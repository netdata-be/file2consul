package diff

import (
	"bytes"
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
	d.PruneSummary([]string{"app/empty", "app/old"}, true)
	want := "[ PRUNE ] app/old  (not in config)\n    - line1\n    - line2\n" +
		"[ PRUNE ] app/empty  (not in config)\n      (empty value)\n" +
		"[ PRUNE: 2 key(s) would be deleted (dry run) ]\n  - app/empty\n  - app/old\n"
	if buf.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", buf.String(), want)
	}
}
