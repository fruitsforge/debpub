# `debpub` Command & Flag Reference

Complete reference guide for all `debpub` CLI commands and options.

---

## 1. `debpub publish`

Publishes one or more Debian packages (`.deb`, `.udeb`, `.ddeb`) to the destination repository, uploads pool files, builds compressed indices (`Packages`, `.gz`, `.bz2`, `.xz`), and generates an atomic `Release` / `InRelease` manifest.

### Usage
```bash
debpub publish [flags] <file.deb|pattern|directory...>
```

### Flags Specification

| Flag | Shorthand | Type | Default | Description |
| :--- | :--- | :--- | :--- | :--- |
| `--config` | | string | | Path to `debpub.json` configuration file |
| `--verbose` | `-v` | count | `0` | Increase logging verbosity (`-v` debug, `-vv` trace with source locations, `-vvv` include AWS SDK/transport diagnostics) |
| `--storage` | | string | `file` | Storage backend (`s3`, `sftp`, `file`) |
| `--codename` | `-c` | string | *(Required)* | Debian distribution codename (`stable`, `bookworm`, `jammy`) |
| `--component` | `-m` | string | `main` | Debian repository component (`main`, `contrib`, `non-free`) |
| `--dir` | | string | `.` | Local repository root directory (for `file` storage) |
| `--bucket` | `-b` | string | *(Required for S3)* | S3 bucket name |
| `--prefix` | | string | `""` | S3 or remote directory path prefix |
| `--s3-endpoint` | | string | | Custom S3 endpoint URL (MinIO, Ceph, R2) |
| `--s3-force-path-style` | | boolean | `false` | Use path-style S3 URLs (required for MinIO) |
| `--s3-legacy-locking` | | boolean | `false` | Opt into non-atomic check-then-put locking for older S3 endpoints that return HTTP `501` on `If-None-Match` |
| `--s3-profile` | | string | | AWS profile name to use for credentials and configuration |
| `--s3-region` | | string | | AWS region for S3 bucket (e.g. `us-east-1`, `eu-central-1`) |
| `--sftp-host` | | string | *(Required for SFTP)* | SFTP server hostname or IP address |
| `--sftp-port` | | int | `22` | SFTP server port |
| `--sftp-user` | | string | `$USER` | SFTP username (defaults to current system user) |
| `--sftp-password` | | string | | SFTP password |
| `--sftp-key` | | string | | SFTP SSH private key file path |
| `--sftp-known-hosts` | | string | `~/.ssh/known_hosts` | Path to SSH `known_hosts` file for host key verification (takes precedence over `--sftp-insecure-ignore-host-key`) |
| `--sftp-insecure-ignore-host-key` | | boolean | `false` | Disable SSH host key verification (insecure; ephemeral CI/testing only; omitted when `--sftp-known-hosts` is set) |
| `--preserve-versions` | | boolean | `true` | Keep older package versions in index rather than replacing |
| `--lock` | | boolean | `true` | Enable distributed repository locking |
| `--lock-timeout` | | duration | `2m` | Max wait time for lock (accepts `2m`, `120s`, or `120`) |
| `--lock-ttl` | | duration | `3m` | Lock expiration TTL before being marked stale (accepts `3m`, `180s`, or `180`) |
| `--sign` | `-s` | boolean | `false` | Enable GPG signing of `Release` manifest (auto if `--gpg-key` is set) |
| `--gpg-key` | `-k` | string | | GPG signing key ID, email, or fingerprint |
| `--gpg-passphrase` | | string | | GPG key passphrase |
| `--origin` | | string | | Custom repository `Origin` header |
| `--label` | | string | | Custom repository `Label` header |
| `--suite` | | string | `--codename` | Custom repository `Suite` header |
| `--description` | | string | | Custom repository `Description` header |

---

## 2. `debpub serve`

Starts an embedded HTTP/HTTPS server with REST API endpoints and an interactive single-page web UI to browse packages, inspect metadata, filter versions, and sync indexes.

### Usage
```bash
debpub serve [flags]
```

### Examples
```bash
# Start web browser against a local repository
debpub serve --dir /var/www/repos/apt -c bookworm

# Browse a foreign remote APT repository over HTTPS (uses system temp cache)
debpub serve --url https://deb.debian.org/debian -c bookworm --component main

# Browse a remote HTTP/HTTPS repository with a custom cache directory or no disk cache
debpub serve --url https://apt.releases.hashicorp.com -c bookworm --cache-dir ./repositories/hashicorp --cache-ttl 30m
debpub serve --url https://example.com/apt -c stable --no-cache
```

### Flags Specification

