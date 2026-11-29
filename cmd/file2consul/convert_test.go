package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunConvert(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "app"), []byte("{path}/app/port = 8080\n{path}/app/host = {env}.example.com\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "db.properties"), []byte("db/name = main\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "groups.json"), []byte(`{"a": 1}`), 0o644)

	var out, errb bytes.Buffer
	if code := run([]string{"convert", dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "2 file(s) converted, 0 failed") {
		t.Errorf("output: %s", out.String())
	}
	y, err := os.ReadFile(filepath.Join(dir, "app.yaml"))
	if err != nil || !strings.Contains(string(y), "    port: 8080\n") {
		t.Fatalf("app.yaml: %v\n%s", err, y)
	}
	if _, err := os.Stat(filepath.Join(dir, "db.yaml")); err != nil {
		t.Error("db.properties must become db.yaml")
	}
	if _, err := os.Stat(filepath.Join(dir, "groups.json.yaml")); err == nil {
		t.Error("data files must not be converted")
	}

	// Existing YAML is kept unless -force; the originals stay.
	out.Reset()
	errb.Reset()
	if code := run([]string{"convert", filepath.Join(dir, "app")}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "exists (use -force") {
		t.Errorf("existing target: exit %d, %s", code, errb.String())
	}
	if code := run([]string{"convert", "-force", filepath.Join(dir, "app")}, &out, &errb); code != 0 {
		t.Errorf("-force: exit %d, %s", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "app")); err != nil {
		t.Error("the original file must be kept")
	}

	out.Reset()
	if code := run([]string{"convert", "-stdout", filepath.Join(dir, "db.properties")}, &out, &errb); code != 0 ||
		!strings.Contains(out.String(), "db:\n  name: main\n") {
		t.Errorf("-stdout: exit %d, %q", code, out.String())
	}
	if code := run([]string{"convert"}, &out, &errb); code != 2 {
		t.Errorf("no paths: exit %d, want 2", code)
	}
}

func TestRunConvertOutput(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "b"), []byte("app/b = 2\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "a"), []byte("app/a = 1\napp/z/x = 3\n"), 0o644)
	target := filepath.Join(dir, "all.yaml")
	var out, errb bytes.Buffer
	if code := run([]string{"convert", "-sorted", "-output", target, dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errb.String())
	}
	y, _ := os.ReadFile(target)
	if string(y) != "---\napp:\n  a: 1\n  b: 2\n  z:\n    x: 3\n" {
		t.Errorf("all.yaml:\n%s", y)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.yaml")); err == nil {
		t.Error("-output must not write one file per property file")
	}
	if code := run([]string{"convert", "-output", target, dir}, &out, &errb); code != 1 {
		t.Errorf("existing -output without -force: exit %d", code)
	}
}
