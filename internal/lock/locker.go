package lock

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"path"
	"sync"
	"time"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/storage"
)

var (
	// ErrLockTimeout is returned when acquiring the lock exceeds the specified timeout.
	ErrLockTimeout = errors.New("lock: timeout waiting to acquire repository lock")
	// ErrLockLost is returned when heartbeat renewal fails or ownership is lost.
	ErrLockLost = errors.New("lock: ownership lost during heartbeat renewal")
)

// Locker manages distributed lock acquisition, heartbeat renewal, and release.
type Locker struct {
	backend    storage.StorageBackend
	lockPath   string
	holder     string
	ttl        time.Duration
	timeout    time.Duration
	reason     string
	metadata   map[string]string
	hbCancel   context.CancelFunc
	lockCancel context.CancelCauseFunc
	hbWG       sync.WaitGroup
	mu         sync.Mutex
}

// LockerOptions configures Locker.
type LockerOptions struct {
	Backend  storage.StorageBackend
	Codename string
	// LockPath optionally overrides the default dists/<Codename>/.lock path.
	LockPath string
	Holder   string
	TTL      time.Duration
	Timeout  time.Duration
	Reason   string
	Metadata map[string]string
}

// NewLocker initializes a new Locker for a repository codename or explicit lock path.
func NewLocker(opts LockerOptions) *Locker {
	holder := opts.Holder
	if holder == "" {
		host, _ := os.Hostname()
		var nonce [8]byte
		_, _ = cryptorand.Read(nonce[:])
		holder = fmt.Sprintf("%s-%d-%x", host, os.Getpid(), nonce)
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = config.DefaultLockTTL
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = config.DefaultLockTimeout
	}

	lockPath := opts.LockPath
	if lockPath == "" {
		lockPath = path.Join("dists", opts.Codename, ".lock")
	}

	return &Locker{
		backend:  opts.Backend,
		lockPath: lockPath,
		holder:   holder,
		ttl:      ttl,
		timeout:  timeout,
		reason:   opts.Reason,
		metadata: opts.Metadata,
	}
}

// Acquire attempts to acquire the distributed lock, retrying with jittered exponential backoff until timeout.
func (l *Locker) Acquire(ctx context.Context) error {
	_, err := l.AcquireContext(ctx)
	return err
}

// AcquireContext acquires the distributed lock and returns a derived context that is
// cancelled if heartbeat renewal fails or lock ownership is lost.
func (l *Locker) AcquireContext(ctx context.Context) (context.Context, error) {
	deadline := time.Now().Add(l.timeout)
	attempt := 0

	slog.InfoContext(ctx, "Attempting to acquire repository lock", "lockPath", l.lockPath, "holder", l.holder, "timeout", l.timeout)

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w after %v for lock %s", ErrLockTimeout, l.timeout, l.lockPath)
		}

		now := time.Now().UTC()
		info := LockInfo{
			Holder:    l.holder,
			PID:       os.Getpid(),
			CreatedAt: now,
			ExpiresAt: now.Add(l.ttl),
			Reason:    l.reason,
			Metadata:  l.metadata,
		}
		data, err := json.MarshalIndent(info, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("lock: marshal lock info: %w", err)
		}

		err = l.backend.PutIfNotExist(ctx, l.lockPath, data)
		if err == nil {
			slog.InfoContext(ctx, "Repository lock acquired successfully", "lockPath", l.lockPath, "expiresAt", info.ExpiresAt)
			lockCtx, lockCancel := context.WithCancelCause(ctx)
			l.startHeartbeat(ctx, lockCancel)
			return lockCtx, nil
		}

		if errors.Is(err, storage.ErrAlreadyExists) {
			// Inspect existing lock for staleness
			stale, existingInfo := l.checkStale(ctx)
			if stale {
				// Apply randomized jitter delay to desynchronize concurrent workers seeing the stale lock
				jitter := time.Duration(100+rand.IntN(400)) * time.Millisecond
				select {
				case <-time.After(jitter):
				case <-ctx.Done():
					return nil, ctx.Err()
				}

				// Re-verify that the lock is STILL stale and has not been replaced or refreshed by another worker
				recheckStale, recheckInfo := l.checkStale(ctx)
				if recheckStale && (recheckInfo.Holder == existingInfo.Holder || existingInfo.Holder == "corrupted") {
					slog.WarnContext(ctx, "Breaking verified stale/expired repository lock",
						"lockPath", l.lockPath,
						"oldHolder", existingInfo.Holder,
						"expiredAt", existingInfo.ExpiresAt)
					_ = l.backend.Delete(ctx, l.lockPath)
				}
				continue
			}

			attempt++
			backoff := time.Duration(1000+(rand.IntN(1000))) * time.Millisecond
			if attempt > 5 {
				backoff = time.Duration(3000+(rand.IntN(2000))) * time.Millisecond
			}

			slog.InfoContext(ctx, "Repository lock currently held by another worker, waiting...", "holder", existingInfo.Holder, "expiresAt", existingInfo.ExpiresAt, "retryIn", backoff)

			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			continue
		}

		return nil, fmt.Errorf("lock: unexpected storage error: %w", err)
	}
}

