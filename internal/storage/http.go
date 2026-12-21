package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/logging"
)

type bypassCacheKey struct{}

// WithBypassCache returns a context that instructs HTTPBackend to bypass fresh local
// cache hits and revalidate objects against the remote server.
func WithBypassCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, bypassCacheKey{}, true)
}

func shouldBypassCache(ctx context.Context) bool {
	v, _ := ctx.Value(bypassCacheKey{}).(bool)
	return v
}

// HTTPOptions configures a read-only HTTP/HTTPS storage backend.
type HTTPOptions struct {
	BaseURL  string
	CacheDir string
	CacheTTL time.Duration
	NoCache  bool
	Timeout  time.Duration
	Client   *http.Client // Optional custom HTTP client (defaults to &http.Client{Timeout: Timeout}).
}

type httpCacheMeta struct {
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"last_modified,omitempty"`
	FetchedAt    time.Time `json:"fetched_at"`
	Size         int64     `json:"size"`
}

// HTTPBackend implements a read-only StorageBackend over HTTP/HTTPS with optional
// local disk caching backed by FileBackend.
type HTTPBackend struct {
	baseURL  *url.URL
	client   *http.Client
	cache    *FileBackend
	cacheTTL time.Duration
	noCache  bool
}

// NewHTTPBackend constructs a read-only HTTP/HTTPS StorageBackend.
func NewHTTPBackend(opts HTTPOptions) (*HTTPBackend, error) {
	if err := config.ValidateRepoURL(opts.BaseURL); err != nil {
		return nil, fmt.Errorf("http storage: %w", err)
	}

	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/"))
	if err != nil {
		return nil, fmt.Errorf("http storage: parse base url: %w", err)
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = config.DefaultHTTPTimeout
	}

	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}

	var cacheStore *FileBackend
	if !opts.NoCache {
		cacheRoot := opts.CacheDir
		if strings.TrimSpace(cacheRoot) == "" {
			cacheRoot = config.DefaultHTTPCacheDir()
		}
		sum := sha256.Sum256([]byte(parsed.String()))
		cacheSubDir := filepath.Join(cacheRoot, hex.EncodeToString(sum[:8]))
		cacheStore, err = NewFileBackend(cacheSubDir)
		if err != nil {
			return nil, fmt.Errorf("http storage: initialize cache directory: %w", err)
		}
	}

	return &HTTPBackend{
		baseURL:  parsed,
		client:   client,
		cache:    cacheStore,
		cacheTTL: opts.CacheTTL,
		noCache:  opts.NoCache,
	}, nil
}

// BaseURL returns the normalized base URL of the remote repository.
func (h *HTTPBackend) BaseURL() string {
	return h.baseURL.String()
}

// ResolveURL resolves a relative repository path against the backend's base URL.
func (h *HTTPBackend) ResolveURL(relPath string) (string, error) {
	cleanPath, err := cleanHTTPPath(relPath)
	if err != nil {
		return "", err
	}
	u := *h.baseURL
	u.Path = path.Join("/", h.baseURL.Path, cleanPath)
	u.RawPath = ""
	return u.String(), nil
}

func cleanHTTPPath(p string) (string, error) {
	if p == "" || strings.ContainsAny(p, "\\\x00") {
		return "", fmt.Errorf("http storage: invalid path %q", p)
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("http storage: absolute path %q is not allowed", p)
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("http storage: path %q escapes repository root", p)
		}
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("http storage: invalid object path %q", p)
	}
	return cleaned, nil
}

func cacheMetaPath(cleanPath string) string {
	return path.Join(".meta", cleanPath+".json")
}

func (h *HTTPBackend) readCacheMeta(ctx context.Context, cleanPath string) (*httpCacheMeta, bool) {
	if h.noCache || h.cache == nil {
		return nil, false
	}
	rc, err := h.cache.Get(ctx, cacheMetaPath(cleanPath))
	if err != nil {
		return nil, false
	}
	defer func() { _ = rc.Close() }()

	var meta httpCacheMeta
	if err := json.NewDecoder(rc).Decode(&meta); err != nil {
		return nil, false
	}
	return &meta, true
}

func (h *HTTPBackend) writeCacheMeta(ctx context.Context, cleanPath string, meta httpCacheMeta) error {
	if h.noCache || h.cache == nil {
		return nil
	}
	data, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("http storage: marshal cache metadata: %w", err)
	}
	return h.cache.PutBytes(ctx, cacheMetaPath(cleanPath), data, "application/json")
}

func (h *HTTPBackend) isFresh(meta *httpCacheMeta) bool {
	if meta == nil {
		return false
	}
	if h.cacheTTL <= 0 {
		return true
	}
	return time.Since(meta.FetchedAt) < h.cacheTTL
}

// Get retrieves an object from local cache (if fresh) or fetches it from the remote HTTP/HTTPS server.
func (h *HTTPBackend) Get(ctx context.Context, objPath string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cleanPath, err := cleanHTTPPath(objPath)
	if err != nil {
		return nil, err
	}

	bypass := shouldBypassCache(ctx)
	meta, hasMeta := h.readCacheMeta(ctx, cleanPath)
	hasCachedFile := false
	if !h.noCache && h.cache != nil {
		hasCachedFile, _ = h.cache.Exists(ctx, cleanPath)
	}

	if !h.noCache && !bypass && hasMeta && hasCachedFile && h.isFresh(meta) {
		logging.Trace(ctx, "http storage cache hit", "path", cleanPath)
		return h.cache.Get(ctx, cleanPath)
	}

	targetURL, err := h.ResolveURL(cleanPath)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, fmt.Errorf("http storage: build request for %s: %w", cleanPath, err)
	}
	if !h.noCache && hasMeta && hasCachedFile {
		if meta.ETag != "" {
			req.Header.Set("If-None-Match", meta.ETag)
		}
		if meta.LastModified != "" {
			req.Header.Set("If-Modified-Since", meta.LastModified)
		}
	}

	logging.Trace(ctx, "http storage get", "path", cleanPath, "url", targetURL, "bypassCache", bypass)
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("http storage: fetch %s: %w", targetURL, err)
	}

	if resp.StatusCode == http.StatusNotModified && !h.noCache && hasCachedFile {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()

		updated := *meta
		updated.FetchedAt = time.Now().UTC()
		if etag := resp.Header.Get("ETag"); etag != "" {
			updated.ETag = etag
		}
		if lm := resp.Header.Get("Last-Modified"); lm != "" {
			updated.LastModified = lm
		}
		_ = h.writeCacheMeta(ctx, cleanPath, updated)
		logging.Trace(ctx, "http storage revalidated (304)", "path", cleanPath)
		return h.cache.Get(ctx, cleanPath)
	}

	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return nil, ErrNotFound
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return nil, fmt.Errorf("http storage: unexpected status %d for %s", resp.StatusCode, targetURL)
	}

	if h.noCache || h.cache == nil {
		return resp.Body, nil
	}

	// Persist response atomically via composed FileBackend, then return reader from cache.
	putErr := h.cache.Put(ctx, cleanPath, resp.Body, resp.ContentLength, resp.Header.Get("Content-Type"))
	_ = resp.Body.Close()
	if putErr != nil {
		return nil, fmt.Errorf("http storage: cache write %s: %w", cleanPath, putErr)
	}

	size, _ := h.cache.Size(ctx, cleanPath)
	_ = h.writeCacheMeta(ctx, cleanPath, httpCacheMeta{
		ETag:         resp.Header.Get("ETag"),
		LastModified: resp.Header.Get("Last-Modified"),
		FetchedAt:    time.Now().UTC(),
		Size:         size,
	})

	return h.cache.Get(ctx, cleanPath)
}

// Exists checks whether an object exists in local cache (if fresh) or on the remote server via HEAD.
func (h *HTTPBackend) Exists(ctx context.Context, objPath string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	cleanPath, err := cleanHTTPPath(objPath)
	if err != nil {
		return false, err
	}

	if !h.noCache && !shouldBypassCache(ctx) && h.cache != nil {
		if meta, ok := h.readCacheMeta(ctx, cleanPath); ok && h.isFresh(meta) {
			if exists, err := h.cache.Exists(ctx, cleanPath); err == nil && exists {
				return true, nil
			}
		}
	}

	targetURL, err := h.ResolveURL(cleanPath)
	if err != nil {
		return false, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, targetURL, nil)
	if err != nil {
		return false, fmt.Errorf("http storage: build HEAD request for %s: %w", cleanPath, err)
	}

	logging.Trace(ctx, "http storage head", "path", cleanPath, "url", targetURL)
	resp, err := h.client.Do(req)
	if err != nil {
		return false, fmt.Errorf("http storage: HEAD %s: %w", targetURL, err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return true, nil
	}
	return false, fmt.Errorf("http storage: unexpected HEAD status %d for %s", resp.StatusCode, targetURL)
}

// Size returns the byte size of an object from local cache (if fresh) or via HTTP HEAD Content-Length.
func (h *HTTPBackend) Size(ctx context.Context, objPath string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	cleanPath, err := cleanHTTPPath(objPath)
	if err != nil {
		return 0, err
	}

	if !h.noCache && !shouldBypassCache(ctx) && h.cache != nil {
		if meta, ok := h.readCacheMeta(ctx, cleanPath); ok && h.isFresh(meta) {
			if size, err := h.cache.Size(ctx, cleanPath); err == nil {
				return size, nil
			}
		}
	}

	targetURL, err := h.ResolveURL(cleanPath)
	if err != nil {
		return 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, targetURL, nil)
	if err != nil {
		return 0, fmt.Errorf("http storage: build HEAD request for %s: %w", cleanPath, err)
	}

	resp, err := h.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("http storage: HEAD %s: %w", targetURL, err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return 0, ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("http storage: unexpected HEAD status %d for %s", resp.StatusCode, targetURL)
	}
	if resp.ContentLength < 0 {
		return 0, fmt.Errorf("http storage: server did not return Content-Length for %s", targetURL)
	}
	return resp.ContentLength, nil
}

// List is not supported on generic HTTP/HTTPS APT repositories.
func (h *HTTPBackend) List(_ context.Context, _ string) ([]string, error) {
	return nil, ErrUnsupported
}

// Put always returns ErrReadOnlyBackend.
func (h *HTTPBackend) Put(_ context.Context, _ string, _ io.Reader, _ int64, _ string) error {
	return ErrReadOnlyBackend
}

// PutBytes always returns ErrReadOnlyBackend.
func (h *HTTPBackend) PutBytes(_ context.Context, _ string, _ []byte, _ string) error {
	return ErrReadOnlyBackend
}

// Delete always returns ErrReadOnlyBackend.
func (h *HTTPBackend) Delete(_ context.Context, _ string) error {
	return ErrReadOnlyBackend
}

// PutIfNotExist always returns ErrReadOnlyBackend.
func (h *HTTPBackend) PutIfNotExist(_ context.Context, _ string, _ []byte) error {
	return ErrReadOnlyBackend
}
