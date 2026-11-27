package cli

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"time"
)

// GitLab writes GitLab CI collapsible section markers, see
// https://docs.gitlab.com/ci/jobs/job_logs/#custom-collapsible-sections
type GitLab struct {
	W   io.Writer
	Now func() time.Time // for tests
}

var sectionNameChars = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

func (g *GitLab) now() int64 {
	if g.Now != nil {
		return g.Now().Unix()
	}
	return time.Now().Unix()
}

// Start opens a section. Collapsed sections are folded in the job log.
func (g *GitLab) Start(name string, header string, collapsed bool) {
	opt := ""
	if collapsed {
		opt = "[collapsed=true]"
	}
	fmt.Fprintf(g.W, "\x1b[0Ksection_start:%d:%s%s\r\x1b[0K%s\n", g.now(), sectionNameChars.ReplaceAllString(name, "_"), opt, header)
}

// End closes a section opened with Start.
func (g *GitLab) End(name string) {
	fmt.Fprintf(g.W, "\x1b[0Ksection_end:%d:%s\r\x1b[0K\n", g.now(), sectionNameChars.ReplaceAllString(name, "_"))
}

// NewSplitLogger logs warnings and errors to important and everything
// below Warn (Info, and Debug when verbose) to details, so the details can
// be shown in a collapsed section.
func NewSplitLogger(important io.Writer, details io.Writer, verbose, color bool) *slog.Logger {
	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}
	if color {
		important, details = ColorLog(important), ColorLog(details)
	}
	opts := func(l slog.Level) *slog.HandlerOptions {
		return &slog.HandlerOptions{Level: l, ReplaceAttr: dropTime}
	}
	return slog.New(&splitHandler{
		hi: slog.NewTextHandler(important, opts(slog.LevelWarn)),
		lo: slog.NewTextHandler(details, opts(level)),
	})
}

type splitHandler struct {
	hi, lo slog.Handler
}

func (h *splitHandler) Enabled(ctx context.Context, l slog.Level) bool {
	if l >= slog.LevelWarn {
		return h.hi.Enabled(ctx, l)
	}
	return h.lo.Enabled(ctx, l)
}

func (h *splitHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		return h.hi.Handle(ctx, r)
	}
	return h.lo.Handle(ctx, r)
}

func (h *splitHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &splitHandler{hi: h.hi.WithAttrs(attrs), lo: h.lo.WithAttrs(attrs)}
}

func (h *splitHandler) WithGroup(name string) slog.Handler {
	return &splitHandler{hi: h.hi.WithGroup(name), lo: h.lo.WithGroup(name)}
}
