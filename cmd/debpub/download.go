package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/spf13/cobra"

	"debpub/internal/repo"
)

var (
	downloadDest         string
	downloadAll          bool
	downloadFromIndex    bool
	downloadInclude      string
	downloadExclude      string
	downloadSkipExisting bool
	downloadOverwrite    bool
	downloadFlatten      bool
	downloadVerify       bool
	downloadConcurrency  int
	downloadJSON         bool
)

var downloadCmd = &cobra.Command{
	Use:     "download [flags] [dest]",
	Aliases: []string{"pull", "get"},
	Short:   "Download raw packages or repository files locally from storage",
	Long: `Downloads .deb/.udeb/.ddeb packages and/or complete directory trees directly from
configured storage (S3, SFTP, or local directory) without requiring a valid Packages index.

Target gathering modes:
  - Default (pool scan): Enumerates all .deb, .udeb, and .ddeb files under pool/.
  - --all: Downloads everything under the repository prefix (including dists/ and metadata).
  - --from-index: Parses Packages indices for --codename/--component and downloads only referenced packages.
  - --include / --exclude: Filters targets using Go regular expressions (composable with any mode).

Examples:
  debpub download --storage s3 -b my-repo --dest ./backup
  debpub pull --storage s3 -b my-repo ./local-pool --flatten --concurrency 8
  debpub get --config debpub.json --all --dest ./cold-backup
  debpub download --dir ./repo -c bookworm --from-index --verify --dest ./out
  debpub download --dir ./repo --include 'amd64\.deb$' --exclude 'dbgsym' --dest ./amd64`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := loadConfigWithPrecedence(cmd); err != nil {
			return fmt.Errorf("config error: %w", err)
		}

		dest, err := resolveDownloadDest(downloadDest, args)
		if err != nil {
			return err
		}

		normalizeReadOnlyConfig(cfg)

		ctx := cmd.Context()
		if ctx == nil {
			ctx = context.Background()
		}

		slog.DebugContext(ctx, "Resolved download command options",
			"dest", dest,
			"all", downloadAll,
			"fromIndex", downloadFromIndex,
			"codename", cfg.Codename,
			"component", cfg.Component,
			"include", downloadInclude,
			"exclude", downloadExclude,
			"skipExisting", downloadSkipExisting,
			"overwrite", downloadOverwrite,
			"flatten", downloadFlatten,
			"verify", downloadVerify,
			"concurrency", downloadConcurrency,
			"json", downloadJSON,
		)

		backend, err := buildStorageBackend(ctx)
		if err != nil {
			return fmt.Errorf("storage backend error: %w", err)
		}
		if closer, ok := backend.(io.Closer); ok {
			defer func() { _ = closer.Close() }()
		}

		downloader := repo.NewDownloader(backend)
		report, dlErr := downloader.Download(ctx, repo.DownloadOptions{
			DestDir:      dest,
			All:          downloadAll,
			FromIndex:    downloadFromIndex,
			Codename:     cfg.Codename,
			Component:    cfg.Component,
			Include:      downloadInclude,
			Exclude:      downloadExclude,
			SkipExisting: downloadSkipExisting,
			Overwrite:    downloadOverwrite,
			Flatten:      downloadFlatten,
			Verify:       downloadVerify,
			Concurrency:  downloadConcurrency,
		})

		if report != nil {
			if renderErr := renderDownloadReport(cmd.OutOrStdout(), report, downloadJSON); renderErr != nil {
				return fmt.Errorf("failed writing download report: %w", renderErr)
			}
		}

		return dlErr
	},
}

func resolveDownloadDest(flagDest string, args []string) (string, error) {
	flagDest = strings.TrimSpace(flagDest)
	var argDest string
	if len(args) > 0 {
		argDest = strings.TrimSpace(args[0])
	}

	if flagDest != "" && argDest != "" && flagDest != argDest {
		return "", fmt.Errorf("conflicting destinations specified via --dest (%q) and positional argument (%q)", flagDest, argDest)
	}
	if flagDest != "" {
		return flagDest, nil
	}
	if argDest != "" {
		return argDest, nil
	}
	return "", errors.New("missing required destination directory (pass --dest <dir> or positional <dir>)")
}

func renderDownloadReport(w io.Writer, report *repo.DownloadReport, asJSON bool) error {
	if asJSON {
		return writeJSON(w, report)
	}

	if _, err := fmt.Fprintf(w, "Total files:      %d\n", report.Total); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Downloaded:       %d\n", report.Downloaded); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Skipped:          %d\n", report.Skipped); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Verified:         %d\n", report.Verified); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Failed:           %d\n", report.Failed); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Bytes downloaded: %d\n", report.BytesDownloaded); err != nil {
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
	downloadCmd.Flags().StringVar(&downloadDest, "dest", "", "Local destination directory (required unless passed as positional argument)")
	downloadCmd.Flags().BoolVar(&downloadAll, "all", false, "Download entire repository tree including dists/ and metadata")
	downloadCmd.Flags().BoolVar(&downloadFromIndex, "from-index", false, "Parse Packages index and download only referenced packages for --codename/--component")
	downloadCmd.Flags().StringVar(&downloadInclude, "include", "", "Include only files whose remote path matches this regular expression")
	downloadCmd.Flags().StringVar(&downloadExclude, "exclude", "", "Exclude files whose remote path matches this regular expression")
	downloadCmd.Flags().BoolVar(&downloadSkipExisting, "skip-existing", true, "Skip files that already exist locally (ignored when --overwrite is set)")
	downloadCmd.Flags().BoolVar(&downloadOverwrite, "overwrite", false, "Overwrite existing files locally")
	downloadCmd.Flags().BoolVar(&downloadFlatten, "flatten", false, "Save all downloaded packages into a flat destination directory")
	downloadCmd.Flags().BoolVar(&downloadVerify, "verify", false, "Verify checksums on download when index metadata is available")
	downloadCmd.Flags().IntVar(&downloadConcurrency, "concurrency", repo.DefaultDownloadConcurrency, "Number of concurrent file downloads")
	downloadCmd.Flags().BoolVar(&downloadJSON, "json", false, "Output download summary report in JSON format")
	rootCmd.AddCommand(downloadCmd)
}
