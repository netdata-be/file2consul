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
	log := NewLogger(&buf, false)
	log.Debug("hidden")
	log.Info("shown", "k", 1)
	out := buf.String()
	if strings.Contains(out, "hidden") || !strings.Contains(out, "msg=shown k=1") || strings.Contains(out, "time=") {
		t.Fatalf("got %q", out)
	}
	buf.Reset()
	NewLogger(&buf, true).Debug("dbg")
	if !strings.Contains(buf.String(), "dbg") {
		t.Fatalf("verbose should log debug: %q", buf.String())
	}
}
