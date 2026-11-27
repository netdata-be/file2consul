package diff

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestDiffLines(t *testing.T) {
	ops := diffLines([]string{"a", "b", "c"}, []string{"a", "x", "c"})
	got := ""
	for _, o := range ops {
		got += string(o.kind) + o.text + ";"
	}
	if got != " a;-b;+x; c;" {
		t.Fatalf("got %q", got)
	}
}

func TestWordDiffPlain(t *testing.T) {
	d := &Printer{}
	a, b := d.wordDiff("Accuracy on 37 validation data: 70.27%", "Accuracy on 12 validation data: 66.67%")
	if a != "Accuracy on [-37-] validation data: [-70-].[-27-]%" || b != "Accuracy on {+12+} validation data: {+66+}.{+67+}%" {
		t.Fatalf("got\n%s\n%s", a, b)
	}
}

func TestAlignSimilar(t *testing.T) {
	dels := []string{"Train: 50.00% Validation: 50.00%"}
	adds := []string{"\\n", "Patient Distribution", "Train: 85.00% Validation: 15.00%"}
	if p := alignSimilar(dels, adds); p[0] != 2 {
		t.Fatalf("got %v", p)
	}
}

func TestRemovedAndPruneSummaryPlain(t *testing.T) {
	var buf bytes.Buffer
	d := NewPrinter(&buf, false)
	d.Removed("app/old", "line1\nline2", "(not in config)")
	d.Removed("app/empty", "", "(not in config)")
	d.PruneSummary([]string{"app/empty", "app/old"}, "would be deleted (dry run)")
	want := "[ PRUNE ] app/old  (not in config)\n    - line1\n    - line2\n" +
		"[ PRUNE ] app/empty  (not in config)\n      (empty value)\n" +
		"[ PRUNE: 2 key(s) would be deleted (dry run) ]\n  - app/empty\n  - app/old\n"
	if buf.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", buf.String(), want)
	}
}

func TestChangedFoldsUnchangedLines(t *testing.T) {
	var lines []string
	for i := range 561 {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	lines[2] = `    image = "registry.example.com:6011/team/iot-terraform:443129-f7e2ef3f"`
	old := strings.Join(lines, "\n")
	lines[2] = `    image = "registry.example.com:6011/team/iot-terraform:443207-23b5c480"`
	newVal := strings.Join(lines, "\n")

	var buf bytes.Buffer
	NewPrinter(&buf, false).Changed("app/main.tf", old, newVal, "(config changed)")
	want := "~ app/main.tf  (config changed)\n" +
		"    2 unchanged context lines\n" +
		`    -     image = "registry.example.com:6011/team/iot-terraform:[-443129-]-[-f7e2ef3f-]"` + "\n" +
		`    +     image = "registry.example.com:6011/team/iot-terraform:{+443207+}-{+23b5c480+}"` + "\n" +
		"    558 unchanged context lines\n"
	if buf.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", buf.String(), want)
	}

	buf.Reset()
	p := NewPrinter(&buf, false)
	p.Context = 1
	p.Changed("k", "a\nb\nc\nd", "a\nb\nX\nd", "")
	if got := buf.String(); !strings.Contains(got, "    1 unchanged context line\n      b\n") {
		t.Fatalf("context 1:\n%s", got)
	}
}
