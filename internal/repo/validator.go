package repo

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"slices"
	"strings"

	"github.com/dsnet/compress/bzip2"
	"github.com/ulikunitz/xz"

	"debpub/internal/debian"
	"debpub/internal/storage"
)

// Signature status constants reported in ValidationReport and DistributionReport.
const (
	SignatureValid    = "valid"
	SignatureInvalid  = "invalid"
	SignatureUnsigned = "unsigned"
	SignatureMissing  = "missing"
	SignatureMixed    = "mixed"
)

// Validation issue kind constants for machine-readable diagnostics.
const (
	IssueMissingRelease          = "missing_release"
	IssueParseError              = "parse_error"
	IssueSignatureInvalid        = "signature_invalid"
	IssueSignatureMissing        = "signature_missing"
	IssueMissingIndex            = "missing_index"
	IssueIndexChecksumMismatch   = "index_checksum_mismatch"
	IssueMissingPackage          = "missing_package"
	IssuePackageSizeMismatch     = "package_size_mismatch"
	IssuePackageChecksumMismatch = "package_checksum_mismatch"
)

// ErrValidationFailed is returned by CLI callers when a repository fails integrity checks.
var ErrValidationFailed = errors.New("repository validation failed")

// ValidateOptions controls how repository validation is executed.
type ValidateOptions struct {
	Codename        string
	Deep            bool
	VerifySignature bool
}

// ValidationIssue describes a single integrity problem detected during validation.
type ValidationIssue struct {
	Codename string `json:"codename"`
	Severity string `json:"severity"`
	Kind     string `json:"kind"`
	Path     string `json:"path,omitempty"`
	Package  string `json:"package,omitempty"`
	Version  string `json:"version,omitempty"`
	Arch     string `json:"arch,omitempty"`
	Message  string `json:"message"`
}

// DistributionReport summarizes validation findings for a single codename.
type DistributionReport struct {
	Codename           string            `json:"codename"`
	Valid              bool              `json:"valid"`
	SignatureStatus    string            `json:"signature_status"`
	IndicesChecked     int               `json:"indices_checked"`
	PackagesChecked    int               `json:"packages_checked"`
	MissingFiles       int               `json:"missing_files"`
	CorruptedChecksums int               `json:"corrupted_checksums"`
	Issues             []ValidationIssue `json:"issues,omitempty"`
}

// ValidationReport aggregates validation results across one or more distributions.
type ValidationReport struct {
	Valid              bool                 `json:"valid"`
	Deep               bool                 `json:"deep"`
	SignatureStatus    string               `json:"signature_status"`
	IndicesChecked     int                  `json:"indices_checked"`
	PackagesChecked    int                  `json:"packages_checked"`
	MissingFiles       int                  `json:"missing_files"`
	CorruptedChecksums int                  `json:"corrupted_checksums"`
	Distributions      []DistributionReport `json:"distributions"`
	Issues             []ValidationIssue    `json:"issues,omitempty"`
}

// Validator inspects Debian repository metadata, signatures, indices, and pool payloads.
type Validator struct {
	storage  storage.StorageBackend
	verifier debian.SignatureVerifier
}

// NewValidator initializes a new Validator engine.
func NewValidator(backend storage.StorageBackend, verifier debian.SignatureVerifier) *Validator {
	return &Validator{
		storage:  backend,
		verifier: verifier,
	}
}

type fileChecksums struct {
	size   int64
	md5    string
	sha1   string
	sha256 string
	sha512 string
}

type poolCheckResult struct {
	missing   bool
	checksums fileChecksums
}

// Validate inspects the configured repository and returns a structured ValidationReport.
// Operational I/O errors (e.g. network failure) are returned as error; repository integrity
// failures are recorded in report.Issues with report.Valid == false.
func (v *Validator) Validate(ctx context.Context, opts ValidateOptions) (*ValidationReport, error) {
	codenames, err := v.resolveCodenames(ctx, opts.Codename)
	if err != nil {
		return nil, err
	}
	if len(codenames) == 0 {
		return nil, errors.New("repo: no distributions found under dists/ (specify --codename)")
	}

	report := &ValidationReport{
		Valid:         true,
		Deep:          opts.Deep,
		Distributions: make([]DistributionReport, 0, len(codenames)),
	}

	poolCache := make(map[string]poolCheckResult)
	sigStatuses := make([]string, 0, len(codenames))

	for _, codename := range codenames {
		distReport, err := v.validateDistribution(ctx, codename, opts, poolCache)
		if err != nil {
			return nil, err
		}

		report.Distributions = append(report.Distributions, distReport)
		report.IndicesChecked += distReport.IndicesChecked
		report.PackagesChecked += distReport.PackagesChecked
		report.MissingFiles += distReport.MissingFiles
		report.CorruptedChecksums += distReport.CorruptedChecksums
		report.Issues = append(report.Issues, distReport.Issues...)
		sigStatuses = append(sigStatuses, distReport.SignatureStatus)
		if !distReport.Valid {
			report.Valid = false
		}
	}

	report.SignatureStatus = aggregateSignatureStatus(sigStatuses)
	return report, nil
}

