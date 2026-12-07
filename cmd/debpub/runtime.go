// Shared CLI runtime initialization helpers (config normalization, storage backend construction,
// and GPG signer setup) used across subcommands (publish, copy, serve, etc.).
// Keep command files focused on their Cobra command definitions and flags, and split shared
// CLI concerns into separate files by responsibility rather than placing them in a command file.

package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/spf13/cobra"

	"debpub/internal/config"
	"debpub/internal/debian"
	"debpub/internal/storage"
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

	// Smart GPG Signing
	if cfg.GPGKey != "" && !cfg.Sign && !cmd.Flags().Changed("sign") {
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
}

func buildStorageBackend(ctx context.Context) (storage.StorageBackend, error) {
	switch cfg.Storage {
	case "file":
		baseDir := cfg.LocalDir
		if baseDir == "" {
			baseDir = config.DefaultLocalDir
		}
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
		return storage.NewSFTPBackend(storage.SFTPOptions{
			Host:     cfg.SFTPHost,
			Port:     cfg.SFTPPort,
			User:     cfg.SFTPUser,
			Password: cfg.SFTPPassword,
			KeyPath:  cfg.SFTPKeyPath,
			BasePath: cfg.Prefix,
		})

	default:
		return nil, fmt.Errorf("unsupported storage backend: %q (supported: file, s3, sftp)", cfg.Storage)
	}
}

func buildSigner() debian.Signer {
	if !cfg.Sign {
		return nil
	}
	return debian.NewGPGSigner(cfg.GPGKey, cfg.GPGPassphrase, cfg.GPGExtraArgs)
}
