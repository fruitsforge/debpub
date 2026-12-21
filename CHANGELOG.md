# Changelog

All notable changes to `debpub` are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [1.0.0] - Unreleased

First stable release of `debpub` with a committed CLI flag, `debpub.json` configuration, and REST API surface for `1.x`.

### Added
- **Canonical Go module path**: Migrated module path to `github.com/fruitsforge/debpub` for `go install github.com/fruitsforge/debpub@latest` and `pkg.go.dev`.
- **Full repository lifecycle CLI**: `publish`, `copy`, `remove`, `clean`, `reindex`, `validate`, `list`, `show`, `download`, `upload`, `serve`, and `completion`.
- **Storage backends**: AWS S3 (and S3-compatible endpoints such as MinIO, Ceph, and Cloudflare R2), SFTP (with SSH key auth and `known_hosts` verification), local filesystem (`file://`), and read-only HTTP/HTTPS (`--url`) with local disk caching for `debpub serve`.
- **Stateless architecture & distributed locking**: 4-phase staged publishing workflow with distributed `.lock` coordination, configurable TTL, stale lock recovery, and S3 conditional writes (`If-None-Match: "*"`).
- **Compression & signing**: Concurrent streaming generation and decompression of `Packages`, `Packages.gz`, `Packages.bz2`, and `Packages.xz`; dual manifest signing (`InRelease` and `Release.gpg`) and verification via `gpg`.
- **Embedded repository browser (`debpub serve`)**: Offline web UI and REST API for browsing packages, inspecting metadata, filtering versions, downloading `.deb` files, and syncing indexes.
- **Distribution & CI/CD**: Multi-architecture GHCR Docker image publishing (`linux/amd64`, `linux/arm64`), `.deb`/`.rpm` packages via GoReleaser `nfpms`, CI linting with `golangci-lint`, Dependabot, `SECURITY.md`, and issue templates.

### Fixed
- Fixed precompiled binary installation instructions in `README.md` to match GoReleaser archive naming.
- Fixed `modernize` (`embedlit`) linter errors in `internal/api/api_test.go`.
- Clarified that the `gpg` binary is required when signing (`--sign`) or verifying signatures (`--verify-signature`).