func (v *Validator) resolveCodenames(ctx context.Context, codename string) ([]string, error) {
	if codename != "" {
		return []string{codename}, nil
	}

	entries, err := v.storage.List(ctx, "dists")
	if err != nil {
		return nil, fmt.Errorf("validate: failed listing dists/: %w", err)
	}

	discovered := make(map[string]bool)
	for _, item := range entries {
		clean := strings.TrimPrefix(strings.TrimPrefix(item, "/"), "dists/")
		parts := strings.Split(clean, "/")
		if len(parts) >= 2 && parts[0] != "" && !strings.HasPrefix(parts[0], ".") {
			discovered[parts[0]] = true
		}
	}

	codenames := make([]string, 0, len(discovered))
	for c := range discovered {
		codenames = append(codenames, c)
	}
	slices.Sort(codenames)
	return codenames, nil
}

func (v *Validator) validateDistribution(
	ctx context.Context,
	codename string,
	opts ValidateOptions,
	poolCache map[string]poolCheckResult,
) (DistributionReport, error) {
	slog.InfoContext(ctx, "Validating Debian distribution", "codename", codename, "deep", opts.Deep)

	dr := DistributionReport{
		Codename:        codename,
		Valid:           true,
		SignatureStatus: SignatureUnsigned,
	}

	addIssue := func(issue ValidationIssue) {
		issue.Codename = codename
		issue.Severity = "error"
		dr.Issues = append(dr.Issues, issue)
		dr.Valid = false
	}

	// 1. Fetch Release, Release.gpg, and InRelease
	releasePath := path.Join("dists", codename, "Release")
	releaseGPGPath := path.Join("dists", codename, "Release.gpg")
	inReleasePath := path.Join("dists", codename, "InRelease")

	releaseBytes, hasRelease, err := v.readOptionalFile(ctx, releasePath)
	if err != nil {
		return dr, fmt.Errorf("validate: failed reading %s: %w", releasePath, err)
	}
	releaseGPGBytes, hasReleaseGPG, err := v.readOptionalFile(ctx, releaseGPGPath)
	if err != nil {
		return dr, fmt.Errorf("validate: failed reading %s: %w", releaseGPGPath, err)
	}
	inReleaseBytes, hasInRelease, err := v.readOptionalFile(ctx, inReleasePath)
	if err != nil {
		return dr, fmt.Errorf("validate: failed reading %s: %w", inReleasePath, err)
	}

	if !hasRelease && !hasInRelease {
		dr.MissingFiles++
		if opts.VerifySignature {
			dr.SignatureStatus = SignatureMissing
		}
		addIssue(ValidationIssue{
			Kind:    IssueMissingRelease,
			Path:    releasePath,
			Message: fmt.Sprintf("neither %s nor %s exists", releasePath, inReleasePath),
		})
		return dr, nil
	}

	// 2. Verify GPG signatures when signed files exist or --verify-signature is requested
	v.verifySignatures(ctx, &dr, addIssue, opts.VerifySignature, releasePath, releaseBytes, hasRelease, releaseGPGPath, releaseGPGBytes, hasReleaseGPG, inReleasePath, inReleaseBytes, hasInRelease)

	// 3. Parse Release manifest (prefer plain Release, fall back to InRelease)
	manifestRaw := releaseBytes
	manifestPath := releasePath
	if !hasRelease {
		manifestRaw = inReleaseBytes
		manifestPath = inReleasePath
	}

	manifest, err := debian.ParseRelease(manifestRaw)
	if err != nil {
		addIssue(ValidationIssue{
			Kind:    IssueParseError,
			Path:    manifestPath,
			Message: fmt.Sprintf("failed parsing Release manifest: %v", err),
		})
		return dr, nil
	}

	// 4. Verify all index checksum entries declared in Release
	// Capture uncompressed Packages bytes (or compressed fallback per binary-<arch> dir) to avoid re-reading.
	packagesByDir := make(map[string]struct {
		relPath string
		data    []byte
	})

	for _, entry := range manifest.Indices {
		dr.IndicesChecked++
		storagePath := path.Join("dists", codename, entry.Path)

		var rawBytes []byte
		var actual fileChecksums
		var missing bool

		base := path.Base(entry.Path)
		dir := path.Dir(entry.Path)
		needBody := isPackagesVariant(base)

		if needBody {
			rawBytes, actual, missing, err = v.readAndHashFile(ctx, storagePath)
		} else {
			actual, missing, err = v.streamHashFile(ctx, storagePath)
		}
		if err != nil {
			return dr, fmt.Errorf("validate: failed reading index %s: %w", storagePath, err)
		}

		if missing {
			dr.MissingFiles++
			addIssue(ValidationIssue{
				Kind:    IssueMissingIndex,
				Path:    storagePath,
				Message: "index file referenced in Release is missing: " + entry.Path,
			})
			continue
		}

		if mismatches := compareIndexChecksums(entry, actual); len(mismatches) > 0 {
			dr.CorruptedChecksums++
			addIssue(ValidationIssue{
				Kind:    IssueIndexChecksumMismatch,
				Path:    storagePath,
				Message: fmt.Sprintf("checksum mismatch for %s: %s", entry.Path, strings.Join(mismatches, "; ")),
			})
		}

		if needBody {
			existing, ok := packagesByDir[dir]
			// Prefer uncompressed "Packages" over compressed variants if available.
			if !ok || (base == "Packages" && path.Base(existing.relPath) != "Packages") {
				packagesByDir[dir] = struct {
					relPath string
					data    []byte
				}{relPath: entry.Path, data: rawBytes}
			}
		}
	}

	// 5. Parse each Packages index and verify every package stanza's referenced pool/ file
	dirs := make([]string, 0, len(packagesByDir))
	for dir := range packagesByDir {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)

	for _, dir := range dirs {
		pkgFile := packagesByDir[dir]
		storagePath := path.Join("dists", codename, pkgFile.relPath)

		rawIndex, err := decodePackagesBytes(pkgFile.relPath, pkgFile.data)
		if err != nil {
			addIssue(ValidationIssue{
				Kind:    IssueParseError,
				Path:    storagePath,
				Message: fmt.Sprintf("failed decompressing %s: %v", pkgFile.relPath, err),
			})
			continue
		}

		idx, err := debian.ParseIndex(rawIndex)
		if err != nil {
			addIssue(ValidationIssue{
				Kind:    IssueParseError,
				Path:    storagePath,
				Message: fmt.Sprintf("failed parsing %s: %v", pkgFile.relPath, err),
			})
			continue
		}

		for _, stanza := range idx.Packages {
			dr.PackagesChecked++
			if err := v.verifyPackageStanza(ctx, stanza, opts.Deep, poolCache, &dr, addIssue); err != nil {
				return dr, err
			}
		}
	}

	return dr, nil
}

