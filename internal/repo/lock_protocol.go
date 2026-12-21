package repo

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/lock"
	"github.com/fruitsforge/debpub/internal/storage"
)

const (
	poolLockPath       = "pool/.lock"
	lockReleaseTimeout = 15 * time.Second
)

// acquireRepoLocks acquires distributed locks in a strict global deadlock-free order:
//  1. pool/.lock (when includePool is true)
//  2. dists/<codename>/.lock for each unique codename in sorted order
//
// The returned context is cancelled if any acquired lock loses heartbeat ownership.
// The returned release function releases all acquired locks in reverse order using
// a bounded timeout independent of parent context cancellation.
func acquireRepoLocks(
	ctx context.Context,
	cfg *config.Config,
	backend storage.StorageBackend,
	reason string,
	includePool bool,
	codenames ...string,
) (context.Context, func(), error) {
	if !cfg.LockEnabled {
		return ctx, func() {}, nil
	}

	uniqueCodenames := make([]string, 0, len(codenames))
	for _, c := range codenames {
		if c != "" && !slices.Contains(uniqueCodenames, c) {
			uniqueCodenames = append(uniqueCodenames, c)
		}
	}
	slices.Sort(uniqueCodenames)

	var acquired []*lock.Locker
	releaseAll := func() {
		baseCtx := context.WithoutCancel(ctx)
		for _, l := range slices.Backward(acquired) {
			relCtx, cancel := context.WithTimeout(baseCtx, lockReleaseTimeout)
			if err := l.Release(relCtx); err != nil {
				slog.WarnContext(relCtx, "Failed releasing repository lock", "reason", reason, "err", err)
			}
			cancel()
		}
	}

	lockCtx := ctx
	acquireOne := func(opts lock.LockerOptions) error {
		l := lock.NewLocker(opts)
		nextCtx, err := l.AcquireContext(lockCtx)
		if err != nil {
			releaseAll()
			return err
		}
		lockCtx = nextCtx
		acquired = append(acquired, l)
		return nil
	}

	if includePool {
		if err := acquireOne(lock.LockerOptions{
			Backend:  backend,
			LockPath: poolLockPath,
			Timeout:  cfg.LockTimeout,
			TTL:      cfg.LockTTL,
			Reason:   reason,
			Metadata: cfg.ExtraMetadata,
		}); err != nil {
			return nil, nil, fmt.Errorf("failed acquiring pool lock: %w", err)
		}
	}

	for _, codename := range uniqueCodenames {
		if err := acquireOne(lock.LockerOptions{
			Backend:  backend,
			Codename: codename,
			Timeout:  cfg.LockTimeout,
			TTL:      cfg.LockTTL,
			Reason:   reason,
			Metadata: cfg.ExtraMetadata,
		}); err != nil {
			return nil, nil, fmt.Errorf("failed acquiring lock for %s: %w", codename, err)
		}
	}

	return lockCtx, releaseAll, nil
}

// acquirePoolAndAllDistLocks acquires pool/.lock first, then acquires locks for every
// codename under dists/ (plus any extraCodenames) in sorted order, repeating discovery
// until a fixed point is reached to close TOCTOU windows.
func acquirePoolAndAllDistLocks(
	ctx context.Context,
	cfg *config.Config,
	backend storage.StorageBackend,
	reason string,
	extraCodenames ...string,
) (context.Context, func(), error) {
	if !cfg.LockEnabled {
		return ctx, func() {}, nil
	}

	var acquired []*lock.Locker
	releaseAll := func() {
		baseCtx := context.WithoutCancel(ctx)
		for _, l := range slices.Backward(acquired) {
			relCtx, cancel := context.WithTimeout(baseCtx, lockReleaseTimeout)
			if err := l.Release(relCtx); err != nil {
				slog.WarnContext(relCtx, "Failed releasing repository lock", "reason", reason, "err", err)
			}
			cancel()
		}
	}

	lockCtx := ctx
	poolLocker := lock.NewLocker(lock.LockerOptions{
		Backend:  backend,
		LockPath: poolLockPath,
		Timeout:  cfg.LockTimeout,
		TTL:      cfg.LockTTL,
		Reason:   reason,
		Metadata: cfg.ExtraMetadata,
	})
	nextCtx, err := poolLocker.AcquireContext(lockCtx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed acquiring pool lock: %w", err)
	}
	lockCtx = nextCtx
	acquired = append(acquired, poolLocker)

	locked := make(map[string]bool)
	for {
		discovered, err := discoverDistCodenames(lockCtx, backend)
		if err != nil {
			releaseAll()
			return nil, nil, fmt.Errorf("failed discovering codenames for locking: %w", err)
		}
		var pending []string
		for _, c := range discovered {
			if c != "" && !locked[c] && !slices.Contains(pending, c) {
				pending = append(pending, c)
			}
		}
		for _, c := range extraCodenames {
			if c != "" && !locked[c] && !slices.Contains(pending, c) {
				pending = append(pending, c)
			}
		}
		if len(pending) == 0 {
			break
		}
		slices.Sort(pending)
		for _, codename := range pending {
			l := lock.NewLocker(lock.LockerOptions{
				Backend:  backend,
				Codename: codename,
				Timeout:  cfg.LockTimeout,
				TTL:      cfg.LockTTL,
				Reason:   reason,
				Metadata: cfg.ExtraMetadata,
			})
			nextCtx, err := l.AcquireContext(lockCtx)
			if err != nil {
				releaseAll()
				return nil, nil, fmt.Errorf("failed acquiring lock for %s: %w", codename, err)
			}
			lockCtx = nextCtx
			locked[codename] = true
			acquired = append(acquired, l)
		}
	}

	return lockCtx, releaseAll, nil
}
