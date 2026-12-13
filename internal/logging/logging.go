// Package logging configures structured slog output and verbosity tiers for debpub.
package logging

import (
	"context"
	"io"
	"log/slog"
	"os"
	"runtime"
	"time"
)

// LevelTrace is a fine-grained diagnostic log level enabled at -vv and above.
const LevelTrace = slog.Level(-8)

// LevelFromVerbosity maps a CLI verbosity count (-v, -vv, -vvv) to a slog.Level.
// Values <= 0 map to LevelInfo; 1 maps to LevelDebug; >= 2 map to LevelTrace.
func LevelFromVerbosity(verbosity int) slog.Level {
	switch {
	case verbosity >= 2:
		return LevelTrace
	case verbosity == 1:
		return slog.LevelDebug
	default:
		return slog.LevelInfo
	}
}

// NewLogger creates a structured text slog.Logger writing to w (defaulting to os.Stderr if nil).
// Source file/line metadata is included when verbosity >= 2.
func NewLogger(w io.Writer, verbosity int) *slog.Logger {
	if w == nil {
		w = os.Stderr
	}
	if verbosity < 0 {
		verbosity = 0
	}

	opts := &slog.HandlerOptions{
		Level:     LevelFromVerbosity(verbosity),
		AddSource: verbosity >= 2,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.LevelKey {
				if lvl, ok := a.Value.Any().(slog.Level); ok && lvl == LevelTrace {
					a.Value = slog.StringValue("TRACE")
				}
			}
			return a
		},
	}

	return slog.New(slog.NewTextHandler(w, opts))
}

// Trace emits a LevelTrace structured log entry using the default slog logger,
// attributing source location to the caller rather than this helper.
func Trace(ctx context.Context, msg string, args ...any) {
	if ctx == nil {
		ctx = context.Background()
	}
	logger := slog.Default()
	if !logger.Enabled(ctx, LevelTrace) {
		return
	}
	var pcs [1]uintptr
	runtime.Callers(2, pcs[:])
	r := slog.NewRecord(time.Now(), LevelTrace, msg, pcs[0])
	r.Add(args...)
	_ = logger.Handler().Handle(ctx, r)
}
