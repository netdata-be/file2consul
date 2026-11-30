package main

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/netdata-be/file2consul/internal/cli"
)

// logger mimics the Python logging format:
// "2021-10-14 07:17:20,002 - consul_to_json - INFO - message"
// With color the same text is decorated with ANSI colours (see colorize).
type logger struct {
	debug bool
	color bool
	out   io.Writer // nil = os.Stderr
}

// newLogger logs to stderr, coloured in a terminal and in GitLab CI
// (whose job log shows ANSI colours), unless NO_COLOR is set or noColor.
func newLogger(debug, noColor bool) *logger {
	color := !noColor && (cli.ColorEnabled(os.Stderr) ||
		(os.Getenv("GITLAB_CI") != "" && os.Getenv("NO_COLOR") == ""))
	return &logger{debug: debug, color: color}
}

func (l *logger) emit(level, format string, args ...any) {
	now := time.Now()
	ts := fmt.Sprintf("%s,%03d", now.Format("2006-01-02 15:04:05"), now.Nanosecond()/1e6)
	msg := fmt.Sprintf(format, args...)
	line := fmt.Sprintf("%s - consul_to_json - %s - %s\n", ts, level, msg)
	if l.color {
		line = colorize(ts, level, msg) + "\n"
	}
	out := l.out
	if out == nil {
		out = os.Stderr
	}
	io.WriteString(out, line)
}

func (l *logger) Debugf(format string, args ...any) {
	if l.debug {
		l.emit("DEBUG", format, args...)
	}
}
func (l *logger) Infof(format string, args ...any)     { l.emit("INFO", format, args...) }
func (l *logger) Warnf(format string, args ...any)     { l.emit("WARNING", format, args...) }
func (l *logger) Errorf(format string, args ...any)    { l.emit("ERROR", format, args...) }
func (l *logger) Criticalf(format string, args ...any) { l.emit("CRITICAL", format, args...) }

// ANSI codes.
const (
	reset     = "\x1b[0m"
	bold      = "\x1b[1m"
	dim       = "\x1b[2m"
	red       = "\x1b[31m"
	boldRed   = "\x1b[1;31m"
	green     = "\x1b[32m"
	boldGreen = "\x1b[1;32m"
	yellow    = "\x1b[33m"
	cyan      = "\x1b[36m"
	magenta   = "\x1b[35m"
	link      = "\x1b[4;34m"
)

var (
	reURL       = regexp.MustCompile(`https?://\S+`)
	reDirective = regexp.MustCompile(`(^|\s)(#[A-Za-z][A-Za-z0-9]*)\b`)
	// "  key = value" (also aligned keys)
	reAssign = regexp.MustCompile(`^(\s+)(\S+)(\s+= )(.*)$`)
	// "  - key: detail" in the problem summary
	reItem = regexp.MustCompile(`^(\s+- )([^\s:]+)(: )(.*)$`)
	// "  Label:  rest" with a short label without paths, e.g. "Vault:",
	// "Consul UI:", "In the Consul UI:", "the value:"
	reLabel = regexp.MustCompile(`^(\s*)([A-Za-z][A-Za-z ,]{0,40}:)(\s+|$)(.*)$`)
	reNote  = regexp.MustCompile(`^\s+\(and \d+ more.*\)$`)
)

// colorize formats one log record like emit, with colours: the timestamp
// and logger name dimmed, the level and the first line of the message in
// the level's colour, and in the lines below it Consul keys cyan,
// directives magenta, URLs underlined, labels bold and "Fix:" green.
func colorize(ts, level, msg string) string {
	lvl, head := "", ""
	switch level {
	case "CRITICAL", "ERROR":
		lvl, head = boldRed, boldRed
	case "WARNING":
		lvl, head = bold+yellow, yellow
	case "INFO":
		lvl = green
	case "DEBUG":
		lvl, head = dim, dim
	}
	lines := strings.Split(msg, "\n")
	var sb strings.Builder
	sb.WriteString(dim + ts + " - consul_to_json - " + reset + lvl + level + reset + dim + " - " + reset)
	sb.WriteString(paint(head, lines[0]))
	for _, l := range lines[1:] {
		sb.WriteString("\n" + colorLine(l))
	}
	return sb.String()
}

func paint(col, s string) string {
	if col == "" || s == "" {
		return s
	}
	return col + s + reset
}

// colorLine decorates one continuation line of a multi-line message.
func colorLine(l string) string {
	switch {
	case strings.HasPrefix(l, "Fix:"):
		return boldGreen + "Fix:" + reset + paint(green, strings.TrimPrefix(l, "Fix:"))
	case reNote.MatchString(l):
		return paint(dim, l)
	case reItem.MatchString(l):
		m := reItem.FindStringSubmatch(l)
		return m[1] + paint(cyan, m[2]) + m[3] + values(m[4])
	case reAssign.MatchString(l):
		m := reAssign.FindStringSubmatch(l)
		return m[1] + paint(cyan, m[2]) + m[3] + values(m[4])
	case reLabel.MatchString(l):
		m := reLabel.FindStringSubmatch(l)
		return m[1] + paint(bold, m[2]) + m[3] + values(m[4])
	}
	return values(l)
}

// values colours directives and URLs in s.
func values(s string) string {
	if s == "..." {
		return paint(dim, s)
	}
	s = reURL.ReplaceAllStringFunc(s, func(u string) string { return link + u + reset })
	return reDirective.ReplaceAllString(s, "$1"+magenta+"$2"+reset)
}

// fatalError carries an exit code; main() logs it and exits.
type fatalError struct {
	code int
	msg  string
}

func (e *fatalError) Error() string { return e.msg }

func fatalf(format string, args ...any) error {
	return &fatalError{code: 2, msg: fmt.Sprintf(format, args...)}
}
