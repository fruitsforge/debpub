package repo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/logging"
	"github.com/fruitsforge/debpub/internal/storage"
)

// DefaultDownloadConcurrency is the default number of concurrent download workers.
const DefaultDownloadConcurrency = 4

// DownloadOptions configures how repository files are gathered and downloaded locally.
type DownloadOptions struct {
	DestDir      string
	All          bool
	FromIndex    bool
	Codename     string
	Component    string
	Include      string
	Exclude      string
	SkipExisting bool
	Overwrite    bool
	Flatten      bool
	Verify       bool
	Concurrency  int
}

// DownloadReport summarizes the outcome of a repository download run.
type DownloadReport struct {
	Total           int      `json:"total"`
	Downloaded      int      `json:"downloaded"`
	Skipped         int      `json:"skipped"`
	Verified        int      `json:"verified"`
	Failed          int      `json:"failed"`
	BytesDownloaded int64    `json:"bytes_downloaded"`
	Errors          []string `json:"errors,omitempty"`
}

type downloadTarget struct {
	remotePath string
	localPath  string
	expected   *debian.PackageStanza
}

// Downloader pulls raw Debian packages and/or repository trees from a StorageBackend.
type Downloader struct {
	storage storage.StorageBackend
}

// NewDownloader initializes a new Downloader engine.
func NewDownloader(backend storage.StorageBackend) *Downloader {
	return &Downloader{storage: backend}
}

// Download gathers targets according to opts and downloads them concurrently to opts.DestDir.
func (d *Downloader) Download(ctx context.Context, opts DownloadOptions) (*DownloadReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	includeRe, excludeRe, err := validateDownloadOptions(opts)
	if err != nil {
		return nil, err
	}

	absDest, err := filepath.Abs(opts.DestDir)
	if err != nil {
		return nil, fmt.Errorf("download: invalid destination directory %q: %w", opts.DestDir, err)
	}

	mode := resolveDownloadMode(opts)
	slog.InfoContext(ctx, "Starting repository download",
		"mode", mode,
		"dest", absDest,
		"concurrency", opts.Concurrency,
		"flatten", opts.Flatten,
		"verify", opts.Verify,
		"overwrite", opts.Overwrite,
	)

	targets, err := d.gatherTargets(ctx, opts)
	if err != nil {
		return nil, err
	}

	beforeFilter := len(targets)
	targets = filterTargets(ctx, targets, includeRe, excludeRe)
	if includeRe != nil || excludeRe != nil {
		slog.DebugContext(ctx, "Applied include/exclude filters",
			"before", beforeFilter,
			"after", len(targets),
			"include", opts.Include,
			"exclude", opts.Exclude,
		)
	}

	if opts.Verify && !opts.FromIndex && len(targets) > 0 {
		d.attachBestEffortChecksums(ctx, opts, targets)
	}

	if err := resolveLocalPaths(absDest, targets, opts.Flatten); err != nil {
		return nil, err
	}

	slog.InfoContext(ctx, "Discovered download targets", "mode", mode, "count", len(targets))

	report := &DownloadReport{
		Total: len(targets),
	}
	if len(targets) == 0 {
		return report, nil
	}

	if err := os.MkdirAll(absDest, 0755); err != nil {
		return nil, fmt.Errorf("download: failed creating destination directory %s: %w", absDest, err)
	}

	errs := d.runWorkers(ctx, targets, opts, report)

	slog.InfoContext(ctx, "Repository download finished",
		"total", report.Total,
		"downloaded", report.Downloaded,
		"skipped", report.Skipped,
		"verified", report.Verified,
		"failed", report.Failed,
		"bytes", report.BytesDownloaded,
	)

	if len(errs) > 0 {
		return report, fmt.Errorf("download completed with %d failure(s): %w", len(errs), errors.Join(errs...))
	}
	return report, nil
}

func validateDownloadOptions(opts DownloadOptions) (*regexp.Regexp, *regexp.Regexp, error) {
	if strings.TrimSpace(opts.DestDir) == "" {
		return nil, nil, errors.New("download: destination directory is required")
	}
	if opts.Concurrency < 1 {
		return nil, nil, fmt.Errorf("download: concurrency must be >= 1, got %d", opts.Concurrency)
	}
	if opts.All && opts.FromIndex {
		return nil, nil, errors.New("download: --all and --from-index are mutually exclusive")
	}
	if opts.All && opts.Flatten {
		return nil, nil, errors.New("download: --all and --flatten are mutually exclusive")
	}
	if opts.FromIndex && strings.TrimSpace(opts.Codename) == "" {
		return nil, nil, errors.New("download: --from-index requires --codename (-c)")
	}

	var includeRe, excludeRe *regexp.Regexp
	var err error
	if opts.Include != "" {
		includeRe, err = regexp.Compile(opts.Include)
		if err != nil {
			return nil, nil, fmt.Errorf("download: invalid --include regex %q: %w", opts.Include, err)
		}
	}
	if opts.Exclude != "" {
		excludeRe, err = regexp.Compile(opts.Exclude)
		if err != nil {
			return nil, nil, fmt.Errorf("download: invalid --exclude regex %q: %w", opts.Exclude, err)
		}
	}
	return includeRe, excludeRe, nil
}

