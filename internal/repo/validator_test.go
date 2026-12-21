package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/storage"
	"github.com/fruitsforge/debpub/internal/testutil"
)

type mockVerifier struct {
	detachedErr    error
	clearErr       error
	detachedCalled bool
	clearCalled    bool
}

func (m *mockVerifier) VerifyDetached(_ context.Context, _, _ []byte) error {
	m.detachedCalled = true
	return m.detachedErr
}

func (m *mockVerifier) VerifyClear(_ context.Context, _ []byte) error {
	m.clearCalled = true
	return m.clearErr
}

func publishFixtureRepo(t *testing.T, codename string, sign bool) (*storage.FileBackend, string) {
	t.Helper()
	repoDir := t.TempDir()
	backend, err := storage.NewFileBackend(repoDir)
	if err != nil {
		t.Fatalf("NewFileBackend failed: %v", err)
	}

	incoming := t.TempDir()
	deb1 := testutil.WriteTestDebToDisk(t, incoming, "alpha-tool", "1.0.0", "amd64")
	deb2 := testutil.WriteTestDebToDisk(t, incoming, "beta-lib", "2.1.0", "arm64")

	pubCfg := config.DefaultConfig()
	pubCfg.Codename = codename
	pubCfg.Component = "main"
	pubCfg.LockEnabled = false
	pubCfg.Sign = sign

	var signer *mockSigner
	if sign {
		signer = &mockSigner{}
	}

	pub := NewPublisher(pubCfg, backend, signer)
	if err := pub.PublishDebFiles(context.Background(), []string{deb1, deb2}); err != nil {
		t.Fatalf("PublishDebFiles failed: %v", err)
	}

	return backend, repoDir
}

func TestValidatorValidRepository(t *testing.T) {
	backend, _ := publishFixtureRepo(t, "bookworm", false)
	validator := NewValidator(backend, nil)

	tests := []struct {
		name string
		deep bool
	}{
		{name: "shallow validation", deep: false},
		{name: "deep validation", deep: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report, err := validator.Validate(context.Background(), ValidateOptions{
				Codename: "bookworm",
				Deep:     tt.deep,
			})
			if err != nil {
				t.Fatalf("Validate() unexpected error: %v", err)
			}
			if !report.Valid {
				t.Fatalf("expected valid report, got issues: %+v", report.Issues)
			}
			if report.PackagesChecked != 2 {
				t.Errorf("PackagesChecked = %d, want 2", report.PackagesChecked)
			}
			if report.IndicesChecked != 8 {
				t.Errorf("IndicesChecked = %d, want 8 (4 variants x 2 archs)", report.IndicesChecked)
			}
			if report.MissingFiles != 0 {
				t.Errorf("MissingFiles = %d, want 0", report.MissingFiles)
			}
			if report.CorruptedChecksums != 0 {
				t.Errorf("CorruptedChecksums = %d, want 0", report.CorruptedChecksums)
			}
			if report.SignatureStatus != SignatureUnsigned {
				t.Errorf("SignatureStatus = %q, want %q", report.SignatureStatus, SignatureUnsigned)
			}
		})
	}
}

