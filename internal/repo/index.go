// Shared Packages* index storage operations (discovery, reading, compression, upload, and checksum scanning).
// Keep shared internal/repo functions split into separate files by Debian domain concept
// (e.g., index.go for Packages indices, release.go for Release manifests) rather than generic helpers.

package repo

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"strings"

	"github.com/dsnet/compress/bzip2"
	"github.com/ulikunitz/xz"

	"debpub/internal/compress"
	"debpub/internal/config"
	"debpub/internal/debian"
	"debpub/internal/logging"
	"debpub/internal/storage"
)

type distIndexTarget struct {
	codename  string
	component string
	arch      string
}

// discoverAllDistIndices enumerates all unique (codename, component, arch) index tuples under dists/.
func discoverAllDistIndices(ctx context.Context, backend storage.StorageBackend) ([]distIndexTarget, error) {
	logging.Trace(ctx, "Discovering all Packages indices under dists/")
	entries, err := backend.List(ctx, "dists")
	if err != nil {
		return nil, fmt.Errorf("failed listing dists/: %w", err)
	}

	seen := make(map[distIndexTarget]bool)
	var targets []distIndexTarget

	for _, item := range entries {
		clean := strings.TrimPrefix(item, "/")
		rel, ok := strings.CutPrefix(clean, "dists/")
		if !ok {
			continue
		}
		parts := strings.Split(rel, "/")
		if len(parts) != 4 {
			continue
		}
		codename, component, binaryDir, file := parts[0], parts[1], parts[2], parts[3]
		if codename == "" || strings.HasPrefix(codename, ".") || component == "" || strings.HasPrefix(component, ".") {
			continue
		}
		arch, ok := strings.CutPrefix(binaryDir, "binary-")
		if !ok || arch == "" || !isPackagesVariant(file) {
			continue
		}

		target := distIndexTarget{codename: codename, component: component, arch: arch}
		if seen[target] {
			continue
		}
		seen[target] = true
		targets = append(targets, target)
		logging.Trace(ctx, "Discovered dist index target", "codename", codename, "component", component, "arch", arch)
	}

	slices.SortFunc(targets, func(a, b distIndexTarget) int {
		if a.codename != b.codename {
			return strings.Compare(a.codename, b.codename)
		}
		if a.component != b.component {
			return strings.Compare(a.component, b.component)
		}
		return strings.Compare(a.arch, b.arch)
	})

	slog.DebugContext(ctx, "Discovered repository dist indices", "count", len(targets))
	return targets, nil
}

// discoverDistCodenames enumerates all sorted active distribution codenames present under dists/.
func discoverDistCodenames(ctx context.Context, backend storage.StorageBackend) ([]string, error) {
	logging.Trace(ctx, "Discovering distribution codenames under dists/")
	entries, err := backend.List(ctx, "dists")
	if err != nil {
		return nil, fmt.Errorf("failed listing dists/: %w", err)
	}

	discovered := make(map[string]bool)
	for _, item := range entries {
		clean := strings.TrimPrefix(item, "/")
		rel, ok := strings.CutPrefix(clean, "dists/")
		if !ok {
			continue
		}
		parts := strings.Split(rel, "/")
		if len(parts) >= 2 && parts[0] != "" && !strings.HasPrefix(parts[0], ".") {
			discovered[parts[0]] = true
		}
	}

	codenames := make([]string, 0, len(discovered))
	for c := range discovered {
		codenames = append(codenames, c)
	}
	slices.Sort(codenames)
	slog.DebugContext(ctx, "Discovered distribution codenames", "codenames", codenames, "count", len(codenames))
	return codenames, nil
}

func discoverComponentArchs(ctx context.Context, backend storage.StorageBackend, codename, component, filterArch string) ([]string, error) {
	if filterArch != "" {
		return []string{filterArch}, nil
	}

	prefix := path.Join("dists", codename, component)
	entries, err := backend.List(ctx, prefix)
	if err != nil {
		return nil, err
	}

	prefixSlash := prefix + "/"
	seen := make(map[string]bool)
	var archs []string
	for _, item := range entries {
		rel, ok := strings.CutPrefix(strings.TrimPrefix(item, "/"), prefixSlash)
		if !ok {
			continue
		}
		parts := strings.Split(rel, "/")
		if len(parts) != 2 || !isPackagesVariant(parts[1]) {
			continue
		}
		if arch, ok := strings.CutPrefix(parts[0], "binary-"); ok && arch != "" && !seen[arch] {
			seen[arch] = true
			archs = append(archs, arch)
		}
	}
	slices.Sort(archs)
	return archs, nil
}

func readPackagesIndex(ctx context.Context, backend storage.StorageBackend, indexPath string) (*debian.Index, error) {
	rc, err := backend.Get(ctx, indexPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, err
	}
	return debian.ParseIndex(data)
}