| Flag | Shorthand | Type | Default | Description |
| :--- | :--- | :--- | :--- | :--- |
| `--server-port` | | int | `8080` | HTTP/HTTPS server listening port |
| `--server-bind` | | string | `127.0.0.1` | HTTP/HTTPS server bind IP address or hostname |
| `--server-tls-cert` | | string | `""` | Path to TLS certificate file for HTTPS |
| `--server-tls-key` | | string | `""` | Path to TLS private key file for HTTPS |
| `--url` | | string | `""` | Base URL of a foreign remote APT repository over `http://` or `https://` (auto-selects read-only `http` storage) |
| `--cache-dir` | | string | `<os.TempDir>/debpub-cache` | Local directory used to cache downloaded HTTP index files (`Release`, `InRelease`, `Packages*`) |
| `--cache-ttl` | | duration | `1h` | Duration cached HTTP index files remain fresh before `ETag`/`If-Modified-Since` revalidation (`0` reuses until manual refresh; accepts units like `30m`, `1h` or raw seconds) |
| `--no-cache` | | boolean | `false` | Disable persisting downloaded HTTP index files to local disk (stream in memory only) |
| `--http-timeout` | | duration | `30s` | Per-request timeout for fetching remote HTTP index files (accepts units like `30s`, `1m` or raw seconds) |
| `--config` | | string | | Path to `debpub.json` configuration file |
| `--verbose` | `-v` | count | `0` | Increase logging verbosity (`-v` debug, `-vv` trace with source locations, `-vvv` include AWS SDK/transport diagnostics) |
| `--storage` | | string | `file` | Storage backend (`s3`, `sftp`, `file`, `http`; `http` is read-only) |
| `--codename` | `-c` | string | `""` | Distribution codename (auto-discovered if omitted) |
| `--component` | `-m` | string | `main` | Repository component (auto-discovered from `Release` or `dists/`) |
| `--dir` | | string | `.` | Local repository root directory (for `file` storage) |
| `--bucket` | `-b` | string | | S3 bucket name (for `s3` storage) |
| `--prefix` | | string | `""` | S3 or remote directory path prefix |
| `--s3-profile` | | string | | AWS profile name for S3 credentials |
| `--s3-region` | | string | | AWS region for S3 bucket |
| `--s3-endpoint` | | string | | Custom S3 endpoint URL (MinIO, Ceph, R2) |
| `--s3-force-path-style` | | boolean | `false` | Use path-style S3 URLs |
| `--sftp-host` | | string | | SFTP server hostname or IP address |
| `--sftp-port` | | int | `22` | SFTP port |
| `--sftp-user` | | string | `$USER` | SFTP username |
| `--sftp-key` | | string | | SFTP SSH private key file path |
| `--sftp-known-hosts` | | string | `~/.ssh/known_hosts` | Path to SSH `known_hosts` file for host key verification (takes precedence over `--sftp-insecure-ignore-host-key`) |
| `--sftp-insecure-ignore-host-key` | | boolean | `false` | Disable SSH host key verification (insecure; ephemeral CI/testing only; omitted when `--sftp-known-hosts` is set) |
| `--sftp-password` | | string | | SFTP password |

---

## 3. `debpub validate` (alias: `verify`)

Inspects the Debian repository metadata and binary payloads on the configured storage backend (`s3`, `sftp`, or `file`) and verifies `Release` / `InRelease` manifests (including strict OpenPGP clearsign framing and payload parity), GPG signatures, `Packages*` index checksums (`MD5Sum`, `SHA1`, `SHA256`, `SHA512`), and referenced `.deb` files in `pool/`.

Exits with code `0` when the repository is valid and non-zero (`1`) on any integrity or signature failure.

### Usage
```bash
debpub validate [flags]
debpub verify [flags]
```

### Examples
```bash
# Shallow validation (verifies Release checksums + pool file existence and sizes)
debpub validate --dir /var/www/repos/apt -c bookworm

# Deep validation with GPG signature verification against a public keyring
debpub validate --storage s3 -b my-debian-repo -c bookworm --deep --verify-signature --keyring pubkey.asc

# Machine-readable JSON report across all discovered distributions
debpub verify --config debpub.json --json
```

### Flags Specification