func TestValidatorIntegrityFailures(t *testing.T) {
	tests := []struct {
		name          string
		corrupt       func(t *testing.T, repoDir string)
		deep          bool
		wantValid     bool
		wantMissing   int
		wantCorrupted int
		wantIssueKind string
	}{
		{
			name: "missing Release manifest",
			corrupt: func(t *testing.T, repoDir string) {
				if err := os.Remove(filepath.Join(repoDir, "dists", "bookworm", "Release")); err != nil {
					t.Fatalf("remove Release: %v", err)
				}
			},
			wantValid:     false,
			wantMissing:   1,
			wantIssueKind: IssueMissingRelease,
		},
		{
			name: "missing Packages.gz index file",
			corrupt: func(t *testing.T, repoDir string) {
				if err := os.Remove(filepath.Join(repoDir, "dists", "bookworm", "main", "binary-amd64", "Packages.gz")); err != nil {
					t.Fatalf("remove Packages.gz: %v", err)
				}
			},
			wantValid:     false,
			wantMissing:   1,
			wantIssueKind: IssueMissingIndex,
		},
		{
			name: "corrupted Packages index checksum",
			corrupt: func(t *testing.T, repoDir string) {
				p := filepath.Join(repoDir, "dists", "bookworm", "main", "binary-amd64", "Packages")
				data, err := os.ReadFile(p)
				if err != nil {
					t.Fatalf("read Packages: %v", err)
				}
				if err := os.WriteFile(p, append(data, '\n'), 0644); err != nil {
					t.Fatalf("write Packages: %v", err)
				}
			},
			wantValid:     false,
			wantCorrupted: 1,
			wantIssueKind: IssueIndexChecksumMismatch,
		},
		{
			name: "missing deb file in pool",
			corrupt: func(t *testing.T, repoDir string) {
				p := filepath.Join(repoDir, "pool", "main", "a", "alpha-tool", "alpha-tool_1.0.0_amd64.deb")
				if err := os.Remove(p); err != nil {
					t.Fatalf("remove deb: %v", err)
				}
			},
			wantValid:     false,
			wantMissing:   1,
			wantIssueKind: IssueMissingPackage,
		},
		{
			name: "deb file size mismatch caught in shallow mode",
			corrupt: func(t *testing.T, repoDir string) {
				p := filepath.Join(repoDir, "pool", "main", "a", "alpha-tool", "alpha-tool_1.0.0_amd64.deb")
				if err := os.WriteFile(p, []byte("truncated"), 0644); err != nil {
					t.Fatalf("truncate deb: %v", err)
				}
			},
			deep:          false,
			wantValid:     false,
			wantCorrupted: 1,
			wantIssueKind: IssuePackageSizeMismatch,
		},
		{
			name: "same-size deb byte corruption passes shallow mode",
			corrupt: func(t *testing.T, repoDir string) {
				p := filepath.Join(repoDir, "pool", "main", "a", "alpha-tool", "alpha-tool_1.0.0_amd64.deb")
				data, err := os.ReadFile(p)
				if err != nil {
					t.Fatalf("read deb: %v", err)
				}
				data[len(data)-1] ^= 0xff
				if err := os.WriteFile(p, data, 0644); err != nil {
					t.Fatalf("write deb: %v", err)
				}
			},
			deep:      false,
			wantValid: true,
		},
		{
			name: "same-size deb byte corruption caught in deep mode",
			corrupt: func(t *testing.T, repoDir string) {
				p := filepath.Join(repoDir, "pool", "main", "a", "alpha-tool", "alpha-tool_1.0.0_amd64.deb")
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
			wantValid:     false,
			wantCorrupted: 1,
			wantIssueKind: IssuePackageChecksumMismatch,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend, repoDir := publishFixtureRepo(t, "bookworm", false)
			tt.corrupt(t, repoDir)

			validator := NewValidator(backend, nil)
			report, err := validator.Validate(context.Background(), ValidateOptions{
				Codename: "bookworm",
				Deep:     tt.deep,
			})
			if err != nil {
				t.Fatalf("Validate() unexpected operational error: %v", err)
			}
			if report.Valid != tt.wantValid {
				t.Errorf("report.Valid = %v, want %v (issues: %+v)", report.Valid, tt.wantValid, report.Issues)
			}
			if report.MissingFiles != tt.wantMissing {
				t.Errorf("MissingFiles = %d, want %d", report.MissingFiles, tt.wantMissing)
			}
			if report.CorruptedChecksums != tt.wantCorrupted {
				t.Errorf("CorruptedChecksums = %d, want %d", report.CorruptedChecksums, tt.wantCorrupted)
			}
			if tt.wantIssueKind != "" {
				found := false
				for _, issue := range report.Issues {
					if issue.Kind == tt.wantIssueKind {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("expected issue kind %q, got issues: %+v", tt.wantIssueKind, report.Issues)
				}
			}
		})
	}
}

func TestValidatorSignatureVerification(t *testing.T) {
	tests := []struct {
		name            string
		signedRepo      bool
		verifySignature bool
		verifier        *mockVerifier
		wantValid       bool
		wantSigStatus   string
		wantDetached    bool
		wantClear       bool
	}{
		{
			name:            "signed repo with valid signatures",
			signedRepo:      true,
			verifySignature: true,
			verifier:        &mockVerifier{},
			wantValid:       true,
			wantSigStatus:   SignatureValid,
			wantDetached:    true,
			wantClear:       true,
		},
		{
			name:            "signed repo auto-verifies even without flag",
			signedRepo:      true,
			verifySignature: false,
			verifier:        &mockVerifier{},
			wantValid:       true,
			wantSigStatus:   SignatureValid,
			wantDetached:    true,
			wantClear:       true,
		},
		{
			name:            "signed repo with invalid detached signature fails",
			signedRepo:      true,
			verifySignature: true,
			verifier:        &mockVerifier{detachedErr: errors.New("bad signature")},
			wantValid:       false,
			wantSigStatus:   SignatureInvalid,
			wantDetached:    true,
			wantClear:       true,
		},
		{
			name:            "unsigned repo with verify-signature required fails",
			signedRepo:      false,
			verifySignature: true,
			verifier:        &mockVerifier{},
			wantValid:       false,
			wantSigStatus:   SignatureMissing,
		},
		{
			name:            "unsigned repo without verify-signature passes",
			signedRepo:      false,
			verifySignature: false,
			verifier:        &mockVerifier{},
			wantValid:       true,
			wantSigStatus:   SignatureUnsigned,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend, _ := publishFixtureRepo(t, "bookworm", tt.signedRepo)
			validator := NewValidator(backend, tt.verifier)

			report, err := validator.Validate(context.Background(), ValidateOptions{
				Codename:        "bookworm",
				VerifySignature: tt.verifySignature,
			})
			if err != nil {
				t.Fatalf("Validate() unexpected error: %v", err)
			}
			if report.Valid != tt.wantValid {
				t.Errorf("Valid = %v, want %v (issues: %+v)", report.Valid, tt.wantValid, report.Issues)
			}
			if report.SignatureStatus != tt.wantSigStatus {
				t.Errorf("SignatureStatus = %q, want %q", report.SignatureStatus, tt.wantSigStatus)
			}
			if tt.verifier.detachedCalled != tt.wantDetached {
				t.Errorf("VerifyDetached called = %v, want %v", tt.verifier.detachedCalled, tt.wantDetached)
			}
			if tt.verifier.clearCalled != tt.wantClear {
				t.Errorf("VerifyClear called = %v, want %v", tt.verifier.clearCalled, tt.wantClear)
			}
		})
	}
}

func TestValidatorAutoDiscoverCodenames(t *testing.T) {
	backend, _ := publishFixtureRepo(t, "bookworm", false)

	// Also publish into a second codename ("trixie") in the same repo
	incoming := t.TempDir()
	deb := testutil.WriteTestDebToDisk(t, incoming, "gamma-app", "3.0.0", "amd64")
	pubCfg := config.DefaultConfig()
	pubCfg.Codename = "trixie"
	pubCfg.Component = "main"
	pubCfg.LockEnabled = false
	pub := NewPublisher(pubCfg, backend, nil)
	if err := pub.PublishDebFiles(context.Background(), []string{deb}); err != nil {
		t.Fatalf("PublishDebFiles(trixie) failed: %v", err)
	}

	validator := NewValidator(backend, nil)
	report, err := validator.Validate(context.Background(), ValidateOptions{})
	if err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}
	if !report.Valid {
		t.Fatalf("expected valid report, got issues: %+v", report.Issues)
	}
	if len(report.Distributions) != 2 {
		t.Fatalf("len(Distributions) = %d, want 2", len(report.Distributions))
	}
	if report.PackagesChecked != 3 {
		t.Errorf("PackagesChecked = %d, want 3", report.PackagesChecked)
	}
}
