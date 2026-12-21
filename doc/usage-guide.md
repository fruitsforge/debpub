# `debpub` Usage Guide & Recipes

This guide provides practical examples, common usage patterns, and advanced recipes for publishing and managing Debian repositories with `debpub`.

---

## Table of Contents

- [1. Publishing to AWS S3 & S3-Compatible Storage](#1-publishing-to-aws-s3--s3-compatible-storage)
  - [Standard AWS S3 Bucket](#standard-aws-s3-bucket)
  - [MinIO, Ceph, Wasabi, or Cloudflare R2](#minio-ceph-wasabi-or-cloudflare-r2)
  - [AWS Profile and Explicit Region](#aws-profile-and-explicit-region)
- [2. Publishing to Local Filesystem or HTTP Roots](#2-publishing-to-local-filesystem-or-http-roots)
- [3. Publishing to Remote Server via SFTP](#3-publishing-to-remote-server-via-sftp)
- [4. Dual Manifest GPG Signing (`InRelease` + `Release.gpg`)](#4-dual-manifest-gpg-signing-inrelease--releasegpg)
- [5. High-Throughput Batch Publishing](#5-high-throughput-batch-publishing)
  - [Multiple Explicit Packages](#multiple-explicit-packages)
  - [Wildcard / Glob Patterns](#wildcard--glob-patterns)
  - [Recursive Directory Scanning](#recursive-directory-scanning)
  - [Why Batch Publishing is Superior in CI/CD](#why-batch-publishing-is-superior-in-cicd)
- [6. Running the Repository Web Browser (`debpub serve`)](#6-running-the-repository-web-browser-debpub-serve)
  - [Local Directory](#local-directory)
  - [AWS S3 with Auto-Discovery](#aws-s3-with-auto-discovery)
  - [Remote SFTP Repository](#remote-sftp-repository)
  - [Custom HTTPS / TLS Termination](#custom-https--tls-termination)
  - [REST API Endpoints](#rest-api-endpoints)
- [7. Downloading Packages & Cold Backups (`debpub download`)](#7-downloading-packages--cold-backups-debpub-download)
  - [Pool Scan (Index-Independent Recovery)](#pool-scan-index-independent-recovery)
  - [Full Repository Cold Backup (`--all`)](#full-repository-cold-backup---all)
  - [Index-Scoped Verified Download (`--from-index --verify`)](#index-scoped-verified-download---from-index---verify)
  - [Regex Filtering & Flat Export (`--include`, `--exclude`, `--flatten`)](#regex-filtering--flat-export---include---exclude---flatten)
- [8. Bulk Uploading, Repairing & Syncing (`debpub upload`)](#8-bulk-uploading-repairing--syncing-debpub-upload)
  - [Concurrent Bulk Upload with Overwrite Protection](#concurrent-bulk-upload-with-overwrite-protection)
  - [Repairing Corrupted Packages (`--overwrite`)](#repairing-corrupted-packages---overwrite)
  - [Previewing Changes (`--dry-run`)](#previewing-changes---dry-run)
  - [Raw Directory Mirroring & Sync Without Reindexing (`--raw`, `--no-reindex`)](#raw-directory-mirroring--sync-without-reindexing---raw---no-reindex)
- [9. Rebuilding Repository Indices from Pool (`debpub reindex`)](#9-rebuilding-repository-indices-from-pool-debpub-reindex)
  - [Reindexing a Single Component](#reindexing-a-single-component)
  - [Reindexing All Components with GPG Signing (`--all-components`)](#reindexing-all-components-with-gpg-signing---all-components)
  - [Previewing Generated Indices (`--dry-run`)](#previewing-generated-indices---dry-run)
  - [Disaster Recovery Workflow (`reindex` + `validate`)](#disaster-recovery-workflow-reindex--validate)
- [10. Removing Packages & Purging Pool Binaries (`debpub remove`)](#10-removing-packages--purging-pool-binaries-debpub-remove)
  - [Removing a Specific Version & Architecture](#removing-a-specific-version--architecture)
  - [Non-Interactive Removal in CI/CD (`-y`)](#non-interactive-removal-in-cicd--y)
  - [Safe Pool Cleanup Across Multiple Distributions (`--purge`)](#safe-pool-cleanup-across-multiple-distributions---purge)
- [11. Garbage Collecting Orphaned Pool Files (`debpub clean`)](#11-garbage-collecting-orphaned-pool-files-debpub-clean)
  - [Previewing Reclaimable Storage (`--dry-run`)](#previewing-reclaimable-storage---dry-run)
  - [Interactive & Scheduled CI/CD Pruning (`-y`)](#interactive--scheduled-cicd-pruning--y)

---

## 1. Publishing to AWS S3 & S3-Compatible Storage

`debpub` natively interfaces with AWS S3 and any S3-compliant object store using the AWS SDK for Go v2.

### Standard AWS S3 Bucket

Publish a package to an S3 bucket with distributed locking enabled:

```bash
debpub publish \
  --storage s3 \
  --bucket my-debian-repo \
  --prefix debian \
  --codename stable \
  --component main \
  ./mypackage_1.0.0_amd64.deb
```

### MinIO, Ceph, Wasabi, or Cloudflare R2

Use custom endpoints and force path-style URLs:

```bash
debpub publish \
  --storage s3 \
  --bucket my-repo \
  --s3-endpoint http://minio.local:9000 \
  --s3-force-path-style \
  --codename bookworm \
  ./mypackage_1.0.0_amd64.deb
```

> [!NOTE]
> `debpub` uses atomic S3 conditional writes (`If-None-Match: "*"`) for distributed locking by default and fails closed if an older S3-compatible server returns HTTP `501 NotImplemented`. On legacy endpoints that do not support `If-None-Match`, pass `--s3-legacy-locking` explicitly.

### AWS Profile and Explicit Region

Specify custom AWS profiles and regions directly via flags:

```bash
debpub publish \
  --storage s3 \
  --bucket my-debian-repo \
  --s3-profile production \
  --s3-region eu-central-1 \
  --codename bookworm \
  ./mypackage_1.0.0_amd64.deb
```

---

## 2. Publishing to Local Filesystem or HTTP Roots

Ideal for local testing, bind mounts, or static web servers (such as Nginx or Apache):

```bash
debpub publish \
  --storage file \
  --dir /var/www/repos/apt \
  --codename stable \
  --component main \
  ./mypackage_1.0.0_amd64.deb
```

---

## 3. Publishing to Remote Server via SFTP

For publishing directly to remote Linux servers, appliances, or mirrors over SSH using key-based authentication:

```bash
debpub publish \
  --storage sftp \
  --sftp-host repo.internal.net \
  --sftp-user deployer \
  --sftp-key ~/.ssh/id_ed25519 \
  --sftp-known-hosts ~/.ssh/known_hosts \
  --prefix /var/www/debian \
  --codename stable \
  ./mypackage_1.0.0_amd64.deb
```

> [!NOTE]
> SFTP verifies server host keys against `~/.ssh/known_hosts` by default. Specifying `--sftp-known-hosts` always takes precedence over `--sftp-insecure-ignore-host-key`. Only use `--sftp-insecure-ignore-host-key` in ephemeral CI or local test environments.

---

## 4. Dual Manifest GPG Signing (`InRelease` + `Release.gpg`)

`debpub` generates modern dual-manifest signatures compliant with Debian/Ubuntu standards:

- **`InRelease`**: An inline-signed cleartext manifest (`BEGIN PGP SIGNED MESSAGE`).
- **`Release.gpg`**: A detached binary OpenPGP signature (`BEGIN PGP SIGNATURE`).

```bash
debpub publish \
  --storage s3 \
  --bucket my-debian-repo \
  --codename stable \
  --sign \
  --gpg-key "support@example.com" \
  --gpg-passphrase "mysecretkeypassphrase" \
  ./mypackage_1.0.0_amd64.deb
```

> [!TIP]
> Supplying `--gpg-key` automatically activates `--sign` without needing to specify `-s`.

---

## 5. High-Throughput Batch Publishing

`debpub` natively supports publishing multiple packages within a **single atomic transaction**. You can supply multiple file arguments, wildcard glob expressions, and directories.

### Multiple Explicit Packages
```bash
debpub publish \
  --storage s3 \
  --bucket my-debian-repo \
  --codename stable \
  ./pkg1_1.0.0_amd64.deb ./pkg2_2.1.0_amd64.deb ./pkg3_0.5.0_all.deb
```

### Wildcard / Glob Patterns
```bash
# Quoted patterns are expanded by debpub directly (ideal for CI/CD runners & Windows):
debpub publish \
  --storage s3 \
  --bucket my-debian-repo \
  --codename stable \
  "./dist/*.deb"
```

### Recursive Directory Scanning
```bash
# Recursively traverses directory tree and discovers all .deb, .udeb, and .ddeb packages:
debpub publish \
  --storage s3 \
  --bucket my-debian-repo \
  --codename stable \
  ./build/output/
```

### Why Batch Publishing is Superior in CI/CD

> [!IMPORTANT]
> When uploading multiple packages in CI/CD, batching is significantly faster and safer:
> 1. **Single Lock Acquisition**: Acquires the distributed lock once for the entire batch.
> 2. **Single Index Rebuild**: Computes hashes and compresses index files (`Packages.gz`, `Packages.bz2`, `Packages.xz`) once.
> 3. **Reduced API Operations**: Saves up to 90% of S3 PUT calls and avoids concurrent race conditions between pipeline steps.

---

## 6. Running the Repository Web Browser (`debpub serve`)

`debpub` includes an embedded zero-dependency HTTP/HTTPS server and single-page web UI to browse repositories, inspect package details (control fields, architectures, dependencies, SHA-256 hashes), and dynamically sync index files.

### Local Directory
```bash
debpub serve --storage file --dir /var/www/repos/apt --server-port 8080
```

### AWS S3 with Auto-Discovery
```bash
debpub serve \
  --storage s3 \
  --bucket repo-deb.dev.example.com \
  --s3-profile dev \
  --server-port 8090
```

### Remote SFTP Repository
```bash
debpub serve \
  --storage sftp \
  --sftp-host repo.example.com \
  --sftp-user debian \
  --sftp-key ~/.ssh/id_ed25519 \
  --prefix /var/www/debian \
  --server-port 8080
```

### Foreign Remote APT Repository (Read-Only HTTP/HTTPS)
Browse any public or internal APT repository directly over `http://` or `https://` without pre-downloading it. Passing `--url` automatically selects the read-only `http` storage backend and caches downloaded `Release`, `InRelease`, and `Packages*` index files locally with `ETag` / `If-Modified-Since` revalidation:

```bash
# Browse Debian bookworm using the default system temp cache directory
debpub serve --url https://deb.debian.org/debian -c bookworm --component main

# Persist cached index files in a custom directory with a 30-minute TTL
debpub serve \
  --url https://apt.releases.hashicorp.com \
  -c bookworm \
  --cache-dir ./repositories/hashicorp \
  --cache-ttl 30m

# Stream index files in memory without writing to local disk
debpub serve \
  --url https://example.com/apt \
  -c stable \
  --no-cache \
  --http-timeout 60s
```

> [!NOTE]
> The `http` storage backend is strictly read-only and is rejected by mutating subcommands (`publish`, `upload`, `remove`, `clean`, `reindex`, `copy`). Clicking **Fetch Index** in the web UI (or calling `POST /api/fetch`) bypasses `--cache-ttl` and revalidates remote metadata on demand.

### Custom HTTPS / TLS Termination
```bash
debpub serve \
  --storage s3 \
  --bucket my-debian-repo \
  --server-port 8443 \
  --server-tls-cert /path/to/cert.pem \
  --server-tls-key /path/to/key.pem
```

Open **`http://localhost:8080/`** (or your configured port) in your browser.

### REST API Endpoints

The embedded daemon exposes REST API endpoints for automation and tooling:

| Endpoint | Method | Description |
| :--- | :--- | :--- |
| `/api/info?codename=<name>&component=<comp>` | `GET` | Returns repository metadata, active targets, and total package/version counts. |
| `/api/packages?codename=<name>&component=<comp>&arch=<arch>&q=<search>` | `GET` | Lists package cards with all available versions. |
| `/api/packages/{name}?codename=<name>&component=<comp>&version=<ver>` | `GET` | Returns complete Debian control paragraph for a package. |
| `/api/download?codename=<name>&component=<comp>&filename=<path>` | `GET` | Downloads a validated `.deb` file from the loaded index (`302` redirect to upstream URL on HTTP/HTTPS backends; streamed directly on `file`/`s3`/`sftp`). |
| `/api/fetch?codename=<name>&component=<comp>` | `POST` | Triggers an in-memory re-sync and auto-discovery of remote indexes (bypasses HTTP `--cache-ttl` to revalidate on demand). |

---

## 7. Downloading Packages & Cold Backups (`debpub download`)

Use `debpub download` (or its aliases `debpub pull` and `debpub get`) to pull raw packages or full repository trees directly from S3, SFTP, or local storage. Because the default mode scans `pool/` directly, it works even when `Packages` or `Release` indices are missing or corrupted.

### Pool Scan (Index-Independent Recovery)

Gather all `.deb`, `.udeb`, and `.ddeb` packages from `pool/` while preserving the remote directory hierarchy—ideal for rebuilding an index from scratch locally:

```bash
debpub download \
  --storage s3 \
  --bucket my-debian-repo \
  --dest ./recovery-pool \
  --concurrency 8
```

### Full Repository Cold Backup (`--all`)

Mirror the entire repository tree (including `dists/`, `Release`, `InRelease`, `Release.gpg`, and `pool/`) into a local backup directory:

```bash
debpub get \
  --config debpub.json \
  --all \
  --dest ./cold-backup
```

### Index-Scoped Verified Download (`--from-index --verify`)

Download only the packages referenced by a specific distribution's `Packages` index and verify their cryptographic checksums (`MD5sum`, `SHA1`, `SHA256`, `SHA512`) and byte sizes on the fly:

```bash
debpub download \
  --storage s3 \
  --bucket my-debian-repo \
  --codename bookworm \
  --component main \
  --from-index \
  --verify \
  --dest ./bookworm-verified
```

> [!TIP]
> By default, `--skip-existing` is enabled so interrupted runs resume cleanly. When combined with `--verify`, any existing local file whose checksum does not match the index is automatically re-downloaded. Pass `--overwrite` to force re-downloading all files.

### Regex Filtering & Flat Export (`--include`, `--exclude`, `--flatten`)

Combine Go regular expressions with `--flatten` to extract a specific subset of packages into a single directory:

```bash
debpub pull \
  --storage s3 \
  --bucket my-debian-repo \
  --include 'amd64\.deb$' \
  --exclude 'dbgsym' \
  --flatten \
  ./amd64-packages
```

---

## 8. Bulk Uploading, Repairing & Syncing (`debpub upload`)

Use `debpub upload` to bulk upload local `.deb`/`.udeb`/`.ddeb` packages or mirror raw directory trees to S3, SFTP, or local storage with parallel workers (`--concurrency`), overwrite protection, dry-run simulation, and optional index regeneration.

### Concurrent Bulk Upload with Overwrite Protection

By default, `debpub upload` computes canonical Debian `pool/` paths from package control metadata, **skips files that already exist remotely** (preventing accidental mutation of published binaries), acquires the distributed lock, and rebuilds `Packages*` and `Release` for newly uploaded packages:

```bash
debpub upload \
  --storage s3 \
  --bucket my-debian-repo \
  --codename bookworm \
  --component main \
  --concurrency 8 \
  ./dist/
```

### Repairing Corrupted Packages (`--overwrite`)

Pass `--overwrite` to replace an existing package binary in `pool/` (for example, to repair a corrupted artifact) and automatically refresh its `Size` and cryptographic checksums (`MD5sum`, `SHA1`, `SHA256`, `SHA512`) in `Packages*` and `Release`:

```bash
debpub upload \
  --storage s3 \
  --bucket my-debian-repo \
  --codename bookworm \
  --overwrite \
  ./repaired-pkg_1.0.0_amd64.deb
```

### Previewing Changes (`--dry-run`)

Inspect which files would be uploaded, overwritten, or skipped without transferring any bytes, acquiring a lock, or modifying repository metadata:

```bash
debpub upload \
  --storage s3 \
  --bucket my-debian-repo \
  --codename bookworm \
  --dry-run \
  "./out/*.deb"
```

### Raw Directory Mirroring & Sync Without Reindexing (`--raw`, `--no-reindex`)

Mirror a local directory structure directly to the remote prefix without canonical `pool/` path rewriting or metadata updates (for example, restoring a cold backup or staging files before a separate reindex):

```bash
debpub upload \
  --storage s3 \
  --bucket my-debian-repo \
  --raw \
  --no-reindex \
  --concurrency 8 \
  ./cold-backup/
```

> [!TIP]
> When `--no-reindex` is passed, `--codename` is not required and no `dists/` metadata writes occur (`pool/.lock` is still acquired when `--lock` is enabled to coordinate with concurrent `clean` runs). Omit `--no-reindex` with `--raw` to mirror the directory tree and index any uploaded `.deb` files under their raw remote paths.

---

## 9. Rebuilding Repository Indices from Pool (`debpub reindex`)

Use `debpub reindex` to regenerate `Packages`, `Packages.gz`, `Packages.bz2`, `Packages.xz`, and `Release` (plus `Release.gpg` and `InRelease` when signing is enabled) directly from the `.deb`, `.udeb`, and `.ddeb` packages stored in `pool/`.

### Reindexing a Single Component

Rebuild only the `main` component while preserving any untouched components (such as `contrib` or `non-free`) in `dists/bookworm/Release`:

```bash
debpub reindex \
  --storage s3 \
  --bucket my-debian-repo \
  --codename bookworm \
  --component main
```

### Reindexing All Components with GPG Signing (`--all-components`)

Scan every component under `pool/` and regenerate a fresh, dual-signed `Release` manifest:

```bash
debpub reindex \
  --storage s3 \
  --bucket my-debian-repo \
  --codename bookworm \
  --all-components \
  --sign \
  --gpg-key "support@example.com"
```

### Previewing Generated Indices (`--dry-run`)

Inspect the exact `Packages` and `Release` output that would be produced without acquiring a distributed lock or writing any files to storage:

```bash
debpub reindex \
  --dir /var/www/repos/apt \
  --codename bookworm \
  --all-components \
  --dry-run
```

### Disaster Recovery Workflow (`reindex` + `validate`)

If `dists/` metadata is accidentally deleted or corrupted, or after bulk-staging raw `.deb` binaries with `debpub upload --no-reindex`, rebuild and verify integrity end-to-end:

```bash
# 1. Regenerate indices from pool/ (pass --preserve-versions=false to keep only latest versions)
debpub reindex --storage s3 -b my-debian-repo -c bookworm --all-components --gpg-key "support@example.com"

# 2. Verify all Release checksums, GPG signatures, and pool/ package hashes
debpub validate --storage s3 -b my-debian-repo -c bookworm --deep --verify-signature --keyring pubkey.asc
```

---

## 10. Removing Packages & Purging Pool Binaries (`debpub remove`)

`debpub remove` (also available as `debpub delete` or `debpub rm`) safely deletes package stanzas from a distribution's `Packages` indices under distributed lock and regenerates compressed indices and `Release` / `InRelease` manifests.

### Removing a Specific Version & Architecture

Remove a single package version from `amd64` while keeping newer versions and other architectures intact. Without `-y`, `debpub` prints the matched stanzas and asks for confirmation (cancellable with `Ctrl+C`) before acquiring locks, removing only the exact confirmed stanzas:

```bash
debpub remove my-app \
  --storage s3 \
  --bucket my-debian-repo \
  --codename bookworm \
  --component main \
  --version 1.2.3 \
  --arch amd64
```

### Non-Interactive Removal in CI/CD (`-y`)

Pass `-y` (or `--yes`) in automated pipelines to skip the interactive confirmation prompt and remove all versions of a package across all architectures:

```bash
debpub rm my-app \
  --storage s3 \
  --bucket my-debian-repo \
  --codename bookworm-test \
  --yes \
  --gpg-key "support@example.com"
```

### Safe Pool Cleanup Across Multiple Distributions (`--purge`)

By default, `debpub remove` only updates `dists/` metadata and leaves `.deb` binaries in `pool/` untouched. Pass `--purge` to delete unreferenced `.deb` files immediately:

```bash
debpub remove my-app \
  --storage s3 \
  --bucket my-debian-repo \
  --codename bookworm-test \
  --purge \
  -y
```

Before deleting any `.deb` binary, `debpub` scans all `Packages` indices across every distribution and component under `dists/`. If a binary was promoted to another distribution (e.g. via `debpub copy` from `bookworm-test` to `bookworm`), it is automatically retained until no index references it.

---

## 11. Garbage Collecting Orphaned Pool Files (`debpub clean`)

Over time, removing packages without `--purge`, replacing older versions when `--preserve-versions=false`, or interrupted uploads can leave unreferenced `.deb` binaries in `pool/`. `debpub clean` (also available as `debpub gc` or `debpub prune`) scans every `Packages` index across all distributions and components under `dists/` and removes any `.deb`/`.udeb`/`.ddeb` file in `pool/` that is no longer referenced.

### Previewing Reclaimable Storage (`--dry-run`)

Always preview what will be reclaimed before deleting binaries from production storage. `--dry-run` is completely read-only and does not acquire repository locks:

```bash
debpub clean \
  --storage s3 \
  --bucket my-debian-repo \
  --dry-run
```

### Interactive & Scheduled CI/CD Pruning (`-y`)

Run interactively to inspect the orphaned file table and confirm before locking and deleting:

```bash
debpub prune --dir /var/www/repos/apt
```

For scheduled maintenance jobs (e.g., weekly GitHub Actions or cron pipelines), pass `-y` (`--yes`) to skip the confirmation prompt. `debpub` automatically acquires distributed locks across `pool/` and all active distributions before re-scanning and deleting orphans:

```bash
debpub gc \
  --storage s3 \
  --bucket my-debian-repo \
  --yes
```
