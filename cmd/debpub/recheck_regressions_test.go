package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/fruitsforge/debpub/internal/config"
)

func TestConfirmActionRespectsContextCancellation(t *testing.T) {
	pr, pw := io.Pipe()
	defer func() {
		_ = pw.Close()
		_ = pr.Close()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	var out bytes.Buffer

	done := make(chan error, 1)
	go func() {
		_, err := confirmAction(ctx, pr, &out, "Proceed? [y/N]: ")
		done <- err
	}()

	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("confirmAction err = %v, want context.Canceled", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("confirmAction hung after context cancellation")
	}
}

func TestSFTPKnownHostsPrecedenceOverInsecureConfig(t *testing.T) {
	origCfg := cfg
	origConfigFile := configFile
	defer func() {
		cfg = origCfg
		configFile = origConfigFile
	}()

	cfgPath := filepath.Join(t.TempDir(), "debpub.json")
	cfgJSON := `{"storage":"sftp","sftp":{"host":"example.com","insecure_ignore_host_key":true}}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg = config.DefaultConfig()
	configFile = cfgPath

	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().StringVar(&cfg.Storage, "storage", cfg.Storage, "")
	cmd.Flags().StringVar(&cfg.Codename, "codename", "", "")
	cmd.Flags().StringVar(&cfg.Component, "component", cfg.Component, "")
	cmd.Flags().StringVar(&cfg.LocalDir, "dir", cfg.LocalDir, "")
	cmd.Flags().StringVar(&cfg.Bucket, "bucket", "", "")
	cmd.Flags().StringVar(&cfg.Prefix, "prefix", "", "")
	cmd.Flags().StringVar(&cfg.S3Endpoint, "s3-endpoint", "", "")
	cmd.Flags().BoolVar(&cfg.S3ForcePathStyle, "s3-force-path-style", false, "")
	cmd.Flags().BoolVar(&cfg.S3LegacyLocking, "s3-legacy-locking", false, "")
	cmd.Flags().StringVar(&cfg.S3Profile, "s3-profile", "", "")
	cmd.Flags().StringVar(&cfg.S3Region, "s3-region", "", "")
	cmd.Flags().StringVar(&cfg.SFTPHost, "sftp-host", "", "")
	cmd.Flags().IntVar(&cfg.SFTPPort, "sftp-port", cfg.SFTPPort, "")
	cmd.Flags().StringVar(&cfg.SFTPUser, "sftp-user", "", "")
	cmd.Flags().StringVar(&cfg.SFTPPassword, "sftp-password", "", "")
	cmd.Flags().StringVar(&cfg.SFTPKeyPath, "sftp-key", "", "")
	cmd.Flags().StringVar(&cfg.SFTPKnownHosts, "sftp-known-hosts", "", "")
	cmd.Flags().BoolVar(&cfg.SFTPInsecureIgnoreHostKey, "sftp-insecure-ignore-host-key", false, "")
	cmd.Flags().BoolVar(&cfg.LockEnabled, "lock", cfg.LockEnabled, "")
	cmd.Flags().DurationVar(&cfg.LockTimeout, "lock-timeout", cfg.LockTimeout, "")
	cmd.Flags().DurationVar(&cfg.LockTTL, "lock-ttl", cfg.LockTTL, "")
	cmd.Flags().StringVar(&cfg.Origin, "origin", "", "")
	cmd.Flags().StringVar(&cfg.Label, "label", "", "")
	cmd.Flags().StringVar(&cfg.Suite, "suite", "", "")
	cmd.Flags().StringVar(&cfg.Description, "description", "", "")
	cmd.Flags().BoolVar(&cfg.PreserveVersions, "preserve-versions", cfg.PreserveVersions, "")
	cmd.Flags().BoolVar(&cfg.Sign, "sign", false, "")
	cmd.Flags().StringVar(&cfg.GPGKey, "gpg-key", "", "")
	cmd.Flags().StringVar(&cfg.GPGPassphrase, "gpg-passphrase", "", "")
	cmd.Flags().IntVar(&cfg.ServerPort, "server-port", cfg.ServerPort, "")
	cmd.Flags().StringVar(&cfg.ServerBind, "server-bind", cfg.ServerBind, "")
	cmd.Flags().StringVar(&cfg.ServerTLSCert, "server-tls-cert", "", "")
	cmd.Flags().StringVar(&cfg.ServerTLSKey, "server-tls-key", "", "")

	if err := cmd.Flags().Set("sftp-known-hosts", "/etc/ssh/known_hosts"); err != nil {
		t.Fatalf("set flag: %v", err)
	}
	if err := loadConfigWithPrecedence(cmd); err != nil {
		t.Fatalf("loadConfigWithPrecedence: %v", err)
	}
	if cfg.SFTPKnownHosts != "/etc/ssh/known_hosts" {
		t.Errorf("SFTPKnownHosts = %q, want /etc/ssh/known_hosts", cfg.SFTPKnownHosts)
	}
	if cfg.SFTPInsecureIgnoreHostKey {
		t.Error("SFTPInsecureIgnoreHostKey = true, want false when --sftp-known-hosts is set")
	}
}
