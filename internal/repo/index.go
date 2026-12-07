// Shared Packages* index storage operations (discovery, reading, compression, upload, and checksum scanning).
// Keep shared internal/repo functions split into separate files by Debian domain concept
// (e.g., index.go for Packages indices, release.go for Release manifests) rather than generic helpers.

package repo

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"strings"

	"debpub/internal/compress"
	"debpub/internal/debian"
	"debpub/internal/storage"
)

func discoverComponentArchs(ctx context.Context, backend storage.StorageBackend, codename, component, filterArch string) ([]string, error) {
	if filterArch != "" {
		return []string{filterArch}, nil
	}

	prefix := path.Join("dists", codename, component)
	entries, err := backend.List(ctx, prefix)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool)
	var archs []string
	for _, item := range entries {
		if path.Base(item) != "Packages" {
			continue
		}
		for part := range strings.SplitSeq(item, "/") {
			if arch, ok := strings.CutPrefix(part, "binary-"); ok {
				if arch != "" && !seen[arch] {
					seen[arch] = true
					archs = append(archs, arch)
				}
				break
			}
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

func uploadCompressedIndex(ctx context.Context, backend storage.StorageBackend, codename, component, arch string, idx *debian.Index) ([]debian.IndexChecksum, error) {
	binaryArch := "binary-" + arch
	rawIndex := idx.Serialize()
	compressedRes, err := compress.CompressAll(rawIndex)
	if err != nil {
		return nil, fmt.Errorf("compression failed for %s/%s/%s: %w", codename, component, binaryArch, err)
	}

	baseDir := path.Join("dists", codename, component, binaryArch)
	relPathBase := path.Join(component, binaryArch, "Packages")
	outputs := compressedRes.AllOutputs()
	checksums := make([]debian.IndexChecksum, 0, len(outputs))

	for _, out := range outputs {
		variantStoragePath := baseDir + "/Packages" + out.Ext
		variantRelPath := relPathBase + out.Ext

		slog.Info("Phase 2: Uploading index variant", "path", variantStoragePath, "size", out.Size)
		if err := backend.PutBytes(ctx, variantStoragePath, out.Data, "text/plain"); err != nil {
			return nil, fmt.Errorf("failed uploading index variant %s: %w", variantStoragePath, err)
		}

		checksums = append(checksums, debian.IndexChecksum{
			Path:   variantRelPath,
			Size:   out.Size,
			MD5:    out.MD5,
			SHA1:   out.SHA1,
			SHA256: out.SHA256,
			SHA512: out.SHA512,
		})
	}
	return checksums, nil
}

func collectExistingDistIndices(ctx context.Context, backend storage.StorageBackend, codename string, skipRelPaths map[string]bool) ([]debian.IndexChecksum, []string, []string, error) {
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

	md5Sum := md5.Sum(data)
	sha1Sum := sha1.Sum(data)
	sha256Sum := sha256.Sum256(data)
	sha512Sum := sha512.Sum512(data)

	return debian.IndexChecksum{
		Path:   relPath,
		Size:   int64(len(data)),
		MD5:    hex.EncodeToString(md5Sum[:]),
		SHA1:   hex.EncodeToString(sha1Sum[:]),
		SHA256: hex.EncodeToString(sha256Sum[:]),
		SHA512: hex.EncodeToString(sha512Sum[:]),
	}, nil
}
