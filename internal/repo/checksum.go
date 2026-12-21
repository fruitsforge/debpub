// Shared cryptographic hashing and Debian checksum verification helpers (MD5, SHA1, SHA256, SHA512).
package repo

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/fruitsforge/debpub/internal/debian"
)

type fileChecksums struct {
	size   int64
	md5    string
	sha1   string
	sha256 string
	sha512 string
}

func hashBytes(data []byte) fileChecksums {
	md5Sum := md5.Sum(data)
	sha1Sum := sha1.Sum(data)
	sha256Sum := sha256.Sum256(data)
	sha512Sum := sha512.Sum512(data)

	return fileChecksums{
		size:   int64(len(data)),
		md5:    hex.EncodeToString(md5Sum[:]),
		sha1:   hex.EncodeToString(sha1Sum[:]),
		sha256: hex.EncodeToString(sha256Sum[:]),
		sha512: hex.EncodeToString(sha512Sum[:]),
	}
}

// copyAndHash streams src while computing MD5, SHA1, SHA256, and SHA512 digests.
// If dst is non-nil, bytes read from src are also written to dst.
func copyAndHash(dst io.Writer, src io.Reader) (fileChecksums, error) {
	hMD5 := md5.New()
	hSHA1 := sha1.New()
	hSHA256 := sha256.New()
	hSHA512 := sha512.New()

	writers := make([]io.Writer, 0, 5)
	if dst != nil {
		writers = append(writers, dst)
	}
	writers = append(writers, hMD5, hSHA1, hSHA256, hSHA512)

	n, err := io.Copy(io.MultiWriter(writers...), src)
	if err != nil {
		return fileChecksums{}, err
	}

	return fileChecksums{
		size:   n,
		md5:    hex.EncodeToString(hMD5.Sum(nil)),
		sha1:   hex.EncodeToString(hSHA1.Sum(nil)),
		sha256: hex.EncodeToString(hSHA256.Sum(nil)),
		sha512: hex.EncodeToString(hSHA512.Sum(nil)),
	}, nil
}

func hashLocalFile(localPath string) (fileChecksums, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return fileChecksums{}, err
	}
	defer func() { _ = f.Close() }()

	return copyAndHash(nil, f)
}

func compareIndexChecksums(expected debian.IndexChecksum, actual fileChecksums) []string {
	var mismatches []string
	if actual.size != expected.Size {
		mismatches = append(mismatches, fmt.Sprintf("Size actual=%d expected=%d", actual.size, expected.Size))
	}
	if expected.MD5 == "" && expected.SHA1 == "" && expected.SHA256 == "" && expected.SHA512 == "" {
		mismatches = append(mismatches, "no cryptographic checksums declared in Release index entry")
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
	if stanza.Size <= 0 {
		mismatches = append(mismatches, fmt.Sprintf("Size missing or invalid (%d)", stanza.Size))
	} else if actual.size != stanza.Size {
		mismatches = append(mismatches, fmt.Sprintf("Size actual=%d expected=%d", actual.size, stanza.Size))
	}
	if stanza.MD5sum == "" && stanza.SHA1 == "" && stanza.SHA256 == "" && stanza.SHA512 == "" {
		mismatches = append(mismatches, "no cryptographic checksums declared in package stanza")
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