func resolveDownloadMode(opts DownloadOptions) string {
	switch {
	case opts.All:
		return "all"
	case opts.FromIndex:
		return "from-index"
	default:
		return "pool"
	}
}

func (d *Downloader) gatherTargets(ctx context.Context, opts DownloadOptions) ([]downloadTarget, error) {
	switch {
	case opts.All:
		return d.gatherAllTargets(ctx)
	case opts.FromIndex:
		return d.gatherFromIndexTargets(ctx, opts.Codename, opts.Component)
	default:
		return d.gatherPoolTargets(ctx)
	}
}

func (d *Downloader) gatherPoolTargets(ctx context.Context) ([]downloadTarget, error) {
	entries, err := d.storage.List(ctx, "pool")
	if err != nil {
		return nil, fmt.Errorf("download: failed listing pool/: %w", err)
	}

	targets := make([]downloadTarget, 0, len(entries))
	for _, entry := range entries {
		clean := strings.TrimPrefix(entry, "/")
		if clean == "" || strings.HasSuffix(clean, "/") {
			continue
		}
		if !debian.IsDebPackageFile(clean) {
			logging.Trace(ctx, "Skipping non-package file during pool scan", "path", clean)
			continue
		}
		targets = append(targets, downloadTarget{remotePath: clean})
	}
	slices.SortFunc(targets, func(a, b downloadTarget) int {
		return strings.Compare(a.remotePath, b.remotePath)
	})
	return targets, nil
}

func (d *Downloader) gatherAllTargets(ctx context.Context) ([]downloadTarget, error) {
	entries, err := d.storage.List(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("download: failed listing repository root: %w", err)
	}

	targets := make([]downloadTarget, 0, len(entries))
	for _, entry := range entries {
		clean := strings.TrimPrefix(entry, "/")
		if clean == "" || strings.HasSuffix(clean, "/") {
			continue
		}
		targets = append(targets, downloadTarget{remotePath: clean})
	}
	slices.SortFunc(targets, func(a, b downloadTarget) int {
		return strings.Compare(a.remotePath, b.remotePath)
	})
	return targets, nil
}

func (d *Downloader) gatherFromIndexTargets(ctx context.Context, codename, component string) ([]downloadTarget, error) {
	if component == "" {
		component = config.DefaultComponent
	}

	archs, err := discoverComponentArchs(ctx, d.storage, codename, component, "")
	if err != nil {
		return nil, fmt.Errorf("download: failed discovering architectures for %s/%s: %w", codename, component, err)
	}
	slog.DebugContext(ctx, "Discovered component architectures for index download",
		"codename", codename,
		"component", component,
		"architectures", archs,
	)

	byPath := make(map[string]*debian.PackageStanza)
	for _, arch := range archs {
		idx, err := readBestPackagesIndex(ctx, d.storage, codename, component, arch)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			return nil, fmt.Errorf("download: failed reading Packages index for %s/%s/%s: %w", codename, component, arch, err)
		}
		for _, stanza := range idx.Packages {
			filename := strings.TrimPrefix(stanza.Filename, "/")
			if filename == "" {
				continue
			}
			if _, exists := byPath[filename]; !exists {
				byPath[filename] = stanza
			}
		}
	}

	targets := make([]downloadTarget, 0, len(byPath))
	for remotePath, stanza := range byPath {
		targets = append(targets, downloadTarget{
			remotePath: remotePath,
			expected:   stanza,
		})
	}
	slices.SortFunc(targets, func(a, b downloadTarget) int {
		return strings.Compare(a.remotePath, b.remotePath)
	})
	return targets, nil
}

