package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/spf13/cobra"

	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/logging"
	"github.com/fruitsforge/debpub/internal/repo"
)

var (
	removeVersion string
	removeArch    string
	removePurge   bool
	removeYes     bool
)

var removeCmd = &cobra.Command{
	Use:     "remove [flags] <package-name>",
	Aliases: []string{"delete", "rm"},
	Short:   "Remove a package from the Debian repository",
	Long: `Removes one or more versions of a Debian package from the target distribution
Packages index, recompresses the affected indices, and activates a new Release /
InRelease manifest under distributed lock.

When --purge is set, removed .deb binaries in pool/ are also deleted if no other
distribution, component, or architecture in the repository references them.

Examples:
  debpub remove my-app -c bookworm --version 1.2.3 --arch amd64
  debpub remove my-app -c bookworm --purge -y
  debpub rm my-app -c bookworm -m contrib --version 1.0.0 --purge`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := loadConfigWithPrecedence(cmd); err != nil {
			return fmt.Errorf("config error: %w", err)
		}
		if err := requireWritableStorage(cmd.Name()); err != nil {
			return err
		}

		if cfg.Codename == "" {
			return errors.New("missing required --codename (-c) or codename in config file")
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

		opts := repo.RemoveOptions{
			Package:      args[0],
			Codename:     cfg.Codename,
			Component:    cfg.Component,
			Version:      removeVersion,
			Architecture: removeArch,
			Purge:        removePurge,
		}
		logging.Trace(ctx, "Prepared remove command options",
			"package", opts.Package,
			"codename", opts.Codename,
			"component", opts.Component,
			"version", opts.Version,
			"arch", opts.Architecture,
			"purge", opts.Purge,
			"yes", removeYes,
		)

		remover := repo.NewRemover(cfg, backend, buildSigner())

		if !removeYes {
			planned, err := remover.PlanRemoveTargets(ctx, opts)
			if err != nil {
				return err
			}

			plannedStanzas := make([]*debian.PackageStanza, 0, len(planned))
			allowed := make([]repo.RemoveTarget, 0, len(planned))
			for _, p := range planned {
				plannedStanzas = append(plannedStanzas, p.Stanza)
				allowed = append(allowed, p.Target)
			}

			errOut := cmd.ErrOrStderr()
			if _, err := fmt.Fprintf(errOut, "The following package stanza(s) will be removed from %s/%s:\n", opts.Codename, opts.Component); err != nil {
				return err
			}
			if err := writePackageTable(errOut, plannedStanzas); err != nil {
				return err
			}
			if opts.Purge {
				if _, err := fmt.Fprintln(errOut, "Unreferenced .deb binaries in pool/ will also be purged."); err != nil {
					return err
				}
			}

			confirmed, err := confirmAction(ctx, cmd.InOrStdin(), errOut, "Proceed with removal? [y/N]: ")
			if err != nil {
				return fmt.Errorf("confirmation prompt failed: %w", err)
			}
			if !confirmed {
				slog.InfoContext(ctx, "Package removal cancelled by user", "package", opts.Package)
				_, _ = fmt.Fprintln(errOut, "Removal cancelled.")
				return nil
			}

			opts.AllowedTargets = allowed
		}

		res, err := remover.RemovePackage(ctx, opts)
		if err != nil {
			return err
		}

		out := cmd.OutOrStdout()
		if _, err := fmt.Fprintf(out, "Removed %d package stanza(s) for %q from %s/%s.\n",
			len(res.Removed), opts.Package, opts.Codename, opts.Component); err != nil {
			return err
		}
		if opts.Purge {
			if _, err := fmt.Fprintf(out, "Pool cleanup: purged %d file(s), retained %d referenced file(s).\n",
				len(res.PurgedFiles), len(res.RetainedFiles)); err != nil {
				return err
			}
		}

		slog.DebugContext(ctx, "Remove command finished",
			"removed", len(res.Removed),
			"purged", len(res.PurgedFiles),
			"retained", len(res.RetainedFiles),
		)
		return nil
	},
}

func init() {
	removeCmd.Flags().StringVar(&removeVersion, "version", "", "Specific package version to delete (if omitted, removes all versions)")
	removeCmd.Flags().StringVar(&removeArch, "arch", "", "Specific architecture to remove (defaults to all architectures)")
	removeCmd.Flags().BoolVar(&removePurge, "purge", false, "Also remove binary .deb file(s) from pool/ if unreferenced")
	removeCmd.Flags().BoolVarP(&removeYes, "yes", "y", false, "Non-interactive confirmation (skip confirmation prompt)")
	rootCmd.AddCommand(removeCmd)
}
