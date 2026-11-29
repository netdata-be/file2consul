package config

import (
	"bytes"
	"log/slog"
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
	if strings.Contains(msg, "missing.txt") {
		t.Errorf("a missing include is skipped, not an error: %q", msg)
	}
	for _, want := range []string{"a.txt:2: include", "is a directory", "nope"} {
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

func TestLoadSkipsIncludeTargetsInDirectory(t *testing.T) {
	dir := t.TempDir()
	cert := "-----BEGIN CERTIFICATE-----\nMIIFNjCCAx6gAwIBAgIQ\nAAAA==\n-----END CERTIFICATE-----"
	writeFile(t, dir, "common/s3_trusted_ca.pem", cert)
	writeFile(t, dir, "common/props.txt", "{env}/ca=@s3_trusted_ca.pem\n{env}/x=1")
	got, err := newLoader(map[string]string{"env": "uat"}).LoadPaths([]string{filepath.Join(dir, "common")})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"uat/ca": cert, "uat/x": "1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestLoadExplicitFileIsNotSkipped(t *testing.T) {
	// A file given directly in -in is always loaded, even if it is
	// also referenced as an include somewhere.
	dir := t.TempDir()
	inc := writeFile(t, dir, "shared.txt", "k=v")
	main := writeFile(t, dir, "main.txt", "all=@shared.txt")
	got, err := newLoader(nil).LoadPaths([]string{main, inc})
	if err != nil {
		t.Fatal(err)
	}
	if got["k"] != "v" || got["all"] != "k=v" {
		t.Fatalf("got %v", got)
	}
}

func TestLoadGroupsIgnoredLineWarnings(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "a.txt", "k=v\nnoise one\nnoise two\nnoise three\n")
	var buf strings.Builder
	l := &Loader{Vars: Vars{}, Log: slog.New(slog.NewTextHandler(&buf, nil))}
	if _, err := l.LoadPaths([]string{p}); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(buf.String(), "level=WARN"); n != 1 || !strings.Contains(buf.String(), "count=3 first_line=2") {
		t.Fatalf("log = %q", buf.String())
	}
}

func TestLoadExcludeAndOrigins(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "conf/a.txt", "k1=1\nk2=@inc.json")
	writeFile(t, dir, "conf/inc.json", `{"a":1}`)
	writeFile(t, dir, "conf/README.md", "this is documentation")
	writeFile(t, dir, "conf/old.bak", "k1=old")
	l := &Loader{Vars: Vars{}, Exclude: []string{"*.md", "conf/*.bak"}}
	got, err := l.LoadPaths([]string{filepath.Join(dir, "conf")})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, map[string]string{"k1": "1", "k2": `{"a":1}`}) {
		t.Fatalf("got %v", got)
	}
	o := l.Origins["k2"]
	if filepath.Base(o.File) != "a.txt" || o.Line != 2 || filepath.Base(o.Include) != "inc.json" {
		t.Fatalf("origin = %+v", o)
	}
	if s := l.Origins["k1"].String(); !strings.HasSuffix(s, "a.txt:1") {
		t.Fatalf("origin string = %q", s)
	}
}

