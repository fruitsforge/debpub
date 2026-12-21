package repo

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/storage"
	"github.com/fruitsforge/debpub/internal/testutil"
)

func newTestUploadBackend(t *testing.T) (*storage.FileBackend, string) {
	t.Helper()
	repoDir := t.TempDir()
	backend, err := storage.NewFileBackend(repoDir)
	if err != nil {
		t.Fatalf("NewFileBackend failed: %v", err)
	}
	return backend, repoDir
}

func readBackendBytes(t *testing.T, backend storage.StorageBackend, p string) []byte {
	t.Helper()
	rc, err := backend.Get(context.Background(), p)
	if err != nil {
		t.Fatalf("backend.Get(%q) failed: %v", p, err)
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll(%q) failed: %v", p, err)
	}
	return data
}

func TestUploader_CanonicalPoolAndReindex(t *testing.T) {
	backend, _ := newTestUploadBackend(t)
	incoming := t.TempDir()

	deb1 := testutil.WriteTestDebToDisk(t, incoming, "alpha", "1.0.0", "amd64")
	deb2 := testutil.WriteTestDebToDisk(t, incoming, "libfoo", "2.1.0", "arm64")

	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = true

	uploader := NewUploader(cfg, backend, nil)
	report, err := uploader.Upload(context.Background(), UploadOptions{
		Paths:       []string{deb1, deb2},
		Concurrency: 2,
	})
	if err != nil {
		t.Fatalf("Upload failed: %v", err)
	}

	if report.Total != 2 || report.Uploaded != 2 || report.Overwritten != 0 || report.Skipped != 0 || report.Failed != 0 {
		t.Fatalf("unexpected report: %+v", report)
	}
	if !report.Reindexed {
		t.Fatalf("expected report.Reindexed = true")
	}
	if report.BytesUploaded <= 0 {
		t.Fatalf("expected positive BytesUploaded, got %d", report.BytesUploaded)
	}

	// Verify canonical pool paths (including lib* 4-char prefix)
	wantPaths := []string{
		"pool/main/a/alpha/alpha_1.0.0_amd64.deb",
		"pool/main/libf/libfoo/libfoo_2.1.0_arm64.deb",
		"dists/bookworm/main/binary-amd64/Packages",
		"dists/bookworm/main/binary-amd64/Packages.gz",
		"dists/bookworm/main/binary-amd64/Packages.bz2",
		"dists/bookworm/main/binary-amd64/Packages.xz",
		"dists/bookworm/main/binary-arm64/Packages",
		"dists/bookworm/Release",
	}
	for _, p := range wantPaths {
		exists, err := backend.Exists(context.Background(), p)
		if err != nil || !exists {
			t.Errorf("expected %q to exist in backend (err=%v)", p, err)
		}
	}

	// Verify lock was cleaned up
	if lockExists, _ := backend.Exists(context.Background(), "dists/bookworm/.lock"); lockExists {
		t.Errorf("expected distributed lock to be released after upload")
	}
}

