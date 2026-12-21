package repo

import (
	"context"
	"errors"
	"testing"

	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/storage"
)

type failingSigner struct{}

func (failingSigner) SignDetached(context.Context, []byte) ([]byte, error) {
	return nil, errors.New("gpg passphrase error")
}

func (failingSigner) SignClear(context.Context, []byte) ([]byte, error) {
	return nil, errors.New("gpg passphrase error")
}

func TestPublishReleaseManifest_AtomicityAndCleanup(t *testing.T) {
	ctx := context.Background()
	fb, err := storage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}

	manifest := &debian.ReleaseManifest{Codename: "bookworm", Suite: "bookworm"}

	// 1. sign=true with signer=nil must error
	if err := publishReleaseManifest(ctx, fb, nil, true, "bookworm", manifest); err == nil {
		t.Fatal("expected error when sign=true and signer=nil")
	}

	// 2. Failing signer must NOT overwrite Release
	if err := publishReleaseManifest(ctx, fb, failingSigner{}, true, "bookworm", manifest); err == nil {
		t.Fatal("expected error from failing signer")
	}
	if exists, _ := fb.Exists(ctx, "dists/bookworm/Release"); exists {
		t.Fatal("Release was uploaded despite GPG signing failure")
	}

	// 3. Unsigned publish must delete stale Release.gpg and InRelease
	_ = fb.PutBytes(ctx, "dists/bookworm/Release.gpg", []byte("old-sig"), "application/pgp-signature")
	_ = fb.PutBytes(ctx, "dists/bookworm/InRelease", []byte("old-inrelease"), "text/plain")
	if err := publishReleaseManifest(ctx, fb, nil, false, "bookworm", manifest); err != nil {
		t.Fatalf("unsigned publish failed: %v", err)
	}
	if exists, _ := fb.Exists(ctx, "dists/bookworm/Release.gpg"); exists {
		t.Error("stale Release.gpg was not deleted on unsigned publish")
	}
	if exists, _ := fb.Exists(ctx, "dists/bookworm/InRelease"); exists {
		t.Error("stale InRelease was not deleted on unsigned publish")
	}
}

func TestDiscoverComponentArchs_NoPrefixLeakAndCompressedOnly(t *testing.T) {
	ctx := context.Background()
	fb, err := storage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}

	_ = fb.PutBytes(ctx, "dists/bookworm/main/binary-amd64/Packages.gz", []byte("gz"), "application/gzip")
	_ = fb.PutBytes(ctx, "dists/bookworm/main-backports/binary-arm64/Packages", []byte("plain"), "text/plain")

	archs, err := discoverComponentArchs(ctx, fb, "bookworm", "main", "")
	if err != nil {
		t.Fatalf("discoverComponentArchs: %v", err)
	}
	if len(archs) != 1 || archs[0] != "amd64" {
		t.Errorf("archs = %v, want [amd64]", archs)
	}
}

func TestIsUnsafeRelativePathAndChecksumBypass(t *testing.T) {
	for _, bad := range []string{"", ".", "./foo", "pool/main/.", "pool/main/", "../pool/a.deb", "/pool/a.deb", `pool\a.deb`} {
		if !isUnsafeRelativePath(bad) {
			t.Errorf("isUnsafeRelativePath(%q) = false, want true", bad)
		}
	}
	if isUnsafeRelativePath("pool/main/a/app/app_1.0_amd64.deb") {
		t.Error("valid pool path rejected")
	}

	mismatches := comparePackageChecksums(&debian.PackageStanza{Size: 0}, fileChecksums{size: 42, sha256: "abc"})
	if len(mismatches) < 2 {
		t.Errorf("expected size and missing-digest mismatches, got: %v", mismatches)
	}
}
