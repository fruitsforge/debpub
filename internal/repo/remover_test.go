package repo

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/storage"
	"github.com/fruitsforge/debpub/internal/testutil"
)

// lockSpyStorage wraps a StorageBackend to track distributed lock acquisitions and releases.
type lockSpyStorage struct {
	storage.StorageBackend
	mu           sync.Mutex
	lockAcquires []string
	lockReleases []string
	deletedPaths []string
}

func (s *lockSpyStorage) PutIfNotExist(ctx context.Context, path string, data []byte) error {
	err := s.StorageBackend.PutIfNotExist(ctx, path, data)
	if err == nil && strings.HasSuffix(path, "/.lock") {
		s.mu.Lock()
		s.lockAcquires = append(s.lockAcquires, path)
		s.mu.Unlock()
	}
	return err
}

func (s *lockSpyStorage) Delete(ctx context.Context, path string) error {
	err := s.StorageBackend.Delete(ctx, path)
	if err == nil {
		s.mu.Lock()
		s.deletedPaths = append(s.deletedPaths, path)
		if strings.HasSuffix(path, "/.lock") {
			s.lockReleases = append(s.lockReleases, path)
		}
		s.mu.Unlock()
	}
	return err
}

func setupRemoveTestRepo(t *testing.T) (*storage.FileBackend, string) {
	t.Helper()
	repoDir := t.TempDir()
	incomingDir := t.TempDir()

	backend, err := storage.NewFileBackend(repoDir)
	if err != nil {
		t.Fatalf("NewFileBackend failed: %v", err)
	}

	ctx := context.Background()
	pubCfg := config.DefaultConfig()
	pubCfg.Codename = "bookworm"
	pubCfg.Component = "main"
	pubCfg.PreserveVersions = true
	pubCfg.Origin = "TestOrigin"
	pubCfg.Label = "TestLabel"
	pub := NewPublisher(pubCfg, backend, nil)

	debs := []string{
		testutil.WriteTestDebToDisk(t, incomingDir, "demo-app", "1.0.0", "amd64"),
		testutil.WriteTestDebToDisk(t, incomingDir, "demo-app", "2.0.0", "amd64"),
		testutil.WriteTestDebToDisk(t, incomingDir, "demo-app", "2.0.0", "arm64"),
		testutil.WriteTestDebToDisk(t, incomingDir, "keep-app", "1.0.0", "amd64"),
	}
	if err := pub.PublishDebFiles(ctx, debs); err != nil {
		t.Fatalf("PublishDebFiles failed: %v", err)
	}

	return backend, repoDir
}

func TestRemoverRemoveSpecificVersionAndArch(t *testing.T) {
	backend, _ := setupRemoveTestRepo(t)
	ctx := context.Background()

	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"

	remover := NewRemover(cfg, backend, nil)

	// Remove only version 1.0.0 on amd64
	res, err := remover.RemovePackage(ctx, RemoveOptions{
		Package:      "demo-app",
		Codename:     "bookworm",
		Component:    "main",
		Version:      "1.0.0",
		Architecture: "amd64",
	})
	if err != nil {
		t.Fatalf("RemovePackage failed: %v", err)
	}
	if len(res.Removed) != 1 {
		t.Fatalf("Removed count = %d, want 1", len(res.Removed))
	}
	if res.Removed[0].Version != "1.0.0" || res.Removed[0].Architecture != "amd64" {
		t.Errorf("Removed[0] = %s/%s, want 1.0.0/amd64", res.Removed[0].Version, res.Removed[0].Architecture)
	}

	// Verify debpub list (Querier) no longer shows demo-app 1.0.0, but retains 2.0.0 amd64/arm64 and keep-app
	querier := NewQuerier(backend)
	pkgs, err := querier.ListPackages(ctx, ListOptions{Codename: "bookworm", Component: "main"})
	if err != nil {
		t.Fatalf("ListPackages failed: %v", err)
	}
	if len(pkgs) != 3 {
		t.Fatalf("remaining packages = %d, want 3", len(pkgs))
	}
	for _, p := range pkgs {
		if p.Package == "demo-app" && p.Version == "1.0.0" {
			t.Errorf("removed package version 1.0.0 still present in ListPackages")
		}
	}

	// Pool binary should remain because --purge was false
	exists, err := backend.Exists(ctx, "pool/main/d/demo-app/demo-app_1.0.0_amd64.deb")
	if err != nil {
		t.Fatalf("Exists failed: %v", err)
	}
	if !exists {
		t.Errorf("expected pool file to remain when Purge is false")
	}

	// Repository must pass validation after removal
	validator := NewValidator(backend, nil)
	report, err := validator.Validate(ctx, ValidateOptions{Codename: "bookworm", Deep: true})
	if err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	if !report.Valid {
		t.Errorf("expected repository to be valid after removal, issues: %+v", report.Issues)
	}
}

