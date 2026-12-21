package cmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/fruitsforge/debpub/internal/repo"
)

var (
	copyToCodename  string
	copyToComponent string
	copyVersion     string
	copyArch        string
)

var copyCmd = &cobra.Command{
	Use:   "copy [flags] <package>",
	Short: "Copy or promote a package between codenames or components",
	Long: `Copies or promotes a Debian package from one codename/component to another
without re-uploading the package binary in pool/.

Locates the package stanza in the source Packages index, merges it into the target
codename/component Packages index (reusing the existing Filename in pool/), rebuilds
the compressed target indices, and activates the target Release manifest.

Examples:
  debpub copy my-app -c bookworm-test --to-codename bookworm
  debpub copy my-app -c unstable --to-codename stable --to-component main --version 1.2.3 --arch amd64`,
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
		if copyToCodename == "" {
			return errors.New("missing required --to-codename")
		}

		// Default target Suite to destination codename rather than source codename when unset.
		if cfg.Suite == "" {
			cfg.Suite = copyToCodename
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

		targetComponent := copyToComponent
		if targetComponent == "" {
			targetComponent = cfg.Component
		}

		copier := repo.NewCopier(cfg, backend, buildSigner())
		_, err = copier.CopyPackage(ctx, repo.CopyOptions{
			Package:       args[0],
			FromCodename:  cfg.Codename,
			FromComponent: cfg.Component,
			ToCodename:    copyToCodename,
			ToComponent:   targetComponent,
			Version:       copyVersion,
			Architecture:  copyArch,
		})
		return err
	},
}

func init() {
	copyCmd.Flags().StringVar(&copyToCodename, "to-codename", "", "Destination distribution codename (required)")
	copyCmd.Flags().StringVar(&copyToComponent, "to-component", "", "Destination component (defaults to source component)")
	copyCmd.Flags().StringVar(&copyVersion, "version", "", "Specific version to copy (defaults to latest)")
	copyCmd.Flags().StringVar(&copyArch, "arch", "", "Specific architecture to copy (defaults to all architectures)")
	rootCmd.AddCommand(copyCmd)
}
