package repo

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/logging"
	"github.com/fruitsforge/debpub/internal/storage"
)

// DefaultUploadConcurrency is the default number of parallel upload workers.
const DefaultUploadConcurrency = 4

// UploadOptions configures bulk package and directory upload behavior.
type UploadOptions struct {
	Paths       []string
	Raw         bool
	Overwrite   bool
	DryRun      bool
	NoReindex   bool
	Concurrency int
}

// UploadFileResult records the outcome of a single file in an upload run.
type UploadFileResult struct {
	LocalPath  string `json:"local_path"`
	RemotePath string `json:"remote_path"`
	Action     string `json:"action"`
	Size       int64  `json:"size"`
	Error      string `json:"error,omitempty"`
}

// UploadReport summarizes the outcome of a bulk upload run.
type UploadReport struct {
	DryRun        bool               `json:"dry_run"`
	Reindexed     bool               `json:"reindexed"`
	Total         int                `json:"total"`
	Uploaded      int                `json:"uploaded"`
	Overwritten   int                `json:"overwritten"`
	Skipped       int                `json:"skipped"`
	Failed        int                `json:"failed"`
	BytesUploaded int64              `json:"bytes_uploaded"`
	Files         []UploadFileResult `json:"files,omitempty"`
	Errors        []string           `json:"errors,omitempty"`
}

type uploadTarget struct {
	localPath  string
	remotePath string
	size       int64
	pkg        *debian.DebPackage
}

// Uploader bulk-uploads local packages or directory trees to a StorageBackend
// with overwrite protection, dry-run simulation, concurrency, and optional reindexing.
type Uploader struct {
	cfg     *config.Config
	storage storage.StorageBackend
	signer  debian.Signer
}

// NewUploader initializes a new Uploader engine.
func NewUploader(cfg *config.Config, backend storage.StorageBackend, signer debian.Signer) *Uploader {
	return &Uploader{
		cfg:     cfg,
		storage: backend,
		signer:  signer,
	}
}

