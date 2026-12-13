// Shared Release manifest activation and dual GPG signing (Release, Release.gpg, InRelease).
// Keep shared internal/repo functions split into separate files by Debian domain concept
// (e.g., index.go for Packages indices, release.go for Release manifests) rather than generic helpers.

package repo

import (
	"context"
	"fmt"
	"log/slog"
	"path"

	"debpub/internal/config"
	"debpub/internal/debian"
	"debpub/internal/storage"
)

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

func publishReleaseManifest(ctx context.Context, backend storage.StorageBackend, signer debian.Signer, sign bool, codename string, manifest *debian.ReleaseManifest) error {
	releaseData := debian.GenerateRelease(manifest)
	releasePath := path.Join("dists", codename, "Release")

	slog.Info("Phase 3: Publishing Release manifest", "path", releasePath)
	if err := backend.PutBytes(ctx, releasePath, releaseData, "text/plain"); err != nil {
		return fmt.Errorf("phase 3: failed uploading Release: %w", err)
	}

	if signer != nil && sign {
		slog.Info("Phase 3: Signing Release manifest with GPG")

		sigData, err := signer.SignDetached(ctx, releaseData)
		if err != nil {
			return fmt.Errorf("failed creating detached Release.gpg signature: %w", err)
		}
		gpgPath := path.Join("dists", codename, "Release.gpg")
		if err := backend.PutBytes(ctx, gpgPath, sigData, "application/pgp-signature"); err != nil {
			return fmt.Errorf("failed uploading Release.gpg: %w", err)
		}

		inReleaseData, err := signer.SignClear(ctx, releaseData)
		if err != nil {
			return fmt.Errorf("failed creating inline InRelease signature: %w", err)
		}
		inReleasePath := path.Join("dists", codename, "InRelease")
		if err := backend.PutBytes(ctx, inReleasePath, inReleaseData, "text/plain"); err != nil {
			return fmt.Errorf("failed uploading InRelease: %w", err)
		}
	}
	return nil
}
