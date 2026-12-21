package cmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/repo"
)

var publishCmd = &cobra.Command{
	Use:   "publish [flags] <file.deb|pattern|directory...>",
	Short: "Publish one or more Debian packages to the repository",
	Long: `Publishes Debian (.deb, .udeb, .ddeb) packages to the target repository using the 4-phase staged upload protocol:
1. Upload package binaries to pool/
2. Generate and upload index files (Packages, Packages.gz, Packages.bz2, Packages.xz)
3. Activate release manifest (Release, Release.gpg, InRelease)
4. Release distributed lock

Positional arguments can be:
- One or more individual .deb file paths:
    debpub publish -c stable ./pkg1.deb ./pkg2.deb
- Wildcard/glob patterns (evaluated directly or shell-expanded):
    debpub publish -c stable "./dist/*.deb"
- Directories (scanned recursively for .deb, .udeb, and .ddeb packages):
    debpub publish -c stable ./build-output/`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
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

		debFiles, err := debian.CollectDebFiles(args)
		if err != nil {
			return fmt.Errorf("package collection error: %w", err)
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

		publisher := repo.NewPublisher(cfg, backend, buildSigner())
		return publisher.PublishDebFiles(ctx, debFiles)
	},
}

func init() {
	rootCmd.AddCommand(publishCmd)
}
