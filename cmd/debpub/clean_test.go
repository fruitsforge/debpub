package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/testutil"
)

func resetCleanCmdState(t *testing.T) {
	t.Helper()
	*cfg = *config.DefaultConfig()
	configFile = ""
	cleanDryRun = false
	cleanYes = false
}

func TestCleanCmdMetadata(t *testing.T) {
	if cleanCmd.Use != "clean [flags]" {
		t.Errorf("cleanCmd.Use = %q, want %q", cleanCmd.Use, "clean [flags]")
	}
	for _, alias := range []string{"gc", "prune"} {
		if !slices.Contains(cleanCmd.Aliases, alias) {
			t.Errorf("expected alias %q in cleanCmd.Aliases (%v)", alias, cleanCmd.Aliases)
		}
	}
	if cleanCmd.Flags().Lookup("dry-run") == nil {
		t.Errorf("expected --dry-run flag on cleanCmd")
	}
	yesFlag := cleanCmd.Flags().Lookup("yes")
	if yesFlag == nil || yesFlag.Shorthand != "y" {
		t.Errorf("expected -y/--yes flag on cleanCmd, got %v", yesFlag)
	}
}

func TestCleanCmdDryRunPromptAndYes(t *testing.T) {
	tempDir := t.TempDir()
	repoDir := filepath.Join(tempDir, "repo")
	incomingDir := filepath.Join(tempDir, "incoming")
	if err := os.MkdirAll(incomingDir, 0755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}

	// Publish one referenced package
	debRef := testutil.WriteTestDebToDisk(t, incomingDir, "active-pkg", "1.0.0", "amd64")
	resetCleanCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	if err := publishCmd.RunE(publishCmd, []string{debRef}); err != nil {
		t.Fatalf("publishCmd.RunE failed: %v", err)
	}

	// Place an orphaned .deb directly into pool/
	orphanDir := filepath.Join(repoDir, "pool", "main", "o", "orphan-pkg")
	if err := os.MkdirAll(orphanDir, 0755); err != nil {
		t.Fatalf("mkdir orphan dir failed: %v", err)
	}
	orphanPath := filepath.Join(orphanDir, "orphan-pkg_0.1.0_amd64.deb")
	if err := os.WriteFile(orphanPath, bytes.Repeat([]byte("A"), 2048), 0644); err != nil {
		t.Fatalf("write orphan deb failed: %v", err)
	}

	refPoolPath := filepath.Join(repoDir, "pool", "main", "a", "active-pkg", "active-pkg_1.0.0_amd64.deb")

	// 1. --dry-run reports orphan and reclaimable bytes without deleting
	resetCleanCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	cleanDryRun = true

	var outBuf, errBuf bytes.Buffer
	cleanCmd.SetOut(&outBuf)
	cleanCmd.SetErr(&errBuf)
	t.Cleanup(func() {
		cleanCmd.SetIn(nil)
		cleanCmd.SetOut(nil)
		cleanCmd.SetErr(nil)
	})

	if err := cleanCmd.RunE(cleanCmd, nil); err != nil {
		t.Fatalf("cleanCmd.RunE (--dry-run) failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "orphan-pkg_0.1.0_amd64.deb") {
		t.Errorf("expected orphan path in dry-run output:\n%s", outBuf.String())
	}
	if !strings.Contains(outBuf.String(), "2048 bytes") {
		t.Errorf("expected reclaimable byte count in dry-run output:\n%s", outBuf.String())
	}
	if _, err := os.Stat(orphanPath); err != nil {
		t.Errorf("expected orphan file to remain after --dry-run, stat err=%v", err)
	}

	// 2. Interactive confirmation declined ("n") leaves orphan intact
	resetCleanCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	outBuf.Reset()
	errBuf.Reset()
	cleanCmd.SetIn(strings.NewReader("n\n"))

	if err := cleanCmd.RunE(cleanCmd, nil); err != nil {
		t.Fatalf("cleanCmd.RunE (declined) failed: %v", err)
	}
	if !strings.Contains(errBuf.String(), "cancelled") {
		t.Errorf("expected cancellation message on stderr, got: %q", errBuf.String())
	}
	if _, err := os.Stat(orphanPath); err != nil {
		t.Errorf("expected orphan file to remain after declining prompt, stat err=%v", err)
	}

	// 2b. Interactive confirmation accepted ("yes") deletes orphan
	orphan2Path := filepath.Join(orphanDir, "orphan-pkg_0.2.0_amd64.deb")
	if err := os.WriteFile(orphan2Path, bytes.Repeat([]byte("B"), 1024), 0644); err != nil {
		t.Fatalf("write second orphan deb failed: %v", err)
	}
	resetCleanCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	outBuf.Reset()
	errBuf.Reset()
	cleanCmd.SetIn(strings.NewReader("yes\n"))

	if err := cleanCmd.RunE(cleanCmd, nil); err != nil {
		t.Fatalf("cleanCmd.RunE (confirmed) failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "Cleaned 2 orphaned file(s)") {
		t.Errorf("expected interactive cleanup summary on stdout, got: %q", outBuf.String())
	}
	if _, err := os.Stat(orphanPath); !os.IsNotExist(err) {
		t.Errorf("expected first orphan file to be deleted, stat err=%v", err)
	}
	if _, err := os.Stat(orphan2Path); !os.IsNotExist(err) {
		t.Errorf("expected second orphan file to be deleted, stat err=%v", err)
	}
	if _, err := os.Stat(refPoolPath); err != nil {
		t.Errorf("expected referenced pool file to remain, stat err=%v", err)
	}

	// 3. Non-interactive (-y) deletes orphan without prompting
	if err := os.WriteFile(orphanPath, bytes.Repeat([]byte("A"), 2048), 0644); err != nil {
		t.Fatalf("rewrite orphan deb failed: %v", err)
	}
	resetCleanCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	cleanYes = true
	outBuf.Reset()
	errBuf.Reset()

	if err := cleanCmd.RunE(cleanCmd, nil); err != nil {
		t.Fatalf("cleanCmd.RunE (-y) failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "Cleaned 1 orphaned file(s)") {
		t.Errorf("expected cleanup summary on stdout, got: %q", outBuf.String())
	}
	if _, err := os.Stat(orphanPath); !os.IsNotExist(err) {
		t.Errorf("expected orphan file to be deleted, stat err=%v", err)
	}
	if _, err := os.Stat(refPoolPath); err != nil {
		t.Errorf("expected referenced pool file to remain, stat err=%v", err)
	}

	// 4. Subsequent clean with zero orphans prints clean message without prompting
	resetCleanCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	outBuf.Reset()
	errBuf.Reset()
	cleanCmd.SetIn(strings.NewReader(""))

	if err := cleanCmd.RunE(cleanCmd, nil); err != nil {
		t.Fatalf("cleanCmd.RunE (zero orphans) failed: %v", err)
	}
	if !strings.Contains(outBuf.String(), "No orphaned files found") {
		t.Errorf("expected no-orphans message on stdout, got: %q", outBuf.String())
	}
}
