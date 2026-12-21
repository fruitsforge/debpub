# `debpub` Architecture & Data Model Specification

## 1. Executive Summary & Vision

`debpub` is a modern, stateless Debian repository management and publishing tool written in pure Go (**Go 1.27+**). It provides:

1. **Stateless Repository Architecture**: The remote `Packages` index in object storage (AWS S3 / S3-compatible, SFTP, or local filesystem) is the sole source of truth — no LevelDB, SQLite, or database tarballs.
2. **Distributed Locking**: Safe concurrent publishing and package promotion across ephemeral CI/CD runners using atomic creation (`If-None-Match: "*"` on S3, atomic exclusive/rename semantics on SFTP and local filesystem) with TTL expiration and stale lock recovery.
3. **Full Debian Policy Compliance**: RFC 822 / deb822 control formatting, `deb-version(7)` comparison, canonical `pool/` and `dists/` hierarchy, multi-format index compression (`Packages`, `.gz`, `.bz2`, `.xz`), and dual GPG signing (`Release.gpg` + `InRelease`).
4. **Embedded Repository Browser (`debpub serve`)**: Built-in HTTP/HTTPS server with REST API and web UI for inspecting repository metadata, packages, and versions.
5. **Zero-Dependency Static Binary**: Compiled with `CGO_ENABLED=0` with zero runtime dependencies on `dpkg-deb`, `apt-ftparchive`, or external runtimes (only system `gpg` when GPG signing is enabled).

---

## 2. Package & Directory Architecture

The codebase follows a clean layered layout (`cmd/debpub` CLI → `internal/repo` & `internal/api` use cases → `internal/debian` domain → `internal/storage`, `internal/lock`, `internal/compress` infrastructure):

```text
debpub/
├── main.go                       # Binary entry point
├── cmd/debpub/                   # Cobra CLI layer
│   ├── root.go                   # Root command, persistent global flags, debpub.json precedence
│   ├── runtime.go                # Shared CLI runtime builders (config normalization, storage, signer)
│   ├── publish.go                # `debpub publish` subcommand
│   ├── copy.go                   # `debpub copy` subcommand (promote packages without pool re-upload)
│   ├── reindex.go                # `debpub reindex` subcommand (regenerate indices & Release from pool/)
│   └── server.go                 # `debpub serve` subcommand (HTTP/HTTPS API & web UI)
├── internal/
│   ├── api/                      # Repository browser HTTP server & index cache
│   │   ├── manager.go            # RepositoryManager (discovery, index sync, search/detail queries)
│   │   ├── handlers.go           # REST API handlers
│   │   ├── models.go             # API response models
│   │   └── ui.go / ui/           # Embedded web UI assets
│   ├── compress/                 # Multi-format index compression & hashing
│   │   └── compress.go           # Plain, gzip, bzip2, xz + MD5/SHA1/SHA256/SHA512
│   ├── config/                   # Configuration domain models, defaults, and JSON loader
│   │   ├── config.go             # Config, ConfigFileSchema, LoadConfigFile
│   │   └── defaults.go           # Default constants & flexible duration parsing
│   ├── debian/                   # Core Debian Domain Models & Specification Logic
│   │   ├── model.go              # Paragraph, PackageControl, PackageStanza, IndexChecksum, ReleaseManifest
│   │   ├── parser.go             # Deb822 paragraph parser & ParagraphToStanza conversion
│   │   ├── control.go            # Streaming .deb (ar + control.tar.*) reader & hash computation
│   │   ├── collector.go          # File, glob, and recursive directory collector (.deb, .udeb, .ddeb)
│   │   ├── index.go              # In-memory Packages Index (ParseIndex, AddOrUpdate, Find, Remove, Sort, Serialize)
│   │   ├── version.go            # Debian Policy deb-version(7) comparison
│   │   ├── release.go            # Release manifest generator (MD5Sum, SHA1, SHA256, SHA512 tables)
│   │   └── sign.go               # Signer interface & GPGSigner (detached Release.gpg + clearsigned InRelease)
│   ├── lock/                     # Distributed locking engine
│   │   ├── model.go              # LockInfo JSON schema (with deb-s3 alias compatibility)
│   │   └── locker.go             # Locker (Acquire, Release, stale lock detection & recovery)
│   ├── repo/                     # Repository Workflows & Storage-Backed Metadata Operations
│   │   ├── publisher.go          # Publisher workflow (4-phase staged publishing)
│   │   ├── copy.go               # Copier workflow (copy/promote stanzas across codenames/components)
│   │   ├── reindexer.go          # Reindexer workflow (rebuild Packages* & Release from pool/)
│   │   ├── pool.go               # Shared pool path computation, pool discovery, and .deb inspection
│   │   ├── index.go              # Shared Packages* index I/O (discover, read, compress/upload, scan/checksum)
│   │   └── release.go            # Shared Release manifest assembly, activation & GPG signing
│   ├── storage/                  # Storage Abstraction (Ports & Adapters)
│   │   ├── storage.go            # StorageBackend interface
│   │   ├── s3.go                 # AWS S3 & S3-compatible backend (aws-sdk-go-v2)
│   │   ├── sftp.go               # SFTP backend (pkg/sftp + x/crypto/ssh)
│   │   ├── http.go               # Read-only HTTP/HTTPS backend with FileBackend-backed disk cache
│   │   └── file.go               # Local filesystem backend (atomic temp-file rename)
│   ├── testutil/                 # Shared test utilities (synthetic .deb generation)
│   └── version/                  # Build metadata & semantic versioning
└── test/integration/             # Docker-based end-to-end tests against MinIO S3 & SFTP
```

