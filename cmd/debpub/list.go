package cmd

import (
	"github.com/spf13/cobra"

	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/repo"
)

var (
	listArch    string
	listPattern string
	listJSON    bool
)

var listCmd = &cobra.Command{
	Use:   "list [flags]",
	Short: "List packages in the Debian repository",
	Long: `Lists packages stored in the Debian repository for the specified codename,
component, and optional architecture or name pattern.

Examples:
  debpub list -c bookworm --dir ./repo
  debpub list -c bookworm --component main --arch amd64 --pattern "lib*"
  debpub list -c bookworm --bucket my-deb-repo --json`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, querier, cleanup, err := initQueryRunner(cmd)
		if err != nil {
			return err
		}
		defer cleanup()

		stanzas, err := querier.ListPackages(ctx, repo.ListOptions{
			Codename:     cfg.Codename,
			Component:    cfg.Component,
			Architecture: listArch,
			Pattern:      listPattern,
		})
		if err != nil {
			return err
		}

		if listJSON {
			if stanzas == nil {
				stanzas = make([]*debian.PackageStanza, 0)
			}
			return writeJSON(cmd.OutOrStdout(), stanzas)
		}

		return writePackageTable(cmd.OutOrStdout(), stanzas)
	},
}

func init() {
	listCmd.Flags().StringVar(&listArch, "arch", "", "Filter packages by architecture (e.g. amd64)")
	listCmd.Flags().StringVar(&listPattern, "pattern", "", "Filter packages by name using a glob or regular expression")
	listCmd.Flags().BoolVar(&listJSON, "json", false, "Output package metadata as structured JSON")
	rootCmd.AddCommand(listCmd)
}
