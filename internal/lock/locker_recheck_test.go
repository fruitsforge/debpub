package lock

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/fruitsforge/debpub/internal/storage"
)

func TestLockerReleaseCancelsLockCtxAndRenewRejectsExpired(t *testing.T) {
	ctx := context.Background()
	fb, err := storage.NewFileBackend(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileBackend: %v", err)
	}

	l := NewLocker(LockerOptions{
		Backend:  fb,
		Codename: "bookworm",
		TTL:      30 * time.Second,
		Timeout:  5 * time.Second,
		Reason:   "test",
	})

	lockCtx, err := l.AcquireContext(ctx)
	if err != nil {
		t.Fatalf("AcquireContext: %v", err)
	}
	if lockCtx.Err() != nil {
		t.Fatalf("lockCtx already cancelled before Release: %v", lockCtx.Err())
	}

	if err := l.Release(ctx); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if lockCtx.Err() == nil {
		t.Fatal("lockCtx was not cancelled on normal Release() (context leak)")
	}

	// Test renewOnce fails closed when lock ExpiresAt is already in the past.
	expired := LockInfo{
		Holder:    l.holder,
		PID:       1,
		CreatedAt: time.Now().UTC().Add(-2 * time.Minute),
		ExpiresAt: time.Now().UTC().Add(-1 * time.Second),
		Reason:    "expired-test",
	}
	raw, _ := json.Marshal(expired)
	if err := fb.PutBytes(ctx, l.lockPath, raw, "application/json"); err != nil {
		t.Fatalf("seed expired lock: %v", err)
	}
	if err := l.renewOnce(ctx); err == nil {
		t.Fatal("renewOnce succeeded on already-expired lock")
	} else if !strings.Contains(err.Error(), "already expired") {
		t.Errorf("renewOnce error = %q, want 'already expired'", err.Error())
	}
}
