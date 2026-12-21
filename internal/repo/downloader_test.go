package repo

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/fruitsforge/debpub/internal/storage"
)

type mockDownloadBackend struct {
	mu           sync.RWMutex
	files        map[string][]byte
	failMessages map[string]string // returns partial bytes then errors.New(msg)
	getCounts    map[string]int
}

func newMockDownloadBackend(files map[string][]byte) *mockDownloadBackend {
	copied := make(map[string][]byte, len(files))
	for k, v := range files {
		copied[k] = slices.Clone(v)
	}
	return &mockDownloadBackend{
		files:        copied,
		failMessages: make(map[string]string),
		getCounts:    make(map[string]int),
	}
}

func (m *mockDownloadBackend) Get(_ context.Context, p string) (io.ReadCloser, error) {
	m.mu.Lock()
	m.getCounts[p]++
	data, ok := m.files[p]
	failMsg := m.failMessages[p]
	m.mu.Unlock()

	if !ok {
		return nil, storage.ErrNotFound
	}
	if failMsg != "" {
		half := len(data) / 2
		return &failingReadCloser{
			prefix: data[:half],
			err:    errors.New(failMsg),
		}, nil
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (m *mockDownloadBackend) Put(_ context.Context, p string, r io.Reader, _ int64, _ string) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.files[p] = data
	m.mu.Unlock()
	return nil
}

func (m *mockDownloadBackend) PutBytes(ctx context.Context, p string, data []byte, contentType string) error {
	return m.Put(ctx, p, bytes.NewReader(data), int64(len(data)), contentType)
}

func (m *mockDownloadBackend) Delete(_ context.Context, p string) error {
	m.mu.Lock()
	delete(m.files, p)
	m.mu.Unlock()
	return nil
}

func (m *mockDownloadBackend) Exists(_ context.Context, p string) (bool, error) {
	m.mu.RLock()
	_, ok := m.files[p]
	m.mu.RUnlock()
	return ok, nil
}

func (m *mockDownloadBackend) Size(_ context.Context, p string) (int64, error) {
	m.mu.RLock()
	data, ok := m.files[p]
	m.mu.RUnlock()
	if !ok {
		return 0, storage.ErrNotFound
	}
	return int64(len(data)), nil
}

func (m *mockDownloadBackend) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	cleanPrefix := strings.Trim(prefix, "/")
	var out []string
	for k := range m.files {
		if cleanPrefix == "" || k == cleanPrefix || strings.HasPrefix(k, cleanPrefix+"/") {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (m *mockDownloadBackend) PutIfNotExist(_ context.Context, p string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.files[p]; ok {
		return storage.ErrAlreadyExists
	}
	m.files[p] = slices.Clone(data)
	return nil
}

func (m *mockDownloadBackend) getCount(p string) int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.getCounts[p]
}

type failingReadCloser struct {
	prefix []byte
	read   bool
	err    error
}

func (f *failingReadCloser) Read(p []byte) (int, error) {
	if !f.read && len(f.prefix) > 0 {
		n := copy(p, f.prefix)
		f.prefix = f.prefix[n:]
		if len(f.prefix) == 0 {
			f.read = true
		}
		return n, nil
	}
	return 0, f.err
}

func (f *failingReadCloser) Close() error { return nil }

func makePackagesStanza(pkg, version, arch, filename string, payload []byte) string {
	md5Sum := md5.Sum(payload)
	sha1Sum := sha1.Sum(payload)
	sha256Sum := sha256.Sum256(payload)
	sha512Sum := sha512.Sum512(payload)
	return fmt.Sprintf(
		"Package: %s\nVersion: %s\nArchitecture: %s\nFilename: %s\nSize: %d\nMD5sum: %s\nSHA1: %s\nSHA256: %s\nSHA512: %s\nDescription: test package\n\n",
		pkg,
		version,
		arch,
		filename,
		len(payload),
		hex.EncodeToString(md5Sum[:]),
		hex.EncodeToString(sha1Sum[:]),
		hex.EncodeToString(sha256Sum[:]),
		hex.EncodeToString(sha512Sum[:]),
	)
}

func assertLocalFileContent(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("expected file %s to exist, read error: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("file %s content = %q, want %q", path, got, want)
	}
}

func assertLocalFileNotExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected file %s not to exist, stat err = %v", path, err)
	}
}