func (d *Downloader) attachBestEffortChecksums(ctx context.Context, opts DownloadOptions, targets []downloadTarget) {
	entries, err := d.storage.List(ctx, "dists")
	if err != nil {
		slog.WarnContext(ctx, "Unable to list dists/ for --verify checksums; continuing without index verification", "error", err)
		return
	}

	checksumByPath := make(map[string]*debian.PackageStanza)
	seenIndexDirs := make(map[string]bool)
	for _, item := range entries {
		clean := strings.TrimPrefix(item, "/")
		parts := strings.Split(clean, "/")
		if len(parts) != 5 || parts[0] != "dists" {
			continue
		}
		codename, comp, binaryDir, file := parts[1], parts[2], parts[3], parts[4]
		if opts.Codename != "" && codename != opts.Codename {
			continue
		}
		if !strings.HasPrefix(binaryDir, "binary-") || !isPackagesVariant(file) {
			continue
		}
		arch := strings.TrimPrefix(binaryDir, "binary-")
		dirKey := codename + "/" + comp + "/" + arch
		if seenIndexDirs[dirKey] {
			continue
		}
		seenIndexDirs[dirKey] = true

		idx, readErr := readBestPackagesIndex(ctx, d.storage, codename, comp, arch)
		if readErr != nil {
			if !errors.Is(readErr, storage.ErrNotFound) {
				slog.WarnContext(ctx, "Skipping unreadable Packages index during best-effort --verify",
					"codename", codename, "component", comp, "arch", arch, "error", readErr)
			}
			continue
		}
		for _, stanza := range idx.Packages {
			fn := strings.TrimPrefix(stanza.Filename, "/")
			if fn != "" {
				checksumByPath[fn] = stanza
			}
		}
	}

	if len(checksumByPath) == 0 {
		slog.WarnContext(ctx, "No readable Packages index found for --verify; checksums cannot be verified")
		return
	}

	matched := 0
	for i := range targets {
		if stanza, ok := checksumByPath[targets[i].remotePath]; ok {
			targets[i].expected = stanza
			matched++
		}
	}
	slog.DebugContext(ctx, "Loaded best-effort checksum metadata for verification",
		"indexedPackages", len(checksumByPath),
		"matchedTargets", matched,
	)
}

func filterTargets(ctx context.Context, targets []downloadTarget, includeRe, excludeRe *regexp.Regexp) []downloadTarget {
	if includeRe == nil && excludeRe == nil {
		return targets
	}
	filtered := make([]downloadTarget, 0, len(targets))
	for _, t := range targets {
		included := includeRe == nil || includeRe.MatchString(t.remotePath)
		excluded := excludeRe != nil && excludeRe.MatchString(t.remotePath)
		logging.Trace(ctx, "Evaluating download target filter",
			"path", t.remotePath,
			"included", included,
			"excluded", excluded,
		)
		if included && !excluded {
			filtered = append(filtered, t)
		}
	}
	return filtered
}

func resolveLocalPaths(absDest string, targets []downloadTarget, flatten bool) error {
	seenLocal := make(map[string]string, len(targets))
	destPrefix := absDest + string(filepath.Separator)

	for i := range targets {
		remote := targets[i].remotePath
		if isUnsafeRelativePath(remote) {
			return fmt.Errorf("download: unsafe remote path %q", remote)
		}

		var localPath string
		if flatten {
			localPath = filepath.Join(absDest, path.Base(remote))
		} else {
			localPath = filepath.Join(absDest, filepath.FromSlash(remote))
		}

		absLocal, err := filepath.Abs(localPath)
		if err != nil {
			return fmt.Errorf("download: failed resolving local path for %q: %w", remote, err)
		}
		if absLocal == absDest || !strings.HasPrefix(absLocal, destPrefix) {
			return fmt.Errorf("download: unsafe remote path %q resolves outside destination", remote)
		}

		if prev, exists := seenLocal[absLocal]; exists {
			return fmt.Errorf("download: flatten filename collision between %q and %q (-> %s)", prev, remote, absLocal)
		}
		seenLocal[absLocal] = remote
		targets[i].localPath = absLocal
	}
	return nil
}

func isUnsafeRelativePath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.Contains(p, "\\") {
		return true
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == "" || part == "." || part == ".." {
			return true
		}
	}
	return false
}

func (d *Downloader) runWorkers(ctx context.Context, targets []downloadTarget, opts DownloadOptions, report *DownloadReport) []error {
	workerCount := min(opts.Concurrency, len(targets))
	jobs := make(chan downloadTarget, len(targets))
	for _, t := range targets {
		jobs <- t
	}
	close(jobs)

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)

	for workerID := range workerCount {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for target := range jobs {
				if err := ctx.Err(); err != nil {
					mu.Lock()
					report.Failed++
					report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", target.remotePath, err))
					errs = append(errs, fmt.Errorf("%s: %w", target.remotePath, err))
					mu.Unlock()
					continue
				}

				outcome, err := d.downloadOne(ctx, id, target, opts)
				mu.Lock()
				if err != nil {
					report.Failed++
					report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", target.remotePath, err))
					errs = append(errs, fmt.Errorf("%s: %w", target.remotePath, err))
				} else {
					if outcome.skipped {
						report.Skipped++
					} else {
						report.Downloaded++
						report.BytesDownloaded += outcome.bytes
					}
					if outcome.verified {
						report.Verified++
					}
				}
				mu.Unlock()
			}
		}(workerID + 1)
	}

	wg.Wait()
	return errs
}

