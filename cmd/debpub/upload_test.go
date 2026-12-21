package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/repo"
	"github.com/fruitsforge/debpub/internal/testutil"
)

func resetUploadCmdState(t *testing.T) {
	t.Helper()
	*cfg = *config.DefaultConfig()
	configFile = ""
	uploadOverwrite = false
	uploadDryRun = false
	uploadNoReindex = false
	uploadRaw = false
	uploadConcurrency = repo.DefaultUploadConcurrency
	uploadJSON = false
}

func TestUploadCmdFlagsRegistered(t *testing.T) {
	for _, flagName := range []string{
		"overwrite", "dry-run", "no-reindex", "raw", "concurrency", "json",
	} {
		if uploadCmd.Flags().Lookup(flagName) == nil {
			t.Errorf("expected flag --%s to be registered on uploadCmd", flagName)
		}
	}
}

func TestUploadCmdExecution(t *testing.T) {
	t.Run("default upload and reindex with JSON output", func(t *testing.T) {
		resetUploadCmdState(t)
		repoDir := t.TempDir()
		incoming := t.TempDir()
		deb := testutil.WriteTestDebToDisk(t, incoming, "cli-upload", "1.0.0", "amd64")

		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		cfg.Component = "main"
		cfg.LockEnabled = false
		uploadJSON = true

		var stdout bytes.Buffer
		uploadCmd.SetOut(&stdout)
		t.Cleanup(func() { uploadCmd.SetOut(nil) })

		if err := uploadCmd.RunE(uploadCmd, []string{deb}); err != nil {
			t.Fatalf("uploadCmd.RunE failed: %v", err)
		}

		var report repo.UploadReport
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("invalid JSON output: %v\nraw:\n%s", err, stdout.String())
		}
		if report.Total != 1 || report.Uploaded != 1 || !report.Reindexed || report.Failed != 0 {
			t.Fatalf("unexpected report: %+v", report)
		}
		if _, err := os.Stat(filepath.Join(repoDir, "dists", "bookworm", "Release")); err != nil {
			t.Fatalf("expected Release file to exist: %v", err)
		}
	})

	t.Run("overwrite protection skips by default and replaces with --overwrite", func(t *testing.T) {
		resetUploadCmdState(t)
		repoDir := t.TempDir()
		incoming := t.TempDir()
		deb := testutil.WriteTestDebToDisk(t, incoming, "cli-ow", "1.0.0", "amd64")

		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		cfg.Component = "main"
		cfg.LockEnabled = false

		var stdout bytes.Buffer
		uploadCmd.SetOut(&stdout)
		t.Cleanup(func() { uploadCmd.SetOut(nil) })

		if err := uploadCmd.RunE(uploadCmd, []string{deb}); err != nil {
			t.Fatalf("first upload failed: %v", err)
		}

		// Second run without --overwrite should skip
		stdout.Reset()
		uploadJSON = true
		if err := uploadCmd.RunE(uploadCmd, []string{deb}); err != nil {
			t.Fatalf("second upload (skip) failed: %v", err)
		}
		var skipReport repo.UploadReport
		if err := json.Unmarshal(stdout.Bytes(), &skipReport); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if skipReport.Skipped != 1 || skipReport.Overwritten != 0 {
			t.Fatalf("expected Skipped=1, got %+v", skipReport)
		}

		// Third run with --overwrite should overwrite
		stdout.Reset()
		uploadOverwrite = true
		if err := uploadCmd.RunE(uploadCmd, []string{deb}); err != nil {
			t.Fatalf("third upload (overwrite) failed: %v", err)
		}
		var owReport repo.UploadReport
		if err := json.Unmarshal(stdout.Bytes(), &owReport); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if owReport.Overwritten != 1 || owReport.Skipped != 0 {
			t.Fatalf("expected Overwritten=1, got %+v", owReport)
		}
	})

	t.Run("dry-run prints planned actions without writing files", func(t *testing.T) {
		resetUploadCmdState(t)
		repoDir := t.TempDir()
		incoming := t.TempDir()
		deb := testutil.WriteTestDebToDisk(t, incoming, "cli-dry", "1.0.0", "amd64")

		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		cfg.LockEnabled = false
		uploadDryRun = true

		var stdout bytes.Buffer
		uploadCmd.SetOut(&stdout)
		t.Cleanup(func() { uploadCmd.SetOut(nil) })

		if err := uploadCmd.RunE(uploadCmd, []string{deb}); err != nil {
			t.Fatalf("dry-run failed: %v", err)
		}
		out := stdout.String()
		if !strings.Contains(out, "DRY RUN") || !strings.Contains(out, "would-upload") {
			t.Fatalf("expected dry-run output to mention DRY RUN and would-upload, got:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(repoDir, "pool")); !os.IsNotExist(err) {
			t.Fatalf("expected no pool/ directory to be created on dry-run")
		}
	})

	t.Run("no-reindex works without codename", func(t *testing.T) {
		resetUploadCmdState(t)
		repoDir := t.TempDir()
		incoming := t.TempDir()
		deb := testutil.WriteTestDebToDisk(t, incoming, "cli-noreidx", "1.0.0", "amd64")

		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = ""
		uploadNoReindex = true

		var stdout bytes.Buffer
		uploadCmd.SetOut(&stdout)
		t.Cleanup(func() { uploadCmd.SetOut(nil) })

		if err := uploadCmd.RunE(uploadCmd, []string{deb}); err != nil {
			t.Fatalf("--no-reindex failed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(repoDir, "pool", "main", "c", "cli-noreidx", "cli-noreidx_1.0.0_amd64.deb")); err != nil {
			t.Fatalf("expected uploaded pool file: %v", err)
		}
	})

	t.Run("missing codename returns error when reindexing", func(t *testing.T) {
		resetUploadCmdState(t)
		repoDir := t.TempDir()
		incoming := t.TempDir()
		deb := testutil.WriteTestDebToDisk(t, incoming, "cli-err", "1.0.0", "amd64")

		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = ""

		err := uploadCmd.RunE(uploadCmd, []string{deb})
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "codename") {
			t.Fatalf("expected codename error, got: %v", err)
		}
	})
}