func TestUploader_OverwriteProtectionAndReindexUpdate(t *testing.T) {
	backend, _ := newTestUploadBackend(t)
	dirV1 := t.TempDir()
	dirV2 := t.TempDir()

	// Create original package
	origData := testutil.CreateTestDeb(t, testutil.DebOptions{
		Package:      "repairme",
		Version:      "1.0.0",
		Architecture: "amd64",
		DataFiles:    map[string][]byte{"./usr/bin/app": []byte("original-payload")},
	})
	origPath := filepath.Join(dirV1, "repairme_1.0.0_amd64.deb")
	if err := os.WriteFile(origPath, origData, 0644); err != nil {
		t.Fatalf("WriteFile orig failed: %v", err)
	}

	// Create repaired package with identical Package/Version/Arch but different payload
	repairedData := testutil.CreateTestDeb(t, testutil.DebOptions{
		Package:      "repairme",
		Version:      "1.0.0",
		Architecture: "amd64",
		DataFiles:    map[string][]byte{"./usr/bin/app": []byte("repaired-payload-with-extra-bytes-123456")},
	})
	repairedPath := filepath.Join(dirV2, "repairme_1.0.0_amd64.deb")
	if err := os.WriteFile(repairedPath, repairedData, 0644); err != nil {
		t.Fatalf("WriteFile repaired failed: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = false

	uploader := NewUploader(cfg, backend, nil)

	// 1. Initial upload
	rep1, err := uploader.Upload(context.Background(), UploadOptions{
		Paths:       []string{origPath},
		Concurrency: 2,
	})
	if err != nil {
		t.Fatalf("initial Upload failed: %v", err)
	}
	if rep1.Uploaded != 1 {
		t.Fatalf("expected Uploaded=1, got %+v", rep1)
	}

	poolPath := "pool/main/r/repairme/repairme_1.0.0_amd64.deb"
	origPkg, err := inspectDebFile(origPath)
	if err != nil {
		t.Fatalf("inspectDebFile orig failed: %v", err)
	}
	repairedPkg, err := inspectDebFile(repairedPath)
	if err != nil {
		t.Fatalf("inspectDebFile repaired failed: %v", err)
	}

	// 2. Upload again with Overwrite=false -> must skip and preserve original remote bytes + checksum
	rep2, err := uploader.Upload(context.Background(), UploadOptions{
		Paths:       []string{repairedPath},
		Overwrite:   false,
		Concurrency: 2,
	})
	if err != nil {
		t.Fatalf("skip Upload failed: %v", err)
	}
	if rep2.Skipped != 1 || rep2.Uploaded != 0 || rep2.Overwritten != 0 || rep2.Reindexed {
		t.Fatalf("expected Skipped=1 and Reindexed=false, got %+v", rep2)
	}
	gotBytes := readBackendBytes(t, backend, poolPath)
	if !bytes.Equal(gotBytes, origData) {
		t.Fatalf("remote file was mutated despite --overwrite=false")
	}
	idxAfterSkip, err := debian.ParseIndex(readBackendBytes(t, backend, "dists/bookworm/main/binary-amd64/Packages"))
	if err != nil {
		t.Fatalf("ParseIndex failed: %v", err)
	}
	stanzaSkip := idxAfterSkip.Find("repairme", "1.0.0")
	if stanzaSkip == nil || stanzaSkip.SHA256 != origPkg.SHA256 {
		t.Fatalf("index SHA256 changed after skipped upload: got %+v, want %s", stanzaSkip, origPkg.SHA256)
	}

	// 3. Upload again with Overwrite=true -> must replace remote bytes and update Packages SHA256
	rep3, err := uploader.Upload(context.Background(), UploadOptions{
		Paths:       []string{repairedPath},
		Overwrite:   true,
		Concurrency: 2,
	})
	if err != nil {
		t.Fatalf("overwrite Upload failed: %v", err)
	}
	if rep3.Overwritten != 1 || rep3.Uploaded != 0 || rep3.Skipped != 0 || !rep3.Reindexed {
		t.Fatalf("expected Overwritten=1 and Reindexed=true, got %+v", rep3)
	}
	gotBytes = readBackendBytes(t, backend, poolPath)
	if !bytes.Equal(gotBytes, repairedData) {
		t.Fatalf("remote file was not replaced when --overwrite=true")
	}
	idxAfterOverwrite, err := debian.ParseIndex(readBackendBytes(t, backend, "dists/bookworm/main/binary-amd64/Packages"))
	if err != nil {
		t.Fatalf("ParseIndex failed: %v", err)
	}
	stanzaOW := idxAfterOverwrite.Find("repairme", "1.0.0")
	if stanzaOW == nil || stanzaOW.SHA256 != repairedPkg.SHA256 || stanzaOW.Size != repairedPkg.Size {
		t.Fatalf("index not updated after overwrite: got %+v, want sha256=%s size=%d", stanzaOW, repairedPkg.SHA256, repairedPkg.Size)
	}
}

func TestUploader_DryRun(t *testing.T) {
	backend, _ := newTestUploadBackend(t)
	incoming := t.TempDir()

	debExisting := testutil.WriteTestDebToDisk(t, incoming, "existing-pkg", "1.0.0", "amd64")
	debNew := testutil.WriteTestDebToDisk(t, incoming, "new-pkg", "1.0.0", "amd64")

	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = true

	uploader := NewUploader(cfg, backend, nil)

	// Seed only debExisting
	if _, err := uploader.Upload(context.Background(), UploadOptions{
		Paths:       []string{debExisting},
		Concurrency: 1,
	}); err != nil {
		t.Fatalf("seed upload failed: %v", err)
	}

	tests := []struct {
		name            string
		overwrite       bool
		wantUploaded    int
		wantOverwritten int
		wantSkipped     int
	}{
		{
			name:            "dry-run without overwrite",
			overwrite:       false,
			wantUploaded:    1,
			wantOverwritten: 0,
			wantSkipped:     1,
		},
		{
			name:            "dry-run with overwrite",
			overwrite:       true,
			wantUploaded:    1,
			wantOverwritten: 1,
			wantSkipped:     0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rep, err := uploader.Upload(context.Background(), UploadOptions{
				Paths:       []string{debExisting, debNew},
				Overwrite:   tt.overwrite,
				DryRun:      true,
				Concurrency: 2,
			})
			if err != nil {
				t.Fatalf("dry-run Upload failed: %v", err)
			}
			if !rep.DryRun || rep.Reindexed || rep.BytesUploaded != 0 {
				t.Fatalf("dry-run invariants violated: %+v", rep)
			}
			if rep.Uploaded != tt.wantUploaded || rep.Overwritten != tt.wantOverwritten || rep.Skipped != tt.wantSkipped {
				t.Fatalf("unexpected dry-run counts: got %+v, want uploaded=%d overwritten=%d skipped=%d",
					rep, tt.wantUploaded, tt.wantOverwritten, tt.wantSkipped)
			}

			// New package must NOT have been uploaded
			exists, _ := backend.Exists(context.Background(), "pool/main/n/new-pkg/new-pkg_1.0.0_amd64.deb")
			if exists {
				t.Fatalf("dry-run unexpectedly uploaded new-pkg to backend")
			}
		})
	}
}

func TestUploader_NoReindex(t *testing.T) {
	backend, _ := newTestUploadBackend(t)
	incoming := t.TempDir()
	deb := testutil.WriteTestDebToDisk(t, incoming, "sync-only", "1.0.0", "amd64")

	cfg := config.DefaultConfig()
	// Codename intentionally empty — not required when --no-reindex is set
	cfg.Component = "main"
	cfg.LockEnabled = true

	uploader := NewUploader(cfg, backend, nil)
	rep, err := uploader.Upload(context.Background(), UploadOptions{
		Paths:       []string{deb},
		NoReindex:   true,
		Concurrency: 2,
	})
	if err != nil {
		t.Fatalf("NoReindex Upload failed: %v", err)
	}
	if rep.Uploaded != 1 || rep.Reindexed {
		t.Fatalf("unexpected report: %+v", rep)
	}

	if exists, _ := backend.Exists(context.Background(), "pool/main/s/sync-only/sync-only_1.0.0_amd64.deb"); !exists {
		t.Fatalf("expected pool binary to be uploaded")
	}
	distsEntries, err := backend.List(context.Background(), "dists")
	if err != nil {
		t.Fatalf("List dists failed: %v", err)
	}
	if len(distsEntries) != 0 {
		t.Fatalf("expected no dists/ metadata with --no-reindex, got: %v", distsEntries)
	}
}

func TestUploader_RawMirror(t *testing.T) {
	t.Run("raw mirror with --no-reindex preserves nested tree including non-deb files", func(t *testing.T) {
		backend, _ := newTestUploadBackend(t)
		staging := t.TempDir()
		subDir := filepath.Join(staging, "custom", "nested")
		if err := os.MkdirAll(subDir, 0755); err != nil {
			t.Fatalf("mkdir failed: %v", err)
		}
		testutil.WriteTestDebToDisk(t, subDir, "rawpkg", "1.0.0", "amd64")
		notePath := filepath.Join(staging, "README.txt")
		if err := os.WriteFile(notePath, []byte("hello raw"), 0644); err != nil {
			t.Fatalf("write note failed: %v", err)
		}

		cfg := config.DefaultConfig()
		uploader := NewUploader(cfg, backend, nil)

		rep, err := uploader.Upload(context.Background(), UploadOptions{
			Paths:       []string{staging},
			Raw:         true,
			NoReindex:   true,
			Concurrency: 2,
		})
		if err != nil {
			t.Fatalf("raw Upload failed: %v", err)
		}
		if rep.Total != 2 || rep.Uploaded != 2 || rep.Reindexed {
			t.Fatalf("unexpected raw report: %+v", rep)
		}
		if exists, _ := backend.Exists(context.Background(), "custom/nested/rawpkg_1.0.0_amd64.deb"); !exists {
			t.Errorf("expected mirrored deb at custom/nested/rawpkg_1.0.0_amd64.deb")
		}
		if got := string(readBackendBytes(t, backend, "README.txt")); got != "hello raw" {
			t.Errorf("expected README.txt content %q, got %q", "hello raw", got)
		}
	})

	t.Run("raw mirror with reindex indexes uploaded deb using raw remote path", func(t *testing.T) {
		backend, _ := newTestUploadBackend(t)
		staging := t.TempDir()
		subDir := filepath.Join(staging, "pool", "main", "custom")
		if err := os.MkdirAll(subDir, 0755); err != nil {
			t.Fatalf("mkdir failed: %v", err)
		}
		testutil.WriteTestDebToDisk(t, subDir, "rawidx", "1.2.3", "amd64")

		cfg := config.DefaultConfig()
		cfg.Codename = "bookworm"
		cfg.Component = "main"
		cfg.LockEnabled = false

		uploader := NewUploader(cfg, backend, nil)
		rep, err := uploader.Upload(context.Background(), UploadOptions{
			Paths:       []string{staging},
			Raw:         true,
			NoReindex:   false,
			Concurrency: 2,
		})
		if err != nil {
			t.Fatalf("raw+reindex Upload failed: %v", err)
		}
		if !rep.Reindexed || rep.Uploaded != 1 {
			t.Fatalf("unexpected report: %+v", rep)
		}

		idx, err := debian.ParseIndex(readBackendBytes(t, backend, "dists/bookworm/main/binary-amd64/Packages"))
		if err != nil {
			t.Fatalf("ParseIndex failed: %v", err)
		}
		stanza := idx.Find("rawidx", "1.2.3")
		if stanza == nil || stanza.Filename != "pool/main/custom/rawidx_1.2.3_amd64.deb" {
			t.Fatalf("unexpected stanza Filename: %+v", stanza)
		}
	})
}

func TestUploader_PreservesExistingArchitecturesAndConcurrentBulk(t *testing.T) {
	backend, _ := newTestUploadBackend(t)
	dir1 := t.TempDir()
	dir2 := t.TempDir()

	// Pre-publish an arm64 package
	debArm := testutil.WriteTestDebToDisk(t, dir1, "arm-base", "1.0.0", "arm64")
	cfg := config.DefaultConfig()
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = false

	pub := NewPublisher(cfg, backend, nil)
	if err := pub.PublishDebFiles(context.Background(), []string{debArm}); err != nil {
		t.Fatalf("seed publish failed: %v", err)
	}

	// Bulk upload 10 amd64 packages concurrently via directory path
	for i := range 10 {
		testutil.WriteTestDebToDisk(t, dir2, fmt.Sprintf("bulk-%02d", i), "1.0.0", "amd64")
	}

	uploader := NewUploader(cfg, backend, nil)
	rep, err := uploader.Upload(context.Background(), UploadOptions{
		Paths:       []string{dir2},
		Concurrency: 4,
	})
	if err != nil {
		t.Fatalf("bulk Upload failed: %v", err)
	}
	if rep.Total != 10 || rep.Uploaded != 10 || !rep.Reindexed {
		t.Fatalf("unexpected bulk report: %+v", rep)
	}

	// Verify Release contains both amd64 and pre-existing arm64
	releaseText := string(readBackendBytes(t, backend, "dists/bookworm/Release"))
	if !strings.Contains(releaseText, "main/binary-arm64/Packages") {
		t.Errorf("expected Release to preserve pre-existing arm64 index:\n%s", releaseText)
	}
	if !strings.Contains(releaseText, "main/binary-amd64/Packages") {
		t.Errorf("expected Release to contain new amd64 index:\n%s", releaseText)
	}
}

func TestUploader_ValidationErrors(t *testing.T) {
	backend, _ := newTestUploadBackend(t)
	incoming := t.TempDir()
	deb := testutil.WriteTestDebToDisk(t, incoming, "valpkg", "1.0.0", "amd64")

	tests := []struct {
		name     string
		codename string
		opts     UploadOptions
		wantErr  string
	}{
		{
			name:     "empty paths",
			codename: "bookworm",
			opts:     UploadOptions{Concurrency: 4},
			wantErr:  "path",
		},
		{
			name:     "invalid concurrency",
			codename: "bookworm",
			opts:     UploadOptions{Paths: []string{deb}, Concurrency: 0},
			wantErr:  "concurrency",
		},
		{
			name:     "missing codename when reindexing",
			codename: "",
			opts:     UploadOptions{Paths: []string{deb}, Concurrency: 2, NoReindex: false},
			wantErr:  "codename",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Codename = tt.codename
			cfg.LockEnabled = false

			uploader := NewUploader(cfg, backend, nil)
			_, err := uploader.Upload(context.Background(), tt.opts)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), tt.wantErr) {
				t.Fatalf("expected error containing %q, got: %v", tt.wantErr, err)
			}
		})
	}
}
