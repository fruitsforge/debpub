package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/testutil"
)

func resetReindexCmdState(t *testing.T) {
	t.Helper()
	*cfg = *config.DefaultConfig()
	configFile = ""
	reindexAllComponents = false
	reindexDryRun = false
}

func seedLocalPoolDeb(t *testing.T, repoDir, relPoolPath, pkg, version, arch string) {
	t.Helper()
	fullPath := filepath.Join(repoDir, filepath.FromSlash(relPoolPath))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", fullPath, err)
	}
	data := testutil.CreateTestDeb(t, testutil.DebOptions{
		Package:      pkg,
		Version:      version,
		Architecture: arch,
	})
	if err := os.WriteFile(fullPath, data, 0644); err != nil {
		t.Fatalf("write %s: %v", fullPath, err)
	}
}

func TestReindexCmdFlags(t *testing.T) {
	for _, flagName := range []string{"all-components", "dry-run"} {
		if reindexCmd.Flags().Lookup(flagName) == nil {
			t.Errorf("expected flag --%s to be registered on reindexCmd", flagName)
		}
	}
}

func TestReindexCmdMissingCodename(t *testing.T) {
	resetReindexCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = t.TempDir()
	cfg.Codename = ""

	if err := reindexCmd.RunE(reindexCmd, nil); err == nil {
		t.Fatal("expected error when --codename is missing, got nil")
	}
}

func TestReindexCmdEndToEndAndValidate(t *testing.T) {
	repoDir := t.TempDir()
	seedLocalPoolDeb(t, repoDir, "pool/main/a/alpha/alpha_1.0.0_amd64.deb", "alpha", "1.0.0", "amd64")
	seedLocalPoolDeb(t, repoDir, "pool/contrib/b/beta/beta_2.0.0_arm64.deb", "beta", "2.0.0", "arm64")

	t.Run("dry-run prints Packages and Release without writing dists", func(t *testing.T) {
		resetReindexCmdState(t)
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		cfg.Component = "main"
		cfg.LockEnabled = false
		reindexAllComponents = true
		reindexDryRun = true

		var stdout bytes.Buffer
		reindexCmd.SetOut(&stdout)
		t.Cleanup(func() { reindexCmd.SetOut(nil) })

		if err := reindexCmd.RunE(reindexCmd, nil); err != nil {
			t.Fatalf("reindexCmd --dry-run failed: %v", err)
		}

		out := stdout.String()
		for _, want := range []string{
			"# dists/bookworm/main/binary-amd64/Packages",
			"Package: alpha",
			"# dists/bookworm/contrib/binary-arm64/Packages",
			"Package: beta",
			"# dists/bookworm/Release",
			"Codename: bookworm",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("expected dry-run stdout to contain %q, got:\n%s", want, out)
			}
		}

		if _, err := os.Stat(filepath.Join(repoDir, "dists")); !os.IsNotExist(err) {
			t.Errorf("expected dists/ not to exist after --dry-run, stat err=%v", err)
		}
	})

	t.Run("reindex all-components passes debpub validate --deep", func(t *testing.T) {
		resetReindexCmdState(t)
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		cfg.LockEnabled = true
		reindexAllComponents = true

		if err := reindexCmd.RunE(reindexCmd, nil); err != nil {
			t.Fatalf("reindexCmd --all-components failed: %v", err)
		}

		resetValidateCmdState(t)
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		validateDeep = true

		var stdout bytes.Buffer
		validateCmd.SetOut(&stdout)
		t.Cleanup(func() { validateCmd.SetOut(nil) })

		if err := validateCmd.RunE(validateCmd, nil); err != nil {
			t.Fatalf("validateCmd --deep failed after reindex: %v\nstdout:\n%s", err, stdout.String())
		}
		if !strings.Contains(stdout.String(), "VALID") || !strings.Contains(stdout.String(), "Packages checked:    2") {
			t.Errorf("unexpected validate output:\n%s", stdout.String())
		}
	})
}
