package cmd

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	"github.com/spf13/cobra"

	"github.com/fruitsforge/debpub/internal/repo"
)

var (
	uploadOverwrite   bool
	uploadDryRun      bool
	uploadNoReindex   bool
	uploadRaw         bool
	uploadConcurrency int
	uploadJSON        bool
)

var uploadCmd = &cobra.Command{
	Use:   "upload [flags] <file.deb|pattern|directory...>",
	Short: "Bulk upload packages or directory structures to the repository",
	Long: `Bulk uploads Debian packages (.deb, .udeb, .ddeb) or raw directory structures
from local storage to the configured target repository (S3, SFTP, or local directory).

By default:
  - Computes canonical Debian pool paths (pool/<component>/<prefix>/<package>/<filename>).
  - Skips files that already exist remotely unless --overwrite is specified.
  - Acquires the distributed lock, rebuilds Packages* indices, and updates Release.

Use --raw to mirror local directory layout directly to the remote prefix.
Use --no-reindex to sync files without locking or modifying dists/ metadata.
Use --dry-run to preview uploads, overwrites, and skips without transferring bytes.

Examples:
  debpub upload -c bookworm ./dist/
  debpub upload -c bookworm --overwrite ./repaired_1.0.0_amd64.deb
  debpub upload --no-reindex --raw ./staging-tree/
  debpub upload -c bookworm --dry-run --concurrency 8 "./out/*.deb"`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := loadConfigWithPrecedence(cmd); err != nil {
			return fmt.Errorf("config error: %w", err)
		}
		if err := requireWritableStorage(cmd.Name()); err != nil {
			return err
		}

		if uploadNoReindex || uploadDryRun {
			normalizeReadOnlyConfig(cfg)
		} else {
			normalizeAndLogConfig(cmd, cfg)
		}

		ctx := cmd.Context()
		if ctx == nil {
			ctx = context.Background()
		}

		slog.DebugContext(ctx, "Resolved upload command options",
			"paths", len(args),
			"codename", cfg.Codename,
			"component", cfg.Component,
			"overwrite", uploadOverwrite,
			"dryRun", uploadDryRun,
			"noReindex", uploadNoReindex,
			"raw", uploadRaw,
			"concurrency", uploadConcurrency,
			"json", uploadJSON,
		)

		backend, err := buildStorageBackend(ctx)
		if err != nil {
			return fmt.Errorf("storage backend error: %w", err)
		}
		defer closeStorageBackend(ctx, backend)

		uploader := repo.NewUploader(cfg, backend, buildSigner())
		report, uploadErr := uploader.Upload(ctx, repo.UploadOptions{
			Paths:       args,
			Raw:         uploadRaw,
			Overwrite:   uploadOverwrite,
			DryRun:      uploadDryRun,
			NoReindex:   uploadNoReindex,
			Concurrency: uploadConcurrency,
		})

		if report != nil {
			if renderErr := renderUploadReport(cmd.OutOrStdout(), report, uploadJSON); renderErr != nil {
				return fmt.Errorf("failed writing upload report: %w", renderErr)
			}
		}

		return uploadErr
	},
}

func renderUploadReport(w io.Writer, report *repo.UploadReport, asJSON bool) error {
	if asJSON {
		return writeJSON(w, report)
	}

	if report.DryRun {
		if _, err := fmt.Fprintln(w, "DRY RUN (no files transferred, no metadata modified)"); err != nil {
			return err
		}
		for _, f := range report.Files {
			if _, err := fmt.Fprintf(w, "  [%s] %s -> %s (%d bytes)\n", f.Action, f.LocalPath, f.RemotePath, f.Size); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
	}

	if _, err := fmt.Fprintf(w, "Total files:    %d\n", report.Total); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Uploaded:       %d\n", report.Uploaded); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Overwritten:    %d\n", report.Overwritten); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Skipped:        %d\n", report.Skipped); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Failed:         %d\n", report.Failed); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Bytes uploaded: %d\n", report.BytesUploaded); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Reindexed:      %t\n", report.Reindexed); err != nil {
		return err
	}

	if len(report.Errors) > 0 {
		if _, err := fmt.Fprintf(w, "\nErrors (%d):\n", len(report.Errors)); err != nil {
			return err
		}
		for _, errMsg := range report.Errors {
			if _, err := fmt.Fprintf(w, "  - %s\n", errMsg); err != nil {
				return err
			}
		}
	}

	return nil
}

func init() {
	uploadCmd.Flags().BoolVar(&uploadOverwrite, "overwrite", false, "Allow replacing existing files in remote storage")
	uploadCmd.Flags().BoolVar(&uploadDryRun, "dry-run", false, "Simulate upload and show affected files without transferring bytes")
	uploadCmd.Flags().BoolVar(&uploadNoReindex, "no-reindex", false, "Skip rebuilding/updating package index and Release manifest after upload")
	uploadCmd.Flags().BoolVar(&uploadRaw, "raw", false, "Mirror local directory structure directly to the remote prefix")
	uploadCmd.Flags().IntVar(&uploadConcurrency, "concurrency", repo.DefaultUploadConcurrency, "Number of parallel upload workers")
	uploadCmd.Flags().BoolVar(&uploadJSON, "json", false, "Output upload summary report in JSON format")
	rootCmd.AddCommand(uploadCmd)
}
