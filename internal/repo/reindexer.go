package repo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"

	"github.com/fruitsforge/debpub/internal/compress"
	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/logging"
	"github.com/fruitsforge/debpub/internal/storage"
)

// ErrNoPoolPackages is returned when no Debian binary packages (.deb, .udeb, .ddeb)
// are discovered under the scanned pool/ directory.
var ErrNoPoolPackages = errors.New("repo: no Debian packages found in pool")

// ReindexOptions controls repository reindexing scope and execution mode.
type ReindexOptions struct {
	AllComponents bool
	DryRun        bool
}

// GeneratedIndex holds a generated uncompressed Packages index for a single component and architecture.
type GeneratedIndex struct {
	Component    string
	Architecture string
	Path         string
	Content      []byte
	PackageCount int
}

// ReindexResult summarizes the indexes and Release manifest built during a reindex operation.
type ReindexResult struct {
	Codename        string
	Components      []string
	Architectures   []string
	PackagesIndexed int
	Indices         []GeneratedIndex
	Release         []byte
	DryRun          bool
}

// Reindexer rebuilds Debian repository indices and Release manifests from binary packages in pool/.
type Reindexer struct {
	cfg     *config.Config
	storage storage.StorageBackend
	signer  debian.Signer
}

// NewReindexer initializes a new Reindexer engine.
func NewReindexer(cfg *config.Config, backend storage.StorageBackend, signer debian.Signer) *Reindexer {
	return &Reindexer{
		cfg:     cfg,
		storage: backend,
		signer:  signer,
	}
}

type preparedIndex struct {
	component string
	arch      string
	path      string
	raw       []byte
	outputs   []compress.Output
	checksums []debian.IndexChecksum
	pkgCount  int
}

// Reindex scans pool/ for Debian packages, regenerates per-architecture Packages indices
// (with gzip, bzip2, and xz variants), and updates (and optionally signs) the Release manifest.
func (r *Reindexer) Reindex(ctx context.Context, opts ReindexOptions) (*ReindexResult, error) {
	if r.cfg.Codename == "" {
		return nil, errors.New("repo: codename is required for reindex")
	}

	component := r.cfg.Component
	if component == "" {
		component = config.DefaultComponent
	}

	slog.InfoContext(ctx, "Starting repository reindex from pool",
		"codename", r.cfg.Codename,
		"component", component,
		"allComponents", opts.AllComponents,
		"preserveVersions", r.cfg.PreserveVersions,
		"dryRun", opts.DryRun,
	)

	// 1. Acquire distributed locks on pool/ and target codename BEFORE scanning pool/ (skipped in --dry-run).
	if !opts.DryRun {
		lockCtx, releaseLocks, err := acquireRepoLocks(ctx, r.cfg, r.storage, "debpub reindex", true, r.cfg.Codename)
		if err != nil {
			return nil, fmt.Errorf("reindex: %w", err)
		}
		defer releaseLocks()
		ctx = lockCtx
	}

	// 2. Discover pool packages.
	poolByComponent, err := discoverPoolPackages(ctx, r.storage, component, opts.AllComponents)
	if err != nil {
		return nil, fmt.Errorf("reindex: %w", err)
	}
	if len(poolByComponent) == 0 {
		if opts.AllComponents {
			return nil, fmt.Errorf("%w under pool/", ErrNoPoolPackages)
		}
		return nil, fmt.Errorf("%w under pool/%s/", ErrNoPoolPackages, component)
	}

	components := make([]string, 0, len(poolByComponent))
	for comp := range poolByComponent {
		components = append(components, comp)
	}
	slices.Sort(components)

	// 3. Inspect packages and build compressed indices in memory.
	prepared, err := r.buildIndicesFromPool(ctx, components, poolByComponent)
	if err != nil {
		return nil, err
	}

	// 4. Aggregate prepared checksums and scan untouched components BEFORE mutating live storage.
	var allIndexChecksums []debian.IndexChecksum
	var allArchs []string
	allComponents := slices.Clone(components)
	generatedIndices := make([]GeneratedIndex, 0, len(prepared))
	newRelPaths := make(map[string]bool)
	totalIndexed := 0

	for _, item := range prepared {
		allIndexChecksums = append(allIndexChecksums, item.checksums...)
		for _, cs := range item.checksums {
			newRelPaths[cs.Path] = true
		}
		if !slices.Contains(allArchs, item.arch) {
			allArchs = append(allArchs, item.arch)
		}
		totalIndexed += item.pkgCount
		generatedIndices = append(generatedIndices, GeneratedIndex{
			Component:    item.component,
			Architecture: item.arch,
			Path:         item.path,
			Content:      item.raw,
			PackageCount: item.pkgCount,
		})
	}

	reindexedSet := make(map[string]bool, len(components))
	for _, comp := range components {
		reindexedSet[comp] = true
	}

	if !opts.AllComponents {
		existingChecksums, existingArchs, existingComps, err := collectUntouchedComponentIndices(ctx, r.storage, r.cfg.Codename, reindexedSet)
		if err != nil {
			return nil, fmt.Errorf("reindex: failed scanning untouched components: %w", err)
		}
		allIndexChecksums = append(allIndexChecksums, existingChecksums...)
		for _, a := range existingArchs {
			if !slices.Contains(allArchs, a) {
				allArchs = append(allArchs, a)
			}
		}
		for _, comp := range existingComps {
			if !slices.Contains(allComponents, comp) {
				allComponents = append(allComponents, comp)
			}
		}
	}

	for _, a := range r.cfg.Architectures {
		if !slices.Contains(allArchs, a) {
			allArchs = append(allArchs, a)
		}
	}
	slices.Sort(allArchs)
	slices.Sort(allComponents)

	// 5. Build Release manifest (and pre-compute GPG signatures before mutating live Packages* files).
	manifest := buildReleaseManifest(r.cfg, r.cfg.Codename, allArchs, allComponents, allIndexChecksums)
	var releaseBytes []byte

	if opts.DryRun {
		releaseBytes = debian.GenerateRelease(manifest)
	} else {
		prepRelease, err := prepareReleasePayload(ctx, r.signer, r.cfg.Sign, manifest)
		if err != nil {
			return nil, fmt.Errorf("reindex: %w", err)
		}
		releaseBytes = prepRelease.releaseData

		for _, item := range prepared {
			if err := uploadIndexOutputs(ctx, r.storage, r.cfg.Codename, item.component, item.arch, item.outputs); err != nil {
				return nil, fmt.Errorf("reindex: %w", err)
			}
		}
		if err := commitPreparedRelease(ctx, r.storage, r.cfg.Codename, prepRelease); err != nil {
			return nil, fmt.Errorf("reindex: %w", err)
		}
		// 6. Prune obsolete Packages* indices under reindexed components that are no longer in Release.
		if err := r.pruneObsoleteIndices(ctx, opts.AllComponents, reindexedSet, newRelPaths); err != nil {
			return nil, fmt.Errorf("reindex: %w", err)
		}
	}

	slog.InfoContext(ctx, "Repository reindex completed successfully",
		"codename", r.cfg.Codename,
		"components", allComponents,
		"architectures", allArchs,
		"packagesIndexed", totalIndexed,
		"dryRun", opts.DryRun,
	)

	return &ReindexResult{
		Codename:        r.cfg.Codename,
		Components:      allComponents,
		Architectures:   allArchs,
		PackagesIndexed: totalIndexed,
		Indices:         generatedIndices,
		Release:         releaseBytes,
		DryRun:          opts.DryRun,
	}, nil
}