| Flag | Shorthand | Type | Default | Description |
| :--- | :--- | :--- | :--- | :--- |
| `--deep` | | boolean | `false` | Stream every `.deb` file in `pool/` and verify `Size`, `MD5sum`, `SHA1`, `SHA256`, and `SHA512` (default checks existence and size only) |
| `--verify-signature` | | boolean | `false` | Require and verify GPG signatures (`Release.gpg` / `InRelease`) against GPG keyring |
| `--keyring` | | string | `""` | Public keyring file (`.gpg` or `.asc`) for GPG signature validation (auto-enables signature verification) |
| `--json` | | boolean | `false` | Output validation report in machine-readable JSON format |
| `--config` | | string | | Path to `debpub.json` configuration file |
| `--verbose` | `-v` | count | `0` | Increase logging verbosity (`-v` debug, `-vv` trace, `-vvv` SDK/transport diagnostics) |
| `--storage` | | string | `file` | Storage backend (`s3`, `sftp`, `file`) |
| `--codename` | `-c` | string | `""` | Distribution codename (auto-discovers all codenames under `dists/` if omitted) |
| `--dir` | | string | `.` | Local repository root directory (for `file` storage) |
| `--bucket` | `-b` | string | | S3 bucket name (for `s3` storage) |
| `--prefix` | | string | `""` | S3 or remote directory path prefix |
| `--s3-profile` | | string | | AWS profile name for S3 credentials |
| `--s3-region` | | string | | AWS region for S3 bucket |
| `--s3-endpoint` | | string | | Custom S3 endpoint URL (MinIO, Ceph, R2) |
| `--s3-force-path-style` | | boolean | `false` | Use path-style S3 URLs |
| `--sftp-host` | | string | | SFTP server hostname or IP address |
| `--sftp-port` | | int | `22` | SFTP port |
| `--sftp-user` | | string | `$USER` | SFTP username |
| `--sftp-key` | | string | | SFTP SSH private key file path |
| `--sftp-known-hosts` | | string | `~/.ssh/known_hosts` | Path to SSH `known_hosts` file for host key verification (takes precedence over `--sftp-insecure-ignore-host-key`) |
| `--sftp-insecure-ignore-host-key` | | boolean | `false` | Disable SSH host key verification (insecure; ephemeral CI/testing only; omitted when `--sftp-known-hosts` is set) |
| `--sftp-password` | | string | | SFTP password |

---

## 4. `debpub download` (aliases: `pull`, `get`)

Downloads raw `.deb`, `.udeb`, and `.ddeb` packages and/or complete directory trees directly from configured storage (`s3`, `sftp`, or `file`) to a local destination directory without depending on the integrity of the `Packages` index.

Downloads are streamed atomically via temporary files (`.debpub-dl-*`) so partial or corrupted transfers are automatically cleaned up and never replace valid destination files.

### Target Gathering Modes
- **Default (Pool scan)**: Enumerates all `.deb`, `.udeb`, and `.ddeb` files under `pool/`.
- **`--all`**: Downloads every file under the repository prefix, including `dists/` and metadata (ideal for cold backups).
- **`--from-index`**: Parses `Packages` indices (with `.gz`/`.bz2`/`.xz` fallback) for `--codename`/`--component` and downloads only referenced packages.
- **`--include` / `--exclude`**: Composable Go regular expression filters applied across any gathering mode.

### Usage
```bash
debpub download [flags] [dest]
debpub pull [flags] [dest]
debpub get [flags] [dest]
```

### Examples
```bash
# Default pool scan preserving pool/ directory hierarchy
debpub download --storage s3 -b my-debian-repo --dest ./local-pool

# Positional destination with flat layout and 8 concurrent workers
debpub pull --storage s3 -b my-debian-repo ./flat-debs --flatten --concurrency 8

# Cold backup of entire repository tree (pool/ + dists/)
debpub get --config debpub.json --all --dest ./cold-backup

# Download and verify only packages referenced in bookworm/main Packages index
debpub download --dir /var/www/repos/apt -c bookworm -m main --from-index --verify --dest ./verified

# Filter using Go regular expressions (include amd64 .deb files, exclude debug symbols)
debpub download --dir /var/www/repos/apt --include 'amd64\.deb$' --exclude 'dbgsym' --dest ./amd64 --json
```

### Flags Specification

