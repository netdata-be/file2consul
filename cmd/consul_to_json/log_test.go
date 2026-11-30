package main

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")

func TestColorLogKeepsText(t *testing.T) {
	msg := "Consul key app/db/credentials refers to a Vault path that does not exist:\n" +
		"  app/db/credentials = #vaultPath secrets/app/db\n" +
		"  Vault: no secret or folder at this path\n" +
		"  Consul UI: https://consul.service.dc1.consul:8501/ui/dc1/kv/app/db/credentials/edit\n" +
		"    (and 3 more)\n" +
		"The value becomes \"[Err. ...]\" in the output and consul_to_json exits with 1.\n" +
		"Fix: create the secret in Vault, or correct the path in the key.\n" +
		"  - app/db/credentials: #vaultPath secrets/app/db (no secret or folder at this path)"
	var plain, col bytes.Buffer
	(&logger{out: &plain}).Errorf("%s", msg)
	(&logger{out: &col, color: true}).Errorf("%s", msg)
	if strings.Contains(plain.String(), "\x1b") {
		t.Fatalf("no colour expected: %q", plain.String())
	}
	got := col.String()
	// Same text once the colours are removed (timestamps may differ).
	strip := func(s string) string { return s[strings.Index(s, " - "):] }
	if strip(ansi.ReplaceAllString(got, "")) != strip(plain.String()) {
		t.Fatalf("text changed:\n%q\n%q", ansi.ReplaceAllString(got, ""), plain.String())
	}
	for _, want := range []string{
		boldRed + "ERROR" + reset,
		cyan + "app/db/credentials" + reset + " = " + magenta + "#vaultPath" + reset,
		bold + "Vault:" + reset,
		link + "https://consul.service.dc1.consul:8501/ui/dc1/kv/app/db/credentials/edit" + reset,
		dim + "    (and 3 more)" + reset,
		boldGreen + "Fix:" + reset,
		"  - " + cyan + "app/db/credentials" + reset + ": " + magenta + "#vaultPath",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}
