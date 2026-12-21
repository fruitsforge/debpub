package repo

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/storage"
	"github.com/fruitsforge/debpub/internal/testutil"
)

func TestValidatorParityEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("corrupted Release with valid InRelease fails validation", func(t *testing.T) {
		backend, _ := publishFixtureRepo(t, "bookworm", true)
		// Remove Release.gpg so step 3 prefers InRelease; corrupt Release.
		_ = backend.Delete(ctx, "dists/bookworm/Release.gpg")
		if err := backend.PutBytes(ctx, "dists/bookworm/Release", []byte(":::corrupted\n"), "text/plain"); err != nil {
			t.Fatalf("corrupt Release: %v", err)
		}

		v := NewValidator(backend, &mockVerifier{})
		report, err := v.Validate(ctx, ValidateOptions{Codename: "bookworm"})
		if err != nil {
			t.Fatalf("Validate: %v", err)
		}
		if report.Valid {
			t.Fatal("Validate returned Valid=true when Release was corrupted")
		}
	})

	t.Run("unmodeled APT field mismatch between Release and InRelease is caught", func(t *testing.T) {
		backend, _ := publishFixtureRepo(t, "bookworm", true)
		rc, err := backend.Get(ctx, "dists/bookworm/Release")
		if err != nil {
			t.Fatalf("get Release: %v", err)
		}
		origRel, _ := io.ReadAll(rc)
		_ = rc.Close()

		modifiedRel := append([]byte("NotAutomatic: yes\n"), origRel...)
		if err := backend.PutBytes(ctx, "dists/bookworm/Release", modifiedRel, "text/plain"); err != nil {
			t.Fatalf("write modified Release: %v", err)
		}

		v := NewValidator(backend, &mockVerifier{})
		report, err := v.Validate(ctx, ValidateOptions{Codename: "bookworm"})
		if err != nil {
			t.Fatalf("Validate: %v", err)
		}
		if report.Valid {
			t.Fatal("Validate returned Valid=true despite NotAutomatic mismatch between Release and InRelease")
		}
	})
}

type cancelAfterPutBackend struct {
	storage.StorageBackend
	cancel context.CancelFunc
	once   sync.Once
}

func (b *cancelAfterPutBackend) Put(ctx context.Context, p string, data io.Reader, size int64, ct string) error {
	err := b.StorageBackend.Put(ctx, p, data, size, ct)
	if err == nil && strings.HasPrefix(p, "pool/") {
		b.once.Do(b.cancel)
	}
	return err
}

func TestUploaderCancelledBeforeReindexReturnsError(t *testing.T) {
	fb, err := storage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	wrapped := &cancelAfterPutBackend{StorageBackend: fb, cancel: cancel}
	debPath := testutil.WriteTestDebToDisk(t, t.TempDir(), "cancel-app", "1.0.0", "amd64")

	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = false

	uploader := NewUploader(cfg, wrapped, nil)
	report, err := uploader.Upload(ctx, UploadOptions{
		Paths:       []string{debPath},
		Concurrency: 1,
	})
	if err == nil {
		t.Fatalf("Upload() returned nil error when ctx cancelled before reindex (reindexed=%v)", report.Reindexed)
	}
	if report.Reindexed {
		t.Error("expected report.Reindexed=false after cancelled reindex")
	}
}