// Upload resolves local inputs, transfers files concurrently according to opts,
// and optionally acquires the distributed lock to rebuild Packages* and Release metadata.
func (u *Uploader) Upload(ctx context.Context, opts UploadOptions) (*UploadReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	if err := u.validateOptions(opts); err != nil {
		return nil, err
	}

	component := u.cfg.Component
	if component == "" {
		component = config.DefaultComponent
	}

	slog.InfoContext(ctx, "Starting repository upload",
		"paths", len(opts.Paths),
		"raw", opts.Raw,
		"overwrite", opts.Overwrite,
		"dryRun", opts.DryRun,
		"reindex", !opts.NoReindex,
		"concurrency", opts.Concurrency,
		"codename", u.cfg.Codename,
		"component", component,
	)

	targets, err := u.resolveTargets(ctx, opts, component)
	if err != nil {
		return nil, err
	}

	slog.InfoContext(ctx, "Resolved upload targets", "count", len(targets), "raw", opts.Raw)

	report := &UploadReport{
		DryRun: opts.DryRun,
		Total:  len(targets),
		Files:  make([]UploadFileResult, 0, len(targets)),
	}
	if len(targets) == 0 {
		return report, nil
	}

	// Acquire distributed locks when not in --dry-run.
	// Always lock pool/.lock to serialize with Cleaner; also lock dists/<codename>/.lock when reindexing.
	if !opts.DryRun {
		var lockCtx context.Context
		var releaseLocks func()
		if !opts.NoReindex {
			lockCtx, releaseLocks, err = acquireRepoLocks(ctx, u.cfg, u.storage, "debpub upload", true, u.cfg.Codename)
		} else {
			lockCtx, releaseLocks, err = acquireRepoLocks(ctx, u.cfg, u.storage, "debpub upload --no-reindex", true)
		}
		if err != nil {
			return nil, fmt.Errorf("upload: %w", err)
		}
		defer releaseLocks()
		ctx = lockCtx
	}

	uploadedStanzas, skippedStanzas, errs := u.runUploadWorkers(ctx, targets, opts, report)

	slices.SortFunc(report.Files, func(a, b UploadFileResult) int {
		return strings.Compare(a.RemotePath, b.RemotePath)
	})

	// Reindex successfully uploaded/overwritten stanzas (even on partial worker failures so overwritten
	// pool binaries stay in sync with Packages), plus any skipped .deb stanzas missing from the target index.
	var reindexErr error
	if !opts.DryRun && !opts.NoReindex {
		if ctx.Err() != nil {
			reindexErr = fmt.Errorf("upload: reindex aborted: %w", context.Cause(ctx))
		} else {
			indexStanzas := slices.Clone(uploadedStanzas)
			if len(skippedStanzas) > 0 {
				missing, errCheck := u.filterUnindexedStanzas(ctx, component, skippedStanzas)
				if errCheck != nil {
					reindexErr = fmt.Errorf("upload: failed checking skipped packages in target index: %w", errCheck)
				} else {
					indexStanzas = append(indexStanzas, missing...)
				}
			}
			if reindexErr == nil && len(indexStanzas) > 0 {
				slog.InfoContext(ctx, "Rebuilding repository indices after upload",
					"codename", u.cfg.Codename,
					"component", component,
					"packages", len(indexStanzas),
				)
				if err := updateIndicesAndRelease(ctx, u.cfg, u.storage, u.signer, indexStanzas); err != nil {
					reindexErr = fmt.Errorf("upload: reindex failed: %w", err)
				} else {
					report.Reindexed = true
				}
			} else if reindexErr == nil {
				slog.InfoContext(ctx, "No new or unindexed Debian packages uploaded; skipping index regeneration")
			}
		}
	}

	if len(errs) > 0 || reindexErr != nil {
		allErrs := slices.Clone(errs)
		if reindexErr != nil {
			allErrs = append(allErrs, reindexErr)
		}
		slog.WarnContext(ctx, "Repository upload completed with errors",
			"total", report.Total,
			"uploaded", report.Uploaded,
			"overwritten", report.Overwritten,
			"skipped", report.Skipped,
			"failed", report.Failed,
			"reindexed", report.Reindexed,
		)
		return report, fmt.Errorf("upload completed with %d failure(s): %w", len(allErrs), errors.Join(allErrs...))
	}

	slog.InfoContext(ctx, "Repository upload finished",
		"dryRun", report.DryRun,
		"reindexed", report.Reindexed,
		"total", report.Total,
		"uploaded", report.Uploaded,
		"overwritten", report.Overwritten,
		"skipped", report.Skipped,
		"failed", report.Failed,
		"bytes", report.BytesUploaded,
	)

	return report, nil
}

func (u *Uploader) validateOptions(opts UploadOptions) error {
	if len(opts.Paths) == 0 {
		return errors.New("upload: at least one file, pattern, or directory path is required")
	}
	if opts.Concurrency < 1 {
		return fmt.Errorf("upload: concurrency must be >= 1, got %d", opts.Concurrency)
	}
	if !opts.NoReindex && strings.TrimSpace(u.cfg.Codename) == "" {
		return errors.New("upload: missing required --codename (-c) for reindexing (pass --no-reindex to skip metadata updates)")
	}
	return nil
}

func (u *Uploader) resolveTargets(ctx context.Context, opts UploadOptions, component string) ([]uploadTarget, error) {
	if opts.Raw {
		return resolveRawUploadTargets(ctx, opts.Paths, !opts.NoReindex)
	}
	return resolvePoolUploadTargets(ctx, opts.Paths, component)
}

