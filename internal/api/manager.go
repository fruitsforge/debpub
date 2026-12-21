package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/storage"

	"github.com/dsnet/compress/bzip2"
	"github.com/ulikunitz/xz"
)

// RepositoryManager coordinates fetching and caching Debian repository indices.
type RepositoryManager struct {
	mu              sync.RWMutex
	syncMu          sync.Mutex // serializes SyncIndexes without blocking m.mu readers
	cfg             *config.Config
	storage         storage.StorageBackend
	lastSync        time.Time
	indexes         map[string]*debian.Index // key: codename + "/" + component + "/" + arch
	knownCodenames  []string
	knownComponents []string
	knownArchs      []string
	releaseMeta     map[string]*debian.ReleaseManifest // key: codename
}

// NewRepositoryManager creates a new RepositoryManager.
func NewRepositoryManager(cfg *config.Config, backend storage.StorageBackend) *RepositoryManager {
	return &RepositoryManager{
		cfg:         cfg,
		storage:     backend,
		indexes:     make(map[string]*debian.Index),
		releaseMeta: make(map[string]*debian.ReleaseManifest),
	}
}

type syncState struct {
	indexes         map[string]*debian.Index
	releaseMeta     map[string]*debian.ReleaseManifest
	knownCodenames  []string
	knownComponents []string
	knownArchs      []string
}

func (s *syncState) addCodename(c string) {
	if c != "" && !slices.Contains(s.knownCodenames, c) {
		s.knownCodenames = append(s.knownCodenames, c)
	}
}

func (s *syncState) addComponent(c string) {
	if c != "" && !slices.Contains(s.knownComponents, c) {
		s.knownComponents = append(s.knownComponents, c)
	}
}

func (s *syncState) addArch(a string) {
	if a != "" && !slices.Contains(s.knownArchs, a) {
		s.knownArchs = append(s.knownArchs, a)
	}
}

// packagesVariantRank orders Packages variants by preference (lowest = best).
// When preferCompressed is true (e.g. over HTTP/HTTPS), compressed variants are preferred
// to minimize network transfer.
func packagesVariantRank(base string, preferCompressed bool) int {
	if preferCompressed {
		switch base {
		case "Packages.gz":
			return 0
		case "Packages.xz":
			return 1
		case "Packages.bz2":
			return 2
		case "Packages":
			return 3
		default:
			return 99
		}
	}
	switch base {
	case "Packages":
		return 0
	case "Packages.gz":
		return 1
	case "Packages.xz":
		return 2
	case "Packages.bz2":
		return 3
	default:
		return 99
	}
}

// selectBestPackagesByDir chooses the highest-priority Packages variant per directory
// from candidate paths under codenamePrefix.
func selectBestPackagesByDir(candidates []string, codenamePrefix string, allowedDirs map[string]bool, preferCompressed bool) map[string]string {
	bestByDir := make(map[string]string)
	for _, item := range candidates {
		cleanItem := strings.TrimPrefix(item, "/")
		if !strings.HasPrefix(cleanItem, codenamePrefix) {
			continue
		}
		dir := path.Dir(cleanItem)
		if allowedDirs != nil && !allowedDirs[dir] {
			continue
		}
		rank := packagesVariantRank(path.Base(cleanItem), preferCompressed)
		if rank == 99 {
			continue
		}
		if existing, ok := bestByDir[dir]; !ok || rank < packagesVariantRank(path.Base(existing), preferCompressed) {
			bestByDir[dir] = cleanItem
		}
	}
	return bestByDir
}