### File Organization Convention
Within `internal/repo` and `cmd/debpub`, files are split by **workflow** and **domain concept** rather than generic `helpers.go` / `shared.go` grab-bags:
- **Workflow files** hold command-specific orchestration (`publisher.go`, `copy.go`, and future `remove.go`, `prune.go`, etc.).
- **Domain-concept files** hold reusable storage-backed operations (`internal/repo/index.go` for `Packages*` indices, `internal/repo/release.go` for `Release` / `Release.gpg` / `InRelease` manifests, `cmd/debpub/runtime.go` for CLI runtime initialization).

---

## 3. Core Debian Data Models (`internal/debian`)

### 3.1 Deb822 Paragraph (`model.go`, `parser.go`)
`Paragraph` stores RFC 822 / deb822 key-value pairs while preserving field ordering and case-insensitive lookups:

```go
type Paragraph struct {
	Order  []string
	Fields map[string]string
}
```

Formatting conforms to Debian Policy 5.1: Unix LF (`\n`), single-space continuation lines, ` .` for empty lines inside multiline fields (such as `Description`), and blank-line paragraph separation. Unknown/vendor fields (e.g., `X-*`, `Built-Using`) are preserved in `PackageControl.CustomFields`.

### 3.2 Package Stanza & Index (`model.go`, `index.go`)
`PackageStanza` embeds `PackageControl` and adds repository-managed fields (`Filename`, `Size`, `SHA256`, `SHA512`, `SHA1`, `MD5sum`).

`Index` manages an in-memory collection of `[]*PackageStanza` with:
- `ParseIndex(data []byte) (*Index, error)`
- `AddOrUpdate(stanza *PackageStanza, preserveVersions bool)`
- `Find(pkgName, version string) *PackageStanza` (exact match or highest `deb-version(7)` when `version == ""`)
- `Remove(pkgName, version string) bool`
- `Sort()` (alphabetical by `Package`, descending by `deb-version(7)`, ascending by `Architecture`)
- `Serialize() []byte`

### 3.3 Release Manifest & Signing (`model.go`, `release.go`, `sign.go`)
`ReleaseManifest` renders `dists/<codename>/Release` with deterministic sorted `Architectures`, `Components`, and `MD5Sum:`, `SHA1:`, `SHA256:`, and `SHA512:` checksum tables.

`Signer` abstracts cryptographic signing; `GPGSigner` invokes system `gpg` in non-interactive batch mode (`--batch --no-tty --pinentry-mode loopback --passphrase-fd 3`) to generate both:
- `dists/<codename>/Release.gpg` (detached ASCII-armored signature)
- `dists/<codename>/InRelease` (inline cleartext-signed manifest)

---

## 4. Storage & Distributed Locking (`internal/storage`, `internal/lock`)

### 4.1 `StorageBackend` Interface
All backends (`FileBackend`, `S3Backend`, `SFTPBackend`, and read-only `HTTPBackend`) implement a unified object storage interface:

```go
type StorageBackend interface {
	Get(ctx context.Context, path string) (io.ReadCloser, error)
	Put(ctx context.Context, path string, data io.Reader, size int64, contentType string) error
	PutBytes(ctx context.Context, path string, data []byte, contentType string) error
	Delete(ctx context.Context, path string) error
	Exists(ctx context.Context, path string) (bool, error)
	List(ctx context.Context, prefix string) ([]string, error)
	PutIfNotExist(ctx context.Context, path string, data []byte) error
}
```

### 4.2 Distributed Lock Protocol (`internal/lock`, `internal/repo/lock_protocol.go`)
Locks are stored as JSON (`LockInfo`) at `pool/.lock` and `dists/<codename>/.lock` and acquired in a strict global deadlock-free order (`pool/.lock` first, then `dists/<codename>/.lock` sorted lexicographically):

```json
{
  "holder": "runner-host-1234",
  "machine_id": "runner-host",
  "pid": 1234,
  "created_at": "2026-12-07T09:00:00Z",
  "expires_at": "2026-12-07T09:03:00Z",
  "reason": "debpub publishing",
  "metadata": {}
}
```

- **Atomic acquisition**: Uses `PutIfNotExist` (`If-None-Match: "*"` on S3, atomic temp-file `os.Link` on local filesystem, `O_CREATE|O_EXCL` on SFTP). On S3, HTTP `501 NotImplemented` fails closed unless `--s3-legacy-locking` is explicitly enabled.
- **Heartbeat & cancellation**: Active locks renew periodically via background heartbeats, rejecting renewal if `ExpiresAt` has already passed and cancelling the operation context (`ErrLockLost`) if ownership is lost. Each lock is released in reverse order with an independent bounded timeout.
- **Stale lock recovery**: When `ErrAlreadyExists` occurs, `Locker` reads `.lock` and checks `time.Now().After(ExpiresAt)`. Expired locks are broken after a jittered recheck and re-acquired; active locks are retried until `--lock-timeout`.
- **Backwards compatibility**: `LockInfo.UnmarshalJSON` also understands legacy `deb-s3` fields (`locked_by`, `timestamp`, `expiration`).

