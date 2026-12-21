package repo

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/storage"
	"github.com/fruitsforge/debpub/internal/testutil"
)

// spyStorage wraps a StorageBackend to record all write paths (Put / PutBytes).
type spyStorage struct {
	storage.StorageBackend
	mu         sync.Mutex
	putPaths   []string
	putBytesOp []string
}

func (s *spyStorage) Put(ctx context.Context, path string, data io.Reader, size int64, contentType string) error {
	s.mu.Lock()
	s.putPaths = append(s.putPaths, path)
	s.mu.Unlock()
	return s.StorageBackend.Put(ctx, path, data, size, contentType)
}

func (s *spyStorage) PutBytes(ctx context.Context, path string, data []byte, contentType string) error {
	s.mu.Lock()
	s.putBytesOp = append(s.putBytesOp, path)
	s.mu.Unlock()
	return s.StorageBackend.PutBytes(ctx, path, data, contentType)
}

func (s *spyStorage) resetWrites() {
	s.mu.Lock()
	s.putPaths = nil
	s.putBytesOp = nil
	s.mu.Unlock()
}

func (s *spyStorage) poolWrites() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var writes []string
	for _, p := range append(append([]string(nil), s.putPaths...), s.putBytesOp...) {
		if strings.HasPrefix(p, "pool/") {
			writes = append(writes, p)
		}
	}
	return writes
}

// mockSigner implements debian.Signer for testing Release.gpg and InRelease generation.
type mockSigner struct {
	detachedCalled bool
	clearCalled    bool
}

func (m *mockSigner) SignDetached(_ context.Context, data []byte) ([]byte, error) {
	m.detachedCalled = true
	return []byte("-----BEGIN PGP SIGNATURE-----\nMOCK\n-----END PGP SIGNATURE-----\n"), nil
}

func (m *mockSigner) SignClear(_ context.Context, data []byte) ([]byte, error) {
	m.clearCalled = true
	out := append([]byte("-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\n\n"), data...)
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	out = append(out, []byte("-----BEGIN PGP SIGNATURE-----\nMOCK-SIGNATURE\n-----END PGP SIGNATURE-----\n")...)
	return out, nil
}

func readStorageText(t *testing.T, backend storage.StorageBackend, p string) string {
	t.Helper()
	rc, err := backend.Get(context.Background(), p)
	if err != nil {
		t.Fatalf("failed reading %s: %v", p, err)
	}
	data, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("failed reading body of %s: %v", p, err)
	}
	return string(data)
}