func TestRemoverRemoveAllVersionsAndAllArchs(t *testing.T) {
	backend, _ := setupRemoveTestRepo(t)
	ctx := context.Background()

	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"

	remover := NewRemover(cfg, backend, nil)

	// PlanRemove should find all 3 stanzas of demo-app (1.0.0 amd64, 2.0.0 amd64, 2.0.0 arm64)
	planned, err := remover.PlanRemove(ctx, RemoveOptions{
		Package:   "demo-app",
		Codename:  "bookworm",
		Component: "main",
	})
	if err != nil {
		t.Fatalf("PlanRemove failed: %v", err)
	}
	if len(planned) != 3 {
		t.Fatalf("PlanRemove count = %d, want 3", len(planned))
	}

	// Remove all versions and architectures of demo-app
	res, err := remover.RemovePackage(ctx, RemoveOptions{
		Package:   "demo-app",
		Codename:  "bookworm",
		Component: "main",
	})
	if err != nil {
		t.Fatalf("RemovePackage failed: %v", err)
	}
	if len(res.Removed) != 3 {
		t.Fatalf("Removed count = %d, want 3", len(res.Removed))
	}

	// Verify only keep-app remains; arm64 index is now empty but valid
	querier := NewQuerier(backend)
	pkgs, err := querier.ListPackages(ctx, ListOptions{Codename: "bookworm", Component: "main"})
	if err != nil {
		t.Fatalf("ListPackages failed: %v", err)
	}
	if len(pkgs) != 1 || pkgs[0].Package != "keep-app" {
		t.Fatalf("remaining packages = %+v, want only keep-app", pkgs)
	}

	arm64Packages := readStorageText(t, backend, "dists/bookworm/main/binary-arm64/Packages")
	if strings.TrimSpace(arm64Packages) != "" {
		t.Errorf("expected empty arm64 Packages index, got:\n%s", arm64Packages)
	}

	// Repository must still validate cleanly with empty arm64 index
	validator := NewValidator(backend, nil)
	report, err := validator.Validate(ctx, ValidateOptions{Codename: "bookworm", Deep: true})
	if err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	if !report.Valid {
		t.Errorf("expected repository to be valid with empty arch index, issues: %+v", report.Issues)
	}
}

func TestRemoverLockAcquisitionAndRelease(t *testing.T) {
	fileBackend, _ := setupRemoveTestRepo(t)
	spy := &lockSpyStorage{StorageBackend: fileBackend}
	ctx := context.Background()

	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = true

	remover := NewRemover(cfg, spy, nil)
	if _, err := remover.RemovePackage(ctx, RemoveOptions{
		Package:   "demo-app",
		Codename:  "bookworm",
		Component: "main",
		Version:   "1.0.0",
	}); err != nil {
		t.Fatalf("RemovePackage failed: %v", err)
	}

	wantLock := "dists/bookworm/.lock"
	if !slices.Contains(spy.lockAcquires, wantLock) {
		t.Errorf("expected lock acquire for %s, got %v", wantLock, spy.lockAcquires)
	}
	if !slices.Contains(spy.lockReleases, wantLock) {
		t.Errorf("expected lock release for %s, got %v", wantLock, spy.lockReleases)
	}

	exists, err := fileBackend.Exists(ctx, wantLock)
	if err != nil {
		t.Fatalf("Exists(%s) failed: %v", wantLock, err)
	}
	if exists {
		t.Errorf("lock file %s still exists after RemovePackage completed", wantLock)
	}
}

