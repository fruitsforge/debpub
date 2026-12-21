package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/repo"
	"github.com/fruitsforge/debpub/internal/testutil"
)

func resetValidateCmdState(t *testing.T) {
	t.Helper()
	*cfg = *config.DefaultConfig()
	configFile = ""
	validateDeep = false
	validateVerifySig = false
	validateKeyring = ""
	validateJSON = false
}

func setupPublishedRepoForValidate(t *testing.T) string {
	t.Helper()
	tempDir := t.TempDir()
	repoDir := filepath.Join(tempDir, "repo")
	incomingDir := filepath.Join(tempDir, "incoming")
	if err := os.MkdirAll(incomingDir, 0755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}

	debFile := testutil.WriteTestDebToDisk(t, incomingDir, "check-app", "1.2.3", "amd64")

	resetValidateCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.LockEnabled = false

	if err := publishCmd.RunE(publishCmd, []string{debFile}); err != nil {
		t.Fatalf("publishCmd.RunE failed: %v", err)
	}
	return repoDir
}

func TestValidateCmdAliasAndFlags(t *testing.T) {
	if !slices.Contains(validateCmd.Aliases, "verify") {
		t.Errorf("validateCmd.Aliases = %v, expected to contain %q", validateCmd.Aliases, "verify")
	}
	for _, flagName := range []string{"deep", "verify-signature", "keyring", "json"} {
		if validateCmd.Flags().Lookup(flagName) == nil {
			t.Errorf("expected flag --%s to be registered on validateCmd", flagName)
		}
	}
}

func TestValidateCmdValidTextAndJSON(t *testing.T) {
	repoDir := setupPublishedRepoForValidate(t)

	t.Run("human-readable valid output", func(t *testing.T) {
		resetValidateCmdState(t)
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"

		var stdout bytes.Buffer
		validateCmd.SetOut(&stdout)
		t.Cleanup(func() { validateCmd.SetOut(nil) })

		if err := validateCmd.RunE(validateCmd, nil); err != nil {
			t.Fatalf("validateCmd.RunE failed: %v", err)
		}

		out := stdout.String()
		for _, want := range []string{"Status:", "VALID", "Packages checked:    1", "Missing files:       0", "Corrupted checksums: 0", "Signature status:    unsigned"} {
			if !strings.Contains(out, want) {
				t.Errorf("expected output to contain %q, got:\n%s", want, out)
			}
		}
	})

	t.Run("json valid output with deep check", func(t *testing.T) {
		resetValidateCmdState(t)
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		validateDeep = true
		validateJSON = true

		var stdout bytes.Buffer
		validateCmd.SetOut(&stdout)
		t.Cleanup(func() { validateCmd.SetOut(nil) })

		if err := validateCmd.RunE(validateCmd, nil); err != nil {
			t.Fatalf("validateCmd.RunE --deep --json failed: %v", err)
		}

		var report repo.ValidationReport
		if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
			t.Fatalf("invalid JSON output: %v\nraw:\n%s", err, stdout.String())
		}
		if !report.Valid || !report.Deep {
			t.Errorf("report = %+v, want Valid=true Deep=true", report)
		}
		if report.PackagesChecked != 1 || report.MissingFiles != 0 || report.CorruptedChecksums != 0 {
			t.Errorf("unexpected counts in report: %+v", report)
		}
	})
}

func TestValidateCmdFailures(t *testing.T) {
	tests := []struct {
		name            string
		corrupt         func(t *testing.T, repoDir string)
		deep            bool
		verifySignature bool
		wantMissing     int
		wantCorrupted   int
		wantSigStatus   string
	}{
		{
			name: "missing pool deb file returns validation error",
			corrupt: func(t *testing.T, repoDir string) {
				p := filepath.Join(repoDir, "pool", "main", "c", "check-app", "check-app_1.2.3_amd64.deb")
				if err := os.Remove(p); err != nil {
					t.Fatalf("remove deb: %v", err)
				}
			},
			wantMissing:   1,
			wantSigStatus: repo.SignatureUnsigned,
		},
		{
			name: "deep mode catches same-size byte corruption",
			corrupt: func(t *testing.T, repoDir string) {
				p := filepath.Join(repoDir, "pool", "main", "c", "check-app", "check-app_1.2.3_amd64.deb")
				data, err := os.ReadFile(p)
				if err != nil {
					t.Fatalf("read deb: %v", err)
				}
				data[len(data)-1] ^= 0xff
				if err := os.WriteFile(p, data, 0644); err != nil {
					t.Fatalf("write deb: %v", err)
				}
			},
			deep:          true,
			wantCorrupted: 1,
			wantSigStatus: repo.SignatureUnsigned,
		},
		{
			name:            "verify-signature fails on unsigned repository",
			corrupt:         func(*testing.T, string) {},
			verifySignature: true,
			wantSigStatus:   repo.SignatureMissing,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repoDir := setupPublishedRepoForValidate(t)
			tt.corrupt(t, repoDir)

			resetValidateCmdState(t)
			cfg.Storage = "file"
			cfg.LocalDir = repoDir
			cfg.Codename = "bookworm"
			validateDeep = tt.deep
			validateVerifySig = tt.verifySignature
			validateJSON = true

			var stdout bytes.Buffer
			validateCmd.SetOut(&stdout)
			t.Cleanup(func() { validateCmd.SetOut(nil) })

			err := validateCmd.RunE(validateCmd, nil)
			if !errors.Is(err, repo.ErrValidationFailed) {
				t.Fatalf("validateCmd.RunE error = %v, want %v", err, repo.ErrValidationFailed)
			}

			var report repo.ValidationReport
			if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
				t.Fatalf("invalid JSON output on failure: %v\nraw:\n%s", err, stdout.String())
			}
			if report.Valid {
				t.Errorf("expected report.Valid == false")
			}
			if report.MissingFiles != tt.wantMissing {
				t.Errorf("MissingFiles = %d, want %d", report.MissingFiles, tt.wantMissing)
			}
			if report.CorruptedChecksums != tt.wantCorrupted {
				t.Errorf("CorruptedChecksums = %d, want %d", report.CorruptedChecksums, tt.wantCorrupted)
			}
			if report.SignatureStatus != tt.wantSigStatus {
				t.Errorf("SignatureStatus = %q, want %q", report.SignatureStatus, tt.wantSigStatus)
			}
		})
	}
}
