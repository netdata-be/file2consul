package cli

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeArgs(t *testing.T) {
	in := []string{"-ENV=Prod", "--URI", "http://X", "-DryRun", "-var", "Region=EU", "-", "--", "-KEEP=As"}
	want := []string{"-env=Prod", "--uri", "http://X", "-dryrun", "-var", "Region=EU", "-", "--", "-KEEP=As"}
	if got := NormalizeArgs(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestNewLoggerLevelsAndNoTime(t *testing.T) {
	var buf bytes.Buffer
	log := NewLogger(&buf, false, false)
	log.Debug("hidden")
	log.Info("shown", "k", 1)
	out := buf.String()
	if strings.Contains(out, "hidden") || !strings.Contains(out, "msg=shown k=1") || strings.Contains(out, "time=") {
		t.Fatalf("got %q", out)
	}
	buf.Reset()
	NewLogger(&buf, true, false).Debug("dbg")
	if !strings.Contains(buf.String(), "dbg") {
		t.Fatalf("verbose should log debug: %q", buf.String())
	}
}

func TestColorLog(t *testing.T) {
	var buf bytes.Buffer
	log := NewLogger(&buf, true, true)
	log.Error("bad")
	log.Warn("careful")
	log.Info("fine")
	log.Debug("detail")
	want := "\x1b[1;31mlevel=ERROR msg=bad\x1b[0m\n" +
		"\x1b[33mlevel=WARN msg=careful\x1b[0m\n" +
		"level=INFO msg=fine\n" +
		"\x1b[2mlevel=DEBUG msg=detail\x1b[0m\n"
	if buf.String() != want {
		t.Fatalf("got %q\nwant %q", buf.String(), want)
	}
}
