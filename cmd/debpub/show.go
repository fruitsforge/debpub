package cmd

import (
	"github.com/spf13/cobra"

	"github.com/fruitsforge/debpub/internal/repo"
)

var (
	showArch string
	showJSON bool
)

var showCmd = &cobra.Command{
	Use:   "show <package-name> [version]",
	Short: "Show full metadata for a Debian package",
	Long: `Displays the full Debian control stanza (including Dependencies, Description,
Homepage, Maintainer, and Checksums) for a specific package in the repository.

If [version] is omitted, the highest Debian version per architecture is shown.

Examples:
  debpub show my-app -c bookworm --dir ./repo
  debpub show my-app 1.2.3 -c bookworm --arch amd64 --dir ./repo
  debpub show my-app -c bookworm --dir ./repo --json`,
	Args: cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, querier, cleanup, err := initQueryRunner(cmd)
		if err != nil {
			return err
		}
		defer cleanup()

		version := ""
		if len(args) == 2 {
			version = args[1]
		}

		stanzas, err := querier.ShowPackage(ctx, repo.ShowOptions{
			Codename:     cfg.Codename,
			Component:    cfg.Component,
			Architecture: showArch,
			Package:      args[0],
			Version:      version,
		})
		if err != nil {
			return err
		}

		if showJSON {
			return writeJSON(cmd.OutOrStdout(), stanzas)
		}

		return writePackageStanzas(cmd.OutOrStdout(), stanzas)
	},
}

func init() {
	showCmd.Flags().StringVar(&showArch, "arch", "", "Filter package by architecture (e.g. amd64)")
	showCmd.Flags().BoolVar(&showJSON, "json", false, "Output package metadata as structured JSON")
	rootCmd.AddCommand(showCmd)
}
