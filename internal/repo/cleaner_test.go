package repo

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/storage"
)

// simulatedStorage is an in-memory StorageBackend for deterministic unit tests,
// recording lock acquisitions and deletions.
type simulatedStorage struct {
	mu           sync.Mutex
	files        map[string][]byte
	locksCreated []string
	deleted      []string
	failGetPath  string
}

func newSimulatedStorage() *simulatedStorage {
	return &simulatedStorage{
		files: make(map[string][]byte),
	}
}

func (s *simulatedStorage) putRaw(p string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[strings.TrimPrefix(p, "/")] = slices.Clone(data)
}

func (s *simulatedStorage) Get(_ context.Context, p string) (io.ReadCloser, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clean := strings.TrimPrefix(p, "/")
	if s.failGetPath != "" && clean == s.failGetPath {
		return nil, errors.New("simulated read error")
	}
	data, ok := s.files[clean]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(slices.Clone(data))), nil
}

func (s *simulatedStorage) Put(_ context.Context, p string, data io.Reader, _ int64, _ string) error {
	raw, err := io.ReadAll(data)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[strings.TrimPrefix(p, "/")] = raw
	return nil
}

func (s *simulatedStorage) PutBytes(ctx context.Context, p string, data []byte, contentType string) error {
	return s.Put(ctx, p, bytes.NewReader(data), int64(len(data)), contentType)
}

func (s *simulatedStorage) Delete(_ context.Context, p string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	clean := strings.TrimPrefix(p, "/")
	if _, ok := s.files[clean]; !ok {
		return nil
	}
	delete(s.files, clean)
	s.deleted = append(s.deleted, clean)
	return nil
}

func (s *simulatedStorage) Exists(_ context.Context, p string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.files[strings.TrimPrefix(p, "/")]
	return ok, nil
}

func (s *simulatedStorage) Size(_ context.Context, p string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.files[strings.TrimPrefix(p, "/")]
	if !ok {
		return 0, storage.ErrNotFound
	}
	return int64(len(data)), nil
}

func (s *simulatedStorage) List(_ context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanPrefix := strings.TrimPrefix(prefix, "/")
	var res []string
	for k := range s.files {
		if cleanPrefix == "" || k == cleanPrefix || strings.HasPrefix(k, cleanPrefix+"/") {
			res = append(res, k)
		}
	}
	slices.Sort(res)
	return res, nil
}

func (s *simulatedStorage) PutIfNotExist(_ context.Context, p string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	clean := strings.TrimPrefix(p, "/")
	if _, ok := s.files[clean]; ok {
		return storage.ErrAlreadyExists
	}
	s.files[clean] = slices.Clone(data)
	s.locksCreated = append(s.locksCreated, clean)
	return nil
}

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(data); err != nil {
		t.Fatalf("gzip write failed: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close failed: %v", err)
	}
	return buf.Bytes()
}