| Flag | Shorthand | Type | Default | Description |
| :--- | :--- | :--- | :--- | :--- |
| `--dest` | | string | *(Required unless positional)* | Local destination directory (may also be passed as positional `[dest]`) |
| `--all` | | boolean | `false` | Download entire repository tree including `dists/` and metadata (mutually exclusive with `--from-index` and `--flatten`) |
| `--from-index` | | boolean | `false` | Parse `Packages` index and download only referenced packages for `--codename`/`--component` |
| `--include` | | string | `""` | Include only files whose remote path matches this Go regular expression |
| `--exclude` | | string | `""` | Exclude files whose remote path matches this Go regular expression |
| `--skip-existing` | | boolean | `true` | Skip files that already exist locally (ignored when `--overwrite` is set; with `--verify`, corrupt local files are re-downloaded) |
| `--overwrite` | | boolean | `false` | Overwrite existing files locally |
| `--flatten` | | boolean | `false` | Save all downloaded packages directly into the destination root instead of preserving `pool/` hierarchy |
| `--verify` | | boolean | `false` | Verify `Size`, `MD5sum`, `SHA1`, `SHA256`, and `SHA512` checksums on download when index metadata is available |
| `--concurrency` | | int | `4` | Number of concurrent file download workers |
| `--json` | | boolean | `false` | Output download summary report in machine-readable JSON format |
| `--config` | | string | | Path to `debpub.json` configuration file |
| `--verbose` | `-v` | count | `0` | Increase logging verbosity (`-v` debug, `-vv` trace with source locations, `-vvv` SDK/transport diagnostics) |
| `--storage` | | string | `file` | Storage backend (`s3`, `sftp`, `file`) |
| `--codename` | `-c` | string | `""` | Distribution codename (required for `--from-index`; scopes `--verify` index lookup) |
| `--component` | `-m` | string | `main` | Repository component (used with `--from-index`) |
| `--dir` | | string | `.` | Local repository root directory (for `file` storage) |
| `--bucket` | `-b` | string | | S3 bucket name (for `s3` storage) |
| `--prefix` | | string | `""` | S3 or remote directory path prefix |
| `--s3-profile` | | string | | AWS profile name for S3 credentials |
| `--s3-region` | | string | | AWS region for S3 bucket |
| `--s3-endpoint` | | string | | Custom S3 endpoint URL (MinIO, Ceph, R2) |
| `--s3-force-path-style` | | boolean | `false` | Use path-style S3 URLs |
| `--sftp-host` | | string | | SFTP server hostname or IP address |
| `--sftp-port` | | int | `22` | SFTP port |
| `--sftp-user` | | string | `$USER` | SFTP username |
| `--sftp-key` | | string | | SFTP SSH private key file path |
| `--sftp-known-hosts` | | string | `~/.ssh/known_hosts` | Path to SSH `known_hosts` file for host key verification (takes precedence over `--sftp-insecure-ignore-host-key`) |
| `--sftp-insecure-ignore-host-key` | | boolean | `false` | Disable SSH host key verification (insecure; ephemeral CI/testing only; omitted when `--sftp-known-hosts` is set) |
| `--sftp-password` | | string | | SFTP password |

---

## 5. `debpub upload`

Bulk uploads local Debian packages (`.deb`, `.udeb`, `.ddeb`) or raw directory structures to the configured storage backend (`s3`, `sftp`, or `file`) using parallel workers, overwrite protection, dry-run simulation, and optional locked index regeneration.

### Routing & Sync Modes
- **Default (Canonical `pool/` routing)**: Collects `.deb`/`.udeb`/`.ddeb` files from paths, directories, or globs, inspects control metadata, and uploads each package to `pool/<component>/<prefix>/<package>/<filename>`.
- **`--raw`**: Mirrors the local directory hierarchy directly to the remote prefix (including non-`.deb` files). When reindexing is enabled, any uploaded `.deb` files are indexed with their raw remote path as `Filename:`.
- **Overwrite protection**: Existing remote objects are skipped by default (`--overwrite=false`); if a skipped pool binary is missing from the target index, it is indexed using the remote pool file's checksums without downgrading newer indexed versions when `--preserve-versions=false`. Pass `--overwrite` to replace existing files and update their checksums in `Packages*` and `Release`.
- **Index coordination**: By default acquires `pool/.lock` and `dists/<codename>/.lock` (when `--lock` is enabled), merges uploaded/overwritten packages into `Packages*`, prepares and signs `Release` before uploading live index variants, preserves untouched architectures/components in `dists/<codename>`, and activates `Release` (plus `Release.gpg`/`InRelease` if signing is enabled). Pass `--no-reindex` to skip `dists/` metadata updates (still locking `pool/.lock` when `--lock` is enabled).

### Usage
```bash
debpub upload [flags] <file.deb|pattern|directory...>
```

### Examples
```bash
# Bulk upload a directory of packages to canonical pool/ and rebuild indices
debpub upload --storage s3 -b my-debian-repo -c bookworm ./dist/

# Repair an existing corrupted package in pool/ and refresh Packages* checksums
debpub upload --storage s3 -b my-debian-repo -c bookworm --overwrite ./mypkg_1.0.0_amd64.deb

# Preview planned uploads, overwrites, and skips without transferring bytes
debpub upload --dir /var/www/repos/apt -c bookworm --dry-run "./out/*.deb"

# Mirror a local directory tree directly without modifying dists/ metadata
debpub upload --storage s3 -b my-debian-repo --raw --no-reindex --concurrency 8 ./staging-tree/

# Machine-readable JSON summary report
debpub upload --dir /var/www/repos/apt -c bookworm --json ./dist/
```

### Flags Specification

