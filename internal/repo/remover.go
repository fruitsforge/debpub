package repo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"

	"debpub/internal/config"
	"debpub/internal/debian"
	"debpub/internal/lock"
	"debpub/internal/logging"
	"debpub/internal/storage"
)

// RemoveOptions specifies the target package, filters, and pool cleanup behavior for removal.
type RemoveOptions struct {
	Package      string
	Codename     string
	Component    string
	Version      string
	Architecture string
	Purge        bool
}

// RemoveResult summarizes the package stanzas removed from indices and any pool binaries purged or retained.
type RemoveResult struct {
	Removed       []*debian.PackageStanza
	PurgedFiles   []string
	RetainedFiles []string
}

// Remover deletes package entries from Debian repository indices and optionally purges unreferenced pool binaries.
type Remover struct {
	cfg     *config.Config
	storage storage.StorageBackend
	signer  debian.Signer
}

// NewRemover initializes a new Remover engine.
func NewRemover(cfg *config.Config, backend storage.StorageBackend, signer debian.Signer) *Remover {
	return &Remover{
		cfg:     cfg,
		storage: backend,
		signer:  signer,
	}
}

func (r *Remover) normalizeOptions(opts RemoveOptions) (RemoveOptions, error) {
	if opts.Package == "" {
		return opts, errors.New("repo: package name is required")
	}
	if opts.Codename == "" {
		opts.Codename = r.cfg.Codename
	}
	if opts.Codename == "" {
		return opts, errors.New("repo: codename is required")
	}
	if opts.Component == "" {
		opts.Component = r.cfg.Component
		if opts.Component == "" {
			opts.Component = config.DefaultComponent
		}
	}
	return opts, nil
}

// PlanRemove performs a read-only discovery of all package stanzas matching opts.
// Returns ErrPackageNotFound if no matching stanzas exist in the target codename/component.
func (r *Remover) PlanRemove(ctx context.Context, opts RemoveOptions) ([]*debian.PackageStanza, error) {
	opts, err := r.normalizeOptions(opts)
	if err != nil {
		return nil, err
	}

	slog.DebugContext(ctx, "Planning package removal",
		"package", opts.Package,
		"version", opts.Version,
		"arch", opts.Architecture,
		"codename", opts.Codename,
		"component", opts.Component,
	)

	archs, err := discoverComponentArchs(ctx, r.storage, opts.Codename, opts.Component, opts.Architecture)
	if err != nil {
		return nil, fmt.Errorf("remove: failed discovering architectures: %w", err)
	}
	slog.DebugContext(ctx, "Discovered architectures for removal plan", "archs", archs, "count", len(archs))

	var matched []*debian.PackageStanza
	for _, arch := range archs {
		indexPath := path.Join("dists", opts.Codename, opts.Component, "binary-"+arch, "Packages")
		idx, err := readPackagesIndex(ctx, r.storage, indexPath)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				logging.Trace(ctx, "Packages index not found during removal plan; skipping", "path", indexPath, "arch", arch)
				continue
			}
			return nil, fmt.Errorf("remove: failed reading index %s: %w", indexPath, err)
		}

		found := idx.FindAll(opts.Package, opts.Version)
		for _, stanza := range found {
			logging.Trace(ctx, "Planned package stanza for removal",
				"package", stanza.Package, "version", stanza.Version, "arch", arch, "filename", stanza.Filename)
		}
		matched = append(matched, found...)
	}

	if len(matched) == 0 {
		return nil, fmt.Errorf("%w: package=%q version=%q arch=%q in %s/%s",
			ErrPackageNotFound, opts.Package, opts.Version, opts.Architecture, opts.Codename, opts.Component)
	}

	sortPackageStanzas(matched)
	slog.DebugContext(ctx, "Completed removal plan", "package", opts.Package, "matched", len(matched))
	return matched, nil
}

