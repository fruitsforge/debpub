package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/repo"
	"github.com/fruitsforge/debpub/internal/testutil"
)

func resetDownloadCmdState(t *testing.T) {
	t.Helper()
	*cfg = *config.DefaultConfig()
	configFile = ""
	downloadDest = ""
	downloadAll = false
	downloadFromIndex = false
	downloadInclude = ""
	downloadExclude = ""
	downloadSkipExisting = true
	downloadOverwrite = false
	downloadFlatten = false
	downloadVerify = false
	downloadConcurrency = 4
	downloadJSON = false
}

func setupPublishedRepoForDownload(t *testing.T) string {
	t.Helper()
	tempDir := t.TempDir()
	repoDir := filepath.Join(tempDir, "repo")
	incomingDir := filepath.Join(tempDir, "incoming")
	if err := os.MkdirAll(incomingDir, 0755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}

	deb1 := testutil.WriteTestDebToDisk(t, incomingDir, "dl-alpha", "1.0.0", "amd64")
	deb2 := testutil.WriteTestDebToDisk(t, incomingDir, "dl-beta", "2.0.0", "arm64")

	resetDownloadCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = false

	if err := publishCmd.RunE(publishCmd, []string{deb1, deb2}); err != nil {
		t.Fatalf("publishCmd.RunE failed: %v", err)
	}
	return repoDir
}

func TestDownloadCmdAliasesAndFlags(t *testing.T) {
	for _, alias := range []string{"pull", "get"} {
		if !slices.Contains(downloadCmd.Aliases, alias) {
			t.Errorf("downloadCmd.Aliases = %v, expected to contain %q", downloadCmd.Aliases, alias)
		}
	}
	for _, flagName := range []string{
		"dest", "all", "from-index", "include", "exclude",
		"skip-existing", "overwrite", "flatten", "verify", "concurrency", "json",
	} {
		if downloadCmd.Flags().Lookup(flagName) == nil {
			t.Errorf("expected flag --%s to be registered on downloadCmd", flagName)
		}
	}
}

func TestDownloadCmdExecution(t *testing.T) {
	repoDir := setupPublishedRepoForDownload(t)

	t.Run("download via --dest flag preserves pool structure", func(t *testing.T) {
		resetDownloadCmdState(t)
		destDir := t.TempDir()
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		downloadDest = destDir

		var stdout bytes.Buffer
		downloadCmd.SetOut(&stdout)
		t.Cleanup(func() { downloadCmd.SetOut(nil) })

		if err := downloadCmd.RunE(downloadCmd, nil); err != nil {
			t.Fatalf("downloadCmd.RunE failed: %v", err)
		}

		out := stdout.String()
		for _, want := range []string{"Total files:", "Downloaded:", "2", "Failed:", "0"} {
			if !strings.Contains(out, want) {
				t.Errorf("expected output to contain %q, got:\n%s", want, out)
			}
		}

		expectedDeb := filepath.Join(destDir, "pool", "main", "d", "dl-alpha", "dl-alpha_1.0.0_amd64.deb")
		if _, err := os.Stat(expectedDeb); err != nil {
			t.Errorf("expected downloaded deb at %s: %v", expectedDeb, err)
		}
	})

	t.Run("download via positional arg with --flatten and --json", func(t *testing.T) {
		resetDownloadCmdState(t)
		destDir := t.TempDir()
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		downloadFlatten = true
		downloadJSON = true

		var stdout bytes.Buffer
		downloadCmd.SetOut(&stdout)
		t.Cleanup(func() { downloadCmd.SetOut(nil) })

		if err := downloadCmd.RunE(downloadCmd, []string{destDir}); err != nil {
			t.Fatalf("downloadCmd.RunE positional failed: %v", err)
		}

		var report repo.DownloadReport
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("invalid JSON output: %v\nraw:\n%s", err, stdout.String())
		}
		if report.Total != 2 || report.Downloaded != 2 || report.Failed != 0 {
			t.Errorf("unexpected JSON report: %+v", report)
		}
		if _, err := os.Stat(filepath.Join(destDir, "dl-alpha_1.0.0_amd64.deb")); err != nil {
			t.Errorf("expected flattened alpha deb: %v", err)
		}
		if _, err := os.Stat(filepath.Join(destDir, "dl-beta_2.0.0_arm64.deb")); err != nil {
			t.Errorf("expected flattened beta deb: %v", err)
		}
	})

	t.Run("download --from-index --verify --include", func(t *testing.T) {
		resetDownloadCmdState(t)
		destDir := t.TempDir()
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		cfg.Component = "main"
		downloadDest = destDir
		downloadFromIndex = true
		downloadVerify = true
		downloadInclude = `dl-alpha`
		downloadJSON = true

		var stdout bytes.Buffer
		downloadCmd.SetOut(&stdout)
		t.Cleanup(func() { downloadCmd.SetOut(nil) })

		if err := downloadCmd.RunE(downloadCmd, nil); err != nil {
			t.Fatalf("downloadCmd.RunE --from-index --verify failed: %v", err)
		}

		var report repo.DownloadReport
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("invalid JSON output: %v", err)
		}
		if report.Total != 1 || report.Downloaded != 1 || report.Verified != 1 || report.Failed != 0 {
			t.Errorf("unexpected report: %+v", report)
		}
	})

	t.Run("download --all includes dists metadata", func(t *testing.T) {
		resetDownloadCmdState(t)
		destDir := t.TempDir()
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		downloadDest = destDir
		downloadAll = true

		var stdout bytes.Buffer
		downloadCmd.SetOut(&stdout)
		t.Cleanup(func() { downloadCmd.SetOut(nil) })

		if err := downloadCmd.RunE(downloadCmd, nil); err != nil {
			t.Fatalf("downloadCmd.RunE --all failed: %v", err)
		}

		releaseFile := filepath.Join(destDir, "dists", "bookworm", "Release")
		if _, err := os.Stat(releaseFile); err != nil {
			t.Errorf("expected dists/bookworm/Release to be downloaded: %v", err)
		}
	})

	t.Run("missing destination returns error", func(t *testing.T) {
		resetDownloadCmdState(t)
		cfg.Storage = "file"
		cfg.LocalDir = repoDir

		err := downloadCmd.RunE(downloadCmd, nil)
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "dest") {
			t.Fatalf("expected missing destination error, got: %v", err)
		}
	})
}