| Flag | Shorthand | Type | Default | Description |
| :--- | :--- | :--- | :--- | :--- |
| `--overwrite` | | boolean | `false` | Allow replacing existing files in remote storage (default skips existing files) |
| `--dry-run` | | boolean | `false` | Simulate upload and report planned actions (`would-upload`, `would-overwrite`, `would-skip`) without transferring bytes or mutating metadata |
| `--no-reindex` | | boolean | `false` | Skip distributed locking and `Packages*`/`Release` regeneration after file upload |
| `--raw` | | boolean | `false` | Mirror local directory structure directly to the remote prefix instead of computing canonical `pool/` paths |
| `--concurrency` | | int | `4` | Number of parallel upload workers |
| `--json` | | boolean | `false` | Output upload summary report in machine-readable JSON format |
| `--config` | | string | | Path to `debpub.json` configuration file |
| `--verbose` | `-v` | count | `0` | Increase logging verbosity (`-v` debug, `-vv` trace with source locations, `-vvv` SDK/transport diagnostics) |
| `--storage` | | string | `file` | Storage backend (`s3`, `sftp`, `file`) |
| `--codename` | `-c` | string | *(Required unless `--no-reindex`)* | Debian distribution codename (`stable`, `bookworm`, `jammy`) |
| `--component` | `-m` | string | `main` | Debian repository component (`main`, `contrib`, `non-free`) |
| `--dir` | | string | `.` | Local repository root directory (for `file` storage) |
| `--bucket` | `-b` | string | *(Required for S3)* | S3 bucket name |
| `--prefix` | | string | `""` | S3 or remote directory path prefix |
| `--s3-endpoint` | | string | | Custom S3 endpoint URL (MinIO, Ceph, R2) |
| `--s3-force-path-style` | | boolean | `false` | Use path-style S3 URLs (required for MinIO) |
| `--s3-legacy-locking` | | boolean | `false` | Opt into non-atomic check-then-put locking for older S3 endpoints that return HTTP `501` on `If-None-Match` |
| `--s3-profile` | | string | | AWS profile name for S3 credentials |
| `--s3-region` | | string | | AWS region for S3 bucket |
| `--sftp-host` | | string | *(Required for SFTP)* | SFTP server hostname or IP address |
| `--sftp-port` | | int | `22` | SFTP server port |
| `--sftp-user` | | string | `$USER` | SFTP username |
| `--sftp-password` | | string | | SFTP password |
| `--sftp-key` | | string | | SFTP SSH private key file path |
| `--sftp-known-hosts` | | string | `~/.ssh/known_hosts` | Path to SSH `known_hosts` file for host key verification (takes precedence over `--sftp-insecure-ignore-host-key`) |
| `--sftp-insecure-ignore-host-key` | | boolean | `false` | Disable SSH host key verification (insecure; ephemeral CI/testing only; omitted when `--sftp-known-hosts` is set) |
| `--preserve-versions` | | boolean | `true` | Keep older package versions in index rather than replacing |
| `--lock` | | boolean | `true` | Enable distributed repository locking during reindex |
| `--lock-timeout` | | duration | `2m` | Max wait time for lock (accepts `2m`, `120s`, or `120`) |
| `--lock-ttl` | | duration | `3m` | Lock expiration TTL before being marked stale (accepts `3m`, `180s`, or `180`) |
| `--sign` | `-s` | boolean | `false` | Enable GPG signing of `Release` manifest (auto if `--gpg-key` is set) |
| `--gpg-key` | `-k` | string | | GPG signing key ID, email, or fingerprint |
| `--gpg-passphrase` | | string | | GPG key passphrase |
| `--origin` | | string | | Custom repository `Origin` header |
| `--label` | | string | | Custom repository `Label` header |
| `--suite` | | string | `--codename` | Custom repository `Suite` header |
| `--description` | | string | | Custom repository `Description` header |

---

## 6. `debpub reindex`

Rebuilds Debian repository metadata (`Packages`, `Packages.gz`, `Packages.bz2`, `Packages.xz`, `Release`, and optional GPG-signed `Release.gpg` / `InRelease`) from scratch by scanning all `.deb`, `.udeb`, and `.ddeb` binary packages present in `pool/`.

### Behavior
- **Pool discovery**: Scans `pool/<component>/` by default (or all components under `pool/` when `--all-components` is set), streaming each binary package to parse control metadata and compute `Size`, `MD5sum`, `SHA1`, `SHA256`, and `SHA512`.
- **Version selection**: Applies `--preserve-versions` (`true` keeps all versions per architecture; `false` retains only the highest Debian version per package and architecture according to `deb-version(7)`).
- **Component scope**: In single-component mode (`--all-components=false`), untouched components already present under `dists/<codename>/` are preserved in the regenerated `Release` manifest, while stale architectures within the reindexed component are dropped. With `--all-components`, `Release` is rebuilt strictly from `pool/`.
- **Empty pool protection**: Returns an error if no `.deb`, `.udeb`, or `.ddeb` files are found under the scanned `pool/` prefix(es), preventing accidental overwrites with empty indices.
- **Locking & dry-run**: Acquires `pool/.lock` and `dists/<codename>/.lock` (when `--lock` is enabled) before scanning `pool/`, and prepares/signs `Release` before mutating live `Packages*` indices. When `--dry-run` is set, no lock is acquired and nothing is uploaded; generated `Packages` and `Release` contents are printed to `stdout`.

