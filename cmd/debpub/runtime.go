// Shared CLI runtime initialization helpers (config normalization, storage backend construction,
// and GPG signer setup) used across subcommands (publish, copy, serve, etc.).
// Keep command files focused on their Cobra command definitions and flags, and split shared
// CLI concerns into separate files by responsibility rather than placing them in a command file.

package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithylogging "github.com/aws/smithy-go/logging"
	"github.com/spf13/cobra"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/logging"
	"github.com/fruitsforge/debpub/internal/storage"
)

func normalizeAndLogConfig(cmd *cobra.Command, cfg *config.Config) {
	// Storage and LocalDir
	if cfg.Storage == "file" {
		if !cmd.Flags().Changed("dir") && cfg.LocalDir == config.DefaultLocalDir {
			slog.Info("Using default local repository directory", "dir", cfg.LocalDir)
		}
	}

	// Codename / Suite fallback
	if cfg.Suite == "" && cfg.Codename != "" {
		cfg.Suite = cfg.Codename
		slog.Info("Repository suite not specified; defaulting to codename", "suite", cfg.Suite)
	}

	// Smart GPG Signing (only auto-enable if neither CLI nor debpub.json explicitly configured sign)
	if cfg.GPGKey != "" && !cfg.Sign && !cmd.Flags().Changed("sign") && !cfg.SignExplicit {
		cfg.Sign = true
		slog.Info("GPG signing key provided; auto-enabling Release manifest signing", "key", cfg.GPGKey)
	}

	// SFTP User fallback
	if cfg.Storage == "sftp" && cfg.SFTPUser == "" {
		if u := os.Getenv("USER"); u != "" {
			cfg.SFTPUser = u
			slog.Info("SFTP user not specified; defaulting to current system user", "user", cfg.SFTPUser)
		}
	}

	// Lock settings logging
	if cfg.LockEnabled {
		slog.Info("Distributed repository locking active",
			"timeout", config.FormatDurationDisplay(cfg.LockTimeout),
			"ttl", config.FormatDurationDisplay(cfg.LockTTL))
	} else {
		slog.Warn("Distributed repository locking is disabled")
	}

	slog.Debug("Resolved runtime configuration",
		"storage", cfg.Storage,
		"codename", cfg.Codename,
		"component", cfg.Component,
		"suite", cfg.Suite,
		"localDir", cfg.LocalDir,
		"bucket", cfg.Bucket,
		"prefix", cfg.Prefix,
		"s3Endpoint", cfg.S3Endpoint,
		"s3Region", cfg.S3Region,
		"s3Profile", cfg.S3Profile,
		"s3ForcePathStyle", cfg.S3ForcePathStyle,
		"s3LegacyLocking", cfg.S3LegacyLocking,
		"sftpHost", cfg.SFTPHost,
		"sftpPort", cfg.SFTPPort,
		"sftpUser", cfg.SFTPUser,
		"sftpHasKey", cfg.SFTPKeyPath != "",
		"sftpHasPassword", cfg.SFTPPassword != "",
		"sign", cfg.Sign,
		"gpgKey", cfg.GPGKey,
		"gpgHasPassphrase", cfg.GPGPassphrase != "",
		"preserveVersions", cfg.PreserveVersions,
		"lockEnabled", cfg.LockEnabled,
		"verbosity", verbosity,
	)
}

func normalizeReadOnlyConfig(cfg *config.Config) {
	if cfg.Storage == "sftp" && cfg.SFTPUser == "" {
		if u := os.Getenv("USER"); u != "" {
			cfg.SFTPUser = u
			slog.Debug("SFTP user not specified; defaulting to current system user", "user", cfg.SFTPUser)
		}
	}

	if cfg.IsReadOnlyStorage() {
		slog.Info("Using read-only HTTP/HTTPS storage backend",
			"url", cfg.RepoURL,
			"cacheDir", cfg.CacheDir,
			"noCache", cfg.NoCache,
			"cacheTTL", config.FormatDurationDisplay(cfg.CacheTTL),
			"httpTimeout", config.FormatDurationDisplay(cfg.HTTPTimeout),
		)
	}

	slog.Debug("Resolved read-only query configuration",
		"storage", cfg.Storage,
		"codename", cfg.Codename,
		"component", cfg.Component,
		"localDir", cfg.LocalDir,
		"repoURL", cfg.RepoURL,
		"cacheDir", cfg.CacheDir,
		"cacheTTL", cfg.CacheTTL,
		"noCache", cfg.NoCache,
		"httpTimeout", cfg.HTTPTimeout,
		"bucket", cfg.Bucket,
		"prefix", cfg.Prefix,
		"s3Endpoint", cfg.S3Endpoint,
		"s3Region", cfg.S3Region,
		"s3Profile", cfg.S3Profile,
		"s3ForcePathStyle", cfg.S3ForcePathStyle,
		"sftpHost", cfg.SFTPHost,
		"sftpPort", cfg.SFTPPort,
		"sftpUser", cfg.SFTPUser,
		"sftpHasKey", cfg.SFTPKeyPath != "",
		"sftpHasPassword", cfg.SFTPPassword != "",
		"verbosity", verbosity,
	)
}

