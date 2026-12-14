package debian

import (
	"context"
	"strings"
	"testing"
)

func TestClearsignPrefixSmugglingAndMultiParagraph(t *testing.T) {
	validBody := "Origin: Test\nCodename: bookworm\nDate: Mon, 01 Jan 2024 00:00:00 UTC\n"
	validClear := "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA256\n\n" +
		validBody +
		"-----BEGIN PGP SIGNATURE-----\nFAKE\n-----END PGP SIGNATURE-----\n"

	gotBody, err := ExtractClearsignedBody([]byte(validClear))
	if err != nil {
		t.Fatalf("ExtractClearsignedBody(valid) unexpected error: %v", err)
	}
	if string(gotBody) != validBody {
		t.Fatalf("ExtractClearsignedBody(valid) = %q, want %q", string(gotBody), validBody)
	}

	// Prefix-smuggled payload: unsigned forged paragraph prepended before valid clearsign block.
	smuggled := "Origin: Forged\nCodename: bookworm\n\n" + validClear
	if _, err := ParseRelease([]byte(smuggled)); err == nil {
		t.Fatal("ParseRelease accepted prefix-smuggled clearsigned Release")
	}
	if _, err := ExtractClearsignedBody([]byte(smuggled)); err == nil {
		t.Fatal("ExtractClearsignedBody accepted prefix-smuggled clearsigned Release")
	}

	// GPGVerifier.VerifyClear must reject prefix-smuggled input before invoking gpg.
	verifier := NewGPGVerifier("", nil)
	if err := verifier.VerifyClear(context.Background(), []byte(smuggled)); err == nil {
		t.Fatal("VerifyClear accepted prefix-smuggled InRelease")
	} else if !strings.Contains(err.Error(), "invalid clearsign envelope") {
		t.Errorf("VerifyClear error = %q, want invalid clearsign envelope", err.Error())
	}

	// Plain Release with multiple paragraphs must be rejected.
	multiPara := "Origin: Test\nCodename: bookworm\n\nOrigin: Extra\nCodename: extra\n"
	if _, err := ParseRelease([]byte(multiPara)); err == nil {
		t.Fatal("ParseRelease accepted multi-paragraph Release manifest")
	}
}