func resolvePoolUploadTargets(ctx context.Context, paths []string, component string) ([]uploadTarget, error) {
	debFiles, err := debian.CollectDebFiles(paths)
	if err != nil {
		return nil, fmt.Errorf("upload: package collection error: %w", err)
	}

	targets := make([]uploadTarget, 0, len(debFiles))
	seenRemote := make(map[string]string, len(debFiles))

	for _, fp := range debFiles {
		pkg, err := inspectDebFile(fp)
		if err != nil {
			return nil, fmt.Errorf("upload: %w", err)
		}
		remotePath := computePoolPath(component, pkg)
		if prev, exists := seenRemote[remotePath]; exists {
			return nil, fmt.Errorf("upload: duplicate target remote path %q from %q and %q", remotePath, prev, fp)
		}
		seenRemote[remotePath] = fp

		logging.Trace(ctx, "Resolved canonical pool upload target",
			"local", fp,
			"remote", remotePath,
			"package", pkg.Control.Package,
			"version", pkg.Control.Version,
			"arch", pkg.Control.Architecture,
			"size", pkg.Size,
		)

		targets = append(targets, uploadTarget{
			localPath:  fp,
			remotePath: remotePath,
			size:       pkg.Size,
			pkg:        pkg,
		})
	}

	slices.SortFunc(targets, func(a, b uploadTarget) int {
		return strings.Compare(a.remotePath, b.remotePath)
	})
	return targets, nil
}

func resolveRawUploadTargets(ctx context.Context, paths []string, parseDebs bool) ([]uploadTarget, error) {
	var targets []uploadTarget
	seenRemote := make(map[string]string)

	addFile := func(localPath, remotePath string, size int64) error {
		remotePath = strings.TrimPrefix(filepath.ToSlash(remotePath), "/")
		if isUnsafeRelativePath(remotePath) {
			return fmt.Errorf("upload: unsafe remote path %q derived from %q", remotePath, localPath)
		}
		if prev, exists := seenRemote[remotePath]; exists {
			return fmt.Errorf("upload: duplicate target remote path %q from %q and %q", remotePath, prev, localPath)
		}
		seenRemote[remotePath] = localPath

		var pkg *debian.DebPackage
		if parseDebs && debian.IsDebPackageFile(localPath) {
			parsed, err := inspectDebFile(localPath)
			if err != nil {
				return fmt.Errorf("upload: %w", err)
			}
			pkg = parsed
		}

		logging.Trace(ctx, "Resolved raw upload target",
			"local", localPath,
			"remote", remotePath,
			"size", size,
			"isDeb", pkg != nil,
		)

		targets = append(targets, uploadTarget{
			localPath:  localPath,
			remotePath: remotePath,
			size:       size,
			pkg:        pkg,
		})
		return nil
	}

	for _, rawInput := range paths {
		input := strings.TrimSpace(rawInput)
		if input == "" {
			continue
		}

		if strings.ContainsAny(input, "*?[") {
			matches, err := filepath.Glob(input)
			if err != nil {
				return nil, fmt.Errorf("upload: invalid pattern %q: %w", input, err)
			}
			if len(matches) == 0 {
				return nil, fmt.Errorf("upload: no files matched pattern %q", input)
			}
			for _, match := range matches {
				fi, err := os.Stat(match)
				if err != nil || fi.IsDir() {
					continue
				}
				if err := addFile(filepath.Clean(match), filepath.Base(match), fi.Size()); err != nil {
					return nil, err
				}
			}
			continue
		}

		fi, err := os.Stat(input)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("upload: file or directory not found: %s", input)
			}
			return nil, fmt.Errorf("upload: unable to access %s: %w", input, err)
		}

		if fi.IsDir() {
			found := 0
			err := filepath.WalkDir(input, func(p string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if d.IsDir() {
					return nil
				}
				info, infoErr := d.Info()
				if infoErr != nil {
					return infoErr
				}
				rel, relErr := filepath.Rel(input, p)
				if relErr != nil {
					return relErr
				}
				found++
				return addFile(filepath.Clean(p), rel, info.Size())
			})
			if err != nil {
				return nil, fmt.Errorf("upload: failed walking directory %s: %w", input, err)
			}
			if found == 0 {
				return nil, fmt.Errorf("upload: no files found in directory %s", input)
			}
			continue
		}

		if err := addFile(filepath.Clean(input), filepath.Base(input), fi.Size()); err != nil {
			return nil, err
		}
	}

	if len(targets) == 0 {
		return nil, errors.New("upload: no files found to upload")
	}

	slices.SortFunc(targets, func(a, b uploadTarget) int {
		return strings.Compare(a.remotePath, b.remotePath)
	})
	return targets, nil
}

