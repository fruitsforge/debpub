package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPBackendGetExistsSizeAndCache(t *testing.T) {
	var getCalls atomic.Int32
	var headCalls atomic.Int32
	etag := `"v1-etag"`
	lastMod := "Mon, 02 Jan 2006 15:04:05 GMT"
	body := []byte("Package: hello\nVersion: 1.0.0\n\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/debian/dists/bookworm/main/binary-amd64/Packages":
			if r.Method == http.MethodHead {
				headCalls.Add(1)
				w.Header().Set("Content-Length", "31")
				w.WriteHeader(http.StatusOK)
				return
			}
			getCalls.Add(1)
			if r.Header.Get("If-None-Match") == etag || r.Header.Get("If-Modified-Since") == lastMod {
				w.Header().Set("ETag", etag)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etag)
			w.Header().Set("Last-Modified", lastMod)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	backend, err := NewHTTPBackend(HTTPOptions{
		BaseURL:  srv.URL + "/debian/",
		CacheDir: cacheDir,
		CacheTTL: 1 * time.Hour,
		Timeout:  5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewHTTPBackend: %v", err)
	}

	ctx := context.Background()
	objPath := "dists/bookworm/main/binary-amd64/Packages"

	// 1. First Get fetches from server and populates cache.
	rc, err := backend.Get(ctx, objPath)
	if err != nil {
		t.Fatalf("first Get: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read first Get: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("first Get body = %q, want %q", got, body)
	}
	if getCalls.Load() != 1 {
		t.Fatalf("getCalls = %d, want 1", getCalls.Load())
	}

	// 2. Second Get within TTL serves from local cache without hitting server.
	rc, err = backend.Get(ctx, objPath)
	if err != nil {
		t.Fatalf("cached Get: %v", err)
	}
	got, err = io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read cached Get: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("cached Get body = %q, want %q", got, body)
	}
	if getCalls.Load() != 1 {
		t.Fatalf("getCalls after cache hit = %d, want 1", getCalls.Load())
	}

	// 3. Exists and Size hit fresh cache without HEAD requests.
	exists, err := backend.Exists(ctx, objPath)
	if err != nil || !exists {
		t.Fatalf("cached Exists = (%v, %v), want (true, nil)", exists, err)
	}
	sz, err := backend.Size(ctx, objPath)
	if err != nil || sz != int64(len(body)) {
		t.Fatalf("cached Size = (%d, %v), want (%d, nil)", sz, err, len(body))
	}
	if headCalls.Load() != 0 {
		t.Fatalf("headCalls after cached Exists/Size = %d, want 0", headCalls.Load())
	}

	// 4. WithBypassCache forces conditional revalidation (304 Not Modified).
	rc, err = backend.Get(WithBypassCache(ctx), objPath)
	if err != nil {
		t.Fatalf("bypass Get: %v", err)
	}
	got, err = io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read bypass Get: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("bypass Get body = %q, want %q", got, body)
	}
	if getCalls.Load() != 2 {
		t.Fatalf("getCalls after bypass = %d, want 2", getCalls.Load())
	}

	// 5. Missing file returns ErrNotFound / Exists=false.
	if _, err := backend.Get(ctx, "dists/bookworm/Release"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing Get err = %v, want ErrNotFound", err)
	}
	if ok, err := backend.Exists(ctx, "dists/bookworm/Release"); err != nil || ok {
		t.Fatalf("missing Exists = (%v, %v), want (false, nil)", ok, err)
	}
	if _, err := backend.Size(ctx, "dists/bookworm/Release"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing Size err = %v, want ErrNotFound", err)
	}
}

func TestHTTPBackendNoCacheAndExpiry(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("release-content"))
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	backend, err := NewHTTPBackend(HTTPOptions{
		BaseURL:  srv.URL,
		CacheDir: cacheDir,
		NoCache:  true,
		Timeout:  5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewHTTPBackend(noCache): %v", err)
	}

	ctx := context.Background()
	for i := range 2 {
		rc, err := backend.Get(ctx, "dists/stable/Release")
		if err != nil {
			t.Fatalf("Get #%d: %v", i+1, err)
		}
		_, _ = io.ReadAll(rc)
		_ = rc.Close()
	}

	if hits.Load() != 2 {
		t.Fatalf("hits = %d, want 2 in no-cache mode", hits.Load())
	}

	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("ReadDir(cacheDir): %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty cacheDir in no-cache mode, found %d entries", len(entries))
	}
}

func TestHTTPBackendPathValidationAndReadOnlyErrors(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()

	backend, err := NewHTTPBackend(HTTPOptions{
		BaseURL: srv.URL,
		NoCache: true,
	})
	if err != nil {
		t.Fatalf("NewHTTPBackend: %v", err)
	}

	ctx := context.Background()

	badPaths := []string{
		"",
		"/",
		"/etc/passwd",
		"../etc/passwd",
		"dists/../../etc/passwd",
		"dists/bookworm\x00/Release",
		`dists\bookworm\Release`,
		".",
	}
	for _, p := range badPaths {
		t.Run("reject_"+p, func(t *testing.T) {
			if _, err := backend.Get(ctx, p); err == nil {
				t.Errorf("Get(%q) expected error, got nil", p)
			}
			if _, err := backend.Exists(ctx, p); err == nil {
				t.Errorf("Exists(%q) expected error, got nil", p)
			}
			if _, err := backend.Size(ctx, p); err == nil {
				t.Errorf("Size(%q) expected error, got nil", p)
			}
			if _, err := backend.ResolveURL(p); err == nil {
				t.Errorf("ResolveURL(%q) expected error, got nil", p)
			}
		})
	}

	if _, err := backend.List(ctx, "dists/"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("List err = %v, want ErrUnsupported", err)
	}
	if err := backend.Put(ctx, "a", bytes.NewReader(nil), 0, "text/plain"); !errors.Is(err, ErrReadOnlyBackend) {
		t.Errorf("Put err = %v, want ErrReadOnlyBackend", err)
	}
	if err := backend.PutBytes(ctx, "a", []byte("x"), "text/plain"); !errors.Is(err, ErrReadOnlyBackend) {
		t.Errorf("PutBytes err = %v, want ErrReadOnlyBackend", err)
	}
	if err := backend.Delete(ctx, "a"); !errors.Is(err, ErrReadOnlyBackend) {
		t.Errorf("Delete err = %v, want ErrReadOnlyBackend", err)
	}
	if err := backend.PutIfNotExist(ctx, "a", []byte("x")); !errors.Is(err, ErrReadOnlyBackend) {
		t.Errorf("PutIfNotExist err = %v, want ErrReadOnlyBackend", err)
	}
}