// SyncIndexes fetches indices for specified or configured codename and component.
// All remote storage I/O runs without holding m.mu so concurrent HTTP reads remain lock-free.
func (m *RepositoryManager) SyncIndexes(ctx context.Context, codename, component string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateRepoSegment(codename); err != nil {
		return err
	}
	if err := validateRepoSegment(component); err != nil {
		return err
	}

	m.syncMu.Lock()
	defer m.syncMu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}

	if codename == "" {
		codename = m.cfg.Codename
	}
	if component == "" {
		component = m.cfg.Component
	}

	fullSync := codename == ""

	// If codename is still empty, attempt to auto-discover codenames in dists/
	var targetCodenames []string
	if codename != "" {
		targetCodenames = []string{codename}
	} else {
		entries, err := m.storage.List(ctx, "dists")
		if err != nil && !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, storage.ErrUnsupported) {
			return fmt.Errorf("sync: failed listing dists/: %w", err)
		}
		if len(entries) == 0 && !errors.Is(err, storage.ErrUnsupported) {
			entries, err = m.storage.List(ctx, "dists/")
			if err != nil && !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, storage.ErrUnsupported) {
				return fmt.Errorf("sync: failed listing dists/: %w", err)
			}
		}
		if len(entries) > 0 {
			discovered := make(map[string]bool)
			for _, item := range entries {
				cleanItem := strings.TrimPrefix(strings.TrimPrefix(item, "/"), "dists/")
				if cleanItem == item {
					cleanItem = strings.TrimPrefix(item, "dists")
					cleanItem = strings.TrimPrefix(cleanItem, "/")
				}
				parts := strings.Split(cleanItem, "/")
				if len(parts) >= 2 && parts[0] != "" && !strings.HasPrefix(parts[0], ".") && !strings.Contains(parts[0], ".") {
					discovered[parts[0]] = true
				}
			}
			for c := range discovered {
				targetCodenames = append(targetCodenames, c)
			}
			slices.Sort(targetCodenames)
		}
		if len(targetCodenames) == 0 {
			common := []string{"stable", "dev", "test", "prod", "bookworm", "bullseye", "trixie", "jammy", "noble"}
			for _, c := range common {
				exists, errEx := m.storage.Exists(ctx, path.Join("dists", c, "Release"))
				if errEx != nil {
					return fmt.Errorf("sync: failed probing dists/%s/Release: %w", c, errEx)
				}
				if exists {
					targetCodenames = append(targetCodenames, c)
				}
			}
		}
	}

	next := &syncState{
		indexes:     make(map[string]*debian.Index),
		releaseMeta: make(map[string]*debian.ReleaseManifest),
	}

	for _, curCodename := range targetCodenames {
		if err := ctx.Err(); err != nil {
			return err
		}

		codenameFound := false

		// 1. Try reading dists/<curCodename>/InRelease or dists/<curCodename>/Release
		var relBytes []byte
		for _, relCandidate := range []string{
			path.Join("dists", curCodename, "InRelease"),
			path.Join("dists", curCodename, "Release"),
		} {
			rc, err := m.storage.Get(ctx, relCandidate)
			if err != nil {
				if errors.Is(err, storage.ErrNotFound) {
					continue
				}
				return fmt.Errorf("sync: failed reading %s: %w", relCandidate, err)
			}
			b, errRead := io.ReadAll(rc)
			_ = rc.Close()
			if errRead != nil {
				return fmt.Errorf("sync: failed reading body of %s: %w", relCandidate, errRead)
			}
			if len(b) > 0 {
				relBytes = b
				codenameFound = true
				break
			}
		}

		if len(relBytes) > 0 {
			manifest, errP := debian.ParseRelease(relBytes)
			if errP != nil {
				slog.WarnContext(ctx, "Failed parsing Release manifest", "codename", curCodename, "err", errP)
			} else {
				if manifest.Codename == "" {
					manifest.Codename = curCodename
				}
				next.releaseMeta[curCodename] = manifest
				slog.InfoContext(ctx, "Discovered Release manifest", "codename", curCodename, "archs", manifest.Architectures, "comps", manifest.Components, "date", manifest.Date)

				for _, comp := range manifest.Components {
					next.addComponent(comp)
				}
				for _, arch := range manifest.Architectures {
					next.addArch(arch)
				}
			}
		}

		// Determine architectures and components to search for
		archs := m.cfg.Architectures
		if len(archs) == 0 {
			if manifest, ok := next.releaseMeta[curCodename]; ok && len(manifest.Architectures) > 0 {
				archs = manifest.Architectures
			}
		}
		if len(archs) == 0 {
			archs = []string{"all", "arm64", "amd64", "armhf", "i386"}
		}

		var comps []string
		if component != "" {
			comps = append(comps, component)
		}
		if manifest, ok := next.releaseMeta[curCodename]; ok && len(manifest.Components) > 0 {
			for _, comp := range manifest.Components {
				if !slices.Contains(comps, comp) {
					comps = append(comps, comp)
				}
			}
		}
		if len(comps) == 0 {
			comps = []string{config.DefaultComponent}
		}

		// 2. Discover and ingest Packages indexes, deduplicating variants per directory.
		loadedDirs := make(map[string]bool)
		preferCompressed := m.cfg.IsReadOnlyStorage()

		probeDirs := []string{path.Join("dists", curCodename)}
		for _, comp := range comps {
			for _, arch := range archs {
				probeDirs = append(probeDirs, path.Join("dists", curCodename, comp, "binary-"+arch))
			}
		}

		codenamePrefix := path.Join("dists", curCodename) + "/"
		listed, err := m.storage.List(ctx, codenamePrefix)
		if err != nil && !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, storage.ErrUnsupported) {
			return fmt.Errorf("sync: failed listing dists/%s: %w", curCodename, err)
		}

		var bestByDir map[string]string
		if len(listed) > 0 {
			bestByDir = selectBestPackagesByDir(listed, codenamePrefix, nil, preferCompressed)
		} else if manifest, ok := next.releaseMeta[curCodename]; ok && len(manifest.Indices) > 0 {
			// When storage does not support List (e.g. HTTP), use the Release manifest's
			// index table to fetch only the exact Packages variants that exist.
			allowedDirs := make(map[string]bool, len(probeDirs))
			for _, d := range probeDirs {
				allowedDirs[d] = true
			}
			candidates := make([]string, 0, len(manifest.Indices))
			for _, idxEntry := range manifest.Indices {
				candidates = append(candidates, path.Join("dists", curCodename, idxEntry.Path))
			}
			bestByDir = selectBestPackagesByDir(candidates, codenamePrefix, allowedDirs, preferCompressed)
		}

		if len(bestByDir) > 0 {
			dirs := make([]string, 0, len(bestByDir))
			for dir := range bestByDir {
				dirs = append(dirs, dir)
			}
			slices.Sort(dirs)

			for _, dir := range dirs {
				item := bestByDir[dir]
				rawIndex, err := m.fetchIndexFile(ctx, item)
				if err != nil {
					if errors.Is(err, storage.ErrNotFound) {
						continue
					}
					return fmt.Errorf("sync: failed fetching %s: %w", item, err)
				}
				parsed, err := debian.ParseIndex(rawIndex)
				if err != nil {
					slog.WarnContext(ctx, "Failed to parse index", "path", item, "err", err)
					continue
				}
				loadedDirs[dir] = true
				codenameFound = true
				m.ingestIndexInto(next, curCodename, item, parsed, component)
			}
		}

		// Second, probe standard flat and hierarchical directories not already loaded via List or Release.
		variants := []string{"", ".gz", ".xz", ".bz2"}
		if preferCompressed {
			variants = []string{".gz", ".xz", ".bz2", ""}
		}

		for _, dir := range probeDirs {
			if loadedDirs[dir] {
				continue
			}
			for _, ext := range variants {
				p := path.Join(dir, "Packages"+ext)
				rawIndex, err := m.fetchIndexFile(ctx, p)
				if err != nil {
					if errors.Is(err, storage.ErrNotFound) {
						continue
					}
					return fmt.Errorf("sync: failed fetching %s: %w", p, err)
				}
				parsed, err := debian.ParseIndex(rawIndex)
				if err != nil {
					slog.WarnContext(ctx, "Failed to parse index", "path", p, "err", err)
					break
				}
				loadedDirs[dir] = true
				codenameFound = true
				m.ingestIndexInto(next, curCodename, p, parsed, component)
				break
			}
		}

		if codenameFound {
			next.addCodename(curCodename)
		}
	}

	// Atomically commit synced snapshot under exclusive lock (evicting stale entries for synced codenames).
	m.mu.Lock()
	defer m.mu.Unlock()

	if fullSync {
		m.indexes = next.indexes
		m.releaseMeta = next.releaseMeta
		m.knownCodenames = next.knownCodenames
		m.knownComponents = next.knownComponents
		m.knownArchs = next.knownArchs
	} else {
		// Evict all previous index/release entries for the synced codename(s) before inserting fresh state.
		for _, c := range targetCodenames {
			prefix := c + "/"
			for k := range m.indexes {
				if strings.HasPrefix(k, prefix) {
					delete(m.indexes, k)
				}
			}
			delete(m.releaseMeta, c)
		}
		maps.Copy(m.indexes, next.indexes)
		maps.Copy(m.releaseMeta, next.releaseMeta)

		// Rebuild known* slices from authoritative committed state so deleted codenames,
		// components, or architectures are evicted cleanly on partial syncs.
		codenameSet := make(map[string]bool)
		compSet := make(map[string]bool)
		archSet := make(map[string]bool)
		for c, rel := range m.releaseMeta {
			if c != "" {
				codenameSet[c] = true
			}
			for _, comp := range rel.Components {
				if comp != "" {
					compSet[comp] = true
				}
			}
			for _, arch := range rel.Architectures {
				if arch != "" {
					archSet[arch] = true
				}
			}
		}
		for k := range m.indexes {
			parts := strings.Split(k, "/")
			if len(parts) == 3 {
				if parts[0] != "" {
					codenameSet[parts[0]] = true
				}
				if parts[1] != "" {
					compSet[parts[1]] = true
				}
				if parts[2] != "" {
					archSet[parts[2]] = true
				}
			}
		}
		m.knownCodenames = make([]string, 0, len(codenameSet))
		for c := range codenameSet {
			m.knownCodenames = append(m.knownCodenames, c)
		}
		m.knownComponents = make([]string, 0, len(compSet))
		for c := range compSet {
			m.knownComponents = append(m.knownComponents, c)
		}
		m.knownArchs = make([]string, 0, len(archSet))
		for a := range archSet {
			m.knownArchs = append(m.knownArchs, a)
		}
	}
	slices.Sort(m.knownCodenames)
	slices.Sort(m.knownComponents)
	slices.Sort(m.knownArchs)

	m.lastSync = time.Now()
	return nil
}