func (v *Validator) verifySignatures(
	ctx context.Context,
	dr *DistributionReport,
	addIssue func(ValidationIssue),
	requireSig bool,
	releasePath string,
	releaseBytes []byte,
	hasRelease bool,
	releaseGPGPath string,
	releaseGPGBytes []byte,
	hasReleaseGPG bool,
	inReleasePath string,
	inReleaseBytes []byte,
	hasInRelease bool,
) {
	hasSignedFiles := hasInRelease || hasReleaseGPG
	if !hasSignedFiles && !requireSig {
		dr.SignatureStatus = SignatureUnsigned
		return
	}
	if !hasSignedFiles && requireSig {
		dr.SignatureStatus = SignatureMissing
		addIssue(ValidationIssue{
			Kind:    IssueSignatureMissing,
			Path:    releasePath,
			Message: "GPG signature verification requested, but neither InRelease nor Release.gpg exists",
		})
		return
	}

	if v.verifier == nil {
		dr.SignatureStatus = SignatureInvalid
		addIssue(ValidationIssue{
			Kind:    IssueSignatureInvalid,
			Path:    releasePath,
			Message: "signed Release manifest found, but no GPG signature verifier is configured",
		})
		return
	}

	sigValid := true
	if hasInRelease {
		if err := v.verifier.VerifyClear(ctx, inReleaseBytes); err != nil {
			sigValid = false
			addIssue(ValidationIssue{
				Kind:    IssueSignatureInvalid,
				Path:    inReleasePath,
				Message: fmt.Sprintf("InRelease signature verification failed: %v", err),
			})
		}
	}

	if hasReleaseGPG {
		if !hasRelease {
			sigValid = false
			addIssue(ValidationIssue{
				Kind:    IssueSignatureInvalid,
				Path:    releaseGPGPath,
				Message: "Release.gpg exists without a corresponding Release file",
			})
		} else if err := v.verifier.VerifyDetached(ctx, releaseBytes, releaseGPGBytes); err != nil {
			sigValid = false
			addIssue(ValidationIssue{
				Kind:    IssueSignatureInvalid,
				Path:    releaseGPGPath,
				Message: fmt.Sprintf("Release.gpg detached signature verification failed: %v", err),
			})
		}
	}

	if sigValid {
		dr.SignatureStatus = SignatureValid
	} else {
		dr.SignatureStatus = SignatureInvalid
	}
}

