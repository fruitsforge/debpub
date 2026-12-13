package debian

import (
	"slices"
	"strings"
	"testing"
)

func TestParseRelease(t *testing.T) {
	sample := &ReleaseManifest{
		Origin:        "debpub-test",
		Label:         "Test Repo",
		Suite:         "stable",
		Codename:      "bookworm",
		Date:          "Mon, 07 Dec 2026 12:00:00 UTC",
		ValidUntil:    "Mon, 14 Dec 2026 12:00:00 UTC",
		Architectures: []string{"amd64", "arm64"},
		Components:    []string{"main", "contrib"},
		Description:   "Test Debian Repository",
		Indices: []IndexChecksum{
			{
				Path:   "main/binary-amd64/Packages",
				Size:   1024,
				MD5:    "d41d8cd98f00b204e9800998ecf8427e",
				SHA1:   "da39a3ee5e6b4b0d3255bfef95601890afd80709",
				SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
				SHA512: "cf83e1357eefb8bdf1542850d66d8007d620e4050b5715dc83f4a921d36ce9ce47d0d13c5d85f2b0ff8318d2877eec2f63b931bd47417a81a538327af927da3e",
			},
			{
				Path:   "main/binary-amd64/Packages.gz",
				Size:   512,
				MD5:    "098f6bcd4621d373cade4e832627b4f6",
				SHA1:   "a94a8fe5ccb19ba61c4c0873d391e987982fbbd3",
				SHA256: "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
				SHA512: "ee26b0dd4af7e749aa1a8ee3c10ae9923f618980772e473f8819a5d4940e0db27ac185f8a0e1d5f84f88bc887fd67b143732c304cc5fa9ad8e6f57f50028a8ff",
			},
		},
	}

	rawRelease := GenerateRelease(sample)
	inRelease := append(
		[]byte("-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\n\n"),
		append(rawRelease, []byte("-----BEGIN PGP SIGNATURE-----\nVersion: GnuPG v2\n\niQEzBAEBCAAdFiEE...\n-----END PGP SIGNATURE-----\n")...)...,
	)

	tests := []struct {
		name      string
		input     []byte
		wantErr   bool
		wantCount int
	}{
		{
			name:      "round-trip plain Release",
			input:     rawRelease,
			wantErr:   false,
			wantCount: 2,
		},
		{
			name:      "clearsigned InRelease",
			input:     inRelease,
			wantErr:   false,
			wantCount: 2,
		},
		{
			name:    "empty input returns error",
			input:   []byte("   \n\n"),
			wantErr: true,
		},
		{
			name:    "malformed checksum line returns error",
			input:   []byte("Codename: bookworm\nSHA256:\n onlytwofields 123\n"),
			wantErr: true,
		},
		{
			name: "inconsistent size across checksum tables returns error",
			input: []byte(strings.Join([]string{
				"Codename: bookworm",
				"MD5Sum:",
				" d41d8cd98f00b204e9800998ecf8427e 100 main/binary-amd64/Packages",
				"SHA256:",
				" e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855 200 main/binary-amd64/Packages",
			}, "\n") + "\n"),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseRelease(tt.input)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseRelease() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got.Codename != sample.Codename {
				t.Errorf("Codename = %q, want %q", got.Codename, sample.Codename)
			}
			if got.Origin != sample.Origin {
				t.Errorf("Origin = %q, want %q", got.Origin, sample.Origin)
			}
			if got.ValidUntil != sample.ValidUntil {
				t.Errorf("ValidUntil = %q, want %q", got.ValidUntil, sample.ValidUntil)
			}
			if !slices.Equal(got.Architectures, []string{"amd64", "arm64"}) {
				t.Errorf("Architectures = %v, want [amd64 arm64]", got.Architectures)
			}
			if !slices.Equal(got.Components, []string{"contrib", "main"}) {
				t.Errorf("Components = %v, want [contrib main]", got.Components)
			}
			if len(got.Indices) != tt.wantCount {
				t.Fatalf("len(Indices) = %d, want %d", len(got.Indices), tt.wantCount)
			}
			if got.Indices[0] != sample.Indices[0] {
				t.Errorf("Indices[0] = %+v, want %+v", got.Indices[0], sample.Indices[0])
			}
			if got.Indices[1] != sample.Indices[1] {
				t.Errorf("Indices[1] = %+v, want %+v", got.Indices[1], sample.Indices[1])
			}
		})
	}
}

func TestStripPGPClearsignDashEscape(t *testing.T) {
	signed := "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\n\nCodename: bookworm\nDescription: - - dash test\n- -Leading dash\n-----BEGIN PGP SIGNATURE-----\nMOCK\n-----END PGP SIGNATURE-----\n"
	plain, err := stripPGPClearsign([]byte(signed))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(string(plain), "-Leading dash") {
		t.Errorf("expected unescaped leading dash, got:\n%s", string(plain))
	}
	if strings.Contains(string(plain), "BEGIN PGP") {
		t.Errorf("expected PGP headers removed, got:\n%s", string(plain))
	}

	// Truncated clearsigned message must error
	truncated := "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\n\nCodename: bookworm\n-----BEGIN PGP SIGNATURE-----\nMOCK\n"
	if _, err := stripPGPClearsign([]byte(truncated)); err == nil {
		t.Error("expected error for truncated clearsigned message missing END PGP SIGNATURE")
	}

	// Trailing content after END PGP SIGNATURE must error
	trailing := signed + "Codename: evil\n"
	if _, err := stripPGPClearsign([]byte(trailing)); err == nil {
		t.Error("expected error for trailing content after END PGP SIGNATURE")
	}
}
