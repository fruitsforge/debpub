package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/logging"
	"github.com/fruitsforge/debpub/internal/version"
)

var (
	configFile string
	verbosity  int
	cfg        *config.Config

	rootCmd = &cobra.Command{
		Use:           "debpub",
		Version:       version.Version,
		SilenceErrors: true,
		Short:         "debpub is a modern, high-performance stateless Debian repository publishing tool",
		Long: `debpub is a stateless Debian repository management and publishing tool in Go.
It supports distributed locking on AWS S3 (and S3-compatible backends), SFTP,
and local filesystems, generating gzip, bzip2, and xz compressed indices,
and dual manifest formats (InRelease and Release.gpg).`,
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			slog.SetDefault(logging.NewLogger(cmd.ErrOrStderr(), verbosity))
		},
	}
)

const bannerHelpTemplate = `{{banner}}

{{with or .Long .Short}}{{. | trimTrailingWhitespaces}}

{{end}}{{if or .Runnable .HasSubCommands}}{{.UsageString}}{{end}}`

const bannerUsageTemplate = `{{if .Runnable}}Usage:
  {{.UseLine}}{{end}}{{if .HasAvailableSubCommands}}

Available Commands:{{range .Commands}}{{if (or .IsAvailableCommand (eq .Name "help"))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}

Flags:
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasAvailableInheritedFlags}}

Global Flags:
{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{if .HasHelpSubCommands}}

Additional help topics:{{range .Commands}}{{if .IsAdditionalHelpTopicCommand}}
  {{rpad .CommandPath .CommandPathPadding}} {{.Short}}{{end}}{{end}}{{end}}{{if .HasAvailableSubCommands}}

Use "{{.CommandPath}} [command] --help" for more information about a command.{{end}}
`

// Execute runs the debpub CLI command hierarchy with OS signal cancellation.
func Execute() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := rootCmd.ExecuteContext(ctx)
	stop()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func init() {
	cobra.AddTemplateFunc("banner", version.Header)
	rootCmd.SetHelpTemplate(bannerHelpTemplate)
	rootCmd.SetUsageTemplate(bannerUsageTemplate)

	cfg = config.DefaultConfig()

	rootCmd.PersistentFlags().StringVar(&configFile, "config", "", "Path to debpub.json configuration file")
	rootCmd.PersistentFlags().CountVarP(&verbosity, "verbose", "v", "Increase logging verbosity (-v debug, -vv trace with source, -vvv include SDK/transport diagnostics)")
	rootCmd.PersistentFlags().StringVar(&cfg.Storage, "storage", cfg.Storage, "Storage backend: s3, sftp, file, http")
	rootCmd.PersistentFlags().StringVarP(&cfg.Codename, "codename", "c", "", "Debian distribution codename (e.g. stable, bookworm, jammy)")
	rootCmd.PersistentFlags().StringVarP(&cfg.Component, "component", "m", cfg.Component, "Debian repository component (e.g. main, contrib, non-free)")
	rootCmd.PersistentFlags().StringVar(&cfg.LocalDir, "dir", cfg.LocalDir, "Local repository directory path when using file storage")

	// S3 Flags
	rootCmd.PersistentFlags().StringVarP(&cfg.Bucket, "bucket", "b", "", "AWS S3 bucket name")
	rootCmd.PersistentFlags().StringVar(&cfg.Prefix, "prefix", "", "S3 or remote directory path prefix")
	rootCmd.PersistentFlags().StringVar(&cfg.S3Endpoint, "s3-endpoint", "", "Custom S3 endpoint URL (for MinIO, Wasabi, Ceph, R2)")
	rootCmd.PersistentFlags().BoolVar(&cfg.S3ForcePathStyle, "s3-force-path-style", false, "Force path-style S3 URLs (e.g. for MinIO)")
	rootCmd.PersistentFlags().BoolVar(&cfg.S3LegacyLocking, "s3-legacy-locking", false, "Use optimistic check-then-put locking instead of S3 conditional writes")
	rootCmd.PersistentFlags().StringVar(&cfg.S3Profile, "s3-profile", "", "AWS profile name to use for credentials and configuration")
	rootCmd.PersistentFlags().StringVar(&cfg.S3Region, "s3-region", "", "AWS region for S3 bucket (e.g. us-east-1, eu-central-1)")

	// SFTP Flags
	rootCmd.PersistentFlags().StringVar(&cfg.SFTPHost, "sftp-host", "", "SFTP server host")
	rootCmd.PersistentFlags().IntVar(&cfg.SFTPPort, "sftp-port", cfg.SFTPPort, "SFTP server port")
	rootCmd.PersistentFlags().StringVar(&cfg.SFTPUser, "sftp-user", "", "SFTP username (defaults to current system user if unset)")
	rootCmd.PersistentFlags().StringVar(&cfg.SFTPPassword, "sftp-password", "", "SFTP password")
	rootCmd.PersistentFlags().StringVar(&cfg.SFTPKeyPath, "sftp-key", "", "SFTP SSH private key file path")
	rootCmd.PersistentFlags().StringVar(&cfg.SFTPKnownHosts, "sftp-known-hosts", "", "Path to SSH known_hosts file for SFTP host key verification (defaults to ~/.ssh/known_hosts)")
	rootCmd.PersistentFlags().BoolVar(&cfg.SFTPInsecureIgnoreHostKey, "sftp-insecure-ignore-host-key", false, "Disable SSH host key verification for SFTP (insecure; for ephemeral CI/testing only)")

	// Lock Flags
	rootCmd.PersistentFlags().BoolVar(&cfg.LockEnabled, "lock", cfg.LockEnabled, "Enable distributed repository locking")
	rootCmd.PersistentFlags().Var(newFlexibleDurationValue(cfg.LockTimeout, &cfg.LockTimeout), "lock-timeout", "Maximum duration to wait for repository lock (accepts units like 2m, 120s or raw seconds like 120)")
	rootCmd.PersistentFlags().Var(newFlexibleDurationValue(cfg.LockTTL, &cfg.LockTTL), "lock-ttl", "Lock expiration TTL before being marked stale (accepts units like 3m, 180s or raw seconds like 180)")

	// Repository Metadata Flags
	rootCmd.PersistentFlags().StringVar(&cfg.Origin, "origin", "", "Debian repository Origin header")
	rootCmd.PersistentFlags().StringVar(&cfg.Label, "label", "", "Debian repository Label header")
	rootCmd.PersistentFlags().StringVar(&cfg.Suite, "suite", "", "Debian repository Suite header (defaults to codename if unset)")
	rootCmd.PersistentFlags().StringVar(&cfg.Description, "description", "", "Debian repository Description")
	rootCmd.PersistentFlags().BoolVar(&cfg.PreserveVersions, "preserve-versions", cfg.PreserveVersions, "Keep older versions of packages in index")

	// Signing Flags
	rootCmd.PersistentFlags().BoolVarP(&cfg.Sign, "sign", "s", false, "GPG sign Release manifest (generates Release.gpg and InRelease; auto-enabled if --gpg-key is provided)")
	rootCmd.PersistentFlags().StringVarP(&cfg.GPGKey, "gpg-key", "k", "", "GPG signing key ID or email")
	rootCmd.PersistentFlags().StringVar(&cfg.GPGPassphrase, "gpg-passphrase", "", "GPG key passphrase")
}