func TestLoadSkipsMissingInclude(t *testing.T) {
	dir := t.TempDir()
	common := writeFile(t, dir, "common.txt", "app/conf=from-common\napp/other=1\n")
	uat := writeFile(t, dir, "uat.txt", "app/conf=@bucket_config.json\n+ continuation of the skipped line\napp/new=@also_missing.json\napp/other=2\n")
	l := newLoader(nil)
	got, err := l.LoadPaths([]string{common, uat})
	if err != nil {
		t.Fatal(err)
	}
	// The skipped line keeps the inherited value; a new key is absent.
	want := map[string]string{"app/conf": "from-common", "app/other": "2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if len(l.Skipped) != 2 || l.Skipped[0].Key != "app/conf" || l.Skipped[0].At.Line != 1 ||
		filepath.Base(l.Skipped[0].Include) != "bucket_config.json" || l.Skipped[1].Key != "app/new" {
		t.Fatalf("skipped = %+v", l.Skipped)
	}
	if filepath.Base(l.Origins["app/conf"].File) != "common.txt" {
		t.Fatalf("origin should stay the inherited one: %+v", l.Origins["app/conf"])
	}
}

func TestUnusedDataFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("app", "app/bucket=@bucket.json\napp/x=1\n")
	write("bucket.json", `{"a": 1}`)
	write("rules.json", "[\n  {\"alert\": \"x\"}\n]\n")
	write("ca.PEM", "-----BEGIN CERTIFICATE-----\n")
	write("notes.txt", "app/y=2\n") // .txt can be a property file
	l := &Loader{Vars: NewVars(nil)}
	got, err := l.LoadPaths([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if got["app/x"] != "1" || got["app/y"] != "2" || got["app/bucket"] != `{"a": 1}` {
		t.Errorf("unexpected keys: %v", got)
	}
	want := []string{filepath.Join(dir, "ca.PEM"), filepath.Join(dir, "rules.json")}
	if !reflect.DeepEqual(l.Unused, want) {
		t.Errorf("Unused = %v, want %v", l.Unused, want)
	}
	// A data file named directly in -in is read as before.
	l2 := &Loader{Vars: NewVars(nil)}
	if _, err := l2.LoadPaths([]string{filepath.Join(dir, "rules.json")}); err != nil || len(l2.Unused) != 0 {
		t.Errorf("explicit file: err=%v unused=%v", err, l2.Unused)
	}
}

func TestDuplicateKeysInOneDirectory(t *testing.T) {
	load := func(files map[string]string) (map[string]string, string, error) {
		dir := t.TempDir()
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		var buf bytes.Buffer
		l := &Loader{Vars: NewVars(nil), Log: slog.New(slog.NewTextHandler(&buf, nil))}
		dict, err := l.LoadPaths([]string{dir})
		return dict, buf.String(), err
	}

	// A property file and its YAML version may complement each other...
	dict, _, err := load(map[string]string{"app": "count = 10\n", "app.yaml": "---\nname: foo\n"})
	if err != nil || dict["count"] != "10" || dict["name"] != "foo" {
		t.Fatalf("merge: %v %v", dict, err)
	}
	// ...but not define the same key.
	_, _, err = load(map[string]string{"app.properties": "count = 10\n", "app.yaml": "---\ncount: 12\nname: foo\n"})
	if err == nil || !strings.Contains(err.Error(), "key count is also defined in") || !strings.Contains(err.Error(), "app.properties:1") {
		t.Fatalf("app.properties + app.yaml with the same key: err = %v", err)
	}
	// Other files of one directory: the last one wins, with a warning.
	dict, log, err := load(map[string]string{"a": "count = 10\n", "b.yaml": "---\ncount: 12\n"})
	if err != nil || dict["count"] != "12" || !strings.Contains(log, "key defined in two files of one input directory") {
		t.Fatalf("a + b.yaml: %v %v\n%s", dict, err, log)
	}
	// Separate -in layers override each other silently, as always.
	base, over := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(base, "app"), []byte("count = 10\n"), 0o644)
	os.WriteFile(filepath.Join(over, "app.yaml"), []byte("---\ncount: 12\n"), 0o644)
	var buf bytes.Buffer
	l := &Loader{Vars: NewVars(nil), Log: slog.New(slog.NewTextHandler(&buf, nil))}
	if dict, err := l.LoadPaths([]string{base, over}); err != nil || dict["count"] != "12" || strings.Contains(buf.String(), "two files") {
		t.Fatalf("layers: %v %v %s", dict, err, buf.String())
	}
}

func TestRelativeKeys(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "svc.yaml"), []byte(`---
nimble:
  job_enabled: true
  service:
    s3: '#includeConsulKey {path}/services/s3'
/customers/acme/shared:
  maintenance: sun 02:00
`), 0o644)
	os.WriteFile(filepath.Join(dir, "more"), []byte("nimble/service/cpu = 200\n/customers/acme/img/{env}/tag = 1.4\n"), 0o644)
	vars := NewVars(map[string]string{"path": "customers/acme/uat", "env": "uat"})
	l := &Loader{Vars: vars, KeyPrefix: "customers/acme/uat/"}
	dict, err := l.LoadPaths([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"customers/acme/uat/nimble/job_enabled": "true",
		"customers/acme/uat/nimble/service/s3":  "#includeConsulKey customers/acme/uat/services/s3",
		"customers/acme/uat/nimble/service/cpu": "200",
		"customers/acme/shared/maintenance":     "sun 02:00",
		"customers/acme/img/uat/tag":            "1.4",
	}
	if !reflect.DeepEqual(dict, want) {
		t.Errorf("got %v\nwant %v", dict, want)
	}

	for name, content := range map[string]string{
		"double":      "{path}/nimble/cpu = 1\n",                 // forgotten {path}/
		"double.yaml": "---\n'{path}':\n  nimble:\n    cpu: 1\n", // same in YAML
		"nested.yaml": "---\nnimble:\n  /abs: 1\n",               // / below the top level
	} {
		d := t.TempDir()
		os.WriteFile(filepath.Join(d, name), []byte(content), 0o644)
		_, err := (&Loader{Vars: vars, KeyPrefix: "customers/acme/uat/"}).LoadPaths([]string{d})
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// Without KeyPrefix nothing changes: keys are absolute.
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "abs"), []byte("{path}/nimble/cpu = 1\n"), 0o644)
	if dict, err := (&Loader{Vars: vars}).LoadPaths([]string{d}); err != nil || dict["customers/acme/uat/nimble/cpu"] != "1" {
		t.Errorf("absolute keys: %v %v", dict, err)
	}
}
