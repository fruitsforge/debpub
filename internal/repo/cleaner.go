package repo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"debpub/internal/config"
	"debpub/internal/lock"
	"debpub/internal/logging"
	"debpub/internal/storage"
)

const poolLockPath = "pool/.lock"

// CleanOptions controls pool garbage collection execution mode.
type CleanOptions struct {
	DryRun bool
}

// OrphanFile describes an unreferenced Debian binary file found in pool/.
type OrphanFile struct {
	Path string
	Size int64
}

// CleanResult summarizes orphan detection and pool garbage collection results.
type CleanResult struct {
	Orphans          []OrphanFile
	DeletedFiles     []OrphanFile
	TotalBytes       int64
	ReclaimedBytes   int64
	ReferencedCount  int
	PoolFilesScanned int
	DryRun           bool
}

// Cleaner identifies and removes orphaned Debian binary files from pool/
// that are not referenced by any Packages index across all distributions.
type Cleaner struct {
	cfg     *config.Config
	storage storage.StorageBackend
}

// NewCleaner initializes a new Cleaner engine.
func NewCleaner(cfg *config.Config, backend storage.StorageBackend) *Cleaner {
	return &Cleaner{
		cfg:     cfg,
		storage: backend,
	}
}

// PlanClean performs a read-only scan of dists/ and pool/ to identify orphaned
// package files and total reclaimable bytes without acquiring locks or deleting files.
func (c *Cleaner) PlanClean(ctx context.Context) (*CleanResult, error) {
	slog.DebugContext(ctx, "Planning pool garbage collection")
	res, err := c.scanOrphans(ctx)
	if err != nil {
		return nil, fmt.Errorf("clean: %w", err)
	}
	res.DryRun = true
	return res, nil
}

// Clean scans pool/ for unreferenced Debian package files and deletes them unless opts.DryRun is set.
// When deleting with locking enabled, it acquires distributed locks across pool/ and all discovered
// distributions before re-scanning and deleting to prevent racing with concurrent publishers.
func (c *Cleaner) Clean(ctx context.Context, opts CleanOptions) (*CleanResult, error) {
	slog.InfoContext(ctx, "Starting pool garbage collection",
		"dryRun", opts.DryRun,
		"lockEnabled", c.cfg.LockEnabled,
	)

	if opts.DryRun {
		res, err := c.scanOrphans(ctx)
		if err != nil {
			return nil, fmt.Errorf("clean: %w", err)
		}
		res.DryRun = true
		slog.InfoContext(ctx, "Pool garbage collection dry-run completed",
			"orphans", len(res.Orphans),
			"reclaimableBytes", res.TotalBytes,
			"referencedFiles", res.ReferencedCount,
			"poolFilesScanned", res.PoolFilesScanned,
		)
		return res, nil
	}

	if c.cfg.LockEnabled {
		releaseLocks, err := c.acquireCleanLocks(ctx)
		if err != nil {
			return nil, fmt.Errorf("clean: %w", err)
		}
		defer releaseLocks()
	}

	res, err := c.scanOrphans(ctx)
	if err != nil {
		return nil, fmt.Errorf("clean: %w", err)
	}

	deleted := make([]OrphanFile, 0, len(res.Orphans))
	var reclaimed int64

	for _, orphan := range res.Orphans {
		slog.InfoContext(ctx, "Deleting orphaned pool file", "path", orphan.Path, "size", orphan.Size)
		if err := c.storage.Delete(ctx, orphan.Path); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				slog.DebugContext(ctx, "Orphaned pool file already absent during delete", "path", orphan.Path)
				continue
			}
			return nil, fmt.Errorf("clean: failed deleting orphaned pool file %s: %w", orphan.Path, err)
		}
		deleted = append(deleted, orphan)
		reclaimed += orphan.Size
	}

	res.DeletedFiles = deleted
	res.ReclaimedBytes = reclaimed

	slog.InfoContext(ctx, "Pool garbage collection completed",
		"orphans", len(res.Orphans),
		"deleted", len(res.DeletedFiles),
		"reclaimedBytes", res.ReclaimedBytes,
		"referencedFiles", res.ReferencedCount,
		"poolFilesScanned", res.PoolFilesScanned,
	)
	return res, nil
}

func (c *Cleaner) scanOrphans(ctx context.Context) (*CleanResult, error) {
	referenced, err := collectReferencedPoolFiles(ctx, c.storage)
	if err != nil {
		return nil, err
	}

	poolFiles, err := listAllPoolPackageFiles(ctx, c.storage)
	if err != nil {
		return nil, err
	}

	var orphans []OrphanFile
	var totalBytes int64

	for _, poolPath := range poolFiles {
		isRef := referenced[poolPath]
		logging.Trace(ctx, "Inspecting pool file for references", "path", poolPath, "referenced", isRef)
		if isRef {
			continue
		}

		sz, err := c.storage.Size(ctx, poolPath)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				slog.DebugContext(ctx, "Orphaned pool file disappeared during scan", "path", poolPath)
				continue
			}
			return nil, fmt.Errorf("failed reading size of orphaned pool file %s: %w", poolPath, err)
		}

		logging.Trace(ctx, "Identified orphaned pool file", "path", poolPath, "size", sz)
		orphans = append(orphans, OrphanFile{Path: poolPath, Size: sz})
		totalBytes += sz
	}

	slog.DebugContext(ctx, "Completed orphan pool scan",
		"poolFiles", len(poolFiles),
		"referencedFiles", len(referenced),
		"orphans", len(orphans),
		"totalBytes", totalBytes,
	)

	return &CleanResult{
		Orphans:          orphans,
		TotalBytes:       totalBytes,
		ReferencedCount:  len(referenced),
		PoolFilesScanned: len(poolFiles),
	}, nil
}

// acquireCleanLocks acquires distributed locks in a deterministic deadlock-free order:
// first pool/.lock, then dists/<codename>/.lock for every discovered active codename sorted alphabetically.
func (c *Cleaner) acquireCleanLocks(ctx context.Context) (func(), error) {
	codenames, err := discoverDistCodenames(ctx, c.storage)
	if err != nil {
		return nil, fmt.Errorf("failed discovering codenames for locking: %w", err)
	}

	slog.DebugContext(ctx, "Acquiring clean locks", "codenames", codenames, "lockCount", len(codenames)+1)

	acquired := make([]*lock.Locker, 0, len(codenames)+1)
	releaseAll := func() {
		for _, l := range slices.Backward(acquired) {
			_ = l.Release(context.Background())
		}
	}

	poolLocker := lock.NewLocker(lock.LockerOptions{
		Backend:  c.storage,
		LockPath: poolLockPath,
		Timeout:  c.cfg.LockTimeout,
		TTL:      c.cfg.LockTTL,
		Reason:   "debpub clean",
		Metadata: c.cfg.ExtraMetadata,
	})
	if err := poolLocker.Acquire(ctx); err != nil {
		return nil, fmt.Errorf("failed acquiring pool lock: %w", err)
	}
	acquired = append(acquired, poolLocker)

	for _, codename := range codenames {
		locker := lock.NewLocker(lock.LockerOptions{
			Backend:  c.storage,
			Codename: codename,
			Timeout:  c.cfg.LockTimeout,
			TTL:      c.cfg.LockTTL,
			Reason:   "debpub clean",
			Metadata: c.cfg.ExtraMetadata,
		})
		if err := locker.Acquire(ctx); err != nil {
			releaseAll()
			return nil, fmt.Errorf("failed acquiring lock for %s: %w", codename, err)
		}
		acquired = append(acquired, locker)
	}

	return releaseAll, nil
}