func TestCopierPromoteBookwormTestToBookworm(t *testing.T) {
	repoDir := t.TempDir()
	fileBackend, err := storage.NewFileBackend(repoDir)
	if err != nil {
		t.Fatalf("failed creating FileBackend: %v", err)
	}
	spy := &spyStorage{StorageBackend: fileBackend}

	ctx := context.Background()

	// Publish a package into bookworm-test/main
	pubCfg := config.DefaultConfig()
	pubCfg.Codename = "bookworm-test"
	pubCfg.Component = "main"
	pubCfg.Origin = "TestOrigin"
	pubCfg.Label = "TestLabel"
	pub := NewPublisher(pubCfg, spy, nil)

	debPath := testutil.WriteTestDebToDisk(t, repoDir, "promo-app", "1.2.3", "amd64")
	if err := pub.PublishDebFiles(ctx, []string{debPath}); err != nil {
		t.Fatalf("PublishDebFiles failed: %v", err)
	}

	// Reset spy before copy so we only track writes performed by CopyPackage
	spy.resetWrites()

	// Promote promo-app from bookworm-test to bookworm
	copyCfg := config.DefaultConfig()
	copyCfg.Codename = "bookworm-test"
	copyCfg.Component = "main"
	copyCfg.Origin = "TestOrigin"
	copyCfg.Label = "TestLabel"
	copier := NewCopier(copyCfg, spy, nil)

	res, err := copier.CopyPackage(ctx, CopyOptions{
		Package:       "promo-app",
		FromCodename:  "bookworm-test",
		FromComponent: "main",
		ToCodename:    "bookworm",
		ToComponent:   "main",
	})
	if err != nil {
		t.Fatalf("CopyPackage failed: %v", err)
	}
	if len(res.Copied) != 1 {
		t.Fatalf("len(res.Copied) = %d, want 1", len(res.Copied))
	}

	// Acceptance criterion: zero writes to pool/ during copy
	if pw := spy.poolWrites(); len(pw) != 0 {
		t.Errorf("expected zero pool writes during copy, got: %v", pw)
	}

	// Verify target index variants exist
	baseIdx := "dists/bookworm/main/binary-amd64/Packages"
	for _, ext := range []string{"", ".gz", ".bz2", ".xz"} {
		exists, err := spy.Exists(ctx, baseIdx+ext)
		if err != nil || !exists {
			t.Errorf("expected target index %s to exist (err=%v)", baseIdx+ext, err)
		}
	}

	// Verify target Packages contains exact Filename pointing to existing pool binary
	targetPackages := readStorageText(t, spy, baseIdx)
	expectedFilename := "Filename: pool/main/p/promo-app/promo-app_1.2.3_amd64.deb"
	if !strings.Contains(targetPackages, "Package: promo-app") {
		t.Errorf("target Packages missing Package: promo-app:\n%s", targetPackages)
	}
	if !strings.Contains(targetPackages, "Version: 1.2.3") {
		t.Errorf("target Packages missing Version: 1.2.3:\n%s", targetPackages)
	}
	if !strings.Contains(targetPackages, expectedFilename) {
		t.Errorf("target Packages missing %q:\n%s", expectedFilename, targetPackages)
	}

	// Verify target Release manifest
	targetRelease := readStorageText(t, spy, "dists/bookworm/Release")
	for _, want := range []string{
		"Codename: bookworm",
		"Suite: bookworm",
		"Architectures: amd64",
		"Components: main",
		"main/binary-amd64/Packages",
		"main/binary-amd64/Packages.gz",
		"main/binary-amd64/Packages.bz2",
		"main/binary-amd64/Packages.xz",
	} {
		if !strings.Contains(targetRelease, want) {
			t.Errorf("target Release missing %q:\n%s", want, targetRelease)
		}
	}

	// Verify target lock released cleanly
	lockExists, _ := spy.Exists(ctx, "dists/bookworm/.lock")
	if lockExists {
		t.Errorf("target lock dists/bookworm/.lock was not released")
	}
}

