// Shared Release manifest activation and dual GPG signing (Release, Release.gpg, InRelease).
// Keep shared internal/repo functions split into separate files by Debian domain concept
// (e.g., index.go for Packages indices, release.go for Release manifests) rather than generic helpers.

package repo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/storage"
)

// preparedRelease holds serialized Release bytes and pre-computed GPG signatures
// ready to be committed after Packages* index variants are uploaded.
type preparedRelease struct {
	releaseData   []byte
	sigData       []byte
	inReleaseData []byte
	sign          bool
}

// prepareReleaseManifest preserves untouched existing indices under dists/<codename>,
// merges architectures and components, generates Release bytes, and pre-computes any
// required GPG signatures in memory before live storage is mutated.
func prepareReleaseManifest(
	ctx context.Context,
	cfg *config.Config,
	backend storage.StorageBackend,
	signer debian.Signer,
	codename string,
	updatedRelPaths map[string]bool,
	updatedChecksums []debian.IndexChecksum,
	touchedArchs []string,
	touchedComponents []string,
) (*preparedRelease, error) {
	existingChecksums, existingArchs, existingComps, err := collectExistingDistIndices(ctx, backend, codename, updatedRelPaths)
	if err != nil {
		return nil, fmt.Errorf("failed scanning existing dist indices: %w", err)
	}

	allChecksums := make([]debian.IndexChecksum, 0, len(updatedChecksums)+len(existingChecksums))
	allChecksums = append(allChecksums, updatedChecksums...)
	allChecksums = append(allChecksums, existingChecksums...)

	allArchs := slices.Clone(touchedArchs)
	for _, a := range existingArchs {
		if !slices.Contains(allArchs, a) {
			allArchs = append(allArchs, a)
		}
	}
	for _, a := range cfg.Architectures {
		if !slices.Contains(allArchs, a) {
			allArchs = append(allArchs, a)
		}
	}

	allComponents := slices.Clone(touchedComponents)
	for _, comp := range existingComps {
		if !slices.Contains(allComponents, comp) {
			allComponents = append(allComponents, comp)
		}
	}

	manifest := buildReleaseManifest(cfg, codename, allArchs, allComponents, allChecksums)
	return prepareReleasePayload(ctx, signer, cfg.Sign, manifest)
}

func buildReleaseManifest(cfg *config.Config, codename string, archs, comps []string, indices []debian.IndexChecksum) *debian.ReleaseManifest {
	suite := cfg.Suite
	if suite == "" {
		suite = codename
	}
	return &debian.ReleaseManifest{
		Origin:        cfg.Origin,
		Label:         cfg.Label,
		Suite:         suite,
		Codename:      codename,
		Architectures: archs,
		Components:    comps,
		Description:   cfg.Description,
		Indices:       indices,
	}
}

func prepareReleasePayload(ctx context.Context, signer debian.Signer, sign bool, manifest *debian.ReleaseManifest) (*preparedRelease, error) {
	if sign && signer == nil {
		return nil, errors.New("phase 3: release signing enabled but GPG signer is nil")
	}

	releaseData := debian.GenerateRelease(manifest)
	var sigData, inReleaseData []byte
	if sign {
		slog.InfoContext(ctx, "Phase 3: Signing Release manifest with GPG")
		var err error
		sigData, err = signer.SignDetached(ctx, releaseData)
		if err != nil {
			return nil, fmt.Errorf("failed creating detached Release.gpg signature: %w", err)
		}
		inReleaseData, err = signer.SignClear(ctx, releaseData)
		if err != nil {
			return nil, fmt.Errorf("failed creating inline InRelease signature: %w", err)
		}
	}

	return &preparedRelease{
		releaseData:   releaseData,
		sigData:       sigData,
		inReleaseData: inReleaseData,
		sign:          sign,
	}, nil
}

func commitPreparedRelease(ctx context.Context, backend storage.StorageBackend, codename string, prep *preparedRelease) error {
	releasePath := path.Join("dists", codename, "Release")
	slog.InfoContext(ctx, "Phase 3: Publishing Release manifest", "path", releasePath)
	if err := backend.PutBytes(ctx, releasePath, prep.releaseData, "text/plain"); err != nil {
		return fmt.Errorf("phase 3: failed uploading Release: %w", err)
	}

	if prep.sign {
		gpgPath := path.Join("dists", codename, "Release.gpg")
		if err := backend.PutBytes(ctx, gpgPath, prep.sigData, "application/pgp-signature"); err != nil {
			return fmt.Errorf("failed uploading Release.gpg: %w", err)
		}
		inReleasePath := path.Join("dists", codename, "InRelease")
		if err := backend.PutBytes(ctx, inReleasePath, prep.inReleaseData, "text/plain"); err != nil {
			return fmt.Errorf("failed uploading InRelease: %w", err)
		}
		return nil
	}

	// Clean up any stale signature files when publishing unsigned Release.
	for _, stale := range []string{"Release.gpg", "InRelease"} {
		stalePath := path.Join("dists", codename, stale)
		if err := backend.Delete(ctx, stalePath); err != nil && !errors.Is(err, storage.ErrNotFound) {
			return fmt.Errorf("phase 3: failed removing stale %s: %w", stalePath, err)
		}
	}
	return nil
}

func publishReleaseManifest(ctx context.Context, backend storage.StorageBackend, signer debian.Signer, sign bool, codename string, manifest *debian.ReleaseManifest) error {
	prep, err := prepareReleasePayload(ctx, signer, sign, manifest)
	if err != nil {
		return err
	}
	return commitPreparedRelease(ctx, backend, codename, prep)
}