func readBestPackagesIndex(ctx context.Context, backend storage.StorageBackend, codename, component, arch string) (*debian.Index, error) {
	baseDir := path.Join("dists", codename, component, "binary-"+arch)
	candidates := []string{"Packages", "Packages.gz", "Packages.bz2", "Packages.xz"}

	for _, name := range candidates {
		indexPath := path.Join(baseDir, name)
		rc, err := backend.Get(ctx, indexPath)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			return nil, err
		}
		raw, readErr := io.ReadAll(rc)
		_ = rc.Close()
		if readErr != nil {
			return nil, fmt.Errorf("failed reading %s: %w", indexPath, readErr)
		}
		decoded, decErr := decodePackagesBytes(name, raw)
		if decErr != nil {
			return nil, fmt.Errorf("failed decoding %s: %w", indexPath, decErr)
		}
		idx, parseErr := debian.ParseIndex(decoded)
		if parseErr != nil {
			return nil, fmt.Errorf("failed parsing %s: %w", indexPath, parseErr)
		}
		slog.DebugContext(ctx, "Loaded Packages index", "path", indexPath, "packages", len(idx.Packages))
		return idx, nil
	}

	return nil, storage.ErrNotFound
}

func decodePackagesBytes(relPath string, data []byte) ([]byte, error) {
	switch {
	case strings.HasSuffix(relPath, ".gz"):
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer func() { _ = gr.Close() }()
		return io.ReadAll(gr)
	case strings.HasSuffix(relPath, ".bz2"):
		br, err := bzip2.NewReader(bytes.NewReader(data), nil)
		if err != nil {
			return nil, err
		}
		defer func() { _ = br.Close() }()
		return io.ReadAll(br)
	case strings.HasSuffix(relPath, ".xz"):
		xr, err := xz.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		return io.ReadAll(xr)
	default:
		return data, nil
	}
}

func compressIndex(codename, component, arch string, idx *debian.Index) ([]byte, []compress.Output, []debian.IndexChecksum, error) {
	binaryArch := "binary-" + arch
	rawIndex := idx.Serialize()
	compressedRes, err := compress.CompressAll(rawIndex)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("compression failed for %s/%s/%s: %w", codename, component, binaryArch, err)
	}

	relPathBase := path.Join(component, binaryArch, "Packages")
	outputs := compressedRes.AllOutputs()
	checksums := make([]debian.IndexChecksum, 0, len(outputs))
	for _, out := range outputs {
		checksums = append(checksums, debian.IndexChecksum{
			Path:   relPathBase + out.Ext,
			Size:   out.Size,
			MD5:    out.MD5,
			SHA1:   out.SHA1,
			SHA256: out.SHA256,
			SHA512: out.SHA512,
		})
	}
	return rawIndex, outputs, checksums, nil
}

func indexVariantContentType(ext string) string {
	switch ext {
	case ".gz":
		return "application/gzip"
	case ".bz2":
		return "application/x-bzip2"
	case ".xz":
		return "application/x-xz"
	default:
		return "text/plain"
	}
}

func uploadIndexOutputs(ctx context.Context, backend storage.StorageBackend, codename, component, arch string, outputs []compress.Output) error {
	baseDir := path.Join("dists", codename, component, "binary-"+arch)
	for _, out := range outputs {
		variantStoragePath := baseDir + "/Packages" + out.Ext
		slog.InfoContext(ctx, "Phase 2: Uploading index variant", "path", variantStoragePath, "size", out.Size)
		if err := backend.PutBytes(ctx, variantStoragePath, out.Data, indexVariantContentType(out.Ext)); err != nil {
			return fmt.Errorf("failed uploading index variant %s: %w", variantStoragePath, err)
		}
	}
	return nil
}

func collectExistingDistIndices(ctx context.Context, backend storage.StorageBackend, codename string, skipRelPaths map[string]bool) ([]debian.IndexChecksum, []string, []string, error) {
	return collectDistIndices(ctx, backend, codename, skipRelPaths, nil)
}

func collectUntouchedComponentIndices(ctx context.Context, backend storage.StorageBackend, codename string, skipComponents map[string]bool) ([]debian.IndexChecksum, []string, []string, error) {
	return collectDistIndices(ctx, backend, codename, nil, skipComponents)
}

func collectDistIndices(ctx context.Context, backend storage.StorageBackend, codename string, skipRelPaths, skipComponents map[string]bool) ([]debian.IndexChecksum, []string, []string, error) {
	distPrefix := path.Join("dists", codename)
	entries, err := backend.List(ctx, distPrefix)
	if err != nil {
		return nil, nil, nil, err
	}

	var checksums []debian.IndexChecksum
	var archs []string
	var comps []string

	distPrefixSlash := distPrefix + "/"
	for _, item := range entries {
		clean := strings.TrimPrefix(item, "/")
		if !strings.HasPrefix(clean, distPrefixSlash) {
			continue
		}
		relPath := strings.TrimPrefix(clean, distPrefixSlash)
		parts := strings.Split(relPath, "/")
		if len(parts) != 3 {
			continue
		}
		comp, binaryDir, file := parts[0], parts[1], parts[2]
		if !strings.HasPrefix(binaryDir, "binary-") || !isPackagesVariant(file) {
			continue
		}
		if skipComponents[comp] {
			continue
		}
		arch := strings.TrimPrefix(binaryDir, "binary-")
		if comp != "" && !slices.Contains(comps, comp) {
			comps = append(comps, comp)
		}
		if arch != "" && !slices.Contains(archs, arch) {
			archs = append(archs, arch)
		}
		if skipRelPaths[relPath] {
			continue
		}

		cs, err := checksumStoredFile(ctx, backend, clean, relPath)
		if err != nil {
			return nil, nil, nil, err
		}
		checksums = append(checksums, cs)
	}

	return checksums, archs, comps, nil
}

