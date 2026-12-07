package cmd

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func resetVerboseState(t *testing.T) {
	t.Helper()
	prevLogger := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(prevLogger)
		verbosity = 0
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		if f := rootCmd.PersistentFlags().Lookup("verbose"); f != nil {
			_ = f.Value.Set("0")
			f.Changed = false
		}
		if f := rootCmd.Flags().Lookup("version"); f != nil {
			_ = f.Value.Set("false")
			f.Changed = false
		}
	})
}

func TestVerboseFlagParsing(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		wantCount int
	}{
		{name: "no verbose flag", args: []string{}, wantCount: 0},
		{name: "single -v", args: []string{"-v"}, wantCount: 1},
		{name: "double -vv", args: []string{"-vv"}, wantCount: 2},
		{name: "triple -vvv", args: []string{"-vvv"}, wantCount: 3},
		{name: "quadruple -vvvv", args: []string{"-vvvv"}, wantCount: 4},
		{name: "long --verbose repeated", args: []string{"--verbose", "--verbose"}, wantCount: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetVerboseState(t)
			verbosity = 0
			if f := rootCmd.PersistentFlags().Lookup("verbose"); f != nil {
				_ = f.Value.Set("0")
				f.Changed = false
			}

			if err := rootCmd.PersistentFlags().Parse(tt.args); err != nil {
				t.Fatalf("Parse(%v) unexpected error: %v", tt.args, err)
			}
			if verbosity != tt.wantCount {
				t.Errorf("verbosity = %d, want %d", verbosity, tt.wantCount)
			}
		})
	}
}

func TestVersionFlagStillWorksWithVerboseShorthand(t *testing.T) {
	resetVerboseState(t)

	var stdout, stderr bytes.Buffer
	rootCmd.SetOut(&stdout)
	rootCmd.SetErr(&stderr)
	rootCmd.SetArgs([]string{"--version"})

	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("debpub --version failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "debpub version") {
		t.Errorf("expected version output, got stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestPublishWithVerboseFlagsDoesNotFail(t *testing.T) {
	tests := []struct {
		name       string
		flag       string
		wantDebug  bool
		wantTrace  bool
		wantSource bool
	}{
		{name: "publish with -v", flag: "-v", wantDebug: true, wantTrace: false, wantSource: false},
		{name: "publish with -vv", flag: "-vv", wantDebug: true, wantTrace: true, wantSource: true},
		{name: "publish with -vvv", flag: "-vvv", wantDebug: true, wantTrace: true, wantSource: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetVerboseState(t)

			tempDir := t.TempDir()
			repoDir := filepath.Join(tempDir, "repo")
			debPath := filepath.Join(tempDir, "verbose-pkg_1.0.0_amd64.deb")
			debBytes := createDummyDebContent(t, "verbose-pkg", "1.0.0", "amd64")
			if err := os.WriteFile(debPath, debBytes, 0644); err != nil {
				t.Fatalf("failed writing test deb: %v", err)
			}

			var stdout, stderr bytes.Buffer
			rootCmd.SetOut(&stdout)
			rootCmd.SetErr(&stderr)
			rootCmd.SetArgs([]string{
				"publish",
				tt.flag,
				"--storage", "file",
				"--dir", repoDir,
				"--codename", "bookworm",
				"--component", "main",
				"--lock=false",
				debPath,
			})

			if err := rootCmd.Execute(); err != nil {
				t.Fatalf("publish %s failed: %v\nstderr:\n%s", tt.flag, err, stderr.String())
			}

			logs := stderr.String()
			if strings.Contains(logs, "level=DEBUG") != tt.wantDebug {
				t.Errorf("DEBUG log present=%v, want %v; stderr:\n%s", strings.Contains(logs, "level=DEBUG"), tt.wantDebug, logs)
			}
			if strings.Contains(logs, "level=TRACE") != tt.wantTrace {
				t.Errorf("TRACE log present=%v, want %v; stderr:\n%s", strings.Contains(logs, "level=TRACE"), tt.wantTrace, logs)
			}
			if strings.Contains(logs, "source=") != tt.wantSource {
				t.Errorf("source= present=%v, want %v; stderr:\n%s", strings.Contains(logs, "source="), tt.wantSource, logs)
			}
		})
	}
}
