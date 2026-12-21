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

func resetRemoveCmdState(t *testing.T) {
	t.Helper()
	*cfg = *config.DefaultConfig()
	configFile = ""
	removeVersion = ""
	removeArch = ""
	removePurge = false
	removeYes = false
}

func TestRemoveCmdMetadataAndValidation(t *testing.T) {
	if removeCmd.Use != "remove [flags] <package-name>" {
		t.Errorf("removeCmd.Use = %q, want %q", removeCmd.Use, "remove [flags] <package-name>")
	}
	for _, alias := range []string{"delete", "rm"} {
		if !slices.Contains(removeCmd.Aliases, alias) {
			t.Errorf("expected alias %q in removeCmd.Aliases (%v)", alias, removeCmd.Aliases)
		}
	}

	// Missing codename should fail
	resetRemoveCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = t.TempDir()
	cfg.Codename = ""
	removeYes = true

	err := removeCmd.RunE(removeCmd, []string{"demo-pkg"})
	if err == nil || !strings.Contains(err.Error(), "--codename") {
		t.Fatalf("expected --codename error, got: %v", err)
	}
}

func TestRemoveCmdInteractivePromptAndEndToEndList(t *testing.T) {
	tempDir := t.TempDir()
	repoDir := filepath.Join(tempDir, "repo")
	incomingDir := filepath.Join(tempDir, "incoming")
	if err := os.MkdirAll(incomingDir, 0755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}

	debV1 := testutil.WriteTestDebToDisk(t, incomingDir, "rm-cli", "1.0.0", "amd64")
	debV2 := testutil.WriteTestDebToDisk(t, incomingDir, "rm-cli", "2.0.0", "amd64")
	debOther := testutil.WriteTestDebToDisk(t, incomingDir, "stay-cli", "1.0.0", "amd64")

	// Publish packages
	resetRemoveCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.PreserveVersions = true
	if err := publishCmd.RunE(publishCmd, []string{debV1, debV2, debOther}); err != nil {
		t.Fatalf("publishCmd.RunE failed: %v", err)
	}

	// 1. Declining confirmation ("n") must NOT remove anything
	resetRemoveCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	removeVersion = "1.0.0"

	var outBuf, errBuf bytes.Buffer
	removeCmd.SetIn(strings.NewReader("n\n"))
	removeCmd.SetOut(&outBuf)
	removeCmd.SetErr(&errBuf)
	t.Cleanup(func() {
		removeCmd.SetIn(nil)
		removeCmd.SetOut(nil)
		removeCmd.SetErr(nil)
	})

	if err := removeCmd.RunE(removeCmd, []string{"rm-cli"}); err != nil {
		t.Fatalf("removeCmd.RunE (declined) returned error: %v", err)
	}
	if !strings.Contains(errBuf.String(), "cancelled") {
		t.Errorf("expected cancellation message on stderr, got: %q", errBuf.String())
	}

	// Confirm rm-cli 1.0.0 is still listed by debpub list
	var listBuf bytes.Buffer
	listCmd.SetOut(&listBuf)
	t.Cleanup(func() { listCmd.SetOut(nil) })
	if err := listCmd.RunE(listCmd, nil); err != nil {
		t.Fatalf("listCmd.RunE failed: %v", err)
	}
	if !strings.Contains(listBuf.String(), "1.0.0") {
		t.Errorf("expected rm-cli 1.0.0 to still appear in list after declining prompt:\n%s", listBuf.String())
	}

	// 2. Confirming interactively ("yes") removes version 1.0.0
	outBuf.Reset()
	errBuf.Reset()
	removeCmd.SetIn(strings.NewReader("yes\n"))
	if err := removeCmd.RunE(removeCmd, []string{"rm-cli"}); err != nil {
		t.Fatalf("removeCmd.RunE (confirmed) failed: %v", err)
	}

	listBuf.Reset()
	if err := listCmd.RunE(listCmd, nil); err != nil {
		t.Fatalf("listCmd.RunE failed: %v", err)
	}
	if strings.Contains(listBuf.String(), "rm-cli") && strings.Contains(listBuf.String(), "1.0.0") {
		// Note: stay-cli also has 1.0.0, so check Packages directly or line by line
		for line := range strings.SplitSeq(listBuf.String(), "\n") {
			if strings.Contains(line, "rm-cli") && strings.Contains(line, "1.0.0") {
				t.Errorf("did not expect rm-cli 1.0.0 in list after removal:\n%s", listBuf.String())
			}
		}
	}

	// 3. Non-interactive (-y) with --purge removes remaining rm-cli 2.0.0 and deletes pool binary
	resetRemoveCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	removeYes = true
	removePurge = true
	outBuf.Reset()
	errBuf.Reset()

	if err := removeCmd.RunE(removeCmd, []string{"rm-cli"}); err != nil {
		t.Fatalf("removeCmd.RunE (-y --purge) failed: %v", err)
	}

	// Verify rm-cli no longer appears in debpub list
	listBuf.Reset()
	if err := listCmd.RunE(listCmd, nil); err != nil {
		t.Fatalf("listCmd.RunE failed: %v", err)
	}
	if strings.Contains(listBuf.String(), "rm-cli") {
		t.Errorf("did not expect rm-cli in debpub list after removal:\n%s", listBuf.String())
	}
	if !strings.Contains(listBuf.String(), "stay-cli") {
		t.Errorf("expected stay-cli to remain in debpub list:\n%s", listBuf.String())
	}

	// Verify pool binary for 2.0.0 was purged
	poolV2 := filepath.Join(repoDir, "pool", "main", "r", "rm-cli", "rm-cli_2.0.0_amd64.deb")
	if _, err := os.Stat(poolV2); !os.IsNotExist(err) {
		t.Errorf("expected %s to be purged, stat err=%v", poolV2, err)
	}
}