### Usage
```bash
debpub reindex [flags]
```

### Examples
```bash
# Rebuild main component indices from pool/main/ for a local repository
debpub reindex --dir /var/www/repos/apt -c bookworm

# Rebuild all components found in pool/ on S3 with GPG signing
debpub reindex --storage s3 -b my-debian-repo -c bookworm --all-components --sign -k "support@example.com"

# Preview generated Packages and Release content without acquiring locks or uploading
debpub reindex --dir /var/www/repos/apt -c bookworm --dry-run

# Rebuild keeping only the latest version of each package per architecture
debpub reindex --dir /var/www/repos/apt -c bookworm --preserve-versions=false
```

### Flags Specification

| Flag | Shorthand | Type | Default | Description |
| :--- | :--- | :--- | :--- | :--- |
| `--all-components` | | boolean | `false` | Reindex all components found in `pool/` instead of just `-m <component>` |
| `--dry-run` | | boolean | `false` | Output generated `Packages` and `Release` content to `stdout` without acquiring locks or uploading |
| `--config` | | string | | Path to `debpub.json` configuration file |
| `--verbose` | `-v` | count | `0` | Increase logging verbosity (`-v` debug, `-vv` trace with source locations, `-vvv` SDK/transport diagnostics) |
| `--storage` | | string | `file` | Storage backend (`s3`, `sftp`, `file`) |
| `--codename` | `-c` | string | *(Required)* | Debian distribution codename (`stable`, `bookworm`, `jammy`) |
| `--component` | `-m` | string | `main` | Debian repository component to reindex (`main`, `contrib`, `non-free`; ignored when `--all-components` is set) |
| `--dir` | | string | `.` | Local repository root directory (for `file` storage) |
| `--bucket` | `-b` | string | *(Required for S3)* | S3 bucket name |
| `--prefix` | | string | `""` | S3 or remote directory path prefix |
| `--s3-endpoint` | | string | | Custom S3 endpoint URL (MinIO, Ceph, R2) |
| `--s3-force-path-style` | | boolean | `false` | Use path-style S3 URLs (required for MinIO) |
| `--s3-legacy-locking` | | boolean | `false` | Opt into non-atomic check-then-put locking for older S3 endpoints that return HTTP `501` on `If-None-Match` |
| `--s3-profile` | | string | | AWS profile name for S3 credentials |
| `--s3-region` | | string | | AWS region for S3 bucket |
| `--sftp-host` | | string | *(Required for SFTP)* | SFTP server hostname or IP address |
| `--sftp-port` | | int | `22` | SFTP server port |
| `--sftp-user` | | string | `$USER` | SFTP username |
| `--sftp-password` | | string | | SFTP password |
| `--sftp-key` | | string | | SFTP SSH private key file path |
| `--sftp-known-hosts` | | string | `~/.ssh/known_hosts` | Path to SSH `known_hosts` file for host key verification (takes precedence over `--sftp-insecure-ignore-host-key`) |
| `--sftp-insecure-ignore-host-key` | | boolean | `false` | Disable SSH host key verification (insecure; ephemeral CI/testing only; omitted when `--sftp-known-hosts` is set) |
| `--preserve-versions` | | boolean | `true` | Keep older package versions in index rather than keeping only the latest per architecture |
| `--lock` | | boolean | `true` | Enable distributed repository locking during index and manifest updates |
| `--lock-timeout` | | duration | `2m` | Max wait time for lock (accepts `2m`, `120s`, or `120`) |
| `--lock-ttl` | | duration | `3m` | Lock expiration TTL before being marked stale (accepts `3m`, `180s`, or `180`) |
| `--sign` | `-s` | boolean | `false` | Enable GPG signing of `Release` manifest (auto if `--gpg-key` is set) |
| `--gpg-key` | `-k` | string | | GPG signing key ID, email, or fingerprint |
| `--gpg-passphrase` | | string | | GPG key passphrase |
| `--origin` | | string | | Custom repository `Origin` header |
| `--label` | | string | | Custom repository `Label` header |
| `--suite` | | string | `--codename` | Custom repository `Suite` header |
| `--description` | | string | | Custom repository `Description` header |


---

## 7. `debpub remove` (aliases: `delete`, `rm`)

Removes one or more versions of a Debian package from the target distribution's `Packages` indices, recompresses affected index variants (`Packages`, `Packages.gz`, `Packages.bz2`, `Packages.xz`), and activates an updated `Release` (and optional `Release.gpg` / `InRelease`) manifest under distributed repository lock.

