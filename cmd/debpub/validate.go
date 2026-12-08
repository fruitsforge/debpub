package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"debpub/internal/debian"
	"debpub/internal/repo"
)

var (
	validateDeep      bool
	validateVerifySig bool
	validateKeyring   string
	validateJSON      bool
)

var validateCmd = &cobra.Command{
	Use:     "validate [flags]",
	Aliases: []string{"verify"},
	Short:   "Validate repository metadata, signatures, checksums, and pool files",
	Long: `Inspects the Debian repository on the configured storage backend (S3, SFTP, or local directory)
and verifies Release/InRelease manifests, optional GPG signatures, Packages index checksums,
and referenced .deb package files in pool/.

By default, pool binary verification checks file existence and byte size. Pass --deep to
stream every .deb file and verify MD5sum, SHA1, SHA256, and SHA512 checksums.

Examples:
  debpub validate --dir /var/www/repos/apt -c bookworm
  debpub validate --storage s3 -b my-repo -c bookworm --deep --verify-signature --keyring pubkey.asc
  debpub verify --config debpub.json --json`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if err := loadConfigWithPrecedence(cmd); err != nil {
			return fmt.Errorf("config error: %w", err)
		}

		normalizeAndLogConfig(cmd, cfg)

		ctx := cmd.Context()
		if ctx == nil {
			ctx = context.Background()
		}

		backend, err := buildStorageBackend(ctx)
		if err != nil {
			return fmt.Errorf("storage backend error: %w", err)
		}
		if closer, ok := backend.(io.Closer); ok {
			defer func() { _ = closer.Close() }()
		}

		verifySig := validateVerifySig || validateKeyring != ""
		verifier := debian.NewGPGVerifier(validateKeyring, cfg.GPGExtraArgs)
		validator := repo.NewValidator(backend, verifier)

		report, err := validator.Validate(ctx, repo.ValidateOptions{
			Codename:        cfg.Codename,
			Deep:            validateDeep,
			VerifySignature: verifySig,
		})
		if err != nil {
			return err
		}

		if err := renderValidationReport(cmd.OutOrStdout(), report, validateJSON); err != nil {
			return fmt.Errorf("failed writing validation report: %w", err)
		}

		if !report.Valid {
			return fmt.Errorf("%w (%d issue(s) found)", repo.ErrValidationFailed, len(report.Issues))
		}
		return nil
	},
}

func renderValidationReport(w io.Writer, report *repo.ValidationReport, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}

	status := "VALID"
	if !report.Valid {
		status = "INVALID"
	}

	mode := "shallow (existence + size)"
	if report.Deep {
		mode = "deep (full checksums)"
	}

	if _, err := fmt.Fprintf(w, "Status:              %s\n", status); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Mode:                %s\n", mode); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Indices checked:     %d\n", report.IndicesChecked); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Packages checked:    %d\n", report.PackagesChecked); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Missing files:       %d\n", report.MissingFiles); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Corrupted checksums: %d\n", report.CorruptedChecksums); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Signature status:    %s\n", report.SignatureStatus); err != nil {
		return err
	}

	if len(report.Issues) > 0 {
		if _, err := fmt.Fprintf(w, "\nIssues (%d):\n", len(report.Issues)); err != nil {
			return err
		}
		for _, issue := range report.Issues {
			if _, err := fmt.Fprintf(w, "  - [%s] (%s) %s\n", issue.Kind, issue.Codename, issue.Message); err != nil {
				return err
			}
		}
	}

	return nil
}

func init() {
	validateCmd.Flags().BoolVar(&validateDeep, "deep", false, "Compute full file hashes for all .deb files in pool/ (default checks existence and size only)")
	validateCmd.Flags().BoolVar(&validateVerifySig, "verify-signature", false, "Verify GPG signature on Release.gpg / InRelease")
	validateCmd.Flags().StringVar(&validateKeyring, "keyring", "", "Public keyring file (.gpg or .asc) for GPG signature validation")
	validateCmd.Flags().BoolVar(&validateJSON, "json", false, "Output validation report in JSON format")
	rootCmd.AddCommand(validateCmd)
}