func TestUploaderSkippedRemoteChecksumsAndNoDowngrade(t *testing.T) {
	ctx := context.Background()
	fb, err := storage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}

	// Publish v2.0.0 first with PreserveVersions=false.
	dirV2 := t.TempDir()
	debV2 := testutil.WriteTestDebToDisk(t, dirV2, "skip-app", "2.0.0", "amd64")
	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = false
	cfg.PreserveVersions = false

	pub := NewPublisher(cfg, fb, nil)
	if err := pub.PublishDebFiles(ctx, []string{debV2}); err != nil {
		t.Fatalf("publish v2: %v", err)
	}

	// Also place v1.0.0 in pool/ (simulating an older leftover file) and upload both with --overwrite=false.
	dirLocal := t.TempDir()
	debV1Local := testutil.WriteTestDebToDisk(t, dirLocal, "skip-app", "1.0.0", "amd64")
	debV2Local := testutil.WriteTestDebToDisk(t, dirLocal, "skip-app", "2.0.0", "amd64")
	rawV1, _ := os.ReadFile(debV1Local)
	if err := fb.PutBytes(ctx, "pool/main/s/skip-app/skip-app_1.0.0_amd64.deb", rawV1, "application/vnd.debian.binary-package"); err != nil {
		t.Fatalf("seed v1 in pool: %v", err)
	}

	uploader := NewUploader(cfg, fb, nil)
	if _, err := uploader.Upload(ctx, UploadOptions{
		Paths:       []string{debV1Local, debV2Local},
		Overwrite:   false,
		Concurrency: 1,
	}); err != nil {
		t.Fatalf("Upload idempotent rerun failed: %v", err)
	}

	idx, err := readBestPackagesIndex(ctx, fb, "bookworm", "main", "amd64")
	if err != nil {
		t.Fatalf("readBestPackagesIndex: %v", err)
	}
	if len(idx.Packages) != 1 || idx.Packages[0].Version != "2.0.0" {
		t.Fatalf("index downgraded or corrupted: got %+v, want only 2.0.0", idx.Packages)
	}

	// Now test that an unindexed skipped file gets indexed using REMOTE pool bytes, not local bytes.
	remoteDir := t.TempDir()
	localDir := t.TempDir()
	// Build two different .deb files with same name/version/arch by using different descriptions/content.
	remoteDeb := testutil.CreateTestDeb(t, testutil.DebOptions{
		Package: "diff-app", Version: "1.0.0", Architecture: "amd64", Description: "remote-build",
	})
	localDeb := testutil.CreateTestDeb(t, testutil.DebOptions{
		Package: "diff-app", Version: "1.0.0", Architecture: "amd64", Description: "local-different-build-with-extra-bytes",
	})
	_ = remoteDir
	localDebPath := filepath.Join(localDir, "diff-app_1.0.0_amd64.deb")
	if err := os.WriteFile(localDebPath, localDeb, 0644); err != nil {
		t.Fatalf("write local deb: %v", err)
	}
	remotePoolPath := "pool/main/d/diff-app/diff-app_1.0.0_amd64.deb"
	if err := fb.PutBytes(ctx, remotePoolPath, remoteDeb, "application/vnd.debian.binary-package"); err != nil {
		t.Fatalf("seed remote deb: %v", err)
	}

	if _, err := uploader.Upload(ctx, UploadOptions{
		Paths:       []string{localDebPath},
		Overwrite:   false,
		Concurrency: 1,
	}); err != nil {
		t.Fatalf("Upload skipped unindexed deb failed: %v", err)
	}

	idx, err = readBestPackagesIndex(ctx, fb, "bookworm", "main", "amd64")
	if err != nil {
		t.Fatalf("readBestPackagesIndex: %v", err)
	}
	stanza := idx.Find("diff-app", "1.0.0")
	if stanza == nil {
		t.Fatal("expected diff-app 1.0.0 to be indexed")
	}
	if stanza.Size != int64(len(remoteDeb)) {
		t.Errorf("indexed Size = %d, want remote size %d (local was %d)", stanza.Size, len(remoteDeb), len(localDeb))
	}
}

func TestSigningFailureDoesNotMutateLivePackagesIndex(t *testing.T) {
	ctx := context.Background()
	fb, _ := publishFixtureRepo(t, "bookworm", false)

	origIdx := readStorageText(t, fb, "dists/bookworm/main/binary-amd64/Packages")

	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = false
	cfg.Sign = true

	// 1. Publisher (updateIndicesAndRelease)
	newDeb := testutil.WriteTestDebToDisk(t, t.TempDir(), "new-app", "9.9.9", "amd64")
	pub := NewPublisher(cfg, fb, failingSigner{})
	if err := pub.PublishDebFiles(ctx, []string{newDeb}); err == nil {
		t.Fatal("PublishDebFiles succeeded with failingSigner")
	}
	if got := readStorageText(t, fb, "dists/bookworm/main/binary-amd64/Packages"); got != origIdx {
		t.Fatal("live Packages index was mutated despite signing failure in PublishDebFiles")
	}

	// 2. Remover
	rem := NewRemover(cfg, fb, failingSigner{})
	if _, err := rem.RemovePackage(ctx, RemoveOptions{Package: "alpha-tool", Codename: "bookworm", Component: "main"}); err == nil {
		t.Fatal("RemovePackage succeeded with failingSigner")
	}
	if got := readStorageText(t, fb, "dists/bookworm/main/binary-amd64/Packages"); got != origIdx {
		t.Fatal("live Packages index was mutated despite signing failure in RemovePackage")
	}

	// 3. Reindexer
	reidx := NewReindexer(cfg, fb, failingSigner{})
	if _, err := reidx.Reindex(ctx, ReindexOptions{}); err == nil {
		t.Fatal("Reindex succeeded with failingSigner")
	}
	if got := readStorageText(t, fb, "dists/bookworm/main/binary-amd64/Packages"); got != origIdx {
		t.Fatal("live Packages index was mutated despite signing failure in Reindex")
	}
}