func isPackagesVariant(name string) bool {
	switch name {
	case "Packages", "Packages.gz", "Packages.bz2", "Packages.xz":
		return true
	default:
		return false
	}
}

func checksumStoredFile(ctx context.Context, backend storage.StorageBackend, storagePath, relPath string) (debian.IndexChecksum, error) {
	rc, err := backend.Get(ctx, storagePath)
	if err != nil {
		return debian.IndexChecksum{}, fmt.Errorf("failed reading existing target index %s: %w", storagePath, err)
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		return debian.IndexChecksum{}, fmt.Errorf("failed reading body of %s: %w", storagePath, err)
	}

	sums := hashBytes(data)

	return debian.IndexChecksum{
		Path:   relPath,
		Size:   sums.size,
		MD5:    sums.md5,
		SHA1:   sums.sha1,
		SHA256: sums.sha256,
		SHA512: sums.sha512,
	}, nil
}

// updateIndicesAndRelease merges stanzas into per-architecture Packages indices, uploads all
// compressed variants, preserves untouched existing indices under dists/<codename>, and publishes
// (and optionally GPG-signs) the Release manifest.
func updateIndicesAndRelease(
	ctx context.Context,
	cfg *config.Config,
	backend storage.StorageBackend,
	signer debian.Signer,
	stanzas []*debian.PackageStanza,
) error {
	component := cfg.Component
	if component == "" {
		component = config.DefaultComponent
	}

	sorted := slices.Clone(stanzas)
	sortStanzasAscending(sorted)

	archGroups := make(map[string][]*debian.PackageStanza)
	for _, s := range sorted {
		archGroups[s.Architecture] = append(archGroups[s.Architecture], s)
	}

	sortedArchs := make([]string, 0, len(archGroups))
	for arch := range archGroups {
		sortedArchs = append(sortedArchs, arch)
	}
	slices.Sort(sortedArchs)

	type stagedArch struct {
		arch      string
		outputs   []compress.Output
		checksums []debian.IndexChecksum
	}

	staged := make([]stagedArch, 0, len(sortedArchs))
	updatedRelPaths := make(map[string]bool)
	var allIndexChecksums []debian.IndexChecksum
	allArchs := make([]string, 0, len(sortedArchs))
	allComponents := []string{component}

	// Stage: read, merge, and compress all architectures in memory before mutating storage.
	for _, arch := range sortedArchs {
		allArchs = append(allArchs, arch)
		index, err := readBestPackagesIndex(ctx, backend, cfg.Codename, component, arch)
		if err != nil {
			if !errors.Is(err, storage.ErrNotFound) {
				return fmt.Errorf("phase 2: error reading existing index for %s/%s/%s: %w", cfg.Codename, component, arch, err)
			}
			slog.DebugContext(ctx, "No existing Packages index found; initializing new index", "codename", cfg.Codename, "component", component, "arch", arch)
			index = debian.NewIndex()
		}

		for _, s := range archGroups[arch] {
			slog.DebugContext(ctx, "Merging package stanza into index",
				"package", s.Package,
				"version", s.Version,
				"arch", s.Architecture,
				"preserveVersions", cfg.PreserveVersions,
			)
			index.AddOrUpdate(s, cfg.PreserveVersions)
		}

		_, outputs, checksums, err := compressIndex(cfg.Codename, component, arch, index)
		if err != nil {
			return fmt.Errorf("phase 2: %w", err)
		}
		staged = append(staged, stagedArch{arch: arch, outputs: outputs, checksums: checksums})
		for _, cs := range checksums {
			updatedRelPaths[cs.Path] = true
			allIndexChecksums = append(allIndexChecksums, cs)
		}
	}

	// Upload all staged index variants.
	for _, s := range staged {
		if err := uploadIndexOutputs(ctx, backend, cfg.Codename, component, s.arch, s.outputs); err != nil {
			return fmt.Errorf("phase 2: %w", err)
		}
	}

	// Preserve any pre-existing untouched indices under dists/<codename> and activate Release manifest.
	return finalizeReleaseManifest(ctx, cfg, backend, signer, cfg.Codename, updatedRelPaths, allIndexChecksums, allArchs, allComponents)
}
