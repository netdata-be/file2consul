package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestGitLabSections(t *testing.T) {
	var buf bytes.Buffer
	g := &GitLab{W: &buf, Now: func() time.Time { return time.Unix(1700000000, 0) }}
	g.Start("consul 1:x", "Consul http://x", true)
	g.End("consul 1:x")
	want := "\x1b[0Ksection_start:1700000000:consul_1_x[collapsed=true]\r\x1b[0KConsul http://x\n" +
		"\x1b[0Ksection_end:1700000000:consul_1_x\r\x1b[0K\n"
	if buf.String() != want {
		t.Fatalf("got %q\nwant %q", buf.String(), want)
	}
}

func TestSplitLogger(t *testing.T) {
	var hi, lo bytes.Buffer
	log := NewSplitLogger(&hi, &lo, false, false).With("consul", "x")
	log.Debug("dbg")
	log.Info("info")
	log.Warn("warn")
	log.Error("err")
	if strings.Contains(lo.String(), "dbg") || !strings.Contains(lo.String(), "msg=info consul=x") || strings.Contains(lo.String(), "warn") {
		t.Errorf("details = %q", lo.String())
	}
	if !strings.Contains(hi.String(), "msg=warn") || !strings.Contains(hi.String(), "msg=err") || strings.Contains(hi.String(), "info") {
		t.Errorf("important = %q", hi.String())
	}
	lo.Reset()
	NewSplitLogger(&hi, &lo, true, false).Debug("dbg")
	if !strings.Contains(lo.String(), "dbg") {
		t.Errorf("verbose details = %q", lo.String())
	}
}