func assertNoTempDownloadFiles(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasPrefix(d.Name(), ".debpub-dl-") {
			t.Errorf("leftover temp download file found: %s", p)
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("WalkDir failed: %v", err)
	}
}

func TestDownloaderModes(t *testing.T) {
	debA := []byte("deb-payload-alpha-1.0.0")
	udebB := []byte("udeb-payload-beta-2.0.0")
	ddebC := []byte("ddeb-payload-gamma-3.0.0")
	allPkg := []byte("deb-payload-common-all")
	releaseData := []byte("Origin: test\nSuite: bookworm\n")

	pathA := "pool/main/a/alpha/alpha_1.0.0_amd64.deb"
	pathB := "pool/contrib/b/beta/beta_2.0.0_arm64.udeb"
	pathC := "pool/main/g/gamma/gamma-dbgsym_3.0.0_amd64.ddeb"
	pathAll := "pool/main/c/common/common_1.0.0_all.deb"

	pkgIndexAMD64 := []byte(
		makePackagesStanza("alpha", "1.0.0", "amd64", pathA, debA) +
			makePackagesStanza("common", "1.0.0", "all", pathAll, allPkg),
	)
	pkgIndexARM64 := []byte(
		makePackagesStanza("common", "1.0.0", "all", pathAll, allPkg),
	)

	baseFiles := map[string][]byte{
		pathA:                    debA,
		pathB:                    udebB,
		pathC:                    ddebC,
		pathAll:                  allPkg,
		"pool/main/README.txt":   []byte("ignore me in pool scan"),
		"dists/bookworm/Release": releaseData,
		"dists/bookworm/main/binary-amd64/Packages":    pkgIndexAMD64,
		"dists/bookworm/main/binary-arm64/Packages":    pkgIndexARM64,
		"dists/bookworm/contrib/binary-arm64/Packages": []byte(makePackagesStanza("beta", "2.0.0", "arm64", pathB, udebB)),
	}

	t.Run("Mode A default pool scan preserves directory hierarchy", func(t *testing.T) {
		backend := newMockDownloadBackend(baseFiles)
		dest := t.TempDir()

		dl := NewDownloader(backend)
		report, err := dl.Download(context.Background(), DownloadOptions{
			DestDir:      dest,
			SkipExisting: true,
			Concurrency:  4,
		})
		if err != nil {
			t.Fatalf("Download() error = %v", err)
		}

		if report.Total != 4 || report.Downloaded != 4 || report.Skipped != 0 || report.Failed != 0 {
			t.Errorf("unexpected report: %+v", report)
		}
		assertLocalFileContent(t, filepath.Join(dest, filepath.FromSlash(pathA)), debA)
		assertLocalFileContent(t, filepath.Join(dest, filepath.FromSlash(pathB)), udebB)
		assertLocalFileContent(t, filepath.Join(dest, filepath.FromSlash(pathC)), ddebC)
		assertLocalFileContent(t, filepath.Join(dest, filepath.FromSlash(pathAll)), allPkg)
		assertLocalFileNotExists(t, filepath.Join(dest, "pool/main/README.txt"))
		assertLocalFileNotExists(t, filepath.Join(dest, "dists/bookworm/Release"))
	})

	t.Run("Mode B --all downloads entire repository tree including dists", func(t *testing.T) {
		backend := newMockDownloadBackend(baseFiles)
		dest := t.TempDir()

		dl := NewDownloader(backend)
		report, err := dl.Download(context.Background(), DownloadOptions{
			DestDir:      dest,
			All:          true,
			SkipExisting: true,
			Concurrency:  4,
		})
		if err != nil {
			t.Fatalf("Download(--all) error = %v", err)
		}

		if report.Total != len(baseFiles) || report.Downloaded != len(baseFiles) || report.Failed != 0 {
			t.Errorf("unexpected report: %+v", report)
		}
		assertLocalFileContent(t, filepath.Join(dest, "dists/bookworm/Release"), releaseData)
		assertLocalFileContent(t, filepath.Join(dest, "dists/bookworm/main/binary-amd64/Packages"), pkgIndexAMD64)
		assertLocalFileContent(t, filepath.Join(dest, "pool/main/README.txt"), []byte("ignore me in pool scan"))
	})

	t.Run("Mode C --from-index downloads only referenced packages and deduplicates arch all", func(t *testing.T) {
		backend := newMockDownloadBackend(baseFiles)
		dest := t.TempDir()

		dl := NewDownloader(backend)
		report, err := dl.Download(context.Background(), DownloadOptions{
			DestDir:      dest,
			FromIndex:    true,
			Codename:     "bookworm",
			Component:    "main",
			SkipExisting: true,
			Verify:       true,
			Concurrency:  4,
		})
		if err != nil {
			t.Fatalf("Download(--from-index) error = %v", err)
		}

		if report.Total != 2 || report.Downloaded != 2 || report.Verified != 2 || report.Failed != 0 {
			t.Errorf("unexpected report: %+v", report)
		}
		assertLocalFileContent(t, filepath.Join(dest, filepath.FromSlash(pathA)), debA)
		assertLocalFileContent(t, filepath.Join(dest, filepath.FromSlash(pathAll)), allPkg)
		assertLocalFileNotExists(t, filepath.Join(dest, filepath.FromSlash(pathB)))
		assertLocalFileNotExists(t, filepath.Join(dest, filepath.FromSlash(pathC)))
	})

	t.Run("Mode D --include and --exclude filter targets", func(t *testing.T) {
		backend := newMockDownloadBackend(baseFiles)
		dest := t.TempDir()

		dl := NewDownloader(backend)
		report, err := dl.Download(context.Background(), DownloadOptions{
			DestDir:      dest,
			Include:      `\.deb$`,
			Exclude:      `common`,
			SkipExisting: true,
			Concurrency:  2,
		})
		if err != nil {
			t.Fatalf("Download(--include/--exclude) error = %v", err)
		}

		if report.Total != 1 || report.Downloaded != 1 || report.Failed != 0 {
			t.Errorf("unexpected report: %+v", report)
		}
		assertLocalFileContent(t, filepath.Join(dest, filepath.FromSlash(pathA)), debA)
		assertLocalFileNotExists(t, filepath.Join(dest, filepath.FromSlash(pathAll)))
		assertLocalFileNotExists(t, filepath.Join(dest, filepath.FromSlash(pathB)))
		assertLocalFileNotExists(t, filepath.Join(dest, filepath.FromSlash(pathC)))
	})
}