type fileUploadOutcome struct {
	result UploadFileResult
	stanza *debian.PackageStanza
	bytes  int64
}

func (u *Uploader) filterUnindexedStanzas(ctx context.Context, component string, skipped []*debian.PackageStanza) ([]*debian.PackageStanza, error) {
	byArch := make(map[string][]*debian.PackageStanza)
	for _, s := range skipped {
		byArch[s.Architecture] = append(byArch[s.Architecture], s)
	}
	var missing []*debian.PackageStanza
	for arch, list := range byArch {
		candidates := list
		if !u.cfg.PreserveVersions {
			bestByPkg := make(map[string]*debian.PackageStanza, len(list))
			for _, s := range list {
				if cur, ok := bestByPkg[s.Package]; !ok || debian.CompareVersions(s.Version, cur.Version) > 0 {
					bestByPkg[s.Package] = s
				}
			}
			candidates = make([]*debian.PackageStanza, 0, len(bestByPkg))
			for _, s := range bestByPkg {
				candidates = append(candidates, s)
			}
		}

		idx, err := readBestPackagesIndex(ctx, u.storage, u.cfg.Codename, component, arch)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			return nil, err
		}
		for _, s := range candidates {
			if idx != nil {
				if !u.cfg.PreserveVersions {
					if latest := idx.Find(s.Package, ""); latest != nil && debian.CompareVersions(s.Version, latest.Version) <= 0 {
						continue
					}
				} else if idx.Find(s.Package, s.Version) != nil {
					continue
				}
			}
			remotePkg, rerr := inspectStoredDeb(ctx, u.storage, s.Filename)
			if rerr != nil {
				return nil, fmt.Errorf("inspect existing remote pool file %s: %w", s.Filename, rerr)
			}
			missing = append(missing, packageToStanza(remotePkg, s.Filename))
		}
	}
	return missing, nil
}

func (u *Uploader) runUploadWorkers(ctx context.Context, targets []uploadTarget, opts UploadOptions, report *UploadReport) ([]*debian.PackageStanza, []*debian.PackageStanza, []error) {
	workerCount := min(opts.Concurrency, len(targets))
	jobs := make(chan uploadTarget, len(targets))
	for _, t := range targets {
		jobs <- t
	}
	close(jobs)

	var (
		wg             sync.WaitGroup
		mu             sync.Mutex
		stanzas        []*debian.PackageStanza
		skippedStanzas []*debian.PackageStanza
		errs           []error
	)

	for workerID := range workerCount {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for target := range jobs {
				if err := ctx.Err(); err != nil {
					mu.Lock()
					report.Failed++
					report.Files = append(report.Files, UploadFileResult{
						LocalPath:  target.localPath,
						RemotePath: target.remotePath,
						Action:     "failed",
						Size:       target.size,
						Error:      err.Error(),
					})
					report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", target.remotePath, err))
					errs = append(errs, fmt.Errorf("%s: %w", target.remotePath, err))
					mu.Unlock()
					continue
				}

				outcome, err := u.uploadOne(ctx, id, target, opts)
				mu.Lock()
				if err != nil {
					report.Failed++
					report.Files = append(report.Files, UploadFileResult{
						LocalPath:  target.localPath,
						RemotePath: target.remotePath,
						Action:     "failed",
						Size:       target.size,
						Error:      err.Error(),
					})
					report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", target.remotePath, err))
					errs = append(errs, fmt.Errorf("%s: %w", target.remotePath, err))
				} else {
					report.Files = append(report.Files, outcome.result)
					switch outcome.result.Action {
					case "upload", "would-upload":
						report.Uploaded++
					case "overwrite", "would-overwrite":
						report.Overwritten++
					case "skip", "would-skip":
						report.Skipped++
					}
					report.BytesUploaded += outcome.bytes
					if outcome.stanza != nil {
						if outcome.result.Action == "skip" {
							skippedStanzas = append(skippedStanzas, outcome.stanza)
						} else {
							stanzas = append(stanzas, outcome.stanza)
						}
					}
				}
				mu.Unlock()
			}
		}(workerID + 1)
	}

	wg.Wait()
	return stanzas, skippedStanzas, errs
}

