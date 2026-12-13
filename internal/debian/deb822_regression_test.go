package debian

import (
	"strings"
	"testing"
)

func TestValidateControlIdentity(t *testing.T) {
	tests := []struct {
		name    string
		ctrl    PackageControl
		wantErr bool
	}{
		{
			name: "valid standard",
			ctrl: PackageControl{Package: "my-app+1.0", Version: "1:2.3.4-1~bpo12+1", Architecture: "amd64"},
		},
		{
			name:    "empty package",
			ctrl:    PackageControl{Package: "", Version: "1.0.0", Architecture: "amd64"},
			wantErr: true,
		},
		{
			name:    "traversal package",
			ctrl:    PackageControl{Package: "a/../../../../tmp/evil", Version: "1.0.0", Architecture: "amd64"},
			wantErr: true,
		},
		{
			name:    "traversal arch",
			ctrl:    PackageControl{Package: "myapp", Version: "1.0.0", Architecture: "../../../dists/bookworm"},
			wantErr: true,
		},
		{
			name:    "traversal version",
			ctrl:    PackageControl{Package: "myapp", Version: "1.0/../../evil", Architecture: "amd64"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateControlIdentity(tt.ctrl)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateControlIdentity(%+v) err = %v, wantErr %v", tt.ctrl, err, tt.wantErr)
			}
		})
	}
}

func TestDeb822MultilineRoundTripAndDeterminism(t *testing.T) {
	raw := "" +
		"# top-level comment ignored\n" +
		"Package: demo\n" +
		"Version: 1.0.0\n" +
		"Architecture: amd64\n" +
		"Maintainer: Test <test@example.com>\n" +
		"Sha256: deadbeef\n" +
		"X-Zeta: 1\n" +
		"X-Alpha: 2\n" +
		"Filename: pool/main/d/demo/demo_1.0.0_amd64.deb\n" +
		"Size: 123\n" +
		"Description: Short synopsis\n" +
		" First paragraph line.\n" +
		" .\n" +
		" Second paragraph line.\n" +
		"  indented verbatim\n" +
		" # hash-prefixed continuation\n"

	paras, err := ParseParagraphs(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ParseParagraphs: %v", err)
	}
	if len(paras) != 1 {
		t.Fatalf("len(paras) = %d, want 1", len(paras))
	}

	stanza := ParagraphToStanza(paras[0])

	// Verify multiline description preserved synopsis, blank line, indent, and '#' line
	wantDesc := "Short synopsis\nFirst paragraph line.\n\nSecond paragraph line.\n indented verbatim\n# hash-prefixed continuation"
	if stanza.Description != wantDesc {
		t.Errorf("Description mismatch:\ngot:  %q\nwant: %q", stanza.Description, wantDesc)
	}

	// Verify case-insensitive standardKeys prevented Sha256 duplication in CustomFields
	if _, dup := stanza.CustomFields["Sha256"]; dup {
		t.Errorf("Sha256 was duplicated into CustomFields: %+v", stanza.CustomFields)
	}
	if stanza.SHA256 != "deadbeef" {
		t.Errorf("SHA256 = %q, want deadbeef", stanza.SHA256)
	}

	// Verify deterministic serialization, synopsis on Description line, Description last
	out1 := stanza.ToParagraph().String()
	out2 := stanza.ToParagraph().String()
	if out1 != out2 {
		t.Errorf("ToParagraph().String() is non-deterministic")
	}
	if !strings.Contains(out1, "Description: Short synopsis\n First paragraph line.\n .\n Second paragraph line.\n  indented verbatim\n # hash-prefixed continuation\n") {
		t.Errorf("serialized Description does not conform to deb-control(5):\n%s", out1)
	}
	if strings.Index(out1, "X-Alpha:") > strings.Index(out1, "X-Zeta:") {
		t.Errorf("CustomFields not sorted deterministically:\n%s", out1)
	}
	if strings.Index(out1, "SHA256:") > strings.Index(out1, "Description:") {
		t.Errorf("Description should appear after checksums:\n%s", out1)
	}
}
