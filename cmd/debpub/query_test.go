package cmd

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fruitsforge/debpub/internal/config"
	"github.com/fruitsforge/debpub/internal/debian"
	"github.com/fruitsforge/debpub/internal/logging"
	"github.com/fruitsforge/debpub/internal/testutil"
)

func resetQueryCmdState(t *testing.T) {
	t.Helper()
	*cfg = *config.DefaultConfig()
	configFile = ""
	verbosity = 0
	listArch = ""
	listPattern = ""
	listJSON = false
	showArch = ""
	showJSON = false
}

func seedCLIQueryRepo(t *testing.T) string {
	t.Helper()

	tempDir := t.TempDir()
	repoDir := filepath.Join(tempDir, "repo")
	incomingDir := filepath.Join(tempDir, "incoming")
	if err := os.MkdirAll(incomingDir, 0755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}

	writeDeb := func(opts testutil.DebOptions) string {
		t.Helper()
		data := testutil.CreateTestDeb(t, opts)
		p := filepath.Join(incomingDir, opts.Package+"_"+opts.Version+"_"+opts.Architecture+".deb")
		if err := os.WriteFile(p, data, 0644); err != nil {
			t.Fatalf("failed writing deb: %v", err)
		}
		return p
	}

	debAmdV1 := writeDeb(testutil.DebOptions{
		Package:      "my-service",
		Version:      "1.0.0",
		Architecture: "amd64",
		Maintainer:   "Ops Team <ops@example.com>",
		Description:  "My service v1",
		CustomFields: map[string]string{
			"Section":  "net",
			"Depends":  "libc6 (>= 2.31)",
			"Homepage": "https://example.com/my-service",
		},
	})
	debAmdV2 := writeDeb(testutil.DebOptions{
		Package:      "my-service",
		Version:      "2.0.0",
		Architecture: "amd64",
		Maintainer:   "Ops Team <ops@example.com>",
		Description:  "My service v2",
		CustomFields: map[string]string{
			"Section":  "net",
			"Depends":  "libc6 (>= 2.36)",
			"Homepage": "https://example.com/my-service",
		},
	})
	debArmV2 := writeDeb(testutil.DebOptions{
		Package:      "my-service",
		Version:      "2.0.0",
		Architecture: "arm64",
		Maintainer:   "Ops Team <ops@example.com>",
		Description:  "My service v2",
		CustomFields: map[string]string{
			"Section":  "net",
			"Depends":  "libc6 (>= 2.36)",
			"Homepage": "https://example.com/my-service",
		},
	})
	debUtil := writeDeb(testutil.DebOptions{
		Package:      "helper-tool",
		Version:      "0.9.1",
		Architecture: "amd64",
		Description:  "Helper utility",
		CustomFields: map[string]string{
			"Section": "utils",
		},
	})

	resetQueryCmdState(t)
	cfg.Storage = "file"
	cfg.LocalDir = repoDir
	cfg.Codename = "bookworm"
	cfg.Component = "main"
	cfg.PreserveVersions = true

	if err := publishCmd.RunE(publishCmd, []string{debAmdV1, debAmdV2, debArmV2, debUtil}); err != nil {
		t.Fatalf("publishCmd.RunE failed: %v", err)
	}

	return repoDir
}

