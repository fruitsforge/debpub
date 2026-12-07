package logging

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestLevelFromVerbosity(t *testing.T) {
	tests := []struct {
		name      string
		verbosity int
		want      slog.Level
	}{
		{name: "negative clamps to info", verbosity: -1, want: slog.LevelInfo},
		{name: "default is info", verbosity: 0, want: slog.LevelInfo},
		{name: "v is debug", verbosity: 1, want: slog.LevelDebug},
		{name: "vv is trace", verbosity: 2, want: LevelTrace},
		{name: "vvv is trace", verbosity: 3, want: LevelTrace},
		{name: "high verbosity clamps to trace", verbosity: 5, want: LevelTrace},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := LevelFromVerbosity(tt.verbosity)
			if got != tt.want {
				t.Errorf("LevelFromVerbosity(%d) = %v, want %v", tt.verbosity, got, tt.want)
			}
		})
	}
}

func TestNewLoggerVerbosityFilteringAndFormatting(t *testing.T) {
	tests := []struct {
		name       string
		verbosity  int
		wantInfo   bool
		wantDebug  bool
		wantTrace  bool
		wantSource bool
	}{
		{
			name:       "default verbosity emits info only",
			verbosity:  0,
			wantInfo:   true,
			wantDebug:  false,
			wantTrace:  false,
			wantSource: false,
		},
		{
			name:       "single -v emits info and debug without source",
			verbosity:  1,
			wantInfo:   true,
			wantDebug:  true,
			wantTrace:  false,
			wantSource: false,
		},
		{
			name:       "double -vv emits trace with TRACE label and source",
			verbosity:  2,
			wantInfo:   true,
			wantDebug:  true,
			wantTrace:  true,
			wantSource: true,
		},
		{
			name:       "triple -vvv emits trace with TRACE label and source",
			verbosity:  3,
			wantInfo:   true,
			wantDebug:  true,
			wantTrace:  true,
			wantSource: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := NewLogger(&buf, tt.verbosity)
			ctx := context.Background()

			logger.InfoContext(ctx, "info message")
			logger.DebugContext(ctx, "debug message")
			logger.Log(ctx, LevelTrace, "trace message")

			out := buf.String()
			if strings.Contains(out, "info message") != tt.wantInfo {
				t.Errorf("info message present=%v, want %v; output=%q", strings.Contains(out, "info message"), tt.wantInfo, out)
			}
			if strings.Contains(out, "debug message") != tt.wantDebug {
				t.Errorf("debug message present=%v, want %v; output=%q", strings.Contains(out, "debug message"), tt.wantDebug, out)
			}
			if strings.Contains(out, "trace message") != tt.wantTrace {
				t.Errorf("trace message present=%v, want %v; output=%q", strings.Contains(out, "trace message"), tt.wantTrace, out)
			}
			if tt.wantTrace && !strings.Contains(out, "level=TRACE") {
				t.Errorf("expected TRACE level label in output, got %q", out)
			}
			if strings.Contains(out, "source=") != tt.wantSource {
				t.Errorf("source attribute present=%v, want %v; output=%q", strings.Contains(out, "source="), tt.wantSource, out)
			}
		})
	}
}

func TestNewLoggerNilWriterDoesNotPanic(t *testing.T) {
	logger := NewLogger(nil, 2)
	if logger == nil {
		t.Fatal("expected non-nil logger for nil writer")
	}
}

func TestTraceHelperUsesDefaultLogger(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	var buf bytes.Buffer
	slog.SetDefault(NewLogger(&buf, 2))

	Trace(context.Background(), "storage trace event", "key", "pool/main/p/pkg/pkg.deb")

	out := buf.String()
	if !strings.Contains(out, "level=TRACE") || !strings.Contains(out, "storage trace event") {
		t.Errorf("expected TRACE log in default logger output, got %q", out)
	}
}
