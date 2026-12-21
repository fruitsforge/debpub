package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/storage"
)

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(data); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestHTTPBackendIntegrationWithAPIServer(t *testing.T) {
	var pkgVersion atomic.Int32
	pkgVersion.Store(1)

	pkgV1 := gzipBytes(t, []byte("Package: demo-cli\nVersion: 1.0.0\nArchitecture: amd64\nMaintainer: Test <test@example.com>\nFilename: pool/main/d/demo-cli/demo-cli_1.0.0_amd64.deb\nSize: 4096\nSHA256: aaaa\nDescription: Demo CLI tool\n\n"))
	pkgV2 := gzipBytes(t, []byte("Package: demo-cli\nVersion: 2.0.0\nArchitecture: amd64\nMaintainer: Test <test@example.com>\nFilename: pool/main/d/demo-cli/demo-cli_2.0.0_amd64.deb\nSize: 8192\nSHA256: bbbb\nDescription: Demo CLI tool v2\n\n"))

	releaseText := "Origin: ForeignRepo\nLabel: Foreign\nCodename: bookworm\nArchitectures: amd64\nComponents: main\nSHA256:\n 0000000000000000000000000000000000000000000000000000000000000000 100 main/binary-amd64/Packages.gz\n"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apt/dists/bookworm/Release":
			w.Header().Set("ETag", `"rel-1"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(releaseText))
		case "/apt/dists/bookworm/main/binary-amd64/Packages.gz":
			if pkgVersion.Load() == 1 {
				w.Header().Set("ETag", `"pkg-1"`)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(pkgV1)
			} else {
				w.Header().Set("ETag", `"pkg-2"`)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(pkgV2)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	cfg.Storage = "http"
	cfg.RepoURL = srv.URL + "/apt"
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.CacheDir = t.TempDir()
	cfg.CacheTTL = 1 * time.Hour

	backend, err := storage.NewHTTPBackend(storage.HTTPOptions{
		BaseURL:  cfg.RepoURL,
		CacheDir: cfg.CacheDir,
		CacheTTL: cfg.CacheTTL,
		Timeout:  5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewHTTPBackend: %v", err)
	}

	mgr := NewRepositoryManager(cfg, backend)
	if err := mgr.SyncIndexes(context.Background(), cfg.Codename, cfg.Component); err != nil {
		t.Fatalf("SyncIndexes: %v", err)
	}

	apiSrv := NewServer(mgr)

	// 1. /api/info reports http storage, repo_url, and Release metadata.
	rec := httptest.NewRecorder()
	apiSrv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/info?codename=bookworm&component=main", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/info status = %d, want 200", rec.Code)
	}
	var info RepoInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("unmarshal RepoInfo: %v", err)
	}
	if info.Storage != "http" || info.RepoURL != cfg.RepoURL || info.Origin != "ForeignRepo" {
		t.Errorf("RepoInfo mismatch: %+v", info)
	}

	// 2. /api/packages returns demo-cli v1.0.0.
	rec = httptest.NewRecorder()
	apiSrv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/packages?codename=bookworm&component=main&q=demo", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/packages status = %d, want 200", rec.Code)
	}
	var cards []PackageCard
	if err := json.Unmarshal(rec.Body.Bytes(), &cards); err != nil {
		t.Fatalf("unmarshal PackageCard: %v", err)
	}
	if len(cards) != 1 || cards[0].Name != "demo-cli" || cards[0].LatestVersion != "1.0.0" {
		t.Fatalf("cards = %+v, want demo-cli 1.0.0", cards)
	}

	// 3. /api/download redirects (302) to remote .deb URL for known package, 404 for unknown.
	rec = httptest.NewRecorder()
	apiSrv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/download?codename=bookworm&component=main&filename=pool/main/d/demo-cli/demo-cli_1.0.0_amd64.deb", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("GET /api/download status = %d, want 302", rec.Code)
	}
	wantLoc := srv.URL + "/apt/pool/main/d/demo-cli/demo-cli_1.0.0_amd64.deb"
	if gotLoc := rec.Header().Get("Location"); gotLoc != wantLoc {
		t.Errorf("Location = %q, want %q", gotLoc, wantLoc)
	}

	rec = httptest.NewRecorder()
	apiSrv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/download?codename=bookworm&component=main&filename=../../etc/passwd", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /api/download traversal status = %d, want 404", rec.Code)
	}

	// 4. POST /api/fetch bypasses cache TTL and picks up v2.0.0 from remote server.
	pkgVersion.Store(2)
	rec = httptest.NewRecorder()
	apiSrv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/fetch?codename=bookworm&component=main", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/fetch status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	apiSrv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/packages/demo-cli?codename=bookworm&component=main", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/packages/demo-cli status = %d, want 200", rec.Code)
	}
	var detail PackageDetailResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal detail: %v", err)
	}
	if len(detail.Versions) != 1 || detail.Versions[0].Version != "2.0.0" {
		t.Fatalf("after /api/fetch versions = %+v, want 2.0.0", detail.Versions)
	}
}