func TestDownloaderSkipExistingOverwriteAndFlatten(t *testing.T) {
	debA := []byte("fresh-remote-deb-content")
	debB := []byte("second-remote-deb-content")
	pathA := "pool/main/a/alpha/alpha_1.0.0_amd64.deb"
	pathB := "pool/main/b/beta/beta_2.0.0_amd64.deb"

	t.Run("skip-existing skips local files and overwrite replaces them", func(t *testing.T) {
		backend := newMockDownloadBackend(map[string][]byte{
			pathA: debA,
			pathB: debB,
		})
		dest := t.TempDir()
		existingPath := filepath.Join(dest, filepath.FromSlash(pathA))
		if err := os.MkdirAll(filepath.Dir(existingPath), 0755); err != nil {
			t.Fatalf("mkdir failed: %v", err)
		}
		staleContent := []byte("already-on-disk")
		if err := os.WriteFile(existingPath, staleContent, 0644); err != nil {
			t.Fatalf("write failed: %v", err)
		}

		dl := NewDownloader(backend)
		report, err := dl.Download(context.Background(), DownloadOptions{
			DestDir:      dest,
			SkipExisting: true,
			Concurrency:  2,
		})
		if err != nil {
			t.Fatalf("Download(skip-existing) error = %v", err)
		}
		if report.Downloaded != 1 || report.Skipped != 1 {
			t.Errorf("report = %+v, want Downloaded=1 Skipped=1", report)
		}
		assertLocalFileContent(t, existingPath, staleContent)
		if backend.getCount(pathA) != 0 {
			t.Errorf("expected pathA not to be fetched when skipped, got %d fetches", backend.getCount(pathA))
		}

		// Now overwrite
		report2, err := dl.Download(context.Background(), DownloadOptions{
			DestDir:      dest,
			SkipExisting: true,
			Overwrite:    true,
			Concurrency:  2,
		})
		if err != nil {
			t.Fatalf("Download(--overwrite) error = %v", err)
		}
		if report2.Downloaded != 2 || report2.Skipped != 0 {
			t.Errorf("report2 = %+v, want Downloaded=2 Skipped=0", report2)
		}
		assertLocalFileContent(t, existingPath, debA)
	})

	t.Run("flatten saves all packages into dest root", func(t *testing.T) {
		backend := newMockDownloadBackend(map[string][]byte{
			pathA: debA,
			pathB: debB,
		})
		dest := t.TempDir()

		dl := NewDownloader(backend)
		report, err := dl.Download(context.Background(), DownloadOptions{
			DestDir:      dest,
			Flatten:      true,
			SkipExisting: true,
			Concurrency:  2,
		})
		if err != nil {
			t.Fatalf("Download(--flatten) error = %v", err)
		}
		if report.Downloaded != 2 {
			t.Errorf("report = %+v, want Downloaded=2", report)
		}
		assertLocalFileContent(t, filepath.Join(dest, "alpha_1.0.0_amd64.deb"), debA)
		assertLocalFileContent(t, filepath.Join(dest, "beta_2.0.0_amd64.deb"), debB)
	})

	t.Run("flatten detects basename collisions before downloading", func(t *testing.T) {
		backend := newMockDownloadBackend(map[string][]byte{
			"pool/main/a/app/app_1.0.0_amd64.deb":    debA,
			"pool/contrib/a/app/app_1.0.0_amd64.deb": debB,
		})
		dest := t.TempDir()

		dl := NewDownloader(backend)
		_, err := dl.Download(context.Background(), DownloadOptions{
			DestDir:      dest,
			Flatten:      true,
			SkipExisting: true,
			Concurrency:  2,
		})
		if err == nil || !strings.Contains(err.Error(), "collision") {
			t.Fatalf("expected flatten collision error, got: %v", err)
		}
	})
}