// ingestIndexInto partitions and stores packages from an index into target state by architecture and component.
func (m *RepositoryManager) ingestIndexInto(state *syncState, curCodename, targetPath string, parsed *debian.Index, defaultComp string) {
	if defaultComp == "" {
		defaultComp = m.cfg.Component
	}
	if defaultComp == "" {
		defaultComp = "main"
	}

	for _, stanza := range parsed.Packages {
		arch := stanza.Architecture
		if arch == "" {
			for part := range strings.SplitSeq(targetPath, "/") {
				if a, ok := strings.CutPrefix(part, "binary-"); ok {
					arch = a
					break
				}
			}
		}
		if arch == "" {
			arch = "all"
		}

		comp := ""
		relToCodename := strings.TrimPrefix(targetPath, path.Join("dists", curCodename)+"/")
		parts := strings.Split(relToCodename, "/")
		if len(parts) >= 2 && !strings.HasPrefix(parts[0], "binary-") && !strings.HasPrefix(parts[0], "Packages") {
			comp = parts[0]
		}

		if comp == "" {
			if poolRel, ok := strings.CutPrefix(stanza.Filename, "pool/"); ok {
				poolParts := strings.Split(poolRel, "/")
				if len(poolParts) > 1 && poolParts[0] != "" {
					comp = poolParts[0]
				}
			} else if strings.Contains(stanza.Section, "/") {
				comp = strings.Split(stanza.Section, "/")[0]
			}
		}

		if comp == "" {
			comp = defaultComp
		}

		state.addComponent(comp)
		state.addArch(arch)

		key := curCodename + "/" + comp + "/" + arch
		idx, exists := state.indexes[key]
		if !exists {
			idx = debian.NewIndex()
			state.indexes[key] = idx
		}
		idx.AddOrUpdate(stanza, true)
	}

	slog.Info("Ingested Packages index", "codename", curCodename, "path", targetPath, "packages", len(parsed.Packages))
}

