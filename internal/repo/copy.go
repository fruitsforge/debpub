package repo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/fruitsforge/debpub/internal/compress"
	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/storage"
)

var (
	// ErrPackageNotFound is returned when the requested package (and optional version/arch)
	// cannot be found in the source codename/component.
	ErrPackageNotFound = errors.New("repo: package not found in source index")

	// ErrSameSourceAndTarget is returned when source and target codename and component are identical.
	ErrSameSourceAndTarget = errors.New("repo: source and target codename/component must differ")
)

// CopyOptions specifies the source, target, and filtering parameters for copying a package.
type CopyOptions struct {
	Package       string
	FromCodename  string
	FromComponent string
	ToCodename    string
	ToComponent   string
	Version       string
	Architecture  string
}

// CopyResult summarizes the package stanzas copied to the target distribution.
type CopyResult struct {
	Copied []*debian.PackageStanza
}

// Copier promotes or copies package metadata between codenames and/or components
// without re-uploading binaries in pool/.
type Copier struct {
	cfg     *config.Config
	storage storage.StorageBackend
	signer  debian.Signer
}

// NewCopier initializes a new Copier engine.
func NewCopier(cfg *config.Config, backend storage.StorageBackend, signer debian.Signer) *Copier {
	return &Copier{
		cfg:     cfg,
		storage: backend,
		signer:  signer,
	}
}

// CopyPackage locates matching package stanzas in the source codename/component,
// merges them into the target codename/component indices (reusing existing pool/ paths),
// and rebuilds and optionally signs the target Release manifest.
func (c *Copier) CopyPackage(ctx context.Context, opts CopyOptions) (*CopyResult, error) {
	if opts.Package == "" {
		return nil, errors.New("repo: package name is required")
	}
	if opts.FromCodename == "" {
		return nil, errors.New("repo: source codename is required")
	}
	if opts.ToCodename == "" {
		return nil, errors.New("repo: target codename is required")
	}
	if opts.FromComponent == "" {
		opts.FromComponent = c.cfg.Component
		if opts.FromComponent == "" {
			opts.FromComponent = config.DefaultComponent
		}
	}
	if opts.ToComponent == "" {
		opts.ToComponent = opts.FromComponent
	}
	if opts.FromCodename == opts.ToCodename && opts.FromComponent == opts.ToComponent {
		return nil, fmt.Errorf("%w: %s/%s", ErrSameSourceAndTarget, opts.FromCodename, opts.FromComponent)
	}

	// 1. Acquire distributed locks on pool/ plus source and target codenames in global sorted order
	// before reading source indices so concurrent purges/cleaners cannot race.
	lockCtx, releaseLocks, err := acquireRepoLocks(ctx, c.cfg, c.storage, "debpub copy", true, opts.FromCodename, opts.ToCodename)
	if err != nil {
		return nil, fmt.Errorf("copy: %w", err)
	}
	defer releaseLocks()
	ctx = lockCtx

	// 2. Discover source architectures and locate matching package stanzas under lock.
	archs, err := discoverComponentArchs(ctx, c.storage, opts.FromCodename, opts.FromComponent, opts.Architecture)
	if err != nil {
		return nil, fmt.Errorf("copy: failed discovering source architectures: %w", err)
	}

	matchedByArch := make(map[string]*debian.PackageStanza)
	var copiedStanzas []*debian.PackageStanza

	for _, arch := range archs {
		idx, err := readBestPackagesIndex(ctx, c.storage, opts.FromCodename, opts.FromComponent, arch)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			return nil, fmt.Errorf("copy: failed reading source index for %s/%s/%s: %w", opts.FromCodename, opts.FromComponent, arch, err)
		}

		stanza := idx.Find(opts.Package, opts.Version)
		if stanza == nil {
			continue
		}

		matchedByArch[arch] = stanza
		copiedStanzas = append(copiedStanzas, stanza)
		slog.Info("Located package stanza in source index",
			"package", stanza.Package,
			"version", stanza.Version,
			"arch", arch,
			"filename", stanza.Filename)
	}

	if len(copiedStanzas) == 0 {
		return nil, fmt.Errorf("%w: package=%q version=%q arch=%q in %s/%s",
			ErrPackageNotFound, opts.Package, opts.Version, opts.Architecture, opts.FromCodename, opts.FromComponent)
	}

	// 3. Stage and upload target Packages indices and all compressed variants.
	type stagedCopyArch struct {
		arch      string
		outputs   []compress.Output
		checksums []debian.IndexChecksum
	}

	updatedRelPaths := make(map[string]bool)
	var allIndexChecksums []debian.IndexChecksum
	allArchs := make([]string, 0, len(matchedByArch))
	allComponents := []string{opts.ToComponent}

	sortedArchs := make([]string, 0, len(matchedByArch))
	for arch := range matchedByArch {
		sortedArchs = append(sortedArchs, arch)
	}
	slices.Sort(sortedArchs)

	staged := make([]stagedCopyArch, 0, len(sortedArchs))
	for _, arch := range sortedArchs {
		stanza := matchedByArch[arch]
		allArchs = append(allArchs, arch)

		targetIdx, err := readBestPackagesIndex(ctx, c.storage, opts.ToCodename, opts.ToComponent, arch)
		if err != nil {
			if !errors.Is(err, storage.ErrNotFound) {
				return nil, fmt.Errorf("copy: failed reading target index for %s/%s/%s: %w", opts.ToCodename, opts.ToComponent, arch, err)
			}
			targetIdx = debian.NewIndex()
		}

		targetIdx.AddOrUpdate(stanza, c.cfg.PreserveVersions)

		_, outputs, checksums, err := compressIndex(opts.ToCodename, opts.ToComponent, arch, targetIdx)
		if err != nil {
			return nil, fmt.Errorf("copy: %w", err)
		}
		staged = append(staged, stagedCopyArch{arch: arch, outputs: outputs, checksums: checksums})
		for _, cs := range checksums {
			updatedRelPaths[cs.Path] = true
			allIndexChecksums = append(allIndexChecksums, cs)
		}
	}

	// 4. Prepare target Release manifest and GPG signatures before mutating live Packages* files.
	prepRelease, err := prepareReleaseManifest(ctx, c.cfg, c.storage, c.signer, opts.ToCodename, updatedRelPaths, allIndexChecksums, allArchs, allComponents)
	if err != nil {
		return nil, fmt.Errorf("copy: %w", err)
	}

	for _, s := range staged {
		if err := uploadIndexOutputs(ctx, c.storage, opts.ToCodename, opts.ToComponent, s.arch, s.outputs); err != nil {
			return nil, fmt.Errorf("copy: %w", err)
		}
	}

	if err := commitPreparedRelease(ctx, c.storage, opts.ToCodename, prepRelease); err != nil {
		return nil, fmt.Errorf("copy: %w", err)
	}

	slog.Info("Package copy completed successfully",
		"package", opts.Package,
		"from", opts.FromCodename+"/"+opts.FromComponent,
		"to", opts.ToCodename+"/"+opts.ToComponent,
		"copied_stanzas", len(copiedStanzas))

	return &CopyResult{Copied: copiedStanzas}, nil
}
