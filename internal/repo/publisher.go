// Package repo implements Debian repository workflows and storage-backed metadata operations.
//
// File organization convention: split files by domain concept and workflow rather than
// grouping unrelated functions into generic helper/shared files:
//   - Command workflows: publisher.go (publish), copy.go (copy/promote), etc.
//   - Shared domain operations: index.go (Packages* index I/O), release.go (Release manifest & GPG signing).
package repo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"

	"debpub/internal/config"
	"debpub/internal/debian"
	"debpub/internal/lock"
	"debpub/internal/storage"
)

// Publisher coordinates the Debian repository publishing lifecycle.
type Publisher struct {
	cfg     *config.Config
	storage storage.StorageBackend
	signer  debian.Signer
	locker  *lock.Locker
}

// NewPublisher initializes a new Publisher engine.
func NewPublisher(cfg *config.Config, backend storage.StorageBackend, signer debian.Signer) *Publisher {
	var locker *lock.Locker
	if cfg.LockEnabled {
		locker = lock.NewLocker(lock.LockerOptions{
			Backend:  backend,
			Codename: cfg.Codename,
			Timeout:  cfg.LockTimeout,
			TTL:      cfg.LockTTL,
			Reason:   "debpub publishing",
			Metadata: cfg.ExtraMetadata,
		})
	}

	return &Publisher{
		cfg:     cfg,
		storage: backend,
		signer:  signer,
		locker:  locker,
	}
}

// PublishDebFiles publishes one or more .deb package files into the repository using the 4-phase staged protocol.
func (p *Publisher) PublishDebFiles(ctx context.Context, debFilePaths []string) error {
	if len(debFilePaths) == 0 {
		return errors.New("no deb files provided to publish")
	}
	slog.DebugContext(ctx, "Starting Debian package publishing workflow",
		"candidateCount", len(debFilePaths),
		"codename", p.cfg.Codename,
		"component", p.cfg.Component,
	)

	// 1. Inspect all candidate packages locally before acquiring lock
	candidates := make([]*debian.DebPackage, 0, len(debFilePaths))
	for _, fp := range debFilePaths {
		pkg, err := inspectDebFile(fp)
		if err != nil {
			return fmt.Errorf("candidate inspection failed: %w", err)
		}
		candidates = append(candidates, pkg)
		slog.Info("Inspected candidate Debian package", "package", pkg.Control.Package, "version", pkg.Control.Version, "arch", pkg.Control.Architecture)
	}

	// 1b. Sort candidates ascending by Debian Version (deb-version(7)) so that if the same package
	// appears multiple times in this batch, older versions are merged first and newer versions take precedence.
	type candidateItem struct {
		pkg  *debian.DebPackage
		path string
	}
	items := make([]candidateItem, len(candidates))
	for i := range candidates {
		items[i] = candidateItem{pkg: candidates[i], path: debFilePaths[i]}
	}
	slices.SortFunc(items, func(a, b candidateItem) int {
		if a.pkg.Control.Package != b.pkg.Control.Package {
			return strings.Compare(a.pkg.Control.Package, b.pkg.Control.Package)
		}
		if a.pkg.Control.Architecture != b.pkg.Control.Architecture {
			return strings.Compare(a.pkg.Control.Architecture, b.pkg.Control.Architecture)
		}
		return debian.CompareVersions(a.pkg.Control.Version, b.pkg.Control.Version)
	})
	for i := range items {
		candidates[i] = items[i].pkg
		debFilePaths[i] = items[i].path
	}

	// 2. Acquire distributed lock
	if p.locker != nil {
		if err := p.locker.Acquire(ctx); err != nil {
			return fmt.Errorf("failed acquiring repository lock: %w", err)
		}
		defer func() {
			_ = p.locker.Release(context.Background())
		}()
	}

	// 3. Phase 1: Payload Upload (Pool binary files)
	stanzas := make([]*debian.PackageStanza, 0, len(candidates))
	for i, pkg := range candidates {
		poolPath := computePoolPath(p.cfg.Component, pkg)
		debPath := debFilePaths[i]

		f, err := os.Open(debPath)
		if err != nil {
			return fmt.Errorf("phase 1: failed opening deb file %s: %w", debPath, err)
		}
		fi, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return fmt.Errorf("phase 1: failed stat deb file %s: %w", debPath, err)
		}

		slog.Info("Phase 1: Uploading package binary to pool", "path", poolPath, "size", fi.Size())
		err = p.storage.Put(ctx, poolPath, f, fi.Size(), "application/vnd.debian.binary-package")
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("phase 1 payload upload failed for %s: %w", poolPath, err)
		}
		stanzas = append(stanzas, packageToStanza(pkg, poolPath))
	}

	// 4. Phase 2 & 3: Index Updates, Compression, and Atomic Release Manifest Activation
	if err := updateIndicesAndRelease(ctx, p.cfg, p.storage, p.signer, stanzas); err != nil {
		return err
	}

	slog.Info("Repository publishing completed successfully!", "codename", p.cfg.Codename, "packages", len(candidates))
	return nil
}