### Behavior
- **Target filtering**: Matches `<package-name>` across all discovered architectures in `--codename`/`--component` by default. Narrow the scope with `--version <ver>` and/or `--arch <arch>`.
- **Confirmation**: When `-y` / `--yes` is not passed, `debpub remove` performs a read-only discovery, prints the matched package table to `stderr`, and prompts for confirmation (`[y/N]`, cancellable via `Ctrl+C`) before acquiring locks. Confirmed removals are strictly scoped to the exact package stanzas shown in the prompt.
- **Distributed locking**: Acquires `dists/<codename>/.lock` (or `pool/.lock` plus all active `dists/<codename>/.lock` locks when `--purge` is set) before mutating indices and releases locks automatically on completion. `Release` signing is validated before overwriting live `Packages*` files.
- **Safe pool purging (`--purge`)**: After updating the target `Packages` indices and `Release`, scans every `Packages` index across all distributions, components, and architectures under `dists/`. Only `.deb` binaries in `pool/` that are no longer referenced anywhere in the repository are deleted; shared binaries are retained.

### Usage
```bash
debpub remove [flags] <package-name>
debpub delete [flags] <package-name>
debpub rm [flags] <package-name>
```

### Examples
```bash
# Remove a specific version and architecture (prompts for confirmation)
debpub remove my-app --dir /var/www/repos/apt -c bookworm --version 1.2.3 --arch amd64

# Remove all versions of a package non-interactively and purge unreferenced pool binaries
debpub remove my-app --storage s3 -b my-debian-repo -c bookworm --purge -y

# Remove using the short alias with GPG re-signing
debpub rm my-app -c bookworm -m contrib --version 1.0.0 --purge -y --gpg-key "support@example.com"
```

### Flags Specification

| Flag | Shorthand | Type | Default | Description |
| :--- | :--- | :--- | :--- | :--- |
| `--version` | | string | `""` | Specific package version to delete (if omitted, removes all versions) |
| `--arch` | | string | `""` | Specific architecture to remove (defaults to all architectures) |
| `--purge` | | boolean | `false` | Also remove binary `.deb` file(s) from `pool/` if unreferenced by any other distribution/component |
| `--yes` | `-y` | boolean | `false` | Non-interactive confirmation (skip confirmation prompt) |
| `--config` | | string | | Path to `debpub.json` configuration file |
| `--verbose` | `-v` | count | `0` | Increase logging verbosity (`-v` debug, `-vv` trace with source locations, `-vvv` include AWS SDK/transport diagnostics) |
| `--storage` | | string | `file` | Storage backend (`s3`, `sftp`, `file`) |
| `--codename` | `-c` | string | *(Required)* | Debian distribution codename (`stable`, `bookworm`, `jammy`) |
| `--component` | `-m` | string | `main` | Debian repository component (`main`, `contrib`, `non-free`) |
| `--dir` | | string | `.` | Local repository root directory (for `file` storage) |
| `--bucket` | `-b` | string | *(Required for S3)* | S3 bucket name |
| `--prefix` | | string | `""` | S3 or remote directory path prefix |
| `--s3-endpoint` | | string | | Custom S3 endpoint URL (MinIO, Ceph, R2) |
| `--s3-force-path-style` | | boolean | `false` | Use path-style S3 URLs (required for MinIO) |
| `--s3-legacy-locking` | | boolean | `false` | Opt into non-atomic check-then-put locking for older S3 endpoints that return HTTP `501` on `If-None-Match` |
| `--s3-profile` | | string | | AWS profile name for S3 credentials |
| `--s3-region` | | string | | AWS region for S3 bucket |
| `--sftp-host` | | string | *(Required for SFTP)* | SFTP server hostname or IP address |
| `--sftp-port` | | int | `22` | SFTP server port |
| `--sftp-user` | | string | `$USER` | SFTP username |
| `--sftp-password` | | string | | SFTP password |
| `--sftp-key` | | string | | SFTP SSH private key file path |
| `--sftp-known-hosts` | | string | `~/.ssh/known_hosts` | Path to SSH `known_hosts` file for host key verification (takes precedence over `--sftp-insecure-ignore-host-key`) |
| `--sftp-insecure-ignore-host-key` | | boolean | `false` | Disable SSH host key verification (insecure; ephemeral CI/testing only; omitted when `--sftp-known-hosts` is set) |
| `--lock` | | boolean | `true` | Enable distributed repository locking during removal |
| `--lock-timeout` | | duration | `2m` | Max wait time for lock (accepts `2m`, `120s`, or `120`) |
| `--lock-ttl` | | duration | `3m` | Lock expiration TTL before being marked stale (accepts `3m`, `180s`, or `180`) |
| `--sign` | `-s` | boolean | `false` | Enable GPG signing of `Release` manifest (auto if `--gpg-key` is set) |
| `--gpg-key` | `-k` | string | | GPG signing key ID, email, or fingerprint |
| `--gpg-passphrase` | | string | | GPG key passphrase |
| `--origin` | | string | | Custom repository `Origin` header |
| `--label` | | string | | Custom repository `Label` header |
| `--suite` | | string | `--codename` | Custom repository `Suite` header |
| `--description` | | string | | Custom repository `Description` header |