func TestRemoverPurgeDeletesUnreferencedAndRetainsReferencedPoolFiles(t *testing.T) {
	backend, _ := setupRemoveTestRepo(t)
	ctx := context.Background()

	// Promote demo-app 2.0.0 (amd64 & arm64) to a second codename "trixie" so pool files are shared
	copyCfg := config.DefaultConfig()
	copyCfg.Codename = "bookworm"
	copyCfg.Component = "main"
	copier := NewCopier(copyCfg, backend, nil)
	if _, err := copier.CopyPackage(ctx, CopyOptions{
		Package:       "demo-app",
		FromCodename:  "bookworm",
		FromComponent: "main",
		ToCodename:    "trixie",
		ToComponent:   "main",
		Version:       "2.0.0",
	}); err != nil {
		t.Fatalf("CopyPackage failed: %v", err)
	}

	// Now remove ALL versions of demo-app from bookworm with --purge
	remCfg := config.DefaultConfig()
	remCfg.Codename = "bookworm"
	remCfg.Component = "main"
	remover := NewRemover(remCfg, backend, nil)

	res, err := remover.RemovePackage(ctx, RemoveOptions{
		Package:   "demo-app",
		Codename:  "bookworm",
		Component: "main",
		Purge:     true,
	})
	if err != nil {
		t.Fatalf("RemovePackage with Purge failed: %v", err)
	}

	unreferenced := "pool/main/d/demo-app/demo-app_1.0.0_amd64.deb"
	sharedAMD64 := "pool/main/d/demo-app/demo-app_2.0.0_amd64.deb"
	sharedARM64 := "pool/main/d/demo-app/demo-app_2.0.0_arm64.deb"

	if !slices.Contains(res.PurgedFiles, unreferenced) {
		t.Errorf("expected %s in PurgedFiles, got %v", unreferenced, res.PurgedFiles)
	}
	if !slices.Contains(res.RetainedFiles, sharedAMD64) || !slices.Contains(res.RetainedFiles, sharedARM64) {
		t.Errorf("expected shared 2.0.0 files in RetainedFiles, got %v", res.RetainedFiles)
	}

	// Verify storage state
	if exists, _ := backend.Exists(ctx, unreferenced); exists {
		t.Errorf("expected unreferenced pool file %s to be deleted", unreferenced)
	}
	if exists, _ := backend.Exists(ctx, sharedAMD64); !exists {
		t.Errorf("expected referenced pool file %s to be retained", sharedAMD64)
	}
	if exists, _ := backend.Exists(ctx, sharedARM64); !exists {
		t.Errorf("expected referenced pool file %s to be retained", sharedARM64)
	}

	// Both bookworm and trixie must validate cleanly
	validator := NewValidator(backend, nil)
	report, err := validator.Validate(ctx, ValidateOptions{Deep: true})
	if err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	if !report.Valid {
		t.Errorf("expected repository to be valid after purge, issues: %+v", report.Issues)
	}
}

func TestRemoverSigningAndNotFoundErrors(t *testing.T) {
	backend, _ := setupRemoveTestRepo(t)
	ctx := context.Background()

	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.Sign = true
	signer := &mockSigner{}
	remover := NewRemover(cfg, backend, signer)

	// Missing package / version / arch errors
	errTests := []struct {
		name string
		opts RemoveOptions
	}{
		{
			name: "missing package",
			opts: RemoveOptions{Package: "no-such-pkg", Codename: "bookworm", Component: "main"},
		},
		{
			name: "missing version",
			opts: RemoveOptions{Package: "demo-app", Codename: "bookworm", Component: "main", Version: "9.9.9"},
		},
		{
			name: "missing arch",
			opts: RemoveOptions{Package: "demo-app", Codename: "bookworm", Component: "main", Architecture: "riscv64"},
		},
	}

	for _, tt := range errTests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := remover.RemovePackage(ctx, tt.opts); !errors.Is(err, ErrPackageNotFound) {
				t.Errorf("RemovePackage() error = %v, want ErrPackageNotFound", err)
			}
		})
	}

	// Valid removal with signing enabled
	if _, err := remover.RemovePackage(ctx, RemoveOptions{
		Package:   "demo-app",
		Codename:  "bookworm",
		Component: "main",
		Version:   "1.0.0",
	}); err != nil {
		t.Fatalf("RemovePackage with signing failed: %v", err)
	}

	if !signer.detachedCalled || !signer.clearCalled {
		t.Errorf("expected both Release.gpg and InRelease signing, detached=%v clear=%v", signer.detachedCalled, signer.clearCalled)
	}
	if exists, _ := backend.Exists(ctx, "dists/bookworm/Release.gpg"); !exists {
		t.Errorf("expected Release.gpg to be uploaded")
	}
	if exists, _ := backend.Exists(ctx, "dists/bookworm/InRelease"); !exists {
		t.Errorf("expected InRelease to be uploaded")
	}
}
