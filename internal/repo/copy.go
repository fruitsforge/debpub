package repo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"

	"debpub/internal/config"
	"debpub/internal/debian"
	"debpub/internal/lock"
	"debpub/internal/storage"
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

	// 1. Discover source architectures and locate matching package stanzas before acquiring lock.
	archs, err := discoverComponentArchs(ctx, c.storage, opts.FromCodename, opts.FromComponent, opts.Architecture)
	if err != nil {
		return nil, fmt.Errorf("copy: failed discovering source architectures: %w", err)
	}

	matchedByArch := make(map[string]*debian.PackageStanza)
	var copiedStanzas []*debian.PackageStanza

	for _, arch := range archs {
		srcIndexPath := path.Join("dists", opts.FromCodename, opts.FromComponent, "binary-"+arch, "Packages")
		idx, err := readPackagesIndex(ctx, c.storage, srcIndexPath)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			return nil, fmt.Errorf("copy: failed reading source index %s: %w", srcIndexPath, err)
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

	// 2. Acquire distributed lock on the TARGET codename.
	if c.cfg.LockEnabled {
		locker := lock.NewLocker(lock.LockerOptions{
			Backend:  c.storage,
			Codename: opts.ToCodename,
			Timeout:  c.cfg.LockTimeout,
			TTL:      c.cfg.LockTTL,
			Reason:   "debpub copy",
			Metadata: c.cfg.ExtraMetadata,
		})
		if err := locker.Acquire(ctx); err != nil {
			return nil, fmt.Errorf("copy: failed acquiring lock for target %s: %w", opts.ToCodename, err)
		}
		defer func() {
			_ = locker.Release(context.Background())
		}()
	}

	// 3. Update target Packages indices and upload all compressed variants.
	updatedRelPaths := make(map[string]bool)
	var allIndexChecksums []debian.IndexChecksum
	allArchs := make([]string, 0, len(matchedByArch))
	allComponents := []string{opts.ToComponent}

	sortedArchs := make([]string, 0, len(matchedByArch))
	for arch := range matchedByArch {
		sortedArchs = append(sortedArchs, arch)
	}
	slices.Sort(sortedArchs)

	for _, arch := range sortedArchs {
		stanza := matchedByArch[arch]
		allArchs = append(allArchs, arch)

		targetIndexPath := path.Join("dists", opts.ToCodename, opts.ToComponent, "binary-"+arch, "Packages")
		targetIdx, err := readPackagesIndex(ctx, c.storage, targetIndexPath)
		if err != nil {
			if !errors.Is(err, storage.ErrNotFound) {
				return nil, fmt.Errorf("copy: failed reading target index %s: %w", targetIndexPath, err)
			}
			targetIdx = debian.NewIndex()
		}

		targetIdx.AddOrUpdate(stanza, c.cfg.PreserveVersions)

		checksums, err := uploadCompressedIndex(ctx, c.storage, opts.ToCodename, opts.ToComponent, arch, targetIdx)
		if err != nil {
			return nil, fmt.Errorf("copy: %w", err)
		}
		for _, cs := range checksums {
			updatedRelPaths[cs.Path] = true
			allIndexChecksums = append(allIndexChecksums, cs)
		}
	}

	// 4. Preserve any pre-existing untouched indices in the target codename's Release manifest.
	existingChecksums, existingArchs, existingComps, err := collectExistingDistIndices(ctx, c.storage, opts.ToCodename, updatedRelPaths)
	if err != nil {
		return nil, fmt.Errorf("copy: failed scanning existing target indices: %w", err)
	}
	allIndexChecksums = append(allIndexChecksums, existingChecksums...)
	for _, a := range existingArchs {
		if !slices.Contains(allArchs, a) {
			allArchs = append(allArchs, a)
		}
	}
	for _, a := range c.cfg.Architectures {
		if !slices.Contains(allArchs, a) {
			allArchs = append(allArchs, a)
		}
	}
	for _, comp := range existingComps {
		if !slices.Contains(allComponents, comp) {
			allComponents = append(allComponents, comp)
		}
	}

	// 5. Generate, upload, and optionally sign target Release manifest.
	suite := c.cfg.Suite
	if suite == "" {
		suite = opts.ToCodename
	}
	manifest := &debian.ReleaseManifest{
		Origin:        c.cfg.Origin,
		Label:         c.cfg.Label,
		Suite:         suite,
		Codename:      opts.ToCodename,
		Architectures: allArchs,
		Components:    allComponents,
		Description:   c.cfg.Description,
		Indices:       allIndexChecksums,
	}

	if err := publishReleaseManifest(ctx, c.storage, c.signer, c.cfg.Sign, opts.ToCodename, manifest); err != nil {
		return nil, fmt.Errorf("copy: %w", err)
	}

	slog.Info("Package copy completed successfully",
		"package", opts.Package,
		"from", opts.FromCodename+"/"+opts.FromComponent,
		"to", opts.ToCodename+"/"+opts.ToComponent,
		"copied_stanzas", len(copiedStanzas))

	return &CopyResult{Copied: copiedStanzas}, nil
}
