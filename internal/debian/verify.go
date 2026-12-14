package debian

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// SignatureVerifier verifies OpenPGP signatures on Debian Release manifests.
type SignatureVerifier interface {
	// VerifyDetached verifies a detached OpenPGP signature (Release.gpg) against Release data.
	VerifyDetached(ctx context.Context, data, signature []byte) error
	// VerifyClear verifies an inline OpenPGP clearsigned manifest (InRelease).
	VerifyClear(ctx context.Context, inRelease []byte) error
}

// GPGVerifier implements SignatureVerifier using the local system `gpg` binary.
type GPGVerifier struct {
	Keyring   string
	ExtraArgs []string
}

// NewGPGVerifier creates a GPGVerifier with an optional public keyring path (.gpg or .asc) and extra gpg arguments.
func NewGPGVerifier(keyring string, extraArgs []string) *GPGVerifier {
	return &GPGVerifier{
		Keyring:   keyring,
		ExtraArgs: extraArgs,
	}
}

// VerifyDetached verifies a detached Release.gpg signature against the Release payload.
func (v *GPGVerifier) VerifyDetached(ctx context.Context, data, signature []byte) error {
	workDir, err := os.MkdirTemp("", "debpub-gpg-verify-*")
	if err != nil {
		return fmt.Errorf("gpg verify temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	dataPath := filepath.Join(workDir, "Release")
	sigPath := filepath.Join(workDir, "Release.gpg")
	if err := os.WriteFile(dataPath, data, 0600); err != nil {
		return fmt.Errorf("gpg verify write Release: %w", err)
	}
	if err := os.WriteFile(sigPath, signature, 0600); err != nil {
		return fmt.Errorf("gpg verify write Release.gpg: %w", err)
	}

	return v.runVerify(ctx, workDir, sigPath, dataPath)
}

// VerifyClear verifies an inline clearsigned InRelease manifest.
func (v *GPGVerifier) VerifyClear(ctx context.Context, inRelease []byte) error {
	if _, err := ExtractClearsignedBody(inRelease); err != nil {
		return fmt.Errorf("gpg verify InRelease: invalid clearsign envelope: %w", err)
	}

	workDir, err := os.MkdirTemp("", "debpub-gpg-verify-*")
	if err != nil {
		return fmt.Errorf("gpg verify temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	inReleasePath := filepath.Join(workDir, "InRelease")
	if err := os.WriteFile(inReleasePath, inRelease, 0600); err != nil {
		return fmt.Errorf("gpg verify write InRelease: %w", err)
	}

	return v.runVerify(ctx, workDir, inReleasePath)
}

func (v *GPGVerifier) runVerify(ctx context.Context, workDir string, targetArgs ...string) error {
	baseArgs := []string{"--batch", "--no-tty"}

	if v.Keyring != "" {
		if _, err := os.Stat(v.Keyring); err != nil {
			return fmt.Errorf("gpg keyring %q: %w", v.Keyring, err)
		}
		homeDir := filepath.Join(workDir, "gnupg")
		if err := os.MkdirAll(homeDir, 0700); err != nil {
			return fmt.Errorf("gpg verify create homedir: %w", err)
		}
		defer func() {
			killCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = exec.CommandContext(killCtx, "gpgconf", "--homedir", homeDir, "--kill", "all").Run()
		}()
		baseArgs = append(baseArgs, "--homedir", homeDir)

		// Import the keyring into an isolated temporary homedir so both ASCII-armored (.asc)
		// and binary (.gpg/.kbx) public keys work uniformly.
		importArgs := append(append([]string(nil), baseArgs...), "--import", v.Keyring)
		if stderr, err := execGPG(ctx, importArgs); err != nil {
			return fmt.Errorf("gpg keyring import failed (%s): %w", stringsTrim(stderr), err)
		}
	}

	verifyArgs := make([]string, 0, len(baseArgs)+len(v.ExtraArgs)+1+len(targetArgs))
	verifyArgs = append(verifyArgs, baseArgs...)
	verifyArgs = append(verifyArgs, v.ExtraArgs...)
	verifyArgs = append(verifyArgs, "--verify")
	verifyArgs = append(verifyArgs, targetArgs...)

	slog.DebugContext(ctx, "Executing gpg verification command",
		"args", verifyArgs,
		"keyring", v.Keyring,
	)

	if stderr, err := execGPG(ctx, verifyArgs); err != nil {
		return fmt.Errorf("gpg signature verification failed (%s): %w", stringsTrim(strings.TrimSpace(stderr)), err)
	}
	return nil
}

func execGPG(ctx context.Context, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, "gpg", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stderr.String(), err
}
