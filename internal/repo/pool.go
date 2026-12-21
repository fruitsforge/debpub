// Shared Debian pool path computation, package inspection, and stanza sorting helpers.
// Keep shared internal/repo functions split into separate files by Debian domain concept
// (e.g., pool.go for pool/package helpers, index.go for Packages indices, release.go for Release manifests).

package repo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/logging"
	"github.com/fruitsforge/debpub/internal/storage"
)

// computePoolPath generates the canonical Debian pool storage path:
// pool/<component>/<prefix>/<package>/<package>_<version>_<arch>.deb
// For packages beginning with "lib" (len > 3), prefix is the first 4 characters (e.g. "libf").
func computePoolPath(component string, pkg *debian.DebPackage) string {
	if component == "" {
		component = config.DefaultComponent
	}
	pkgName := pkg.Control.Package
	prefix := "_"
	if len(pkgName) > 0 {
		prefix = string(pkgName[0])
		if strings.HasPrefix(pkgName, "lib") && len(pkgName) > 3 {
			prefix = pkgName[:4]
		}
	}

	filename := fmt.Sprintf("%s_%s_%s.deb", pkg.Control.Package, pkg.Control.Version, pkg.Control.Architecture)
	return path.Join("pool", component, prefix, pkgName, filename)
}

// inspectDebFile opens a local Debian binary package and parses its control metadata and checksums.
func inspectDebFile(filePath string) (*debian.DebPackage, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed opening deb %s: %w", filePath, err)
	}
	defer func() { _ = f.Close() }()

	pkg, err := debian.ParseDebReader(f)
	if err != nil {
		return nil, fmt.Errorf("failed parsing deb %s: %w", filePath, err)
	}
	return pkg, nil
}

// inspectStoredDeb streams a Debian binary package (.deb, .udeb, .ddeb) from storage and parses
// its control metadata and checksums (MD5, SHA1, SHA256, SHA512).
func inspectStoredDeb(ctx context.Context, backend storage.StorageBackend, poolPath string) (*debian.DebPackage, error) {
	logging.Trace(ctx, "Inspecting stored Debian package", "path", poolPath)
	rc, err := backend.Get(ctx, poolPath)
	if err != nil {
		return nil, fmt.Errorf("failed opening stored package %s: %w", poolPath, err)
	}
	defer func() { _ = rc.Close() }()

	pkg, err := debian.ParseDebReader(rc)
	if err != nil {
		return nil, fmt.Errorf("failed parsing stored package %s: %w", poolPath, err)
	}
	return pkg, nil
}

// discoverPoolPackages scans pool/<component>/ (or all components under pool/ when allComponents
// is true) for Debian binary packages (.deb, .udeb, .ddeb), returning a map of component -> sorted pool paths.
func discoverPoolPackages(ctx context.Context, backend storage.StorageBackend, component string, allComponents bool) (map[string][]string, error) {
	listPrefix := "pool"
	requiredPrefix := "pool/"
	if !allComponents {
		if component == "" {
			component = config.DefaultComponent
		}
		listPrefix = path.Join("pool", component)
		requiredPrefix = listPrefix + "/"
	}

	logging.Trace(ctx, "Scanning storage pool for Debian packages", "prefix", listPrefix, "allComponents", allComponents)
	entries, err := backend.List(ctx, listPrefix)
	if err != nil {
		return nil, fmt.Errorf("failed listing %s: %w", listPrefix, err)
	}

	byComponent := make(map[string][]string)
	seen := make(map[string]bool)

	for _, item := range entries {
		clean := strings.TrimPrefix(item, "/")
		if !strings.HasPrefix(clean, requiredPrefix) {
			continue
		}
		if !debian.IsDebPackageFile(clean) {
			logging.Trace(ctx, "Skipping non-package pool entry", "path", clean)
			continue
		}

		rel := strings.TrimPrefix(clean, "pool/")
		parts := strings.Split(rel, "/")
		if len(parts) < 2 {
			continue
		}
		comp := parts[0]
		if comp == "" || strings.HasPrefix(comp, ".") {
			continue
		}
		if strings.HasPrefix(path.Base(clean), ".") {
			continue
		}
		if seen[clean] {
			continue
		}
		seen[clean] = true
		byComponent[comp] = append(byComponent[comp], clean)
	}

	for comp := range byComponent {
		slices.Sort(byComponent[comp])
	}
	return byComponent, nil
}

