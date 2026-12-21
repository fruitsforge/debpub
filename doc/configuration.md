# `debpub` Configuration Specification (`debpub.json`)

To avoid repeating flags across CI/CD pipeline steps, `debpub` can be configured declaratively via a `debpub.json` file passed with `--config`.

---

## Annotated Configuration Example

```json
{
  "storage": "s3",
  "bucket": "my-debian-repo",
  "prefix": "apt",
  "codename": "stable",
  "component": "main",
  "architectures": ["amd64", "arm64"],
  "preserve_versions": true,
  "origin": "MyCompany",
  "label": "MyCompany Packages",
  "suite": "stable",
  "description": "Production Debian Repository",
  "gpg": {
    "sign": true,
    "key": "support@example.com",
    "passphrase": "",
    "extra_args": []
  },
  "lock": {
    "enabled": true,
    "timeout": "2m",
    "ttl": "3m"
  },
  "server": {
    "port": 8080,
    "bind": "0.0.0.0",
    "tls_cert": "",
    "tls_key": ""
  },
  "s3": {
    "endpoint": "",
    "force_path_style": false,
    "legacy_locking": false,
    "profile": "production",
    "region": "eu-central-1"
  },
  "sftp": {
    "host": "repo.example.com",
    "port": 22,
    "user": "deployer",
    "key": "~/.ssh/id_ed25519",
    "known_hosts": "~/.ssh/known_hosts",
    "insecure_ignore_host_key": false
  },
  "http": {
    "url": "https://deb.debian.org/debian",
    "cache_dir": "",
    "cache_ttl": "1h",
    "no_cache": false,
    "timeout": "30s"
  }
}
```

Running with a configuration file:
```bash
debpub publish --config debpub.json ./mypackage_1.0.0_amd64.deb
```

---

## Configuration Layering & Option Precedence

`debpub` strictly enforces a layered configuration priority:

```text
1. Command-line flags        (Highest priority: explicitly overrides any setting)
        ↓
2. Config file (debpub.json) (Loaded when --config <file> is provided)
        ↓
3. Environment variables     (e.g., AWS_REGION, AWS_PROFILE, USER)
        ↓
4. Built-in defaults         (e.g., --lock-timeout 2m, --component main, --dir .)
```

---

## Smart Auto-Detection & Fallback Rules

- **Suite Fallback**: If `--suite` is omitted, it automatically defaults to the distribution `--codename`.
- **GPG Auto-Sign**: Supplying `--gpg-key` automatically enables Release manifest signing (`--sign`) without requiring an explicit `-s` flag.
- **SFTP User**: If `--sftp-user` is omitted, it automatically defaults to the invoking system user (`$USER`).
- **SFTP Host Key Verification & Precedence**: SSH host keys are verified against `~/.ssh/known_hosts` by default. Supplying `--sftp-known-hosts` (or `sftp.known_hosts`) always takes precedence over `--sftp-insecure-ignore-host-key` (`insecure_ignore_host_key` is omitted whenever a `known_hosts` path is configured).
- **S3 Conditional Locking**: Uses atomic `If-None-Match: "*"` conditional writes by default and fails closed if an S3-compatible endpoint returns HTTP `501 NotImplemented`. Explicitly set `"legacy_locking": true` (or `--s3-legacy-locking`) to opt into non-atomic check-then-put locking on legacy endpoints.
- **HTTP Storage Auto-Selection**: Supplying `--url` (or `http.url` in `debpub.json`) automatically selects the read-only `http` storage backend unless `--storage` is explicitly overridden. Write subcommands (`publish`, `upload`, `remove`, `clean`, `reindex`, `copy`) reject read-only `http` storage.
- **Flexible Time Formats**: `--lock-timeout`, `--lock-ttl`, `--cache-ttl`, and `--http-timeout` (and their JSON equivalents) accept both duration strings (e.g. `1h`, `2m`, `30s`) and raw integer seconds without units (e.g. `120`, `180`, `30`).
- **Auditable Logging**: When defaults or smart fallbacks are applied, `debpub` logs them to standard output for complete transparency in CI/CD pipelines.