type flexibleDurationValue struct {
	target *time.Duration
}

func newFlexibleDurationValue(val time.Duration, target *time.Duration) *flexibleDurationValue {
	*target = val
	return &flexibleDurationValue{target: target}
}

func (d *flexibleDurationValue) Set(s string) error {
	v, err := config.ParseDurationFlexible(s)
	if err != nil {
		return err
	}
	*d.target = v
	return nil
}

func (d *flexibleDurationValue) Type() string {
	return "duration"
}

func (d *flexibleDurationValue) String() string {
	if d.target == nil {
		return "0s"
	}
	return config.FormatDurationDisplay(*d.target)
}

// loadConfigWithPrecedence merges --config debpub.json into cfg without overwriting CLI flags explicitly set by user.
func loadConfigWithPrecedence(cmd *cobra.Command) error {
	if configFile != "" {
		fileCfg := config.DefaultConfig()
		if err := config.LoadConfigFile(configFile, fileCfg); err != nil {
			return err
		}
		slog.Debug("Loaded configuration file", "path", configFile)

		// Apply file configuration only for flags that were NOT explicitly set on the command line
		applyStringIfNotChanged(cmd, "storage", &cfg.Storage, fileCfg.Storage)
		applyStringIfNotChanged(cmd, "codename", &cfg.Codename, fileCfg.Codename)
		applyStringIfNotChanged(cmd, "component", &cfg.Component, fileCfg.Component)
		applyStringIfNotChanged(cmd, "dir", &cfg.LocalDir, fileCfg.LocalDir)
		applyStringIfNotChanged(cmd, "url", &cfg.RepoURL, fileCfg.RepoURL)
		applyStringIfNotChanged(cmd, "cache-dir", &cfg.CacheDir, fileCfg.CacheDir)
		if !cmd.Flags().Changed("cache-ttl") {
			cfg.CacheTTL = fileCfg.CacheTTL
		}
		applyBoolIfNotChanged(cmd, "no-cache", &cfg.NoCache, fileCfg.NoCache)
		applyDurationIfNotChanged(cmd, "http-timeout", &cfg.HTTPTimeout, fileCfg.HTTPTimeout)
		applyStringIfNotChanged(cmd, "bucket", &cfg.Bucket, fileCfg.Bucket)
		applyStringIfNotChanged(cmd, "prefix", &cfg.Prefix, fileCfg.Prefix)
		applyStringIfNotChanged(cmd, "s3-endpoint", &cfg.S3Endpoint, fileCfg.S3Endpoint)
		applyBoolIfNotChanged(cmd, "s3-force-path-style", &cfg.S3ForcePathStyle, fileCfg.S3ForcePathStyle)
		applyBoolIfNotChanged(cmd, "s3-legacy-locking", &cfg.S3LegacyLocking, fileCfg.S3LegacyLocking)
		applyStringIfNotChanged(cmd, "s3-profile", &cfg.S3Profile, fileCfg.S3Profile)
		applyStringIfNotChanged(cmd, "s3-region", &cfg.S3Region, fileCfg.S3Region)
		applyStringIfNotChanged(cmd, "sftp-host", &cfg.SFTPHost, fileCfg.SFTPHost)
		applyIntIfNotChanged(cmd, "sftp-port", &cfg.SFTPPort, fileCfg.SFTPPort)
		applyStringIfNotChanged(cmd, "sftp-user", &cfg.SFTPUser, fileCfg.SFTPUser)
		applyStringIfNotChanged(cmd, "sftp-password", &cfg.SFTPPassword, fileCfg.SFTPPassword)
		applyStringIfNotChanged(cmd, "sftp-key", &cfg.SFTPKeyPath, fileCfg.SFTPKeyPath)
		applyStringIfNotChanged(cmd, "sftp-known-hosts", &cfg.SFTPKnownHosts, fileCfg.SFTPKnownHosts)
		applyBoolIfNotChanged(cmd, "sftp-insecure-ignore-host-key", &cfg.SFTPInsecureIgnoreHostKey, fileCfg.SFTPInsecureIgnoreHostKey)
		if cfg.SFTPKnownHosts != "" {
			cfg.SFTPInsecureIgnoreHostKey = false
		}
		applyBoolIfNotChanged(cmd, "lock", &cfg.LockEnabled, fileCfg.LockEnabled)
		applyDurationIfNotChanged(cmd, "lock-timeout", &cfg.LockTimeout, fileCfg.LockTimeout)
		applyDurationIfNotChanged(cmd, "lock-ttl", &cfg.LockTTL, fileCfg.LockTTL)
		applyStringIfNotChanged(cmd, "origin", &cfg.Origin, fileCfg.Origin)
		applyStringIfNotChanged(cmd, "label", &cfg.Label, fileCfg.Label)
		applyStringIfNotChanged(cmd, "suite", &cfg.Suite, fileCfg.Suite)
		applyStringIfNotChanged(cmd, "description", &cfg.Description, fileCfg.Description)
		applyBoolIfNotChanged(cmd, "preserve-versions", &cfg.PreserveVersions, fileCfg.PreserveVersions)
		applyBoolIfNotChanged(cmd, "sign", &cfg.Sign, fileCfg.Sign)
		if !cmd.Flags().Changed("sign") && fileCfg.SignExplicit {
			cfg.SignExplicit = true
		}
		applyStringIfNotChanged(cmd, "gpg-key", &cfg.GPGKey, fileCfg.GPGKey)
		applyStringIfNotChanged(cmd, "gpg-passphrase", &cfg.GPGPassphrase, fileCfg.GPGPassphrase)
		applyIntIfNotChanged(cmd, "server-port", &cfg.ServerPort, fileCfg.ServerPort)
		applyStringIfNotChanged(cmd, "server-bind", &cfg.ServerBind, fileCfg.ServerBind)
		applyStringIfNotChanged(cmd, "server-tls-cert", &cfg.ServerTLSCert, fileCfg.ServerTLSCert)
		applyStringIfNotChanged(cmd, "server-tls-key", &cfg.ServerTLSKey, fileCfg.ServerTLSKey)

		if len(fileCfg.Architectures) > 0 {
			cfg.Architectures = slices.Clone(fileCfg.Architectures)
		}
		if len(fileCfg.GPGExtraArgs) > 0 {
			cfg.GPGExtraArgs = slices.Clone(fileCfg.GPGExtraArgs)
		}
		maps.Copy(cfg.ExtraMetadata, fileCfg.ExtraMetadata)
	}

	// Auto-select read-only HTTP storage backend when --url / http.url is provided
	// and --storage was not explicitly overridden to another backend.
	if cfg.RepoURL != "" && !cmd.Flags().Changed("storage") && cfg.Storage == config.DefaultStorage {
		cfg.Storage = "http"
	}

	return nil
}

func applyStringIfNotChanged(cmd *cobra.Command, flagName string, target *string, fileVal string) {
	if fileVal != "" && !cmd.Flags().Changed(flagName) {
		*target = fileVal
	}
}

func applyBoolIfNotChanged(cmd *cobra.Command, flagName string, target *bool, fileVal bool) {
	if !cmd.Flags().Changed(flagName) {
		*target = fileVal
	}
}

func applyIntIfNotChanged(cmd *cobra.Command, flagName string, target *int, fileVal int) {
	if fileVal != 0 && !cmd.Flags().Changed(flagName) {
		*target = fileVal
	}
}

func applyDurationIfNotChanged(cmd *cobra.Command, flagName string, target *time.Duration, fileVal time.Duration) {
	if fileVal > 0 && !cmd.Flags().Changed(flagName) {
		*target = fileVal
	}
}
