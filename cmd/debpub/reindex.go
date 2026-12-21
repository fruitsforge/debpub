package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"

	"github.com/spf13/cobra"

	"github.com/fruitsforge/debpub/internal/repo"
)

var (
	reindexAllComponents bool
	reindexDryRun        bool
)

var reindexCmd = &cobra.Command{
	Use:   "reindex [flags]",
	Short: "Regenerate repository Packages indices and Release manifest from pool/",
	Long: `Rebuilds Debian repository metadata (Packages, Packages.gz, Packages.bz2, Packages.xz,
Release, and optional GPG-signed Release.gpg / InRelease) from scratch by scanning
all .deb, .udeb, and .ddeb binary packages currently present in pool/.

By default, reindexes only the configured component (-m main) while preserving untouched
components in Release. Pass --all-components to scan and rebuild all components under pool/.
Pass --dry-run to print the generated Packages and Release content to stdout without uploading.

Examples:
  debpub reindex --dir /var/www/repos/apt -c bookworm
  debpub reindex --storage s3 -b my-repo -c bookworm --all-components --sign -k <key-id>
  debpub reindex --dir /var/www/repos/apt -c bookworm --dry-run`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if err := loadConfigWithPrecedence(cmd); err != nil {
			return fmt.Errorf("config error: %w", err)
		}
		if err := requireWritableStorage(cmd.Name()); err != nil {
			return err
		}

		normalizeAndLogConfig(cmd, cfg)

		if cfg.Codename == "" {
			return errors.New("missing required --codename (-c) or codename in config file")
		}

		ctx := cmd.Context()
		if ctx == nil {
			ctx = context.Background()
		}

		backend, err := buildStorageBackend(ctx)
		if err != nil {
			return fmt.Errorf("storage backend error: %w", err)
		}
		defer closeStorageBackend(ctx, backend)

		reindexer := repo.NewReindexer(cfg, backend, buildSigner())
		res, err := reindexer.Reindex(ctx, repo.ReindexOptions{
			AllComponents: reindexAllComponents,
			DryRun:        reindexDryRun,
		})
		if err != nil {
			return err
		}

		if reindexDryRun {
			if err := renderReindexDryRun(cmd.OutOrStdout(), res); err != nil {
				return fmt.Errorf("failed writing dry-run output: %w", err)
			}
		}

		return nil
	},
}

func renderReindexDryRun(w io.Writer, res *repo.ReindexResult) error {
	for _, idx := range res.Indices {
		if _, err := fmt.Fprintf(w, "# %s\n", idx.Path); err != nil {
			return err
		}
		if _, err := w.Write(idx.Content); err != nil {
			return err
		}
		if len(idx.Content) > 0 && idx.Content[len(idx.Content)-1] != '\n' {
			if _, err := io.WriteString(w, "\n"); err != nil {
				return err
			}
		}
	}

	releasePath := path.Join("dists", res.Codename, "Release")
	if _, err := fmt.Fprintf(w, "# %s\n", releasePath); err != nil {
		return err
	}
	if _, err := w.Write(res.Release); err != nil {
		return err
	}
	return nil
}

func init() {
	reindexCmd.Flags().BoolVar(&reindexAllComponents, "all-components", false, "Reindex all components found in pool/ instead of just -m <component>")
	reindexCmd.Flags().BoolVar(&reindexDryRun, "dry-run", false, "Output generated index content without uploading")
	rootCmd.AddCommand(reindexCmd)
}