func (u *Uploader) uploadOne(ctx context.Context, workerID int, target uploadTarget, opts UploadOptions) (fileUploadOutcome, error) {
	logging.Trace(ctx, "Worker checking remote target for upload",
		"worker", workerID,
		"local", target.localPath,
		"remote", target.remotePath,
		"size", target.size,
	)

	exists, err := u.storage.Exists(ctx, target.remotePath)
	if err != nil {
		return fileUploadOutcome{}, fmt.Errorf("storage exists check: %w", err)
	}

	if exists && !opts.Overwrite {
		action := "skip"
		if opts.DryRun {
			action = "would-skip"
		}
		slog.DebugContext(ctx, "Skipping existing remote file (--overwrite is false)",
			"worker", workerID,
			"remote", target.remotePath,
			"dryRun", opts.DryRun,
		)
		var skippedStanza *debian.PackageStanza
		if !opts.DryRun && !opts.Raw && !opts.NoReindex && target.pkg != nil {
			skippedStanza = packageToStanza(target.pkg, target.remotePath)
		}
		return fileUploadOutcome{
			result: UploadFileResult{
				LocalPath:  target.localPath,
				RemotePath: target.remotePath,
				Action:     action,
				Size:       target.size,
			},
			stanza: skippedStanza,
		}, nil
	}

	if opts.DryRun {
		action := "would-upload"
		if exists {
			action = "would-overwrite"
		}
		slog.InfoContext(ctx, "Dry-run upload plan",
			"action", action,
			"local", target.localPath,
			"remote", target.remotePath,
			"size", target.size,
		)
		return fileUploadOutcome{
			result: UploadFileResult{
				LocalPath:  target.localPath,
				RemotePath: target.remotePath,
				Action:     action,
				Size:       target.size,
			},
		}, nil
	}

	f, err := os.Open(target.localPath)
	if err != nil {
		return fileUploadOutcome{}, fmt.Errorf("open local file %s: %w", target.localPath, err)
	}
	defer func() { _ = f.Close() }()

	contentType := "application/octet-stream"
	if debian.IsDebPackageFile(target.localPath) {
		contentType = "application/vnd.debian.binary-package"
	}

	if err := u.storage.Put(ctx, target.remotePath, f, target.size, contentType); err != nil {
		return fileUploadOutcome{}, fmt.Errorf("storage put: %w", err)
	}

	action := "upload"
	if exists {
		action = "overwrite"
		slog.InfoContext(ctx, "Overwrote existing remote file",
			"worker", workerID,
			"remote", target.remotePath,
			"size", target.size,
		)
	} else {
		slog.InfoContext(ctx, "Uploaded file",
			"worker", workerID,
			"remote", target.remotePath,
			"size", target.size,
		)
	}

	var stanza *debian.PackageStanza
	if target.pkg != nil {
		stanza = packageToStanza(target.pkg, target.remotePath)
	}

	return fileUploadOutcome{
		result: UploadFileResult{
			LocalPath:  target.localPath,
			RemotePath: target.remotePath,
			Action:     action,
			Size:       target.size,
		},
		stanza: stanza,
		bytes:  target.size,
	}, nil
}