type lockRecordingBackend struct {
	storage.StorageBackend
	mu    sync.Mutex
	locks []string
}

func (b *lockRecordingBackend) PutIfNotExist(ctx context.Context, p string, data []byte) error {
	b.mu.Lock()
	b.locks = append(b.locks, p)
	b.mu.Unlock()
	return b.StorageBackend.PutIfNotExist(ctx, p, data)
}

func TestCopyAndReindexAcquirePoolAndSourceLocks(t *testing.T) {
	ctx := context.Background()
	fb, _ := publishFixtureRepo(t, "bookworm", false)

	rec := &lockRecordingBackend{StorageBackend: fb}
	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = true

	copier := NewCopier(cfg, rec, nil)
	if _, err := copier.CopyPackage(ctx, CopyOptions{
		Package:      "alpha-tool",
		FromCodename: "bookworm",
		ToCodename:   "trixie",
	}); err != nil {
		t.Fatalf("CopyPackage: %v", err)
	}
	wantCopyLocks := []string{"pool/.lock", "dists/bookworm/.lock", "dists/trixie/.lock"}
	if !slices.Equal(rec.locks, wantCopyLocks) {
		t.Errorf("CopyPackage locks = %v, want %v", rec.locks, wantCopyLocks)
	}

	rec.locks = nil
	reidx := NewReindexer(cfg, rec, nil)
	if _, err := reidx.Reindex(ctx, ReindexOptions{}); err != nil {
		t.Fatalf("Reindex: %v", err)
	}
	wantReindexLocks := []string{"pool/.lock", "dists/bookworm/.lock"}
	if !slices.Equal(rec.locks, wantReindexLocks) {
		t.Errorf("Reindex locks = %v, want %v", rec.locks, wantReindexLocks)
	}
}