func (l *Locker) checkStale(ctx context.Context) (bool, LockInfo) {
	rc, err := l.backend.Get(ctx, l.lockPath)
	if err != nil {
		return false, LockInfo{}
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		return false, LockInfo{}
	}

	var info LockInfo
	if err := json.Unmarshal(data, &info); err != nil {
		// Corrupted lock file, consider stale
		return true, LockInfo{Holder: "corrupted"}
	}

	if !info.ExpiresAt.IsZero() && time.Now().UTC().After(info.ExpiresAt) {
		return true, info
	}

	return false, info
}

func (l *Locker) startHeartbeat(parentCtx context.Context, lockCancel context.CancelCauseFunc) {
	hbCtx, hbCancel := context.WithCancel(parentCtx)
	l.mu.Lock()
	if l.hbCancel != nil {
		l.hbCancel()
	}
	l.hbCancel = hbCancel
	l.lockCancel = lockCancel
	l.mu.Unlock()

	interval := min(max(l.ttl/3, 100*time.Millisecond), max(l.ttl/2, time.Millisecond))

	l.hbWG.Go(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				reqCtx, reqCancel := context.WithTimeout(hbCtx, min(interval, 15*time.Second))
				err := l.renewOnce(reqCtx)
				reqCancel()
				if err != nil {
					if hbCtx.Err() != nil {
						return
					}
					slog.ErrorContext(hbCtx, "Lock heartbeat failed; cancelling operation", "lockPath", l.lockPath, "err", err)
					lockCancel(fmt.Errorf("%w (%s): %w", ErrLockLost, l.lockPath, err))
					return
				}
			}
		}
	})
}

func (l *Locker) renewOnce(ctx context.Context) error {
	rc, err := l.backend.Get(ctx, l.lockPath)
	if err != nil {
		return fmt.Errorf("read current lock before renew: %w", err)
	}
	raw, errRead := io.ReadAll(rc)
	_ = rc.Close()
	if errRead != nil {
		return fmt.Errorf("read current lock body before renew: %w", errRead)
	}
	var currentInfo LockInfo
	if err := json.Unmarshal(raw, &currentInfo); err != nil {
		return fmt.Errorf("parse current lock before renew: %w", err)
	}
	if currentInfo.Holder != l.holder {
		return fmt.Errorf("lock owned by %q, expected %q", currentInfo.Holder, l.holder)
	}

	now := time.Now().UTC()
	if !currentInfo.ExpiresAt.IsZero() && !now.Before(currentInfo.ExpiresAt) {
		return fmt.Errorf("lock already expired at %s", currentInfo.ExpiresAt.Format(time.RFC3339))
	}
	info := LockInfo{
		Holder:    l.holder,
		PID:       os.Getpid(),
		CreatedAt: now,
		ExpiresAt: now.Add(l.ttl),
		Reason:    l.reason,
		Metadata:  l.metadata,
	}
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal refreshed lock info: %w", err)
	}
	if err := l.backend.PutBytes(ctx, l.lockPath, data, "application/json"); err != nil {
		return fmt.Errorf("write refreshed lock info: %w", err)
	}
	slog.DebugContext(ctx, "Refreshed lock TTL heartbeat", "lockPath", l.lockPath, "newExpiresAt", info.ExpiresAt)
	return nil
}

// Release releases the lock and terminates the heartbeat routine.
func (l *Locker) Release(ctx context.Context) error {
	l.mu.Lock()
	hbCancel := l.hbCancel
	l.hbCancel = nil
	lockCancel := l.lockCancel
	l.lockCancel = nil
	l.mu.Unlock()
	if hbCancel != nil {
		hbCancel()
	}
	l.hbWG.Wait()
	if lockCancel != nil {
		defer lockCancel(nil)
	}

	slog.InfoContext(ctx, "Releasing repository lock", "lockPath", l.lockPath)

	// Verify we still hold the lock before deleting it; fail closed on read/parse errors
	// so transient errors never clobber another worker's lock.
	rc, err := l.backend.Get(ctx, l.lockPath)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil
		}
		return fmt.Errorf("lock: verify ownership before release: %w", err)
	}
	data, errRead := io.ReadAll(rc)
	_ = rc.Close()
	if errRead != nil {
		return fmt.Errorf("lock: read lock info before release: %w", errRead)
	}
	var currentInfo LockInfo
	if err := json.Unmarshal(data, &currentInfo); err != nil {
		return fmt.Errorf("lock: parse lock info before release: %w", err)
	}
	if currentInfo.Holder != l.holder {
		slog.WarnContext(ctx, "Lock expired and was acquired by another worker before release; skipping delete",
			"lockPath", l.lockPath, "currentHolder", currentInfo.Holder, "ourHolder", l.holder)
		return nil
	}

	return l.backend.Delete(ctx, l.lockPath)
}