// fetchIndexFile retrieves and decompresses an index file from storage.
func (m *RepositoryManager) fetchIndexFile(ctx context.Context, targetPath string) ([]byte, error) {
	rc, err := m.storage.Get(ctx, targetPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, err
	}

	ext := path.Ext(targetPath)
	return decompressData(ext, data)
}

func decompressData(ext string, data []byte) ([]byte, error) {
	switch ext {
	case "":
		return data, nil
	case ".gz":
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		out, err := io.ReadAll(gr)
		_ = gr.Close()
		return out, err
	case ".bz2":
		br, err := bzip2.NewReader(bytes.NewReader(data), nil)
		if err != nil {
			return nil, err
		}
		out, err := io.ReadAll(br)
		_ = br.Close()
		return out, err
	case ".xz":
		xr, err := xz.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		return io.ReadAll(xr)
	default:
		return nil, fmt.Errorf("unsupported compression: %s", ext)
	}
}

// GetRepoInfo returns current status and metadata of the repository.
func (m *RepositoryManager) GetRepoInfo(codename, component string) RepoInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if codename == "" {
		codename = m.cfg.Codename
	}
	if codename == "" && len(m.knownCodenames) > 0 {
		codename = m.knownCodenames[0]
	}
	if component == "" {
		component = m.cfg.Component
	}

	info := RepoInfo{
		Storage:        m.cfg.Storage,
		Bucket:         m.cfg.Bucket,
		Prefix:         m.cfg.Prefix,
		LocalDir:       m.cfg.LocalDir,
		RepoURL:        m.cfg.RepoURL,
		Codename:       codename,
		Component:      component,
		Architectures:  slices.Clone(m.knownArchs),
		AllCodenames:   slices.Clone(m.knownCodenames),
		AllComponents:  slices.Clone(m.knownComponents),
		LastSyncedTime: m.lastSync,
	}

	if rel, ok := m.releaseMeta[codename]; ok {
		info.ReleaseDate = rel.Date
		info.Origin = rel.Origin
		info.Label = rel.Label
		info.Description = rel.Description
	}

	allStanzas := m.collectStanzas(codename, component, "")
	pkgsMap := make(map[string]bool)
	for _, s := range allStanzas {
		pkgsMap[s.Package] = true
	}
	info.TotalPackages = len(pkgsMap)
	info.TotalVersions = len(allStanzas)

	return info
}

