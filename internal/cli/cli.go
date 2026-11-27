// Package cli holds helpers shared by the file2consul commands: flag
// normalisation, logging and terminal detection.
package cli

import (
	"io"
	"log/slog"
	"os"
	"strings"
)

// NormalizeArgs lower-cases flag names (not values) so the historical
// upper-case style keeps working with the flag package:
// "-ENV=Prod" -> "-env=Prod", "--URI" -> "--uri". Arguments after "--"
// are left alone.
func NormalizeArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i, a := range args {
		if a == "--" {
			return append(out, args[i:]...)
		}
		if len(a) > 1 && a[0] == '-' {
			name := strings.TrimLeft(a, "-")
			dashes := a[:len(a)-len(name)]
			if n, v, hasValue := strings.Cut(name, "="); hasValue {
				a = dashes + strings.ToLower(n) + "=" + v
			} else {
				a = dashes + strings.ToLower(name)
			}
		}
		out = append(out, a)
	}
	return out
}

// NewLogger returns a text logger on w without timestamps.
// Level is Debug when verbose, Info otherwise. With color, lines are
// coloured by level (see ColorLog).
func NewLogger(w io.Writer, verbose, color bool) *slog.Logger {
	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}
	if color {
		w = ColorLog(w)
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{
		Level:       level,
		ReplaceAttr: dropTime,
	}))
}

func dropTime(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return a
}

// ColorEnabled reports whether coloured output should be used for w:
// only for a terminal, and not when NO_COLOR is set.
func ColorEnabled(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// ColorLog wraps w so every log line is coloured by its level: ERROR bold
// red, WARN yellow, DEBUG dimmed, INFO unchanged. slog's text handler
// writes one line per Write call.
func ColorLog(w io.Writer) io.Writer { return colorWriter{w} }

type colorWriter struct{ w io.Writer }

func (c colorWriter) Write(p []byte) (int, error) {
	line := string(p)
	var col string
	switch {
	case strings.HasPrefix(line, "level=ERROR"):
		col = "\x1b[1;31m"
	case strings.HasPrefix(line, "level=WARN"):
		col = "\x1b[33m"
	case strings.HasPrefix(line, "level=DEBUG"):
		col = "\x1b[2m"
	default:
		return c.w.Write(p)
	}
	_, err := io.WriteString(c.w, col+strings.TrimSuffix(line, "\n")+"\x1b[0m\n")
	return len(p), err
}
