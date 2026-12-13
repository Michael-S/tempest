// Package logging adds helpers for logging
package logging

import (
	"io"
	"os"

	"log/slog"
)

// Create a new logger with our preferred settings.
func NewLogger() *slog.Logger {
	return NewLoggerTo(os.Stdout)
}

// NewLoggerTo is NewLogger writing to w. Tests use it to capture output; the
// handler is otherwise identical, including the secret redaction rule
// (RedactAttr).
func NewLoggerTo(w io.Writer) *slog.Logger {
	opts := slog.HandlerOptions{
		Level:       slog.LevelDebug,
		ReplaceAttr: RedactAttr,
	}
	th := slog.NewTextHandler(w, &opts)
	return slog.New(th)
}

// Log a message and then panic
func Panic(l *slog.Logger, msg string, args ...any) {
	msg = "FATAL: " + msg
	l.Error(msg, args...)
	panic(msg)
}
