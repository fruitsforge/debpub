package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/storage"
)

func TestAPI_ReviewRegressions(t *testing.T) {
	ctx := context.Background()
	fb, err := storage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}

	// Clearsigned InRelease + Packages
	inRelease := "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\nOrigin: TestOrg\nLabel: TestLabel\nCodename: bookworm\nArchitectures: amd64 arm64\nComponents: main\n-----BEGIN PGP SIGNATURE-----\nMOCKSIG\n-----END PGP SIGNATURE-----\n"
	_ = fb.PutBytes(ctx, "dists/bookworm/InRelease", []byte(inRelease), "text/plain")
	pkgStanza := "Package: alpha\nVersion: 1.0.0\nArchitecture: amd64\nFilename: pool/main/a/alpha/alpha_1.0.0_amd64.deb\nSize: 100\nSHA256: abc\nDescription: Alpha pkg\n\n"
	_ = fb.PutBytes(ctx, "dists/bookworm/main/binary-amd64/Packages", []byte(pkgStanza), "text/plain")

	cfg := config.DefaultConfig()
	cfg.Codename = ""
	cfg.Component = ""
	mgr := NewRepositoryManager(cfg, fb)
	srv := NewServer(mgr)

	// 1. Path traversal in /api/fetch must return 400 Bad Request
	req := httptest.NewRequest(http.MethodPost, "/api/fetch?codename=../../etc", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("traversal /api/fetch status = %d, want 400", rec.Code)
	}

	// 2. SyncIndexes parses clearsigned InRelease metadata
	if err := mgr.SyncIndexes(ctx, "bookworm", ""); err != nil {
		t.Fatalf("SyncIndexes: %v", err)
	}
	info := mgr.GetRepoInfo("bookworm", "")
	if info.Origin != "TestOrg" || info.Label != "TestLabel" {
		t.Errorf("InRelease metadata not parsed: Origin=%q Label=%q", info.Origin, info.Label)
	}

	// 3. ListPackages filters by arch when component == ""
	cards := mgr.ListPackages("bookworm", "", "amd64", "")
	if len(cards) != 1 || cards[0].Name != "alpha" {
		t.Errorf("ListPackages(arch=amd64, component='') = %+v, want [alpha]", cards)
	}
	cardsArm := mgr.ListPackages("bookworm", "", "arm64", "")
	if len(cardsArm) != 0 {
		t.Errorf("ListPackages(arch=arm64, component='') = %+v, want empty", cardsArm)
	}

	// 4. Stale/deleted packages are evicted on re-sync
	_ = fb.PutBytes(ctx, "dists/bookworm/main/binary-amd64/Packages", []byte(""), "text/plain")
	if err := mgr.SyncIndexes(ctx, "bookworm", ""); err != nil {
		t.Fatalf("SyncIndexes resync: %v", err)
	}
	if got := mgr.ListPackages("bookworm", "", "", ""); len(got) != 0 {
		t.Errorf("deleted package was not evicted on re-sync: %+v", got)
	}

	// 5. Embedded local UI assets are served
	for _, asset := range []string{"/assets/app.css", "/assets/vue.global.prod.js"} {
		r := httptest.NewRequest(http.MethodGet, asset, nil)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusOK || w.Body.Len() == 0 {
			t.Errorf("GET %s: status=%d len=%d, want 200 non-empty", asset, w.Code, w.Body.Len())
		}
	}
}