---

## 5. Repository Workflows (`internal/repo`)

### 5.1 Staged Publishing (`debpub publish` → `Publisher.PublishDebFiles`)
1. **Local Inspection & Sorting**: Stream-parse candidate `.deb`/`.udeb`/`.ddeb` archives in memory (`debian.ParseDebReader`), computing `Size`, `MD5`, `SHA1`, `SHA256`, and `SHA512`. Sort ascending by `deb-version(7)` so newer versions take precedence within a batch.
2. **Acquire Locks**: Acquire `pool/.lock` and `dists/<codename>/.lock` (when `--lock` is enabled).
3. **Phase 1 — Pool Payload Upload**: Upload binaries to `pool/<component>/<prefix>/<package>/<package>_<version>_<arch>.deb` (using `lib<x>` prefix for `lib*` packages).
4. **Phase 2 — Stage Indices & Prepare Release**: For each affected architecture, read existing `Packages*` (or start empty on `ErrNotFound`), merge stanzas respecting `--preserve-versions`, serialize, and compress (`Packages`, `.gz`, `.bz2`, `.xz`) in memory. Scan untouched indices and pre-compute `Release` + GPG signatures (`prepareReleaseManifest`) **before** mutating live `Packages*` files.
5. **Phase 3 — Commit Indices & Release**: Upload all staged `Packages*` variants (`uploadIndexOutputs`), then commit `dists/<codename>/Release` (plus `Release.gpg` and `InRelease` if signing is enabled) via `commitPreparedRelease`.
6. **Phase 4 — Lock Release**: Release locks in reverse order via deferred per-lock bounded cleanup.

### 5.2 Package Promotion / Copy (`debpub copy` → `Copier.CopyPackage`)
Promotes packages between codenames and/or components with **zero pool binary uploads**:
1. **Acquire Locks**: Acquire `pool/.lock` plus sorted `{FromCodename, ToCodename}` locks before reading source indices to prevent concurrent purge/clean races.
2. **Source Discovery & Lookup**: Discover source architectures under `dists/<fromCodename>/<fromComponent>/` (or filter by `--arch`), read `Packages*` indices, and locate matching stanzas via `Index.Find(pkg, version)` (exact `--version` or latest `deb-version(7)`).
3. **Target Index Staging & Release Preparation**: For each matched architecture, read the target `Packages*` index, merge the stanza verbatim (preserving its original `Filename` and checksums in `pool/`), compress all 4 variants in memory, scan untouched target indices, and pre-compute signed `Release` payloads via `prepareReleaseManifest`.
4. **Commit & Lock Release**: Upload target `Packages*` variants, commit `dists/<toCodename>/Release` (and signatures), then release all locks in reverse order.

### 5.3 Embedded Web Browser & API (`debpub serve` → `internal/api`)
`RepositoryManager` discovers codenames, components, architectures, and `Release`/`Packages*` indices (supporting plain, `.gz`, `.bz2`, `.xz`, including `Release`-manifest-driven discovery when `List` returns `storage.ErrUnsupported` on `HTTPBackend`), serializes concurrent `SyncIndexes` runs via `syncMu` while keeping HTTP reads non-blocking under `sync.RWMutex`, evicts deleted metadata on partial syncs, bypasses HTTP cache TTL on `POST /api/fetch`, supports validated `.deb` downloads (`GET /api/download`, redirecting on HTTP/HTTPS backends or streaming otherwise), and serves a JSON REST API alongside offline embedded web UI assets over HTTP or HTTPS.

### 5.4 Repository Reindexing from Pool (`debpub reindex` → `Reindexer.Reindex`)
Rebuilds `dists/<codename>` metadata from scratch using `pool/` as the sole input:
1. **Lock Acquisition**: Unless `--dry-run` is set, acquires `pool/.lock` and `dists/<codename>/.lock` before scanning `pool/`.
2. **Pool Discovery & Streaming Inspection**: Scans `pool/<component>/` (or all components under `pool/` when `--all-components` is set) via `discoverPoolPackages`, filtering for `.deb`, `.udeb`, and `.ddeb` files (failing with `ErrNoPoolPackages` if empty). Streams each package through `inspectStoredDeb` to extract control fields and checksums, merges into fresh per-architecture indices respecting `--preserve-versions`, and compresses all 4 variants.
3. **Release Preparation & Commit**: In `--dry-run` mode, builds the `Release` manifest in memory without locking or uploading. Otherwise preserves untouched components via `collectUntouchedComponentIndices`, pre-computes `Release` and GPG signatures (`prepareReleasePayload`) before uploading `Packages*` variants, commits `Release` (+ `Release.gpg` / `InRelease`), prunes obsolete indices, and releases locks.