---

## 8. `debpub clean` (aliases: `gc`, `prune`)

Identifies and deletes orphaned Debian package binaries (`.deb`, `.udeb`, `.ddeb`) in `pool/` that are not referenced by any `Packages` index across all active distribution codenames, components, and architectures under `dists/`.

### Behavior
- **Reference collection**: Scans every `Packages` (or compressed `.gz` / `.bz2` / `.xz` fallback) index across all discovered distributions and components under `dists/` and builds the complete set of active `Filename` references. Aborts safely on any index read or parse error to prevent deleting referenced files.
- **Orphan identification**: Scans `pool/` for Debian binary package files (`.deb`, `.udeb`, `.ddeb`), ignoring hidden files/directories (such as `.lock` or `.DS_Store`). Any package file not present in the active reference set is marked as an orphan.
- **Dry run (`--dry-run`)**: Lists all orphaned files with their sizes and prints the total reclaimable storage size without acquiring locks or deleting files.
- **Confirmation & distributed locking**: When `-y` / `--yes` is not passed, prints the orphan table to `stderr` and prompts (`[y/N]`) before acquiring locks. Before deleting, acquires `pool/.lock` and `dists/<codename>/.lock` (in sorted order across all active codenames when `--lock` is enabled), re-scans references and `pool/`, deletes orphaned files, and releases all locks automatically.

### Usage
```bash
debpub clean [flags]
debpub gc [flags]
debpub prune [flags]
```

### Examples
```bash
# Preview orphaned files and total reclaimable storage without deleting
debpub clean --dir /var/www/repos/apt --dry-run

# Interactively prune orphaned files from an S3 repository
debpub prune --storage s3 -b my-debian-repo

# Non-interactive garbage collection in CI/CD pipelines
debpub gc --config debpub.json -y
```

### Flags Specification

| Flag | Shorthand | Type | Default | Description |
| :--- | :--- | :--- | :--- | :--- |
| `--dry-run` | | boolean | `false` | Report unreferenced files and total reclaimable bytes without deleting |
| `--yes` | `-y` | boolean | `false` | Non-interactive confirmation (skip confirmation prompt) |
| `--config` | | string | | Path to `debpub.json` configuration file |
| `--verbose` | `-v` | count | `0` | Increase logging verbosity (`-v` debug, `-vv` trace with source locations, `-vvv` include AWS SDK/transport diagnostics) |
| `--storage` | | string | `file` | Storage backend (`s3`, `sftp`, `file`) |
| `--dir` | | string | `.` | Local repository root directory (for `file` storage) |
| `--bucket` | `-b` | string | *(Required for S3)* | S3 bucket name |
| `--prefix` | | string | `""` | S3 or remote directory path prefix |
| `--s3-endpoint` | | string | | Custom S3 endpoint URL (MinIO, Ceph, R2) |
| `--s3-force-path-style` | | boolean | `false` | Use path-style S3 URLs (required for MinIO) |
| `--s3-legacy-locking` | | boolean | `false` | Opt into non-atomic check-then-put locking for older S3 endpoints that return HTTP `501` on `If-None-Match` |
| `--s3-profile` | | string | | AWS profile name for S3 credentials |
| `--s3-region` | | string | | AWS region for S3 bucket |
| `--sftp-host` | | string | *(Required for SFTP)* | SFTP server hostname or IP address |
| `--sftp-port` | | int | `22` | SFTP server port |
| `--sftp-user` | | string | `$USER` | SFTP username |
| `--sftp-password` | | string | | SFTP password |
| `--sftp-key` | | string | | SFTP SSH private key file path |
| `--sftp-known-hosts` | | string | `~/.ssh/known_hosts` | Path to SSH `known_hosts` file for host key verification (takes precedence over `--sftp-insecure-ignore-host-key`) |
| `--sftp-insecure-ignore-host-key` | | boolean | `false` | Disable SSH host key verification (insecure; ephemeral CI/testing only; omitted when `--sftp-known-hosts` is set) |
| `--lock` | | boolean | `true` | Enable distributed repository locking during deletion |
| `--lock-timeout` | | duration | `2m` | Max wait time for lock (accepts `2m`, `120s`, or `120`) |
| `--lock-ttl` | | duration | `3m` | Lock expiration TTL before being marked stale (accepts `3m`, `180s`, or `180`) |
