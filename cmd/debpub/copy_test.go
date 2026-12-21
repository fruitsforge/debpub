package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/testutil"
)

func resetCopyCmdState(t *testing.T) {
	t.Helper()
	*cfg = *config.DefaultConfig()
	configFile = ""
	copyToCodename = ""
	copyToComponent = ""
	copyVersion = ""
	copyArch = ""
}

func TestCopyCmdValidation(t *testing.T) {
	tests := []struct {
		name         string
		fromCodename string
		toCodename   string
		wantErrSub   string
	}{
		{
			name:         "missing source codename",
			fromCodename: "",
			toCodename:   "bookworm",
			wantErrSub:   "--codename",
		},
		{
			name:         "missing target codename",
			fromCodename: "bookworm-test",
			toCodename:   "",
			wantErrSub:   "--to-codename",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetCopyCmdState(t)
			cfg.Storage = "file"
			cfg.LocalDir = t.TempDir()
			cfg.Codename = tt.fromCodename
			copyToCodename = tt.toCodename

			err := copyCmd.RunE(copyCmd, []string{"demo-pkg"})
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantErrSub)
			}
			if !strings.Contains(err.Error(), tt.wantErrSub) {
				t.Errorf("error = %q, want substring %q", err.Error(), tt.wantErrSub)
			}
		})
	}
}

func TestCopyCmdPromoteBookwormTestToBookworm(t *testing.T) {
	tempDir := t.TempDir()
	repoDir := filepath.Join(tempDir, "repo")
	incomingDir := filepath.Join(tempDir, "incoming")
	if err := os.MkdirAll(incomingDir, 0755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}

	// Publish two versions into bookworm-test/main
	debV1 := testutil.WriteTestDebToDisk(t, incomingDir, "promo-cli", "1.0.0", "amd64")
	debV2 := testutil.WriteTestDebToDisk(t, incomingDir, "promo-cli", "2.0.0", "amd64")

	resetCopyCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	cfg.Codename = "bookworm-test"
	cfg.Component = "main"
	cfg.PreserveVersions = true

	if err := publishCmd.RunE(publishCmd, []string{debV1, debV2}); err != nil {
		t.Fatalf("publishCmd.RunE failed: %v", err)
	}

	// Record pool file info before copy
	poolFileV2 := filepath.Join(repoDir, "pool", "main", "p", "promo-cli", "promo-cli_2.0.0_amd64.deb")
	statBefore, err := os.Stat(poolFileV2)
	if err != nil {
		t.Fatalf("expected pool file %s before copy: %v", poolFileV2, err)
	}

	// Promote latest version from bookworm-test to bookworm
	resetCopyCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	cfg.Codename = "bookworm-test"
	cfg.Component = "main"
	copyToCodename = "bookworm"

	if err := copyCmd.RunE(copyCmd, []string{"promo-cli"}); err != nil {
		t.Fatalf("copyCmd.RunE failed: %v", err)
	}

	// Verify pool file was NOT modified or duplicated
	statAfter, err := os.Stat(poolFileV2)
	if err != nil {
		t.Fatalf("expected pool file %s after copy: %v", poolFileV2, err)
	}
	if !statAfter.ModTime().Equal(statBefore.ModTime()) || statAfter.Size() != statBefore.Size() {
		t.Errorf("pool binary changed during copy: before=(%v,%d) after=(%v,%d)",
			statBefore.ModTime(), statBefore.Size(), statAfter.ModTime(), statAfter.Size())
	}

	// Verify target index and Release manifest
	targetPackagesBytes, err := os.ReadFile(filepath.Join(repoDir, "dists", "bookworm", "main", "binary-amd64", "Packages"))
	if err != nil {
		t.Fatalf("failed reading target Packages: %v", err)
	}
	targetPackages := string(targetPackagesBytes)
	if !strings.Contains(targetPackages, "Version: 2.0.0") {
		t.Errorf("expected latest version 2.0.0 in target Packages:\n%s", targetPackages)
	}
	if strings.Contains(targetPackages, "Version: 1.0.0") {
		t.Errorf("did not expect older version 1.0.0 in target Packages:\n%s", targetPackages)
	}

	// Now promote explicit --version 1.0.0 to --to-component contrib with --arch amd64
	resetCopyCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	cfg.Codename = "bookworm-test"
	cfg.Component = "main"
	copyToCodename = "bookworm"
	copyToComponent = "contrib"
	copyVersion = "1.0.0"
	copyArch = "amd64"

	if err := copyCmd.RunE(copyCmd, []string{"promo-cli"}); err != nil {
		t.Fatalf("copyCmd.RunE with --version/--to-component/--arch failed: %v", err)
	}

	contribPackagesBytes, err := os.ReadFile(filepath.Join(repoDir, "dists", "bookworm", "contrib", "binary-amd64", "Packages"))
	if err != nil {
		t.Fatalf("failed reading target contrib Packages: %v", err)
	}
	if !strings.Contains(string(contribPackagesBytes), "Version: 1.0.0") {
		t.Errorf("expected version 1.0.0 in contrib Packages:\n%s", string(contribPackagesBytes))
	}

	// Target Release should list both main and contrib components
	releaseBytes, err := os.ReadFile(filepath.Join(repoDir, "dists", "bookworm", "Release"))
	if err != nil {
		t.Fatalf("failed reading target Release: %v", err)
	}
	releaseStr := string(releaseBytes)
	if !strings.Contains(releaseStr, "Components: contrib main") {
		t.Errorf("expected both contrib and main in target Release:\n%s", releaseStr)
	}
}