func TestDownloaderCorruptAndPartialCleanup(t *testing.T) {
	goodPayload := []byte("valid-debian-package-bytes-1234567890")
	corruptPayload := []byte("corrupted-debian-package-bytes-999999")
	pkgPath := "pool/main/a/alpha/alpha_1.0.0_amd64.deb"

	t.Run("mid-stream read error cleans up partial temp file", func(t *testing.T) {
		backend := newMockDownloadBackend(map[string][]byte{
			pkgPath: goodPayload,
		})
		backend.failMessages[pkgPath] = "simulated connection reset"
		dest := t.TempDir()

		dl := NewDownloader(backend)
		report, err := dl.Download(context.Background(), DownloadOptions{
			DestDir:      dest,
			SkipExisting: true,
			Concurrency:  2,
		})
		if err == nil {
			t.Fatal("expected error for mid-stream failure, got nil")
		}
		if report == nil || report.Failed != 1 || report.Downloaded != 0 {
			t.Errorf("unexpected report: %+v", report)
		}

		assertLocalFileNotExists(t, filepath.Join(dest, filepath.FromSlash(pkgPath)))
		assertNoTempDownloadFiles(t, dest)
	})

	t.Run("checksum mismatch with --verify cleans up corrupt temp file", func(t *testing.T) {
		// Index expects goodPayload checksums, but storage serves corruptPayload.
		pkgIndex := []byte(makePackagesStanza("alpha", "1.0.0", "amd64", pkgPath, goodPayload))
		backend := newMockDownloadBackend(map[string][]byte{
			pkgPath: corruptPayload,
			"dists/bookworm/main/binary-amd64/Packages": pkgIndex,
		})
		dest := t.TempDir()

		dl := NewDownloader(backend)
		report, err := dl.Download(context.Background(), DownloadOptions{
			DestDir:      dest,
			FromIndex:    true,
			Codename:     "bookworm",
			Component:    "main",
			Verify:       true,
			SkipExisting: true,
			Concurrency:  2,
		})
		if err == nil {
			t.Fatal("expected checksum verification error, got nil")
		}
		if report == nil || report.Failed != 1 || report.Downloaded != 0 {
			t.Errorf("unexpected report: %+v", report)
		}

		assertLocalFileNotExists(t, filepath.Join(dest, filepath.FromSlash(pkgPath)))
		assertNoTempDownloadFiles(t, dest)
	})

	t.Run("corrupt existing local file is re-downloaded when --skip-existing and --verify are set", func(t *testing.T) {
		pkgIndex := []byte(makePackagesStanza("alpha", "1.0.0", "amd64", pkgPath, goodPayload))
		backend := newMockDownloadBackend(map[string][]byte{
			pkgPath: goodPayload,
			"dists/bookworm/main/binary-amd64/Packages": pkgIndex,
		})
		dest := t.TempDir()
		localPath := filepath.Join(dest, filepath.FromSlash(pkgPath))
		if err := os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
			t.Fatalf("mkdir failed: %v", err)
		}
		if err := os.WriteFile(localPath, corruptPayload, 0644); err != nil {
			t.Fatalf("write failed: %v", err)
		}

		dl := NewDownloader(backend)
		report, err := dl.Download(context.Background(), DownloadOptions{
			DestDir:      dest,
			FromIndex:    true,
			Codename:     "bookworm",
			Component:    "main",
			Verify:       true,
			SkipExisting: true,
			Concurrency:  2,
		})
		if err != nil {
			t.Fatalf("expected corrupt local file to be repaired, got error: %v", err)
		}
		if report.Downloaded != 1 || report.Verified != 1 || report.Skipped != 0 {
			t.Errorf("unexpected report: %+v", report)
		}
		assertLocalFileContent(t, localPath, goodPayload)
		assertNoTempDownloadFiles(t, dest)
	})
}