func TestRemoverAllowedTargetsAndPoolLockPurgeProtection(t *testing.T) {
	ctx := context.Background()
	fb, err := storage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}

	// Create an index containing both Architecture: amd64 and Architecture: all for the same (Package, Version).
	idx := debian.NewIndex()
	idx.Packages = []*debian.PackageStanza{
		{Package: "dual-app", Version: "1.0.0", Architecture: "amd64", Filename: "pool/main/d/dual-app/dual-app_1.0.0_amd64.deb", Size: 10},
		{Package: "dual-app", Version: "1.0.0", Architecture: "all", Filename: "pool/main/d/dual-app/dual-app_1.0.0_all.deb", Size: 10},
		{Package: "evil-app", Version: "1.0.0", Architecture: "amd64", Filename: "pool/.lock", Size: 10},
	}
	if err := fb.PutBytes(ctx, "dists/bookworm/main/binary-amd64/Packages", idx.Serialize(), "text/plain"); err != nil {
		t.Fatalf("seed Packages: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = false
	rem := NewRemover(cfg, fb, nil)

	// Non-nil empty AllowedTargets must remove nothing (ErrPackageNotFound).
	if _, err := rem.RemovePackage(ctx, RemoveOptions{
		Package:        "dual-app",
		Codename:       "bookworm",
		Component:      "main",
		AllowedTargets: []RemoveTarget{},
	}); !errors.Is(err, ErrPackageNotFound) {
		t.Fatalf("RemovePackage with empty AllowedTargets = %v, want ErrPackageNotFound", err)
	}

	// Confirming only amd64 must preserve the coexisting 'all' stanza.
	res, err := rem.RemovePackage(ctx, RemoveOptions{
		Package:   "dual-app",
		Codename:  "bookworm",
		Component: "main",
		AllowedTargets: []RemoveTarget{
			{
				Package:      "dual-app",
				Version:      "1.0.0",
				Architecture: "amd64",
				IndexArch:    "amd64",
				Filename:     "pool/main/d/dual-app/dual-app_1.0.0_amd64.deb",
			},
		},
	})
	if err != nil {
		t.Fatalf("RemovePackage(amd64 only): %v", err)
	}
	if len(res.Removed) != 1 || res.Removed[0].Architecture != "amd64" {
		t.Fatalf("Removed = %+v, want only amd64", res.Removed)
	}
	afterIdx, err := readBestPackagesIndex(ctx, fb, "bookworm", "main", "amd64")
	if err != nil {
		t.Fatalf("readBestPackagesIndex: %v", err)
	}
	foundAll := false
	for _, s := range afterIdx.Packages {
		if s.Package == "dual-app" && s.Architecture == "all" {
			foundAll = true
		}
	}
	if !foundAll {
		t.Fatal("coexisting Architecture: all stanza was erroneously removed")
	}

	// purgeUnreferencedPoolFiles must refuse to delete pool/.lock.
	if err := fb.PutBytes(ctx, "pool/.lock", []byte(`{"holder":"active"}`), "application/json"); err != nil {
		t.Fatalf("seed pool/.lock: %v", err)
	}
	if _, _, err := rem.purgeUnreferencedPoolFiles(ctx, []*debian.PackageStanza{
		{Package: "evil-app", Version: "1.0.0", Architecture: "amd64", Filename: "pool/.lock"},
	}); err == nil {
		t.Fatal("purgeUnreferencedPoolFiles allowed purging pool/.lock")
	}
	if exists, _ := fb.Exists(ctx, "pool/.lock"); !exists {
		t.Fatal("pool/.lock was deleted")
	}
}

func TestCleanerEmptyAllowedPathsDeletesNothing(t *testing.T) {
	ctx := context.Background()
	fb, err := storage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}
	orphanPath := "pool/main/o/orphan/orphan_1.0.0_amd64.deb"
	if err := fb.PutBytes(ctx, orphanPath, []byte("orphan"), "application/octet-stream"); err != nil {
		t.Fatalf("seed orphan: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.LockEnabled = false
	cleaner := NewCleaner(cfg, fb)

	res, err := cleaner.Clean(ctx, CleanOptions{AllowedPaths: []string{}})
	if err != nil {
		t.Fatalf("Clean: %v", err)
	}
	if len(res.DeletedFiles) != 0 {
		t.Fatalf("DeletedFiles = %d, want 0", len(res.DeletedFiles))
	}
	if exists, _ := fb.Exists(ctx, orphanPath); !exists {
		t.Fatal("orphan was deleted despite empty AllowedPaths")
	}
}

func TestQuerierSupportsCompressedOnlyRepository(t *testing.T) {
	ctx := context.Background()
	fb, err := storage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}

	idx := debian.NewIndex()
	idx.Packages = []*debian.PackageStanza{
		{Package: "gz-only", Version: "1.2.3", Architecture: "amd64", Filename: "pool/main/g/gz-only/gz-only_1.2.3_amd64.deb", Size: 100},
	}
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(idx.Serialize())
	_ = gw.Close()

	if err := fb.PutBytes(ctx, "dists/bookworm/main/binary-amd64/Packages.gz", gzBuf.Bytes(), "application/gzip"); err != nil {
		t.Fatalf("write Packages.gz: %v", err)
	}

	q := NewQuerier(fb)
	listed, err := q.ListPackages(ctx, ListOptions{Codename: "bookworm", Component: "main"})
	if err != nil {
		t.Fatalf("ListPackages: %v", err)
	}
	if len(listed) != 1 || listed[0].Package != "gz-only" {
		t.Fatalf("ListPackages = %+v, want [gz-only]", listed)
	}

	shown, err := q.ShowPackage(ctx, ShowOptions{Codename: "bookworm", Component: "main", Package: "gz-only"})
	if err != nil {
		t.Fatalf("ShowPackage: %v", err)
	}
	if len(shown) != 1 || shown[0].Version != "1.2.3" {
		t.Fatalf("ShowPackage = %+v, want [1.2.3]", shown)
	}
}