func (v *Validator) verifyPackageStanza(
	ctx context.Context,
	stanza *debian.PackageStanza,
	deep bool,
	poolCache map[string]poolCheckResult,
	dr *DistributionReport,
	addIssue func(ValidationIssue),
) error {
	if stanza.Filename == "" {
		dr.MissingFiles++
		addIssue(ValidationIssue{
			Kind:    IssueMissingPackage,
			Package: stanza.Package,
			Version: stanza.Version,
			Arch:    stanza.Architecture,
			Message: fmt.Sprintf("package %s (%s/%s) has empty Filename field", stanza.Package, stanza.Version, stanza.Architecture),
		})
		return nil
	}

	cached, ok := poolCache[stanza.Filename]
	if !ok {
		if deep {
			sums, missing, err := v.streamHashFile(ctx, stanza.Filename)
			if err != nil {
				return fmt.Errorf("validate: failed reading package %s: %w", stanza.Filename, err)
			}
			cached = poolCheckResult{missing: missing, checksums: sums}
		} else {
			sz, err := v.storage.Size(ctx, stanza.Filename)
			if err != nil {
				if errors.Is(err, storage.ErrNotFound) {
					cached = poolCheckResult{missing: true}
				} else {
					return fmt.Errorf("validate: failed stat package %s: %w", stanza.Filename, err)
				}
			} else {
				cached = poolCheckResult{checksums: fileChecksums{size: sz}}
			}
		}
		poolCache[stanza.Filename] = cached
	}

	if cached.missing {
		dr.MissingFiles++
		addIssue(ValidationIssue{
			Kind:    IssueMissingPackage,
			Path:    stanza.Filename,
			Package: stanza.Package,
			Version: stanza.Version,
			Arch:    stanza.Architecture,
			Message: "referenced package file missing in pool: " + stanza.Filename,
		})
		return nil
	}

	if !deep {
		if stanza.Size > 0 && cached.checksums.size != stanza.Size {
			dr.CorruptedChecksums++
			addIssue(ValidationIssue{
				Kind:    IssuePackageSizeMismatch,
				Path:    stanza.Filename,
				Package: stanza.Package,
				Version: stanza.Version,
				Arch:    stanza.Architecture,
				Message: fmt.Sprintf("size mismatch for %s: actual %d bytes, expected %d bytes", stanza.Filename, cached.checksums.size, stanza.Size),
			})
		}
		return nil
	}

	if mismatches := comparePackageChecksums(stanza, cached.checksums); len(mismatches) > 0 {
		dr.CorruptedChecksums++
		addIssue(ValidationIssue{
			Kind:    IssuePackageChecksumMismatch,
			Path:    stanza.Filename,
			Package: stanza.Package,
			Version: stanza.Version,
			Arch:    stanza.Architecture,
			Message: fmt.Sprintf("checksum mismatch for %s: %s", stanza.Filename, strings.Join(mismatches, "; ")),
		})
	}
	return nil
}

func (v *Validator) readOptionalFile(ctx context.Context, filePath string) ([]byte, bool, error) {
	rc, err := v.storage.Get(ctx, filePath)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func (v *Validator) readAndHashFile(ctx context.Context, filePath string) ([]byte, fileChecksums, bool, error) {
	rc, err := v.storage.Get(ctx, filePath)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, fileChecksums{}, true, nil
		}
		return nil, fileChecksums{}, false, err
	}
	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, fileChecksums{}, false, err
	}

	md5Sum := md5.Sum(data)
	sha1Sum := sha1.Sum(data)
	sha256Sum := sha256.Sum256(data)
	sha512Sum := sha512.Sum512(data)

	return data, fileChecksums{
		size:   int64(len(data)),
		md5:    hex.EncodeToString(md5Sum[:]),
		sha1:   hex.EncodeToString(sha1Sum[:]),
		sha256: hex.EncodeToString(sha256Sum[:]),
		sha512: hex.EncodeToString(sha512Sum[:]),
	}, false, nil
}