func requireWritableStorage(cmdName string) error {
	if cfg.IsReadOnlyStorage() || cfg.RepoURL != "" {
		return fmt.Errorf("storage backend %q is read-only and cannot be used with %q", cfg.Storage, cmdName)
	}
	return nil
}

func buildStorageBackend(ctx context.Context) (storage.StorageBackend, error) {
	switch cfg.Storage {
	case "file":
		baseDir := cfg.LocalDir
		if baseDir == "" {
			baseDir = config.DefaultLocalDir
		}
		slog.Debug("Initializing file storage backend", "baseDir", baseDir)
		return storage.NewFileBackend(baseDir)

	case "s3":
		if cfg.Bucket == "" {
			return nil, errors.New("missing required --bucket (-b) for s3 storage")
		}

		var optFns []func(*awsconfig.LoadOptions) error
		if cfg.S3Profile != "" {
			optFns = append(optFns, awsconfig.WithSharedConfigProfile(cfg.S3Profile))
		}
		if cfg.S3Region != "" {
			optFns = append(optFns, awsconfig.WithRegion(cfg.S3Region))
		}
		if verbosity >= 3 {
			optFns = append(optFns,
				awsconfig.WithClientLogMode(aws.LogRetries|aws.LogRequest|aws.LogResponse),
				awsconfig.WithLogger(smithylogging.LoggerFunc(func(classification smithylogging.Classification, format string, v ...any) {
					logging.Trace(ctx, "aws-sdk", "classification", string(classification), "detail", fmt.Sprintf(format, v...))
				})),
			)
		}
		awsCfg, err := awsconfig.LoadDefaultConfig(ctx, optFns...)
		if err != nil {
			return nil, fmt.Errorf("failed loading AWS config: %w", err)
		}

		s3Client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
			if cfg.S3Endpoint != "" {
				o.BaseEndpoint = &cfg.S3Endpoint
			}
			if cfg.S3ForcePathStyle {
				o.UsePathStyle = true
			}
		})

		slog.Debug("Initializing S3 storage backend",
			"bucket", cfg.Bucket,
			"prefix", cfg.Prefix,
			"region", awsCfg.Region,
			"endpoint", cfg.S3Endpoint,
			"forcePathStyle", cfg.S3ForcePathStyle,
			"legacyLocking", cfg.S3LegacyLocking,
			"sdkTracing", verbosity >= 3,
		)

		return storage.NewS3Backend(storage.S3Options{
			Client:        s3Client,
			Bucket:        cfg.Bucket,
			Prefix:        cfg.Prefix,
			LegacyLocking: cfg.S3LegacyLocking,
		}), nil

	case "sftp":
		if cfg.SFTPHost == "" {
			return nil, errors.New("missing required --sftp-host for sftp storage")
		}
		slog.Debug("Initializing SFTP storage backend",
			"host", cfg.SFTPHost,
			"port", cfg.SFTPPort,
			"user", cfg.SFTPUser,
			"basePath", cfg.Prefix,
			"hasKey", cfg.SFTPKeyPath != "",
			"hasPassword", cfg.SFTPPassword != "",
		)
		return storage.NewSFTPBackend(ctx, storage.SFTPOptions{
			Host:                  cfg.SFTPHost,
			Port:                  cfg.SFTPPort,
			User:                  cfg.SFTPUser,
			Password:              cfg.SFTPPassword,
			KeyPath:               cfg.SFTPKeyPath,
			BasePath:              cfg.Prefix,
			KnownHostsPath:        cfg.SFTPKnownHosts,
			InsecureIgnoreHostKey: cfg.SFTPInsecureIgnoreHostKey,
		})

	case "http", "https":
		if err := config.ValidateRepoURL(cfg.RepoURL); err != nil {
			return nil, err
		}
		slog.Debug("Initializing HTTP/HTTPS storage backend",
			"url", cfg.RepoURL,
			"cacheDir", cfg.CacheDir,
			"cacheTTL", cfg.CacheTTL,
			"noCache", cfg.NoCache,
			"timeout", cfg.HTTPTimeout,
		)
		return storage.NewHTTPBackend(storage.HTTPOptions{
			BaseURL:  cfg.RepoURL,
			CacheDir: cfg.CacheDir,
			CacheTTL: cfg.CacheTTL,
			NoCache:  cfg.NoCache,
			Timeout:  cfg.HTTPTimeout,
		})

	default:
		return nil, fmt.Errorf("unsupported storage backend: %q (supported: file, s3, sftp, http)", cfg.Storage)
	}
}

func closeStorageBackend(ctx context.Context, backend storage.StorageBackend) {
	if closer, ok := backend.(io.Closer); ok {
		if err := closer.Close(); err != nil {
			slog.WarnContext(ctx, "Failed closing storage backend", "err", err)
		}
	}
}

func buildSigner() debian.Signer {
	if !cfg.Sign {
		return nil
	}
	return debian.NewGPGSigner(cfg.GPGKey, cfg.GPGPassphrase, cfg.GPGExtraArgs)
}