func TestCopierVersionAndArchFiltering(t *testing.T) {
	repoDir := t.TempDir()
	backend, err := storage.NewFileBackend(repoDir)
	if err != nil {
		t.Fatalf("failed creating FileBackend: %v", err)
	}
	ctx := context.Background()

	// Publish multiple versions and architectures to bookworm-test
	pubCfg := config.DefaultConfig()
	pubCfg.Codename = "bookworm-test"
	pubCfg.Component = "main"
	pubCfg.PreserveVersions = true
	pub := NewPublisher(pubCfg, backend, nil)

	debs := []string{
		testutil.WriteTestDebToDisk(t, repoDir, "multi-app", "1.2.0", "amd64"),
		testutil.WriteTestDebToDisk(t, repoDir, "multi-app", "1.10.0", "amd64"),
		testutil.WriteTestDebToDisk(t, repoDir, "multi-app", "1.10.0", "arm64"),
	}
	if err := pub.PublishDebFiles(ctx, debs); err != nil {
		t.Fatalf("PublishDebFiles failed: %v", err)
	}

	t.Run("default copies latest version across all architectures", func(t *testing.T) {
		copyCfg := config.DefaultConfig()
		copyCfg.Codename = "bookworm-test"
		copyCfg.Component = "main"
		copier := NewCopier(copyCfg, backend, nil)

		res, err := copier.CopyPackage(ctx, CopyOptions{
			Package:       "multi-app",
			FromCodename:  "bookworm-test",
			FromComponent: "main",
			ToCodename:    "bookworm-all",
			ToComponent:   "main",
		})
		if err != nil {
			t.Fatalf("CopyPackage failed: %v", err)
		}
		if len(res.Copied) != 2 {
			t.Fatalf("len(res.Copied) = %d, want 2 (amd64 + arm64)", len(res.Copied))
		}

		amd64Pkg := readStorageText(t, backend, "dists/bookworm-all/main/binary-amd64/Packages")
		if !strings.Contains(amd64Pkg, "Version: 1.10.0") || strings.Contains(amd64Pkg, "Version: 1.2.0") {
			t.Errorf("expected only latest version 1.10.0 in amd64 index:\n%s", amd64Pkg)
		}

		arm64Pkg := readStorageText(t, backend, "dists/bookworm-all/main/binary-arm64/Packages")
		if !strings.Contains(arm64Pkg, "Version: 1.10.0") {
			t.Errorf("expected version 1.10.0 in arm64 index:\n%s", arm64Pkg)
		}
	})

	t.Run("explicit version and arch filter", func(t *testing.T) {
		copyCfg := config.DefaultConfig()
		copyCfg.Codename = "bookworm-test"
		copyCfg.Component = "main"
		copier := NewCopier(copyCfg, backend, nil)

		res, err := copier.CopyPackage(ctx, CopyOptions{
			Package:       "multi-app",
			FromCodename:  "bookworm-test",
			FromComponent: "main",
			ToCodename:    "bookworm-pinned",
			ToComponent:   "contrib",
			Version:       "1.2.0",
			Architecture:  "amd64",
		})
		if err != nil {
			t.Fatalf("CopyPackage failed: %v", err)
		}
		if len(res.Copied) != 1 || res.Copied[0].Version != "1.2.0" {
			t.Fatalf("expected single copied stanza 1.2.0, got: %+v", res.Copied)
		}

		amd64Pkg := readStorageText(t, backend, "dists/bookworm-pinned/contrib/binary-amd64/Packages")
		if !strings.Contains(amd64Pkg, "Version: 1.2.0") {
			t.Errorf("expected version 1.2.0 in contrib/binary-amd64:\n%s", amd64Pkg)
		}
		if !strings.Contains(amd64Pkg, "Filename: pool/main/m/multi-app/multi-app_1.2.0_amd64.deb") {
			t.Errorf("expected original pool/main Filename to be reused:\n%s", amd64Pkg)
		}

		// arm64 should NOT have been created
		exists, _ := backend.Exists(ctx, "dists/bookworm-pinned/contrib/binary-arm64/Packages")
		if exists {
			t.Errorf("did not expect arm64 index when --arch amd64 was specified")
		}
	})
}

func TestCopierPreservesExistingTargetIndicesAndSigns(t *testing.T) {
	repoDir := t.TempDir()
	backend, err := storage.NewFileBackend(repoDir)
	if err != nil {
		t.Fatalf("failed creating FileBackend: %v", err)
	}
	ctx := context.Background()

	// Seed target codename "bookworm" with an existing arm64 package in main
	targetPubCfg := config.DefaultConfig()
	targetPubCfg.Codename = "bookworm"
	targetPubCfg.Component = "main"
	targetPub := NewPublisher(targetPubCfg, backend, nil)
	existingArmDeb := testutil.WriteTestDebToDisk(t, repoDir, "existing-arm", "1.0.0", "arm64")
	if err := targetPub.PublishDebFiles(ctx, []string{existingArmDeb}); err != nil {
		t.Fatalf("seed target publish failed: %v", err)
	}

	// Seed source codename "bookworm-test" with an amd64 package
	srcPubCfg := config.DefaultConfig()
	srcPubCfg.Codename = "bookworm-test"
	srcPubCfg.Component = "main"
	srcPub := NewPublisher(srcPubCfg, backend, nil)
	newAmdDeb := testutil.WriteTestDebToDisk(t, repoDir, "promoted-amd", "2.0.0", "amd64")
	if err := srcPub.PublishDebFiles(ctx, []string{newAmdDeb}); err != nil {
		t.Fatalf("seed source publish failed: %v", err)
	}

	// Copy promoted-amd from bookworm-test to bookworm with GPG signing enabled
	signer := &mockSigner{}
	copyCfg := config.DefaultConfig()
	copyCfg.Codename = "bookworm-test"
	copyCfg.Component = "main"
	copyCfg.Sign = true
	copier := NewCopier(copyCfg, backend, signer)

	if _, err := copier.CopyPackage(ctx, CopyOptions{
		Package:       "promoted-amd",
		FromCodename:  "bookworm-test",
		FromComponent: "main",
		ToCodename:    "bookworm",
		ToComponent:   "main",
	}); err != nil {
		t.Fatalf("CopyPackage failed: %v", err)
	}

	// Verify both amd64 (new) and arm64 (pre-existing) appear in target Release
	rel := readStorageText(t, backend, "dists/bookworm/Release")
	for _, want := range []string{
		"Architectures: amd64 arm64",
		"main/binary-amd64/Packages",
		"main/binary-arm64/Packages",
	} {
		if !strings.Contains(rel, want) {
			t.Errorf("target Release missing %q:\n%s", want, rel)
		}
	}

	// Verify dual GPG signatures generated and stored
	if !signer.detachedCalled || !signer.clearCalled {
		t.Errorf("expected both detached and clear GPG signing, got detached=%v clear=%v", signer.detachedCalled, signer.clearCalled)
	}
	for _, sigPath := range []string{"dists/bookworm/Release.gpg", "dists/bookworm/InRelease"} {
		exists, _ := backend.Exists(ctx, sigPath)
		if !exists {
			t.Errorf("expected %s to exist", sigPath)
		}
	}
}