// listAllPoolPackageFiles scans pool/ for all Debian binary package files (.deb, .udeb, .ddeb),
// skipping hidden files/directories (e.g. .lock, .debpub-tmp-*, .DS_Store), and returns sorted paths.
func listAllPoolPackageFiles(ctx context.Context, backend storage.StorageBackend) ([]string, error) {
	logging.Trace(ctx, "Scanning pool/ for all Debian package files")
	entries, err := backend.List(ctx, "pool")
	if err != nil {
		return nil, fmt.Errorf("failed listing pool/: %w", err)
	}

	seen := make(map[string]bool, len(entries))
	files := make([]string, 0, len(entries))

	for _, item := range entries {
		clean := strings.TrimPrefix(item, "/")
		rel, ok := strings.CutPrefix(clean, "pool/")
		if !ok || rel == "" {
			continue
		}
		if hasHiddenPathSegment(rel) {
			logging.Trace(ctx, "Skipping hidden pool entry", "path", clean)
			continue
		}
		if !debian.IsDebPackageFile(clean) {
			logging.Trace(ctx, "Skipping non-package pool entry", "path", clean)
			continue
		}
		if seen[clean] {
			continue
		}
		seen[clean] = true
		files = append(files, clean)
	}

	slices.Sort(files)
	slog.DebugContext(ctx, "Completed pool/ package file scan", "count", len(files))
	return files, nil
}

func hasHiddenPathSegment(relPath string) bool {
	for seg := range strings.SplitSeq(relPath, "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

// packageToStanza converts a parsed DebPackage and its repository-relative filename into a PackageStanza.
func packageToStanza(pkg *debian.DebPackage, filename string) *debian.PackageStanza {
	return &debian.PackageStanza{
		PackageControl: pkg.Control,
		Filename:       filename,
		Size:           pkg.Size,
		SHA256:         pkg.SHA256,
		SHA512:         pkg.SHA512,
		SHA1:           pkg.SHA1,
		MD5sum:         pkg.MD5,
	}
}

// sortStanzasAscending orders stanzas deterministically by Package, Architecture, and ascending Debian Version
// so that when multiple versions of the same package are merged in a batch, newer versions take precedence.
func sortStanzasAscending(stanzas []*debian.PackageStanza) {
	slices.SortFunc(stanzas, func(a, b *debian.PackageStanza) int {
		if a.Package != b.Package {
			return strings.Compare(a.Package, b.Package)
		}
		if a.Architecture != b.Architecture {
			return strings.Compare(a.Architecture, b.Architecture)
		}
		return debian.CompareVersions(a.Version, b.Version)
	})
}

// collectReferencedPoolFiles scans every Packages index across all distributions, components,
// and architectures under dists/ and returns the set of normalized pool filenames still referenced.
// Any index read or parse error aborts the scan to prevent deleting a still-referenced binary.
func collectReferencedPoolFiles(ctx context.Context, backend storage.StorageBackend) (map[string]bool, error) {
	targets, err := discoverAllDistIndices(ctx, backend)
	if err != nil {
		return nil, fmt.Errorf("failed discovering dist indices for pool reference scan: %w", err)
	}

	referenced := make(map[string]bool)
	for _, t := range targets {
		idx, err := readBestPackagesIndex(ctx, backend, t.codename, t.component, t.arch)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				logging.Trace(ctx, "Skipping missing index during pool reference scan",
					"codename", t.codename, "component", t.component, "arch", t.arch)
				continue
			}
			return nil, fmt.Errorf("failed reading index %s/%s/binary-%s during pool reference scan: %w",
				t.codename, t.component, t.arch, err)
		}
		for _, stanza := range idx.Packages {
			fn := strings.TrimPrefix(stanza.Filename, "/")
			if fn != "" {
				referenced[fn] = true
				logging.Trace(ctx, "Recorded referenced pool file",
					"filename", fn, "codename", t.codename, "component", t.component, "arch", t.arch)
			}
		}
	}

	slog.DebugContext(ctx, "Completed pool reference scan", "indicesScanned", len(targets), "referencedFiles", len(referenced))
	return referenced, nil
}
