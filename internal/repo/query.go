package repo

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/logging"
	"github.com/fruitsforge/debpub/internal/storage"
)

// ListOptions specifies repository scope and filtering criteria for listing packages.
type ListOptions struct {
	Codename     string
	Component    string
	Architecture string
	Pattern      string
}

// ShowOptions specifies repository scope and lookup criteria for inspecting a package.
type ShowOptions struct {
	Codename     string
	Component    string
	Architecture string
	Package      string
	Version      string
}

// Querier performs read-only package queries against Debian repository Packages indices.
type Querier struct {
	storage storage.StorageBackend
}

// NewQuerier creates a new Querier backed by the given StorageBackend.
func NewQuerier(backend storage.StorageBackend) *Querier {
	return &Querier{storage: backend}
}

// ListPackages reads matching Packages indices from storage, filters by optional name pattern,
// deduplicates identical package stanzas, and returns them sorted deterministically.
func (q *Querier) ListPackages(ctx context.Context, opts ListOptions) ([]*debian.PackageStanza, error) {
	if opts.Codename == "" {
		return nil, errors.New("repo: codename is required")
	}
	if opts.Component == "" {
		opts.Component = config.DefaultComponent
	}

	matchName, matchMode, err := compileNameMatcher(opts.Pattern)
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}

	slog.DebugContext(ctx, "Listing repository packages",
		"codename", opts.Codename,
		"component", opts.Component,
		"arch", opts.Architecture,
		"pattern", opts.Pattern,
		"matchMode", matchMode,
	)

	archs, err := discoverComponentArchs(ctx, q.storage, opts.Codename, opts.Component, opts.Architecture)
	if err != nil {
		return nil, fmt.Errorf("query: failed discovering architectures: %w", err)
	}
	slog.DebugContext(ctx, "Discovered architectures for query", "archs", archs, "count", len(archs))

	results := make([]*debian.PackageStanza, 0)
	seen := make(map[string]bool)

	for _, arch := range archs {
		idx, err := readBestPackagesIndex(ctx, q.storage, opts.Codename, opts.Component, arch)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				slog.DebugContext(ctx, "Packages index not found; skipping architecture", "codename", opts.Codename, "component", opts.Component, "arch", arch)
				continue
			}
			return nil, fmt.Errorf("query: failed reading index for %s/%s/%s: %w", opts.Codename, opts.Component, arch, err)
		}

		slog.DebugContext(ctx, "Loaded Packages index for query", "codename", opts.Codename, "component", opts.Component, "arch", arch, "packages", len(idx.Packages))

		for _, stanza := range idx.Packages {
			if !matchName(stanza.Package) {
				logging.Trace(ctx, "Skipping package not matching pattern",
					"package", stanza.Package, "version", stanza.Version, "arch", stanza.Architecture, "pattern", opts.Pattern)
				continue
			}
			key := stanzaIdentityKey(stanza)
			if seen[key] {
				logging.Trace(ctx, "Skipping duplicate package stanza",
					"package", stanza.Package, "version", stanza.Version, "arch", stanza.Architecture)
				continue
			}
			seen[key] = true
			results = append(results, stanza)
		}
	}

	sortPackageStanzas(results)
	slog.DebugContext(ctx, "Completed package list query", "matched", len(results))
	return results, nil
}

// ShowPackage locates matching package stanzas by name and optional version across discovered architectures.
// When opts.Version is empty, the highest Debian version per architecture is selected.
func (q *Querier) ShowPackage(ctx context.Context, opts ShowOptions) ([]*debian.PackageStanza, error) {
	if opts.Codename == "" {
		return nil, errors.New("repo: codename is required")
	}
	if opts.Package == "" {
		return nil, errors.New("repo: package name is required")
	}
	if opts.Component == "" {
		opts.Component = config.DefaultComponent
	}

	slog.DebugContext(ctx, "Showing package metadata",
		"package", opts.Package,
		"version", opts.Version,
		"codename", opts.Codename,
		"component", opts.Component,
		"arch", opts.Architecture,
	)

	archs, err := discoverComponentArchs(ctx, q.storage, opts.Codename, opts.Component, opts.Architecture)
	if err != nil {
		return nil, fmt.Errorf("query: failed discovering architectures: %w", err)
	}
	slog.DebugContext(ctx, "Discovered architectures for package lookup", "archs", archs, "count", len(archs))

	results := make([]*debian.PackageStanza, 0, len(archs))
	seen := make(map[string]bool)

	for _, arch := range archs {
		idx, err := readBestPackagesIndex(ctx, q.storage, opts.Codename, opts.Component, arch)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				slog.DebugContext(ctx, "Packages index not found; skipping architecture", "codename", opts.Codename, "component", opts.Component, "arch", arch)
				continue
			}
			return nil, fmt.Errorf("query: failed reading index for %s/%s/%s: %w", opts.Codename, opts.Component, arch, err)
		}

		stanza := idx.Find(opts.Package, opts.Version)
		if stanza == nil {
			logging.Trace(ctx, "Package not present in architecture index",
				"package", opts.Package, "version", opts.Version, "arch", arch)
			continue
		}

		key := stanzaIdentityKey(stanza)
		if seen[key] {
			logging.Trace(ctx, "Skipping duplicate matched stanza",
				"package", stanza.Package, "version", stanza.Version, "arch", stanza.Architecture)
			continue
		}
		seen[key] = true
		results = append(results, stanza)
		logging.Trace(ctx, "Matched package stanza",
			"package", stanza.Package, "version", stanza.Version, "arch", stanza.Architecture, "filename", stanza.Filename)
	}

	if len(results) == 0 {
		return nil, fmt.Errorf("%w: package=%q version=%q arch=%q in %s/%s",
			ErrPackageNotFound, opts.Package, opts.Version, opts.Architecture, opts.Codename, opts.Component)
	}

	sortPackageStanzas(results)
	slog.DebugContext(ctx, "Completed package show query", "package", opts.Package, "matched", len(results))
	return results, nil
}

func stanzaIdentityKey(s *debian.PackageStanza) string {
	return s.Package + "\x00" + s.Version + "\x00" + s.Architecture
}

func sortPackageStanzas(stanzas []*debian.PackageStanza) {
	slices.SortFunc(stanzas, func(a, b *debian.PackageStanza) int {
		if c := cmp.Compare(a.Package, b.Package); c != 0 {
			return c
		}
		if c := debian.CompareVersions(b.Version, a.Version); c != 0 {
			return c
		}
		return cmp.Compare(a.Architecture, b.Architecture)
	})
}
