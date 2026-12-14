package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestFileBackend_PathTraversalRejected(t *testing.T) {
	base := t.TempDir()
	fb, err := NewFileBackend(base)
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}
	ctx := context.Background()

	badPaths := []string{
		"../outside.txt",
		"../../etc/passwd",
		"a/../../outside.txt",
		"foo\x00bar",
	}

	for _, p := range badPaths {
		if err := fb.PutBytes(ctx, p, []byte("x"), "text/plain"); err == nil {
			t.Errorf("PutBytes(%q) succeeded, expected traversal error", p)
		}
		if _, err := fb.Get(ctx, p); err == nil {
			t.Errorf("Get(%q) succeeded, expected traversal error", p)
		}
		if err := fb.Delete(ctx, p); err == nil {
			t.Errorf("Delete(%q) succeeded, expected traversal error", p)
		}
		if err := fb.PutIfNotExist(ctx, p, []byte("x")); err == nil {
			t.Errorf("PutIfNotExist(%q) succeeded, expected traversal error", p)
		}
	}
}

func TestFileBackend_PutPermissionsAndAtomicExclusive(t *testing.T) {
	base := t.TempDir()
	fb, err := NewFileBackend(base)
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}
	ctx := context.Background()

	if err := fb.PutBytes(ctx, "dists/stable/Release", []byte("Codename: stable\n"), "text/plain"); err != nil {
		t.Fatalf("PutBytes: %v", err)
	}
	info, err := os.Stat(filepath.Join(base, "dists/stable/Release"))
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0644 {
		t.Errorf("published file mode = %o, want 0644", mode)
	}

	if err := fb.PutIfNotExist(ctx, "dists/stable/.lock", []byte(`{"holder":"a"}`)); err != nil {
		t.Fatalf("PutIfNotExist first: %v", err)
	}
	if err := fb.PutIfNotExist(ctx, "dists/stable/.lock", []byte(`{"holder":"b"}`)); !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("PutIfNotExist second err = %v, want ErrAlreadyExists", err)
	}
}