func TestListCmdTableAndJSON(t *testing.T) {
	repoDir := seedCLIQueryRepo(t)

	t.Run("formatted table output", func(t *testing.T) {
		resetQueryCmdState(t)
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		cfg.Component = "main"

		var stdout bytes.Buffer
		listCmd.SetOut(&stdout)
		t.Cleanup(func() { listCmd.SetOut(nil) })

		if err := listCmd.RunE(listCmd, nil); err != nil {
			t.Fatalf("listCmd.RunE failed: %v", err)
		}

		out := stdout.String()
		for _, want := range []string{
			"PACKAGE", "VERSION", "ARCHITECTURE", "SECTION", "SIZE",
			"helper-tool", "0.9.1", "utils",
			"my-service", "2.0.0", "1.0.0", "amd64", "arm64", "net",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("table output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("filtered json output with verbose stderr logs kept separate", func(t *testing.T) {
		resetQueryCmdState(t)
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		cfg.Component = "main"
		listArch = "amd64"
		listPattern = "my-*"
		listJSON = true
		verbosity = 2

		var stdout, stderr bytes.Buffer
		listCmd.SetOut(&stdout)
		listCmd.SetErr(&stderr)
		prevLogger := slog.Default()
		slog.SetDefault(logging.NewLogger(&stderr, verbosity))
		t.Cleanup(func() {
			slog.SetDefault(prevLogger)
			listCmd.SetOut(nil)
			listCmd.SetErr(nil)
		})

		if err := listCmd.RunE(listCmd, nil); err != nil {
			t.Fatalf("listCmd.RunE failed: %v", err)
		}

		var stanzas []debian.PackageStanza
		if err := json.Unmarshal(stdout.Bytes(), &stanzas); err != nil {
			t.Fatalf("failed unmarshaling JSON stdout: %v\nstdout:\n%s", err, stdout.String())
		}
		if len(stanzas) != 2 {
			t.Fatalf("len(stanzas) = %d, want 2", len(stanzas))
		}
		if stanzas[0].Package != "my-service" || stanzas[0].Version != "2.0.0" || stanzas[0].Architecture != "amd64" {
			t.Errorf("unexpected first stanza: %+v", stanzas[0])
		}
		if stanzas[0].Size <= 0 {
			t.Errorf("expected positive exact byte size in JSON, got %d", stanzas[0].Size)
		}
		if !strings.Contains(stderr.String(), "level=DEBUG") {
			t.Errorf("expected DEBUG logs on stderr at -vv, got:\n%s", stderr.String())
		}
	})

	t.Run("empty json result outputs empty array", func(t *testing.T) {
		resetQueryCmdState(t)
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		cfg.Component = "main"
		listPattern = "no-match-*"
		listJSON = true

		var stdout bytes.Buffer
		listCmd.SetOut(&stdout)
		t.Cleanup(func() { listCmd.SetOut(nil) })

		if err := listCmd.RunE(listCmd, nil); err != nil {
			t.Fatalf("listCmd.RunE failed: %v", err)
		}

		if got := strings.TrimSpace(stdout.String()); got != "[]" {
			t.Errorf("empty JSON output = %q, want %q", got, "[]")
		}
	})
}

func TestShowCmdDeb822AndJSON(t *testing.T) {
	repoDir := seedCLIQueryRepo(t)

	t.Run("deb822 stanza for specific version", func(t *testing.T) {
		resetQueryCmdState(t)
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		cfg.Component = "main"

		var stdout bytes.Buffer
		showCmd.SetOut(&stdout)
		t.Cleanup(func() { showCmd.SetOut(nil) })

		if err := showCmd.RunE(showCmd, []string{"my-service", "1.0.0"}); err != nil {
			t.Fatalf("showCmd.RunE failed: %v", err)
		}

		out := stdout.String()
		for _, want := range []string{
			"Package: my-service",
			"Version: 1.0.0",
			"Architecture: amd64",
			"Maintainer: Ops Team <ops@example.com>",
			"Depends: libc6 (>= 2.31)",
			"Homepage: https://example.com/my-service",
			"Description: My service v1",
			"SHA256: ",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("deb822 output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("json output is always an array even for single match", func(t *testing.T) {
		resetQueryCmdState(t)
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = "bookworm"
		cfg.Component = "main"
		showArch = "amd64"
		showJSON = true

		var stdout bytes.Buffer
		showCmd.SetOut(&stdout)
		t.Cleanup(func() { showCmd.SetOut(nil) })

		if err := showCmd.RunE(showCmd, []string{"my-service"}); err != nil {
			t.Fatalf("showCmd.RunE failed: %v", err)
		}

		var stanzas []debian.PackageStanza
		if err := json.Unmarshal(stdout.Bytes(), &stanzas); err != nil {
			t.Fatalf("expected JSON array from show --json, got error: %v\nstdout:\n%s", err, stdout.String())
		}
		if len(stanzas) != 1 {
			t.Fatalf("len(stanzas) = %d, want 1", len(stanzas))
		}
		if stanzas[0].Version != "2.0.0" || stanzas[0].Depends != "libc6 (>= 2.36)" {
			t.Errorf("unexpected stanza: %+v", stanzas[0])
		}
	})

	t.Run("missing codename returns validation error", func(t *testing.T) {
		resetQueryCmdState(t)
		cfg.Storage = "file"
		cfg.LocalDir = repoDir
		cfg.Codename = ""

		err := showCmd.RunE(showCmd, []string{"my-service"})
		if err == nil || !strings.Contains(err.Error(), "--codename") {
			t.Fatalf("expected --codename validation error, got: %v", err)
		}
	})
}
