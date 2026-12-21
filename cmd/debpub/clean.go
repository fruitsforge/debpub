package cmd

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/spf13/cobra"

	"github.com/fruitsforge/debpub/internal/logging"
	"github.com/fruitsforge/debpub/internal/repo"
)

var (
	cleanDryRun bool
	cleanYes    bool
)

var cleanCmd = &cobra.Command{
	Use:     "clean [flags]",
	Aliases: []string{"gc", "prune"},
	Short:   "Garbage collect unreferenced .deb files from pool/",
	Long: `Scans all Packages indices across every active distribution codename and component
under dists/, identifies orphaned Debian package files (.deb, .udeb, .ddeb) in pool/
that are no longer referenced anywhere, and deletes them under distributed lock.

Pass --dry-run to report orphaned files and total reclaimable storage size without
deleting anything or acquiring locks.

Examples:
  debpub clean --dir /var/www/repos/apt --dry-run
  debpub gc --storage s3 -b my-repo -y
  debpub prune --config debpub.json`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if err := loadConfigWithPrecedence(cmd); err != nil {
			return fmt.Errorf("config error: %w", err)
		}
		if err := requireWritableStorage(cmd.Name()); err != nil {
			return err
		}

		normalizeAndLogConfig(cmd, cfg)

		ctx := cmd.Context()
		if ctx == nil {
			ctx = context.Background()
		}

		backend, err := buildStorageBackend(ctx)
		if err != nil {
			return fmt.Errorf("storage backend error: %w", err)
		}
		defer closeStorageBackend(ctx, backend)

		logging.Trace(ctx, "Prepared clean command options",
			"dryRun", cleanDryRun,
			"yes", cleanYes,
		)

		cleaner := repo.NewCleaner(cfg, backend)
		out := cmd.OutOrStdout()
		errOut := cmd.ErrOrStderr()

		if cleanDryRun {
			res, err := cleaner.Clean(ctx, repo.CleanOptions{DryRun: true})
			if err != nil {
				return err
			}
			if len(res.Orphans) == 0 {
				_, err := fmt.Fprintln(out, "No orphaned files found in pool/.")
				return err
			}
			if err := writeOrphanTable(out, res.Orphans); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(out, "\nDry run: would delete %d orphaned file(s) and reclaim %s (%d bytes).\n",
				len(res.Orphans), formatByteSize(res.TotalBytes), res.TotalBytes); err != nil {
				return err
			}
			slog.DebugContext(ctx, "Clean command finished",
				"orphans", len(res.Orphans),
				"reclaimableBytes", res.TotalBytes,
				"dryRun", true,
			)
			return nil
		}

		cleanOpts := repo.CleanOptions{DryRun: false}
		if !cleanYes {
			plan, err := cleaner.PlanClean(ctx)
			if err != nil {
				return err
			}
			if len(plan.Orphans) == 0 {
				_, err := fmt.Fprintln(out, "No orphaned files found in pool/.")
				return err
			}

			if _, err := fmt.Fprintln(errOut, "The following orphaned file(s) in pool/ will be permanently deleted:"); err != nil {
				return err
			}
			if err := writeOrphanTable(errOut, plan.Orphans); err != nil {
				return err
			}

			prompt := fmt.Sprintf("Proceed with deleting %d orphaned file(s) (%s)? [y/N]: ",
				len(plan.Orphans), formatByteSize(plan.TotalBytes))
			confirmed, err := confirmAction(ctx, cmd.InOrStdin(), errOut, prompt)
			if err != nil {
				return fmt.Errorf("confirmation prompt failed: %w", err)
			}
			if !confirmed {
				slog.InfoContext(ctx, "Pool cleanup cancelled by user")
				_, _ = fmt.Fprintln(errOut, "Cleanup cancelled.")
				return nil
			}

			allowed := make([]string, 0, len(plan.Orphans))
			for _, o := range plan.Orphans {
				allowed = append(allowed, o.Path)
			}
			cleanOpts.AllowedPaths = allowed
		}

		res, err := cleaner.Clean(ctx, cleanOpts)
		if err != nil {
			return err
		}

		if len(res.DeletedFiles) == 0 {
			if _, err := fmt.Fprintln(out, "No orphaned files found in pool/."); err != nil {
				return err
			}
		} else {
			if _, err := fmt.Fprintf(out, "Cleaned %d orphaned file(s) from pool/, reclaimed %s (%d bytes).\n",
				len(res.DeletedFiles), formatByteSize(res.ReclaimedBytes), res.ReclaimedBytes); err != nil {
				return err
			}
		}

		slog.DebugContext(ctx, "Clean command finished",
			"deleted", len(res.DeletedFiles),
			"reclaimedBytes", res.ReclaimedBytes,
			"dryRun", false,
		)
		return nil
	},
}

func init() {
	cleanCmd.Flags().BoolVar(&cleanDryRun, "dry-run", false, "Report unreferenced files and total reclaimable bytes without deleting")
	cleanCmd.Flags().BoolVarP(&cleanYes, "yes", "y", false, "Non-interactive confirmation (skip confirmation prompt)")
	rootCmd.AddCommand(cleanCmd)
}