func TestCleanerOrphanDetectionAndPruning(t *testing.T) {
	const (
		refBookwormMain = "pool/main/a/app/app_2.0.0_amd64.deb"
		refBullseyeMain = "pool/main/a/app/app_1.0.0_amd64.deb"
		refContribGz    = "pool/contrib/l/libfoo/libfoo_1.0.0_arm64.deb"
		orphanOld       = "pool/main/a/app/app_0.9.0_amd64.deb"
		orphanUdeb      = "pool/main/i/installer/installer_1.0_amd64.udeb"
		hiddenFile      = "pool/main/.DS_Store"
		nonDebFile      = "pool/main/a/app/README.txt"
	)

	buildSim := func(t *testing.T) *simulatedStorage {
		t.Helper()
		sim := newSimulatedStorage()

		// Bookworm main amd64 plain Packages
		sim.putRaw("dists/bookworm/main/binary-amd64/Packages", []byte(
			"Package: app\nVersion: 2.0.0\nArchitecture: amd64\nFilename: "+refBookwormMain+"\nSize: 100\n\n",
		))
		// Bullseye main amd64 plain Packages (retains 1.0.0)
		sim.putRaw("dists/bullseye/main/binary-amd64/Packages", []byte(
			"Package: app\nVersion: 1.0.0\nArchitecture: amd64\nFilename: "+refBullseyeMain+"\nSize: 90\n\n",
		))
		// Bookworm contrib arm64 compressed-only Packages.gz
		sim.putRaw("dists/bookworm/contrib/binary-arm64/Packages.gz", gzipBytes(t, []byte(
			"Package: libfoo\nVersion: 1.0.0\nArchitecture: arm64\nFilename: "+refContribGz+"\nSize: 80\n\n",
		)))

		// Pool files
		sim.putRaw(refBookwormMain, make([]byte, 100))
		sim.putRaw(refBullseyeMain, make([]byte, 90))
		sim.putRaw(refContribGz, make([]byte, 80))
		sim.putRaw(orphanOld, make([]byte, 250))
		sim.putRaw(orphanUdeb, make([]byte, 150))
		sim.putRaw(hiddenFile, []byte("ignored"))
		sim.putRaw(nonDebFile, []byte("ignored"))
		return sim
	}

	t.Run("dry-run identifies orphans and total bytes without deleting or locking", func(t *testing.T) {
		sim := buildSim(t)
		cfg := config.DefaultConfig()
		cfg.LockEnabled = true

		cleaner := NewCleaner(cfg, sim)
		res, err := cleaner.Clean(context.Background(), CleanOptions{DryRun: true})
		if err != nil {
			t.Fatalf("Clean(dry-run) returned error: %v", err)
		}

		if !res.DryRun {
			t.Errorf("expected DryRun=true")
		}
		if len(res.Orphans) != 2 {
			t.Fatalf("expected 2 orphans, got %d: %+v", len(res.Orphans), res.Orphans)
		}
		if res.Orphans[0].Path != orphanOld || res.Orphans[0].Size != 250 {
			t.Errorf("unexpected orphan[0]: %+v", res.Orphans[0])
		}
		if res.Orphans[1].Path != orphanUdeb || res.Orphans[1].Size != 150 {
			t.Errorf("unexpected orphan[1]: %+v", res.Orphans[1])
		}
		if res.TotalBytes != 400 {
			t.Errorf("TotalBytes = %d, want 400", res.TotalBytes)
		}
		if len(res.DeletedFiles) != 0 || res.ReclaimedBytes != 0 {
			t.Errorf("expected no deletions in dry-run, got deleted=%d reclaimed=%d", len(res.DeletedFiles), res.ReclaimedBytes)
		}
		if len(sim.locksCreated) != 0 {
			t.Errorf("expected no locks acquired in dry-run, got %v", sim.locksCreated)
		}
		if len(sim.deleted) != 0 {
			t.Errorf("expected no storage deletions in dry-run, got %v", sim.deleted)
		}
	})

	t.Run("clean acquires distributed locks and deletes only orphans", func(t *testing.T) {
		sim := buildSim(t)
		cfg := config.DefaultConfig()
		cfg.LockEnabled = true

		cleaner := NewCleaner(cfg, sim)
		res, err := cleaner.Clean(context.Background(), CleanOptions{DryRun: false})
		if err != nil {
			t.Fatalf("Clean() returned error: %v", err)
		}

		if res.DryRun {
			t.Errorf("expected DryRun=false")
		}
		if len(res.DeletedFiles) != 2 {
			t.Fatalf("expected 2 deleted files, got %d: %+v", len(res.DeletedFiles), res.DeletedFiles)
		}
		if res.ReclaimedBytes != 400 {
			t.Errorf("ReclaimedBytes = %d, want 400", res.ReclaimedBytes)
		}

		// Verify locks were acquired in deterministic order: pool/.lock, dists/bookworm/.lock, dists/bullseye/.lock
		wantLocks := []string{"pool/.lock", "dists/bookworm/.lock", "dists/bullseye/.lock"}
		if !slices.Equal(sim.locksCreated, wantLocks) {
			t.Errorf("locksCreated = %v, want %v", sim.locksCreated, wantLocks)
		}

		// Verify all locks were released
		for _, lp := range wantLocks {
			exists, _ := sim.Exists(context.Background(), lp)
			if exists {
				t.Errorf("expected lock %s to be released", lp)
			}
		}

		// Verify orphans deleted
		for _, p := range []string{orphanOld, orphanUdeb} {
			exists, _ := sim.Exists(context.Background(), p)
			if exists {
				t.Errorf("expected orphan %s to be deleted", p)
			}
		}

		// Verify referenced, hidden, and non-deb files retained
		for _, p := range []string{refBookwormMain, refBullseyeMain, refContribGz, hiddenFile, nonDebFile} {
			exists, _ := sim.Exists(context.Background(), p)
			if !exists {
				t.Errorf("expected %s to be retained", p)
			}
		}
	})

	t.Run("aborts safely when an index cannot be read", func(t *testing.T) {
		sim := buildSim(t)
		sim.failGetPath = "dists/bullseye/main/binary-amd64/Packages"
		cfg := config.DefaultConfig()
		cfg.LockEnabled = false

		cleaner := NewCleaner(cfg, sim)
		if _, err := cleaner.Clean(context.Background(), CleanOptions{DryRun: false}); err == nil {
			t.Fatalf("expected error when Packages index read fails")
		}
		if len(sim.deleted) != 0 {
			t.Errorf("expected zero deletions when index read fails, got %v", sim.deleted)
		}
	})

	t.Run("empty repository returns zero orphans without error", func(t *testing.T) {
		sim := newSimulatedStorage()
		cfg := config.DefaultConfig()
		cfg.LockEnabled = true

		cleaner := NewCleaner(cfg, sim)
		res, err := cleaner.Clean(context.Background(), CleanOptions{DryRun: false})
		if err != nil {
			t.Fatalf("Clean() on empty repo returned error: %v", err)
		}
		if len(res.Orphans) != 0 || len(res.DeletedFiles) != 0 || res.ReclaimedBytes != 0 {
			t.Errorf("unexpected result on empty repo: %+v", res)
		}
	})
}
