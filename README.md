# debpub

[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)
[![Go Version](https://img.shields.io/badge/Go-1.27%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Release](https://img.shields.io/github/v/release/fruitsforge/debpub?color=emerald&logo=github)](https://github.com/fruitsforge/debpub/releases)
[![AI-assisted](https://img.shields.io/badge/AI--assisted-pair--programming-8E75B2?logo=google&logoColor=white)](https://github.com/fruitsforge/debpub#authors--development)

> **Modern, stateless Debian repository packaging and publishing tool written in Go.**  
> Built for cloud-native CI/CD, ephemeral runners, and high-concurrency environments with distributed locking and full multi-stream compression (`gz`, `bz2`, `xz`).

---

## Why `debpub`?

Managing Debian repositories in modern CI/CD pipelines (such as **GitHub Actions**, **GitLab CI**, **Azure DevOps**, and **AWS CodeBuild**) has historically required compromising between two paradigms:

1. **The Heavy Database Dilemma (Aptly)**: Aptly requires an embedded database (LevelDB). Ephemeral runners must either maintain a 24/7 centralized API server or coordinate fragile database tarballs (`aptly-db.tar.gz`), risking state corruption during concurrent deployments.
2. **The Dependency & Compression Dilemma (`deb-s3`)**: While pioneering a stateless architecture, Ruby `deb-s3` requires installing Ruby and gem dependencies inside every CI runner, lacks native `Packages.bz2` or `.xz` compression, and is no longer actively maintained.

### The `debpub` Advantage

`debpub` combines the **stateless architecture** of `deb-s3` with the **speed, reliability, and single static binary distribution** of Go:

- 🚀 **Stateless Index Architecture**: The remote `Packages` manifest on S3, SFTP, or disk **is** the repository database. No LevelDB, SQLite, or state synchronization needed.
- 🔒 **Distributed Locking (`--lock`)**: Safe concurrent writes from multiple independent CI/CD runners using atomic `.lock` metadata with configurable TTL, automatic stale lock recovery, and S3 conditional writes (`If-None-Match: "*"`).
- 📦 **Modern Compression**: Native streaming generation and decompression of `Packages`, `Packages.gz`, **`Packages.bz2`**, and `Packages.xz`.
- 🌐 **Multi-Storage Protocols**: First-class support for **AWS S3** (and S3-compatible endpoints like MinIO, Ceph, Cloudflare R2), **SFTP** (SSH key authentication with `known_hosts` host-key verification), **Local Filesystem** (`file://`), and read-only **HTTP/HTTPS** (`--url`) for browsing foreign APT repositories with local disk caching.
- 🖥️ **Embedded Repository Browser & REST API (`debpub serve`)**: Zero-dependency, fully offline web server and interactive UI to browse packages, inspect metadata, filter versions, download `.deb` binaries, and sync indexes—including directly against remote `http://`/`https://` APT repositories.
- ✅ **Repository Integrity Validation (`debpub validate`)**: Verify `Release`/`InRelease` manifests, GPG signatures (`--verify-signature`, `--keyring`), compressed index checksums, and `pool/` binaries (`--deep`, `--json`).
- 🔄 **Pool-Based Index Regeneration (`debpub reindex`)**: Rebuild `Packages*` (`.gz`, `.bz2`, `.xz`) and signed `Release`/`InRelease` manifests from scratch by scanning `.deb`/`.udeb`/`.ddeb` binaries in `pool/`, with `--all-components`, `--preserve-versions`, `--dry-run`, and distributed locking.
- ⬇️ **Raw Package & Repository Downloads (`debpub download`)**: Pull `.deb`/`.udeb`/`.ddeb` packages or full repository cold backups (`--all`) concurrently from S3, SFTP, or disk—with regex filtering (`--include`/`--exclude`), flat export (`--flatten`), and optional checksum verification (`--verify`).
- ⬆️ **Bulk Upload & Repair Sync (`debpub upload`)**: Concurrently upload `.deb` packages or raw directory trees (`--raw`) to S3, SFTP, or disk with overwrite protection (`--overwrite`), simulation (`--dry-run`), and optional locked reindexing (`--no-reindex`).
- 🗑️ **Safe Package Removal & Pool Purging (`debpub remove`)**: Remove specific versions or architectures (or all versions) from a distribution index under distributed lock, with interactive confirmation (`-y`/`--yes`) and cross-distribution reference-checked `--purge` cleanup of unreferenced `pool/` binaries.
- 🧹 **Pool Garbage Collection (`debpub clean`)**: Scan all `Packages` indices across every distribution and component under `dists/` to identify and delete orphaned `.deb`/`.udeb`/`.ddeb` binaries in `pool/` under distributed lock, with `--dry-run` reclaim reporting and `-y`/`--yes` non-interactive mode.
- ⚡ **Zero Runtime Dependencies**: A single self-contained static binary (< 20 MB). Runs cleanly in minimal containers without language runtimes. (The `gpg` binary is only required when signing with `--sign` or verifying signatures with `--verify-signature`.)

---

## Getting Started in 60 Seconds

### 1. Installation

#### Precompiled Static Binary (`.tar.gz` / `.zip`)
Download the archive for your OS and architecture from [GitHub Releases](https://github.com/fruitsforge/debpub/releases):

```bash
# Example for Linux amd64
curl -sSL https://github.com/fruitsforge/debpub/releases/download/v1.0.0/debpub_1.0.0_linux_amd64.tar.gz \
  | tar -xz -C /usr/local/bin debpub
```

#### `.deb` / `.rpm` Packages
Installable `.deb` and `.rpm` packages for `amd64` and `arm64` are attached to each [GitHub Release](https://github.com/fruitsforge/debpub/releases).

#### Go Install
```bash
go install github.com/fruitsforge/debpub@latest
```

#### Docker
Run `debpub` inside any container pipeline with zero installation (runs as a non-root `debpub` user with writable `/workspace`, `/home/debpub/.gnupg`, and `/home/debpub/.ssh` directories):

```bash
docker run --rm -v $(pwd):/workspace ghcr.io/fruitsforge/debpub:latest publish --config debpub.json ./package.deb
```

### 2. Publish Your First Package

Publish a Debian package directly to an AWS S3 bucket with distributed locking:

```bash
debpub publish \
  --storage s3 \
  --bucket my-debian-repo \
  --codename bookworm \
  --component main \
  ./mypackage_1.0.0_amd64.deb
```

For local directories or static web servers:
```bash
debpub publish \
  --storage file \
  --dir /var/www/repos/apt \
  --codename bookworm \
  ./mypackage_1.0.0_amd64.deb
```

---

## Embedded Repository Browser (`debpub serve`)

Inspect and explore your repository with the built-in, zero-dependency web interface:

```bash
# Browse an S3 repository
debpub serve --storage s3 --bucket my-debian-repo --server-port 8080

# Browse a foreign remote APT repository over HTTPS (read-only, with local index caching)
debpub serve --url https://deb.debian.org/debian -c bookworm --component main
```

Open **`http://localhost:8080/`** to browse package versions, inspect dependencies, review Debian control paragraphs, and monitor repository indices.

![debpub Repository Browser](doc/assets/debpub-browser.png)

---

## Documentation & Guides

For complete configuration options, advanced recipes, and command references:

- 📖 **[Usage Guide & Recipes](doc/usage-guide.md)**  
  Step-by-step cookbook for AWS S3, MinIO, Cloudflare R2, SFTP SSH authentication, dual-manifest GPG signing (`InRelease` + `Release.gpg`), and high-throughput batch uploads.
- ⚙️ **[Configuration Specification](doc/configuration.md)**  
  Annotated `debpub.json` schema, layered configuration precedence (CLI flags > Config file > Environment variables > Built-in defaults), and smart auto-detection rules.
- 📋 **[Command & Flag Reference](doc/reference.md)**  
  Full flag tables for `debpub publish`, `debpub remove`, `debpub clean`, `debpub serve`, `debpub validate`, `debpub download`, `debpub upload`, and `debpub reindex`, along with REST API endpoint specifications.
- 🛠️ **[Developer Guide](DEVELOPMENT.md)**  
  Building from source, running tests with race detector (`-race`), and using the Docker Compose test harness (MinIO + SFTP).

---

## Prior Art & Acknowledgments

`debpub` is built upon principles established by leaders in the Debian packaging ecosystem:

- **[deb-s3](https://github.com/deb-s3/deb-s3)**: Designed by Keith Rarick, morph027, and community contributors (MIT License). `debpub` adopts `deb-s3`'s stateless index philosophy and distributed lock semantics.
- **[aptly](https://github.com/aptly-dev/aptly)**: Designed by Andrey Smirnov and contributors (MIT License). `debpub` is informed by Aptly's Debian manifest generation and compression standards.

---

## Feedback & Feature Requests

Bug reports and feature requests are welcome via [GitHub Issues](https://github.com/fruitsforge/debpub/issues). For security vulnerabilities, please follow [SECURITY.md](SECURITY.md) using GitHub Private Vulnerability Reporting.

Please note that `debpub` does **not** accept external code contributions (pull requests).

---

## Authors & Development

- **Architecture & Maintainer**: Vladimir
- **Development**: Architected and developed with pair-programming assistance from Advanced AI Coding Agents (Google Antigravity / Gemini).

---

## License

`debpub` is open source software licensed under the **Apache License, Version 2.0**. See [LICENSE](LICENSE) for details.
