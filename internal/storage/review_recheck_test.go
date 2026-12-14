package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestFileBackendContextCancellation(t *testing.T) {
	fb, err := NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}
	if err := fb.PutBytes(context.Background(), "dists/bookworm/Release", []byte("ok"), "text/plain"); err != nil {
		t.Fatalf("setup PutBytes: %v", err)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := fb.Get(canceledCtx, "dists/bookworm/Release"); !errors.Is(err, context.Canceled) {
		t.Errorf("Get(canceled) = %v, want context.Canceled", err)
	}
	if err := fb.PutBytes(canceledCtx, "dists/bookworm/Release2", []byte("x"), "text/plain"); !errors.Is(err, context.Canceled) {
		t.Errorf("PutBytes(canceled) = %v, want context.Canceled", err)
	}
	if err := fb.Delete(canceledCtx, "dists/bookworm/Release"); !errors.Is(err, context.Canceled) {
		t.Errorf("Delete(canceled) = %v, want context.Canceled", err)
	}
	if _, err := fb.Exists(canceledCtx, "dists/bookworm/Release"); !errors.Is(err, context.Canceled) {
		t.Errorf("Exists(canceled) = %v, want context.Canceled", err)
	}
	if _, err := fb.Size(canceledCtx, "dists/bookworm/Release"); !errors.Is(err, context.Canceled) {
		t.Errorf("Size(canceled) = %v, want context.Canceled", err)
	}
	if _, err := fb.List(canceledCtx, "dists"); !errors.Is(err, context.Canceled) {
		t.Errorf("List(canceled) = %v, want context.Canceled", err)
	}
	if err := fb.PutIfNotExist(canceledCtx, "pool/.lock", []byte("{}")); !errors.Is(err, context.Canceled) {
		t.Errorf("PutIfNotExist(canceled) = %v, want context.Canceled", err)
	}
}

func TestFileBackendRootMutationAndSymlinkEscapeBlocked(t *testing.T) {
	baseDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	fb, err := NewFileBackend(baseDir)
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}
	ctx := context.Background()

	// Root object paths must be rejected for mutations, but allowed for List.
	for _, rootPath := range []string{"", ".", "/"} {
		if err := fb.PutBytes(ctx, rootPath, []byte("x"), "text/plain"); err == nil {
			t.Errorf("PutBytes(%q) succeeded, want error", rootPath)
		}
		if err := fb.Delete(ctx, rootPath); err == nil {
			t.Errorf("Delete(%q) succeeded, want error", rootPath)
		}
		if err := fb.PutIfNotExist(ctx, rootPath, []byte("x")); err == nil {
			t.Errorf("PutIfNotExist(%q) succeeded, want error", rootPath)
		}
		if _, err := fb.List(ctx, rootPath); err != nil {
			t.Errorf("List(%q) unexpected error: %v", rootPath, err)
		}
	}

	// Symlink to external file must be rejected.
	escapeLink := filepath.Join(fb.BaseDir, "escape.txt")
	if err := os.Symlink(outsideFile, escapeLink); err != nil {
		t.Fatalf("symlink file: %v", err)
	}
	if _, err := fb.Get(ctx, "escape.txt"); err == nil {
		t.Error("Get via external symlink succeeded, want error")
	}

	// Symlink directory to external dir must be rejected on writes.
	escapeDirLink := filepath.Join(fb.BaseDir, "escape-dir")
	if err := os.Symlink(outsideDir, escapeDirLink); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	if err := fb.PutBytes(ctx, "escape-dir/pwned.txt", []byte("pwned"), "text/plain"); err == nil {
		t.Error("PutBytes via external directory symlink succeeded, want error")
	}

	// Dangling symlink pointing outside must be rejected.
	danglingLink := filepath.Join(fb.BaseDir, "dangling.txt")
	if err := os.Symlink(filepath.Join(outsideDir, "nonexistent.txt"), danglingLink); err != nil {
		t.Fatalf("symlink dangling: %v", err)
	}
	if err := fb.PutBytes(ctx, "dangling.txt", []byte("pwned"), "text/plain"); err == nil {
		t.Error("PutBytes via dangling external symlink succeeded, want error")
	}
}

func TestSFTPResolveDotBasePathAndHostKeyPrecedence(t *testing.T) {
	b := &SFTPBackend{opts: SFTPOptions{BasePath: "."}}

	got, err := b.resolve("dists/bookworm/Release", false)
	if err != nil {
		t.Fatalf("resolve with BasePath='.' failed: %v", err)
	}
	if got != "dists/bookworm/Release" {
		t.Errorf("resolve = %q, want dists/bookworm/Release", got)
	}

	for _, rootPath := range []string{"", ".", "/"} {
		if _, err := b.resolve(rootPath, false); err == nil {
			t.Errorf("resolve(%q, allowRoot=false) succeeded, want error", rootPath)
		}
		if _, err := b.resolve(rootPath, true); err != nil {
			t.Errorf("resolve(%q, allowRoot=true) failed: %v", rootPath, err)
		}
	}

	// B-15: KnownHostsPath must take precedence over InsecureIgnoreHostKey.
	// Passing a nonexistent known_hosts path alongside InsecureIgnoreHostKey=true
	// proves known_hosts was loaded rather than silently bypassed.
	missingKH := filepath.Join(t.TempDir(), "missing_known_hosts")
	_, err = buildHostKeyCallback(context.Background(), SFTPOptions{
		Host:                  "example.com",
		Port:                  22,
		KnownHostsPath:        missingKH,
		InsecureIgnoreHostKey: true,
	})
	if err == nil {
		t.Fatal("buildHostKeyCallback bypassed KnownHostsPath when InsecureIgnoreHostKey=true")
	}
	if !strings.Contains(err.Error(), "load known_hosts") {
		t.Errorf("buildHostKeyCallback error = %q, want load known_hosts", err.Error())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestS3PutIfNotExistFailsClosedOnHTTP501(t *testing.T) {
	putCount := 0
	client := s3.New(s3.Options{
		Region:       "us-east-1",
		Credentials:  credentials.NewStaticCredentialsProvider("AKIA", "SECRET", ""),
		BaseEndpoint: aws.String("http://127.0.0.1:9"),
		UsePathStyle: true,
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodPut {
					putCount++
				}
				return &http.Response{
					StatusCode: http.StatusNotImplemented,
					Status:     "501 Not Implemented",
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewReader(nil)),
					Request:    req,
				}, nil
			}),
		},
	})

	sb := NewS3Backend(S3Options{
		Client:        client,
		Bucket:        "test-bucket",
		LegacyLocking: false,
	})

	err := sb.PutIfNotExist(context.Background(), "pool/.lock", []byte(`{"holder":"a"}`))
	if err == nil {
		t.Fatal("PutIfNotExist on HTTP 501 succeeded, want fail-closed error")
	}
	if !strings.Contains(err.Error(), "--s3-legacy-locking") {
		t.Errorf("error = %q, want hint about --s3-legacy-locking", err.Error())
	}
	if putCount != 1 {
		t.Errorf("putCount = %d, want 1 (must not fall back to legacy put)", putCount)
	}
}
