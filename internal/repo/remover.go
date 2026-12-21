package repo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/fruitsforge/debpub/internal/compress"
	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/logging"
	"github.com/fruitsforge/debpub/internal/storage"
)

// RemoveTarget uniquely identifies a package stanza confirmed for removal.
type RemoveTarget struct {
	Package      string
	Version      string
	Architecture string
	IndexArch    string
	Filename     string
}

// PlannedRemoval pairs a planned package stanza with its exact RemoveTarget identity.
type PlannedRemoval struct {
	Stanza *debian.PackageStanza
	Target RemoveTarget
}

// RemoveOptions specifies the target package, filters, and pool cleanup behavior for removal.
type RemoveOptions struct {
	Package      string
	Codename     string
	Component    string
	Version      string
	Architecture string
	Purge        bool
	// AllowedTargets optionally restricts removal to an operator-confirmed set of package stanzas.
	AllowedTargets []RemoveTarget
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
	planned, err := r.PlanRemoveTargets(ctx, opts)
	if err != nil {
		return nil, err
	}
	stanzas := make([]*debian.PackageStanza, 0, len(planned))
	for _, p := range planned {
		stanzas = append(stanzas, p.Stanza)
	}
	return stanzas, nil
}

// PlanRemoveTargets performs a read-only discovery of all matching package stanzas along with
// their exact RemoveTarget identity (including IndexArch and Filename) for confirmed removal.
func (r *Remover) PlanRemoveTargets(ctx context.Context, opts RemoveOptions) ([]PlannedRemoval, error) {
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

	var matched []PlannedRemoval
	for _, arch := range archs {
		idx, err := readBestPackagesIndex(ctx, r.storage, opts.Codename, opts.Component, arch)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				logging.Trace(ctx, "Packages index not found during removal plan; skipping", "codename", opts.Codename, "component", opts.Component, "arch", arch)
				continue
			}
			return nil, fmt.Errorf("remove: failed reading index for %s/%s/%s: %w", opts.Codename, opts.Component, arch, err)
		}

		found := idx.FindAll(opts.Package, opts.Version)
		for _, stanza := range found {
			logging.Trace(ctx, "Planned package stanza for removal",
				"package", stanza.Package, "version", stanza.Version, "arch", arch, "filename", stanza.Filename)
			matched = append(matched, PlannedRemoval{
				Stanza: stanza,
				Target: RemoveTarget{
					Package:      stanza.Package,
					Version:      stanza.Version,
					Architecture: stanza.Architecture,
					IndexArch:    arch,
					Filename:     stanza.Filename,
				},
			})
		}
	}

	if len(matched) == 0 {
		return nil, fmt.Errorf("%w: package=%q version=%q arch=%q in %s/%s",
			ErrPackageNotFound, opts.Package, opts.Version, opts.Architecture, opts.Codename, opts.Component)
	}

	slices.SortFunc(matched, func(a, b PlannedRemoval) int {
		if c := strings.Compare(a.Stanza.Package, b.Stanza.Package); c != 0 {
			return c
		}
		if c := debian.CompareVersions(b.Stanza.Version, a.Stanza.Version); c != 0 {
			return c
		}
		if c := strings.Compare(a.Stanza.Architecture, b.Stanza.Architecture); c != 0 {
			return c
		}
		return strings.Compare(a.Target.IndexArch, b.Target.IndexArch)
	})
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

	// 1. Acquire distributed lock(s). When purging shared pool/, lock pool/.lock + all dists/.
	var lockCtx context.Context
	var releaseLocks func()
	if opts.Purge {
		lockCtx, releaseLocks, err = acquirePoolAndAllDistLocks(ctx, r.cfg, r.storage, "debpub remove --purge", opts.Codename)
	} else {
		lockCtx, releaseLocks, err = acquireRepoLocks(ctx, r.cfg, r.storage, "debpub remove", false, opts.Codename)
	}
	if err != nil {
		return nil, fmt.Errorf("remove: %w", err)
	}
	defer releaseLocks()
	ctx = lockCtx

	restrictTargets := opts.AllowedTargets != nil
	matchesAllowed := func(stanza *debian.PackageStanza, indexArch string) bool {
		for _, t := range opts.AllowedTargets {
			if t.Package != stanza.Package || t.Version != stanza.Version || t.Architecture != stanza.Architecture {
				continue
			}
			if t.IndexArch != "" && t.IndexArch != indexArch {
				continue
			}
			if t.Filename != "" && t.Filename != stanza.Filename {
				continue
			}
			return true
		}
		return false
	}

	// 2. Discover architectures and stage removal from each affected Packages index.
	archs, err := discoverComponentArchs(ctx, r.storage, opts.Codename, opts.Component, opts.Architecture)
	if err != nil {
		return nil, fmt.Errorf("remove: failed discovering architectures: %w", err)
	}
	slog.DebugContext(ctx, "Discovered architectures for removal", "archs", archs, "count", len(archs))

	type stagedRemovalArch struct {
		arch      string
		outputs   []compress.Output
		checksums []debian.IndexChecksum
	}

	var staged []stagedRemovalArch
	updatedRelPaths := make(map[string]bool)
	var allIndexChecksums []debian.IndexChecksum
	var touchedArchs []string
	var removedStanzas []*debian.PackageStanza

	for _, arch := range archs {
		idx, err := readBestPackagesIndex(ctx, r.storage, opts.Codename, opts.Component, arch)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				logging.Trace(ctx, "Packages index not found; skipping architecture", "codename", opts.Codename, "component", opts.Component, "arch", arch)
				continue
			}
			return nil, fmt.Errorf("remove: failed reading index for %s/%s/%s: %w", opts.Codename, opts.Component, arch, err)
		}

		matched := idx.FindAll(opts.Package, opts.Version)
		if restrictTargets {
			filtered := make([]*debian.PackageStanza, 0, len(matched))
			for _, stanza := range matched {
				if matchesAllowed(stanza, arch) {
					filtered = append(filtered, stanza)
				}
			}
			matched = filtered
		}
		if len(matched) == 0 {
			logging.Trace(ctx, "No matching package stanzas in architecture index",
				"package", opts.Package, "version", opts.Version, "arch", arch)
			continue
		}

		if restrictTargets {
			kept := make([]*debian.PackageStanza, 0, len(idx.Packages))
			for _, existing := range idx.Packages {
				if existing.Package == opts.Package &&
					(opts.Version == "" || existing.Version == opts.Version) &&
					matchesAllowed(existing, arch) {
					continue
				}
				kept = append(kept, existing)
			}
			idx.Packages = kept
		} else {
			idx.Remove(opts.Package, opts.Version)
		}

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

		_, outputs, checksums, err := compressIndex(opts.Codename, opts.Component, arch, idx)
		if err != nil {
			return nil, fmt.Errorf("remove: %w", err)
		}
		staged = append(staged, stagedRemovalArch{arch: arch, outputs: outputs, checksums: checksums})
		for _, cs := range checksums {
			updatedRelPaths[cs.Path] = true
			allIndexChecksums = append(allIndexChecksums, cs)
		}
	}

	if len(removedStanzas) == 0 {
		return nil, fmt.Errorf("%w: package=%q version=%q arch=%q in %s/%s",
			ErrPackageNotFound, opts.Package, opts.Version, opts.Architecture, opts.Codename, opts.Component)
	}

	// 3. Prepare Release manifest and GPG signatures before mutating live Packages* files.
	prepRelease, err := prepareReleaseManifest(
		ctx,
		r.cfg,
		r.storage,
		r.signer,
		opts.Codename,
		updatedRelPaths,
		allIndexChecksums,
		touchedArchs,
		[]string{opts.Component},
	)
	if err != nil {
		return nil, fmt.Errorf("remove: %w", err)
	}

	for _, s := range staged {
		if err := uploadIndexOutputs(ctx, r.storage, opts.Codename, opts.Component, s.arch, s.outputs); err != nil {
			return nil, fmt.Errorf("remove: %w", err)
		}
	}

	if err := commitPreparedRelease(ctx, r.storage, opts.Codename, prepRelease); err != nil {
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
		fn := stanza.Filename
		if fn == "" || candidateSet[fn] {
			continue
		}
		relPool, ok := strings.CutPrefix(fn, "pool/")
		if !ok || isUnsafeRelativePath(fn) || hasHiddenPathSegment(relPool) || !debian.IsDebPackageFile(fn) {
			return nil, nil, fmt.Errorf("refusing to purge unsafe or non-pool filename %q", stanza.Filename)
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
