package api

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/storage"
)

type prefixBleedBackend struct {
	storage.StorageBackend
	extraList map[string][]string
}

func (b *prefixBleedBackend) List(ctx context.Context, prefix string) ([]string, error) {
	items, err := b.StorageBackend.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	if extras, ok := b.extraList[prefix]; ok {
		items = append(items, extras...)
	}
	return items, nil
}

func TestManagerPartialSyncEvictionAndPrefixBoundaryAndCSS(t *testing.T) {
	ctx := context.Background()
	fb, err := storage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}

	// Seed bookworm/main/amd64 and bookworm/main/arm64, plus sibling bookworm-updates/main/amd64.
	pkgAmd64 := "Package: app-a\nVersion: 1.0.0\nArchitecture: amd64\nFilename: pool/main/a/app-a/app-a_1.0.0_amd64.deb\nSize: 10\n\n"
	pkgArm64 := "Package: app-b\nVersion: 1.0.0\nArchitecture: arm64\nFilename: pool/main/a/app-b/app-b_1.0.0_arm64.deb\nSize: 10\n\n"
	pkgSibling := "Package: sibling-app\nVersion: 1.0.0\nArchitecture: amd64\nFilename: pool/main/s/sibling-app/sibling-app_1.0.0_amd64.deb\nSize: 10\n\n"

	_ = fb.PutBytes(ctx, "dists/bookworm/main/binary-amd64/Packages", []byte(pkgAmd64), "text/plain")
	_ = fb.PutBytes(ctx, "dists/bookworm/main/binary-arm64/Packages", []byte(pkgArm64), "text/plain")
	_ = fb.PutBytes(ctx, "dists/bookworm-updates/main/binary-amd64/Packages", []byte(pkgSibling), "text/plain")

	// Simulate an S3 backend returning sibling prefix entries on List.
	wrapped := &prefixBleedBackend{
		StorageBackend: fb,
		extraList: map[string][]string{
			"dists/bookworm/": {"dists/bookworm-updates/main/binary-amd64/Packages"},
		},
	}

	cfg := config.DefaultConfig()
	mgr := NewRepositoryManager(cfg, wrapped)

	// Concurrent SyncIndexes calls must serialize cleanly without race detector errors.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := mgr.SyncIndexes(ctx, "bookworm", ""); err != nil {
				t.Errorf("concurrent SyncIndexes failed: %v", err)
			}
		})
	}
	wg.Wait()

	// Sibling codename must NOT have bled into bookworm.
	info := mgr.GetRepoInfo("", "")
	if slices.Contains(info.AllComponents, "dists") {
		t.Fatalf("sibling codename bled into bogus 'dists' component: %v", info.AllComponents)
	}
	if !slices.Contains(info.Architectures, "arm64") {
		t.Fatalf("expected arm64 in known architectures, got %v", info.Architectures)
	}

	// Delete arm64 index and run partial SyncIndexes("bookworm", "") — arm64 must be evicted.
	if err := fb.Delete(ctx, "dists/bookworm/main/binary-arm64/Packages"); err != nil {
		t.Fatalf("delete arm64 index: %v", err)
	}
	if err := mgr.SyncIndexes(ctx, "bookworm", ""); err != nil {
		t.Fatalf("partial SyncIndexes after delete: %v", err)
	}
	info = mgr.GetRepoInfo("", "")
	if slices.Contains(info.Architectures, "arm64") {
		t.Fatalf("deleted architecture arm64 still present after partial sync: %v", info.Architectures)
	}

	// F-1: Verify embedded app.css defines all 5 required utility classes.
	css := string(AppCSS)
	for _, cls := range []string{".text-2xs", ".text-3xs", ".shadow-2xs", ".shadow-xs", ".backdrop-blur-xs"} {
		if !strings.Contains(css, cls) {
			t.Errorf("embedded app.css missing utility class %q", cls)
		}
	}
}