// RemovePackage acquires the distributed lock, removes matching package stanzas from the target
// Packages indices, recompresses and uploads updated indices, activates the Release manifest,
// and optionally deletes unreferenced .deb binaries from pool/ when opts.Purge is true.
func (r *Remover) RemovePackage(ctx context.Context, opts RemoveOptions) (*RemoveResult, error) {
	opts, err := r.normalizeOptions(opts)
	if err != nil {
		return nil, err
	}

	slog.InfoContext(ctx, "Starting package removal",
		"package", opts.Package,
		"version", opts.Version,
		"arch", opts.Architecture,
		"codename", opts.Codename,
		"component", opts.Component,
		"purge", opts.Purge,
	)

	// 1. Acquire distributed lock on target codename.
	if r.cfg.LockEnabled {
		locker := lock.NewLocker(lock.LockerOptions{
			Backend:  r.storage,
			Codename: opts.Codename,
			Timeout:  r.cfg.LockTimeout,
			TTL:      r.cfg.LockTTL,
			Reason:   "debpub remove",
			Metadata: r.cfg.ExtraMetadata,
		})
		if err := locker.Acquire(ctx); err != nil {
			return nil, fmt.Errorf("remove: failed acquiring lock for %s: %w", opts.Codename, err)
		}
		defer func() {
			_ = locker.Release(context.Background())
		}()
	}

	// 2. Discover architectures and remove matched stanzas from each affected Packages index.
	archs, err := discoverComponentArchs(ctx, r.storage, opts.Codename, opts.Component, opts.Architecture)
	if err != nil {
		return nil, fmt.Errorf("remove: failed discovering architectures: %w", err)
	}
	slog.DebugContext(ctx, "Discovered architectures for removal", "archs", archs, "count", len(archs))

	updatedRelPaths := make(map[string]bool)
	var allIndexChecksums []debian.IndexChecksum
	var touchedArchs []string
	var removedStanzas []*debian.PackageStanza

	for _, arch := range archs {
		indexPath := path.Join("dists", opts.Codename, opts.Component, "binary-"+arch, "Packages")
		idx, err := readPackagesIndex(ctx, r.storage, indexPath)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				logging.Trace(ctx, "Packages index not found; skipping architecture", "path", indexPath, "arch", arch)
				continue
			}
			return nil, fmt.Errorf("remove: failed reading index %s: %w", indexPath, err)
		}

		matched := idx.FindAll(opts.Package, opts.Version)
		if len(matched) == 0 {
			logging.Trace(ctx, "No matching package stanzas in architecture index",
				"package", opts.Package, "version", opts.Version, "arch", arch)
			continue
		}

		idx.Remove(opts.Package, opts.Version)
		for _, stanza := range matched {
			slog.InfoContext(ctx, "Removed package stanza from index",
				"package", stanza.Package,
				"version", stanza.Version,
				"arch", arch,
				"filename", stanza.Filename,
			)
		}
		removedStanzas = append(removedStanzas, matched...)
		touchedArchs = append(touchedArchs, arch)

		slog.DebugContext(ctx, "Recompressing and uploading updated Packages index",
			"path", indexPath, "arch", arch, "remainingPackages", len(idx.Packages))
		checksums, err := uploadCompressedIndex(ctx, r.storage, opts.Codename, opts.Component, arch, idx)
		if err != nil {
			return nil, fmt.Errorf("remove: %w", err)
		}
		for _, cs := range checksums {
			updatedRelPaths[cs.Path] = true
			allIndexChecksums = append(allIndexChecksums, cs)
		}
	}

	if len(removedStanzas) == 0 {
		return nil, fmt.Errorf("%w: package=%q version=%q arch=%q in %s/%s",
			ErrPackageNotFound, opts.Package, opts.Version, opts.Architecture, opts.Codename, opts.Component)
	}

	// 3. Preserve untouched existing indices and activate Release manifest (with optional GPG signing).
	if err := finalizeReleaseManifest(
		ctx,
		r.cfg,
		r.storage,
		r.signer,
		opts.Codename,
		updatedRelPaths,
		allIndexChecksums,
		touchedArchs,
		[]string{opts.Component},
	); err != nil {
		return nil, fmt.Errorf("remove: %w", err)
	}

	sortPackageStanzas(removedStanzas)
	result := &RemoveResult{
		Removed: removedStanzas,
	}

	// 4. Optional pool cleanup: delete removed .deb binaries if unreferenced by any dists/ index.
	if opts.Purge {
		purged, retained, err := r.purgeUnreferencedPoolFiles(ctx, removedStanzas)
		if err != nil {
			return nil, fmt.Errorf("remove: %w", err)
		}
		result.PurgedFiles = purged
		result.RetainedFiles = retained
	}

	slog.InfoContext(ctx, "Package removal completed successfully",
		"package", opts.Package,
		"codename", opts.Codename,
		"component", opts.Component,
		"removedStanzas", len(result.Removed),
		"purgedFiles", len(result.PurgedFiles),
		"retainedFiles", len(result.RetainedFiles),
	)
	return result, nil
}

func (r *Remover) purgeUnreferencedPoolFiles(ctx context.Context, removed []*debian.PackageStanza) ([]string, []string, error) {
	candidateSet := make(map[string]bool, len(removed))
	var candidates []string
	for _, stanza := range removed {
		fn := strings.TrimPrefix(stanza.Filename, "/")
		if fn == "" || candidateSet[fn] {
			continue
		}
		candidateSet[fn] = true
		candidates = append(candidates, fn)
	}
	slices.Sort(candidates)

	if len(candidates) == 0 {
		return nil, nil, nil
	}

	slog.DebugContext(ctx, "Checking pool references across all distributions before purge", "candidates", len(candidates))
	referenced, err := collectReferencedPoolFiles(ctx, r.storage)
	if err != nil {
		return nil, nil, err
	}

	var purged, retained []string
	for _, fn := range candidates {
		if referenced[fn] {
			slog.InfoContext(ctx, "Retaining pool file still referenced by another index", "filename", fn)
			retained = append(retained, fn)
			continue
		}

		slog.InfoContext(ctx, "Purging unreferenced pool file", "filename", fn)
		if err := r.storage.Delete(ctx, fn); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				slog.DebugContext(ctx, "Pool file already absent during purge", "filename", fn)
				continue
			}
			return nil, nil, fmt.Errorf("failed deleting unreferenced pool file %s: %w", fn, err)
		}
		purged = append(purged, fn)
	}

	return purged, retained, nil
}