// ListPackages returns package cards matching the query parameters.
func (m *RepositoryManager) ListPackages(codename, component, arch, query string) []PackageCard {
	m.mu.RLock()
	defer m.mu.RUnlock()

	stanzas := m.collectStanzas(codename, component, arch)

	// Group stanzas by package name
	grouped := make(map[string][]*debian.PackageStanza)
	for _, s := range stanzas {
		grouped[s.Package] = append(grouped[s.Package], s)
	}

	query = strings.ToLower(strings.TrimSpace(query))
	cards := make([]PackageCard, 0)

	for name, list := range grouped {
		if query != "" {
			matched := strings.Contains(strings.ToLower(name), query)
			if !matched {
				for _, s := range list {
					if strings.Contains(strings.ToLower(s.Description), query) {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
		}

		// Sort versions descending (latest first)
		slices.SortFunc(list, func(a, b *debian.PackageStanza) int {
			return debian.CompareVersions(b.Version, a.Version)
		})

		latest := list[0]
		var archs []string
		for _, s := range list {
			if !slices.Contains(archs, s.Architecture) {
				archs = append(archs, s.Architecture)
			}
		}

		cards = append(cards, PackageCard{
			Name:           name,
			LatestVersion:  latest.Version,
			Architectures:  archs,
			VersionCount:   len(list),
			Description:    latest.Description,
			Maintainer:     latest.Maintainer,
			LatestSize:     latest.Size,
			LatestFilename: latest.Filename,
			LatestSHA256:   latest.SHA256,
		})
	}

	// Sort cards alphabetically by package name
	slices.SortFunc(cards, func(a, b PackageCard) int {
		return strings.Compare(a.Name, b.Name)
	})

	return cards
}

// GetPackageDetail returns detailed information for all versions of a package.
func (m *RepositoryManager) GetPackageDetail(codename, component, name string) (*PackageDetailResponse, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	stanzas := m.collectStanzas(codename, component, "")
	var versions []PackageVersionDetail

	for _, s := range stanzas {
		if s.Package != name {
			continue
		}
		versions = append(versions, PackageVersionDetail{
			Package:       s.Package,
			Version:       s.Version,
			Architecture:  s.Architecture,
			Maintainer:    s.Maintainer,
			InstalledSize: s.InstalledSize,
			Section:       s.Section,
			Priority:      s.Priority,
			Depends:       s.Depends,
			PreDepends:    s.PreDepends,
			Recommends:    s.Recommends,
			Suggests:      s.Suggests,
			Conflicts:     s.Conflicts,
			Breaks:        s.Breaks,
			Replaces:      s.Replaces,
			Provides:      s.Provides,
			Description:   s.Description,
			Homepage:      s.Homepage,
			Filename:      s.Filename,
			Size:          s.Size,
			SHA256:        s.SHA256,
			SHA512:        s.SHA512,
			SHA1:          s.SHA1,
			MD5sum:        s.MD5sum,
			CustomFields:  maps.Clone(s.CustomFields),
		})
	}

	if len(versions) == 0 {
		return nil, false
	}

	// Sort versions descending
	slices.SortFunc(versions, func(a, b PackageVersionDetail) int {
		return debian.CompareVersions(b.Version, a.Version)
	})

	return &PackageDetailResponse{
		Name:     name,
		Versions: versions,
	}, true
}

func (m *RepositoryManager) collectStanzas(codename, component, arch string) []*debian.PackageStanza {
	if codename == "" {
		codename = m.cfg.Codename
	}
	if codename == "" && len(m.knownCodenames) > 0 {
		codename = m.knownCodenames[0]
	}
	if component == "" {
		component = m.cfg.Component
	}

	var results []*debian.PackageStanza
	seenKey := make(map[string]bool)

	for key, idx := range m.indexes {
		parts := strings.SplitN(key, "/", 3)
		if len(parts) != 3 {
			continue
		}
		kCodename, kComp, kArch := parts[0], parts[1], parts[2]
		if (codename != "" && kCodename != codename) ||
			(component != "" && kComp != component) ||
			(arch != "" && kArch != arch) {
			continue
		}

		for _, s := range idx.Packages {
			ident := s.Package + "_" + s.Version + "_" + s.Architecture
			if !seenKey[ident] {
				seenKey[ident] = true
				results = append(results, s)
			}
		}
	}

	return results
}

type urlResolver interface {
	ResolveURL(relPath string) (string, error)
}

// ResolvePackageDownload validates that filename belongs to a known package stanza
// in the loaded index. If the storage backend exposes remote URLs (HTTPBackend),
// redirectURL is populated so callers can issue a 302 redirect instead of proxying.
func (m *RepositoryManager) ResolvePackageDownload(codename, component, filename string) (redirectURL string, ok bool) {
	if filename == "" {
		return "", false
	}

	m.mu.RLock()
	stanzas := m.collectStanzas(codename, component, "")
	found := false
	for _, s := range stanzas {
		if s.Filename == filename {
			found = true
			break
		}
	}
	m.mu.RUnlock()

	if !found {
		return "", false
	}

	if resolver, isHTTP := m.storage.(urlResolver); isHTTP {
		u, err := resolver.ResolveURL(filename)
		if err != nil {
			return "", false
		}
		return u, true
	}

	return "", true
}

// OpenPackage opens a validated package path from the underlying storage backend.
func (m *RepositoryManager) OpenPackage(ctx context.Context, filename string) (io.ReadCloser, error) {
	return m.storage.Get(ctx, filename)
}
