package cli

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBanner(t *testing.T) {
	got := Banner("File2consul prefix: customers/acme/platform/config/uat/", [][2]string{
		{"env", "uat"},
		{"path", "customers/acme/platform/config/uat"},
		{"company", "acme"},
	})
	want := []string{
		"#### File2consul prefix: customers/acme/platform/config/uat/  ##",
		"# env     : uat                                               ##",
		"# path    : customers/acme/platform/config/uat                ##",
		"# company : acme                                              ##",
		"################################################################",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// A long value widens the whole box; all lines stay equally long and
	// the colons stay aligned.
	got = Banner("File2consul prefix: x/", [][2]string{{"a", strings.Repeat("v", 80)}, {"longer", "é"}})
	for _, l := range got {
		if utf8.RuneCountInString(l) != utf8.RuneCountInString(got[0]) {
			t.Fatalf("unequal line lengths:\n%s", strings.Join(got, "\n"))
		}
	}
	if strings.Index(got[1], ":") != strings.Index(got[2], ":") {
		t.Fatalf("colons not aligned:\n%s", strings.Join(got, "\n"))
	}
}