type fileDownloadOutcome struct {
	skipped  bool
	verified bool
	bytes    int64
}

func (d *Downloader) downloadOne(ctx context.Context, workerID int, target downloadTarget, opts DownloadOptions) (outcome fileDownloadOutcome, err error) {
	logging.Trace(ctx, "Worker starting file download",
		"worker", workerID,
		"remote", target.remotePath,
		"local", target.localPath,
	)

	// Check existing local file when --skip-existing is active and --overwrite is false.
	if opts.SkipExisting && !opts.Overwrite {
		if info, statErr := os.Stat(target.localPath); statErr == nil && !info.IsDir() {
			if opts.Verify && target.expected != nil {
				localSums, hashErr := hashLocalFile(target.localPath)
				if hashErr == nil && len(comparePackageChecksums(target.expected, localSums)) == 0 {
					slog.DebugContext(ctx, "Skipping verified existing local file",
						"remote", target.remotePath,
						"local", target.localPath,
					)
					return fileDownloadOutcome{skipped: true, verified: true}, nil
				}
				slog.WarnContext(ctx, "Existing local file failed checksum verification; re-downloading",
					"remote", target.remotePath,
					"local", target.localPath,
				)
			} else {
				slog.DebugContext(ctx, "Skipping existing local file",
					"remote", target.remotePath,
					"local", target.localPath,
				)
				return fileDownloadOutcome{skipped: true}, nil
			}
		}
	}

	localDir := filepath.Dir(target.localPath)
	if err := os.MkdirAll(localDir, 0755); err != nil {
		return fileDownloadOutcome{}, fmt.Errorf("mkdir %s: %w", localDir, err)
	}

	rc, err := d.storage.Get(ctx, target.remotePath)
	if err != nil {
		return fileDownloadOutcome{}, fmt.Errorf("storage get: %w", err)
	}
	defer func() { _ = rc.Close() }()

	tmpFile, err := os.CreateTemp(localDir, ".debpub-dl-*")
	if err != nil {
		return fileDownloadOutcome{}, fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	logging.Trace(ctx, "Created temporary download file", "worker", workerID, "tempPath", tmpPath)

	committed := false
	defer func() {
		if !committed {
			if remErr := os.Remove(tmpPath); remErr == nil {
				logging.Trace(ctx, "Cleaned up temporary download file", "worker", workerID, "tempPath", tmpPath)
			}
		}
	}()

	needVerify := opts.Verify && target.expected != nil
	var (
		written int64
		sums    fileChecksums
	)

	if needVerify {
		sums, err = copyAndHash(tmpFile, rc)
		if err != nil {
			_ = tmpFile.Close()
			slog.WarnContext(ctx, "Download stream interrupted; discarding partial file",
				"remote", target.remotePath,
				"error", err,
			)
			return fileDownloadOutcome{}, fmt.Errorf("stream copy: %w", err)
		}
		written = sums.size
	} else {
		written, err = io.Copy(tmpFile, rc)
		if err != nil {
			_ = tmpFile.Close()
			slog.WarnContext(ctx, "Download stream interrupted; discarding partial file",
				"remote", target.remotePath,
				"error", err,
			)
			return fileDownloadOutcome{}, fmt.Errorf("stream copy: %w", err)
		}
	}

	if err := tmpFile.Close(); err != nil {
		return fileDownloadOutcome{}, fmt.Errorf("close temp file: %w", err)
	}

	if needVerify {
		if mismatches := comparePackageChecksums(target.expected, sums); len(mismatches) > 0 {
			slog.WarnContext(ctx, "Downloaded file failed checksum verification; discarding corrupt file",
				"remote", target.remotePath,
				"mismatches", strings.Join(mismatches, "; "),
			)
			return fileDownloadOutcome{}, fmt.Errorf("checksum mismatch: %s", strings.Join(mismatches, "; "))
		}
		logging.Trace(ctx, "Verified downloaded file checksums",
			"worker", workerID,
			"remote", target.remotePath,
			"size", sums.size,
			"sha256", sums.sha256,
		)
	}

	if err := os.Rename(tmpPath, target.localPath); err != nil {
		return fileDownloadOutcome{}, fmt.Errorf("atomic rename to %s: %w", target.localPath, err)
	}
	committed = true

	logging.Trace(ctx, "Atomically committed downloaded file",
		"worker", workerID,
		"tempPath", tmpPath,
		"local", target.localPath,
	)
	slog.InfoContext(ctx, "Downloaded file",
		"remote", target.remotePath,
		"local", target.localPath,
		"bytes", written,
		"verified", needVerify,
	)

	return fileDownloadOutcome{
		bytes:    written,
		verified: needVerify,
	}, nil
}