func (v *Validator) streamHashFile(ctx context.Context, filePath string) (fileChecksums, bool, error) {
	rc, err := v.storage.Get(ctx, filePath)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return fileChecksums{}, true, nil
		}
		return fileChecksums{}, false, err
	}
	defer func() { _ = rc.Close() }()

	hMD5 := md5.New()
	hSHA1 := sha1.New()
	hSHA256 := sha256.New()
	hSHA512 := sha512.New()

	n, err := io.Copy(io.MultiWriter(hMD5, hSHA1, hSHA256, hSHA512), rc)
	if err != nil {
		return fileChecksums{}, false, err
	}

	return fileChecksums{
		size:   n,
		md5:    hex.EncodeToString(hMD5.Sum(nil)),
		sha1:   hex.EncodeToString(hSHA1.Sum(nil)),
		sha256: hex.EncodeToString(hSHA256.Sum(nil)),
		sha512: hex.EncodeToString(hSHA512.Sum(nil)),
	}, false, nil
}

func compareIndexChecksums(expected debian.IndexChecksum, actual fileChecksums) []string {
	var mismatches []string
	if actual.size != expected.Size {
		mismatches = append(mismatches, fmt.Sprintf("Size actual=%d expected=%d", actual.size, expected.Size))
	}
	if expected.MD5 != "" && !strings.EqualFold(actual.md5, expected.MD5) {
		mismatches = append(mismatches, fmt.Sprintf("MD5Sum actual=%s expected=%s", actual.md5, expected.MD5))
	}
	if expected.SHA1 != "" && !strings.EqualFold(actual.sha1, expected.SHA1) {
		mismatches = append(mismatches, fmt.Sprintf("SHA1 actual=%s expected=%s", actual.sha1, expected.SHA1))
	}
	if expected.SHA256 != "" && !strings.EqualFold(actual.sha256, expected.SHA256) {
		mismatches = append(mismatches, fmt.Sprintf("SHA256 actual=%s expected=%s", actual.sha256, expected.SHA256))
	}
	if expected.SHA512 != "" && !strings.EqualFold(actual.sha512, expected.SHA512) {
		mismatches = append(mismatches, fmt.Sprintf("SHA512 actual=%s expected=%s", actual.sha512, expected.SHA512))
	}
	return mismatches
}

func comparePackageChecksums(stanza *debian.PackageStanza, actual fileChecksums) []string {
	var mismatches []string
	if stanza.Size > 0 && actual.size != stanza.Size {
		mismatches = append(mismatches, fmt.Sprintf("Size actual=%d expected=%d", actual.size, stanza.Size))
	}
	if stanza.MD5sum != "" && !strings.EqualFold(actual.md5, stanza.MD5sum) {
		mismatches = append(mismatches, fmt.Sprintf("MD5sum actual=%s expected=%s", actual.md5, stanza.MD5sum))
	}
	if stanza.SHA1 != "" && !strings.EqualFold(actual.sha1, stanza.SHA1) {
		mismatches = append(mismatches, fmt.Sprintf("SHA1 actual=%s expected=%s", actual.sha1, stanza.SHA1))
	}
	if stanza.SHA256 != "" && !strings.EqualFold(actual.sha256, stanza.SHA256) {
		mismatches = append(mismatches, fmt.Sprintf("SHA256 actual=%s expected=%s", actual.sha256, stanza.SHA256))
	}
	if stanza.SHA512 != "" && !strings.EqualFold(actual.sha512, stanza.SHA512) {
		mismatches = append(mismatches, fmt.Sprintf("SHA512 actual=%s expected=%s", actual.sha512, stanza.SHA512))
	}
	return mismatches
}

func decodePackagesBytes(relPath string, data []byte) ([]byte, error) {
	switch {
	case strings.HasSuffix(relPath, ".gz"):
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer func() { _ = gr.Close() }()
		return io.ReadAll(gr)
	case strings.HasSuffix(relPath, ".bz2"):
		br, err := bzip2.NewReader(bytes.NewReader(data), nil)
		if err != nil {
			return nil, err
		}
		defer func() { _ = br.Close() }()
		return io.ReadAll(br)
	case strings.HasSuffix(relPath, ".xz"):
		xr, err := xz.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		return io.ReadAll(xr)
	default:
		return data, nil
	}
}

func aggregateSignatureStatus(statuses []string) string {
	if len(statuses) == 0 {
		return SignatureUnsigned
	}
	first := statuses[0]
	for _, s := range statuses[1:] {
		if s != first {
			if slices.Contains(statuses, SignatureInvalid) {
				return SignatureInvalid
			}
			if slices.Contains(statuses, SignatureMissing) {
				return SignatureMissing
			}
			return SignatureMixed
		}
	}
	return first
}