func TestCopierErrors(t *testing.T) {
	repoDir := t.TempDir()
	backend, err := storage.NewFileBackend(repoDir)
	if err != nil {
		t.Fatalf("failed creating FileBackend: %v", err)
	}
	ctx := context.Background()

	// Seed one package in bookworm-test/main
	pubCfg := config.DefaultConfig()
	pubCfg.Codename = "bookworm-test"
	pubCfg.Component = "main"
	pub := NewPublisher(pubCfg, backend, nil)
	deb := testutil.WriteTestDebToDisk(t, repoDir, "only-pkg", "1.0.0", "amd64")
	if err := pub.PublishDebFiles(ctx, []string{deb}); err != nil {
		t.Fatalf("PublishDebFiles failed: %v", err)
	}

	copyCfg := config.DefaultConfig()
	copyCfg.Codename = "bookworm-test"
	copyCfg.Component = "main"
	copier := NewCopier(copyCfg, backend, nil)

	tests := []struct {
		name    string
		opts    CopyOptions
		wantErr error
	}{
		{
			name: "same source and target codename and component",
			opts: CopyOptions{
				Package:       "only-pkg",
				FromCodename:  "bookworm-test",
				FromComponent: "main",
				ToCodename:    "bookworm-test",
				ToComponent:   "main",
			},
			wantErr: ErrSameSourceAndTarget,
		},
		{
			name: "package does not exist",
			opts: CopyOptions{
				Package:       "ghost-pkg",
				FromCodename:  "bookworm-test",
				FromComponent: "main",
				ToCodename:    "bookworm",
				ToComponent:   "main",
			},
			wantErr: ErrPackageNotFound,
		},
		{
			name: "requested version does not exist",
			opts: CopyOptions{
				Package:       "only-pkg",
				FromCodename:  "bookworm-test",
				FromComponent: "main",
				ToCodename:    "bookworm",
				ToComponent:   "main",
				Version:       "9.9.9",
			},
			wantErr: ErrPackageNotFound,
		},
		{
			name: "requested arch does not exist",
			opts: CopyOptions{
				Package:       "only-pkg",
				FromCodename:  "bookworm-test",
				FromComponent: "main",
				ToCodename:    "bookworm",
				ToComponent:   "main",
				Architecture:  "arm64",
			},
			wantErr: ErrPackageNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := copier.CopyPackage(ctx, tt.opts)
			if err == nil {
				t.Fatalf("expected error %v, got nil", tt.wantErr)
			}
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("error = %v, want errors.Is(_, %v)", err, tt.wantErr)
			}
		})
	}
}
