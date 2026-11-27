package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func newLoader(vars map[string]string) *Loader {
	return &Loader{Vars: NewVars(vars)}
}

func TestLoadFileSyntax(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "inc.txt", "host={env}.example.com\nport=1")
	p := writeFile(t, dir, "a.txt", `
# comment
  {env}/name = app-{env}.
{env}/list=one
+ two
+three
not a key value line
{env}/conf=@inc.txt
{env}/url=http://x/?a=b
`)
	got, err := newLoader(map[string]string{"ENV": "PROD"}).LoadPaths([]string{p})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"PROD/name": "app-PROD.",
		"PROD/list": "one\ttwo\tthree",
		"PROD/conf": "host=PROD.example.com\nport=1",
		"PROD/url":  "http://x/?a=b",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

func TestLoadInheritanceAndDirectoryOrder(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "base/b.txt", "k1=base-b\nk2=base-b")
	writeFile(t, dir, "base/a.txt", "k1=base-a\nk3=base-a")
	writeFile(t, dir, "base/.hidden", "k1=hidden")
	writeFile(t, dir, "base/sub/x.txt", "k1=sub")
	override := writeFile(t, dir, "prod.txt", "k2=prod")
	got, err := newLoader(nil).LoadPaths([]string{filepath.Join(dir, "base"), override})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"k1": "base-b", "k2": "prod", "k3": "base-a"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestLoadErrors(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "incdir/x", "")
	p := writeFile(t, dir, "a.txt", "k/a=@missing.txt\nk/b=@incdir\nk/c=ok\n")
	_, err := newLoader(nil).LoadPaths([]string{p, filepath.Join(dir, "nope")})
	if err == nil {
		t.Fatal("expected errors")
	}
	msg := err.Error()
	for _, want := range []string{"a.txt:1: include", "a.txt:2: include", "is a directory", "nope"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not mention %q", msg, want)
		}
	}
}

func TestSelfInterpolate(t *testing.T) {
	dict := map[string]string{
		"logdir":        "/var/logs/{env}",
		"env":           "test",
		"logpath":       "{logdir}/{appname}",
		"appname":       "fromfile",
		"{env}/enabled": "true",
	}
	got := SelfInterpolate(dict, NewVars(map[string]string{"appname": "cli"}))
	if got["logpath"] != "/var/logs/test/cli" {
		t.Errorf("logpath = %q", got["logpath"])
	}
	if got["test/enabled"] != "true" {
		t.Errorf("interpolated key missing: %v", got)
	}
	if _, ok := got["{env}/enabled"]; ok {
		t.Errorf("original key should be replaced: %v", got)
	}
}

func TestWriteDictSortedAndEncoded(t *testing.T) {
	p := filepath.Join(t.TempDir(), "out.txt")
	dict := map[string]string{"b": "2\nline", "a": "1", "c": "x y"}
	for enc, want := range map[Encoding]string{
		Readable:   "a=1\nb=2\tline\nc=x y\n",
		Base64:     "a=MQ==\nb=MgpsaW5l\nc=eCB5\n",
		URLEncoded: "a=1\nb=2%0Aline\nc=x+y\n",
	} {
		if err := WriteDict(p, dict, enc); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(p)
		if string(got) != want {
			t.Errorf("enc %d: got %q want %q", enc, got, want)
		}
	}
}
