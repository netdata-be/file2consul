package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joeatbayes/file2consul/internal/jutil"
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadMissingIncludeIsError(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "a.txt", "k/a=@missing.txt\nk/b=ok\n")
	dict := map[string]string{}
	pargs := jutil.ParseCommandLine([]string{"x"})
	if n := loadFileAsDict(p, dict, pargs, true); n != 1 {
		t.Fatalf("expected 1 error, got %d", n)
	}
}

func TestLoadMissingInputPathIsError(t *testing.T) {
	pargs := jutil.ParseCommandLine([]string{"x"})
	if _, n := loadInFiles([]string{filepath.Join(t.TempDir(), "nope")}, pargs, true); n != 1 {
		t.Fatalf("expected 1 error, got %d", n)
	}
}

func TestLoadIncludeAndInterpolate(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "inc.txt", "host={env}.example.com")
	p := writeFile(t, dir, "a.txt", "{env}/conf=@inc.txt\n{env}/name=app-{env}.\n")
	dict := map[string]string{}
	pargs := jutil.ParseCommandLine([]string{"x", "-env=PROD"})
	if n := loadFileAsDict(p, dict, pargs, true); n != 0 {
		t.Fatalf("unexpected errors: %d", n)
	}
	if dict["PROD/conf"] != "host=PROD.example.com" || dict["PROD/name"] != "app-PROD." {
		t.Fatalf("got %v", dict)
	}
}