func TestDownloaderValidationErrors(t *testing.T) {
	backend := newMockDownloadBackend(map[string][]byte{
		"pool/main/a/alpha/alpha_1.0.0_amd64.deb": []byte("payload"),
		"../escape.deb": []byte("malicious"),
	})

	tests := []struct {
		name    string
		opts    DownloadOptions
		wantErr string
	}{
		{
			name:    "missing destination",
			opts:    DownloadOptions{Concurrency: 4},
			wantErr: "destination",
		},
		{
			name:    "invalid concurrency",
			opts:    DownloadOptions{DestDir: t.TempDir(), Concurrency: 0},
			wantErr: "concurrency",
		},
		{
			name:    "all and from-index mutually exclusive",
			opts:    DownloadOptions{DestDir: t.TempDir(), All: true, FromIndex: true, Codename: "bookworm", Concurrency: 4},
			wantErr: "mutually exclusive",
		},
		{
			name:    "all and flatten mutually exclusive",
			opts:    DownloadOptions{DestDir: t.TempDir(), All: true, Flatten: true, Concurrency: 4},
			wantErr: "mutually exclusive",
		},
		{
			name:    "from-index requires codename",
			opts:    DownloadOptions{DestDir: t.TempDir(), FromIndex: true, Concurrency: 4},
			wantErr: "codename",
		},
		{
			name:    "invalid include regex",
			opts:    DownloadOptions{DestDir: t.TempDir(), Include: "[invalid", Concurrency: 4},
			wantErr: "include",
		},
		{
			name:    "invalid exclude regex",
			opts:    DownloadOptions{DestDir: t.TempDir(), Exclude: "(unclosed", Concurrency: 4},
			wantErr: "exclude",
		},
		{
			name:    "path traversal rejected in --all mode",
			opts:    DownloadOptions{DestDir: t.TempDir(), All: true, Concurrency: 2},
			wantErr: "unsafe",
		},
	}

	dl := NewDownloader(backend)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := dl.Download(context.Background(), tt.opts)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantErr)
			}
			if !strings.Contains(strings.ToLower(err.Error()), tt.wantErr) {
				t.Errorf("error = %q, want substring %q", err.Error(), tt.wantErr)
			}
		})
	}
}