func (r *Reindexer) buildIndicesFromPool(ctx context.Context, components []string, poolByComponent map[string][]string) ([]preparedIndex, error) {
	var prepared []preparedIndex

	for _, comp := range components {
		poolPaths := poolByComponent[comp]
		slog.InfoContext(ctx, "Scanning component pool packages", "component", comp, "files", len(poolPaths))

		stanzas := make([]*debian.PackageStanza, 0, len(poolPaths))
		for _, poolPath := range poolPaths {
			pkg, err := inspectStoredDeb(ctx, r.storage, poolPath)
			if err != nil {
				return nil, fmt.Errorf("reindex: %w", err)
			}
			if pkg.Control.Package == "" || pkg.Control.Version == "" || pkg.Control.Architecture == "" {
				return nil, fmt.Errorf("reindex: package %s is missing required control fields (Package, Version, Architecture)", poolPath)
			}
			logging.Trace(ctx, "Parsed pool package control stanza",
				"component", comp,
				"path", poolPath,
				"package", pkg.Control.Package,
				"version", pkg.Control.Version,
				"arch", pkg.Control.Architecture,
				"size", pkg.Size,
			)
			stanzas = append(stanzas, packageToStanza(pkg, poolPath))
		}

		sortStanzasAscending(stanzas)

		archGroups := make(map[string][]*debian.PackageStanza)
		for _, s := range stanzas {
			archGroups[s.Architecture] = append(archGroups[s.Architecture], s)
		}

		archs := make([]string, 0, len(archGroups))
		for arch := range archGroups {
			archs = append(archs, arch)
		}
		slices.Sort(archs)

		for _, arch := range archs {
			idx := debian.NewIndex()
			for _, s := range archGroups[arch] {
				idx.AddOrUpdate(s, r.cfg.PreserveVersions)
			}

			raw, outputs, checksums, err := compressIndex(r.cfg.Codename, comp, arch, idx)
			if err != nil {
				return nil, fmt.Errorf("reindex: %w", err)
			}

			prepared = append(prepared, preparedIndex{
				component: comp,
				arch:      arch,
				path:      path.Join("dists", r.cfg.Codename, comp, "binary-"+arch, "Packages"),
				raw:       raw,
				outputs:   outputs,
				checksums: checksums,
				pkgCount:  len(idx.Packages),
			})
		}
	}

	return prepared, nil
}

func (r *Reindexer) pruneObsoleteIndices(ctx context.Context, allComponents bool, reindexedComps, activeRelPaths map[string]bool) error {
	distPrefix := path.Join("dists", r.cfg.Codename)
	entries, err := r.storage.List(ctx, distPrefix)
	if err != nil {
		return fmt.Errorf("failed listing dists for obsolete index pruning: %w", err)
	}
	distPrefixSlash := distPrefix + "/"
	for _, item := range entries {
		clean := strings.TrimPrefix(item, "/")
		relPath, ok := strings.CutPrefix(clean, distPrefixSlash)
		if !ok {
			continue
		}
		parts := strings.Split(relPath, "/")
		if len(parts) != 3 {
			continue
		}
		comp, binaryDir, file := parts[0], parts[1], parts[2]
		if !strings.HasPrefix(binaryDir, "binary-") || !isPackagesVariant(file) {
			continue
		}
		if !allComponents && !reindexedComps[comp] {
			continue
		}
		if activeRelPaths[relPath] {
			continue
		}
		slog.InfoContext(ctx, "Pruning obsolete Packages index", "path", clean)
		if err := r.storage.Delete(ctx, clean); err != nil && !errors.Is(err, storage.ErrNotFound) {
			return fmt.Errorf("failed pruning obsolete index %s: %w", clean, err)
		}
	}
	return nil
}
