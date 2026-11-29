package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestYAMLName(t *testing.T) {
	for in, want := range map[string]string{
		"dir/app":             "dir/app.yaml",
		"dir/app.properties":  "dir/app.yaml",
		"dir/app.TXT":         "dir/app.yaml",
		"dir/app.example.org": "dir/app.example.org.yaml",
		"dir/svc-v1.2":        "dir/svc-v1.2.yaml",
	} {
		if got := YAMLName(in); got != want {
			t.Errorf("YAMLName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConvert(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("ca.pem", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----\n")
	src := write("app", `# Application settings
{path}/app/enabled          = true
{path}/app/version          = 1.10
{path}/app/mode             = 0755
{path}/app/answer           = yes
{path}/app/empty            =
{path}/app/host             = {env}.example.com
{path}/app/ca               = @ca.pem
{path}/app/missing          = @missing.pem
{path}/app/secret           = #vaultSecret kv/app/{env}/db
{path}/app/note             = value # not a comment
{path}/app/json             = ["a", "b"]
{path}/app/colon            = key: value
{path}/app/multi            = first
+ second
+ third
{path}/app/shared           = #includeConsulKey shared/settings
{path}/app/shared/extra     = 1
{path}/app/dup              = old
{path}/app/dup              = new
line without equals sign
# trailing comment
`)
	l := &Loader{Vars: NewVars(nil)}
	out, err := l.Convert(src, ConvertOptions{})
	if err != nil {
		t.Fatal(err)
	}
	y := string(out)
	for _, want := range []string{
		"---\n'{path}':\n  app:\n    # Application settings\n    enabled: true\n",
		"    enabled: true\n",
		"    version: 1.10\n",
		"    host: '{env}.example.com'\n",
		"    ca: '@ca.pem'\n",
		"    secret: '#vaultSecret kv/app/{env}/db'\n",
		"    shared: '#includeConsulKey shared/settings'\n    shared/extra: 1\n",
		"    dup: new\n",
		"# line without equals sign",
		"# trailing comment",
	} {
		if !strings.Contains(y, want) {
			t.Errorf("YAML lacks %q:\n%s", want, y)
		}
	}
	// Convert already compared the YAML with the property file; check
	// it once more through the public loader, with interpolation.
	yp := write("app.yaml", y)
	vars := NewVars(map[string]string{"path": "customers/x/uat", "env": "uat"})
	a, b := map[string]string{}, map[string]string{}
	if err := (&Loader{Vars: vars}).LoadFile(src, a); err != nil {
		t.Fatal(err)
	}
	if err := (&Loader{Vars: vars}).LoadFile(yp, b); err != nil {
		t.Fatal(err)
	}
	if len(a) != len(b) || len(a) != 15 {
		t.Fatalf("%d keys from properties, %d from YAML, want 15", len(a), len(b))
	}
	for k, v := range a {
		if b[k] != v {
			t.Errorf("%s: properties %q, YAML %q", k, v, b[k])
		}
	}

	files, err := l.ConvertibleFiles([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0] != src {
		t.Errorf("ConvertibleFiles = %v, want only %s (no YAML, data or include files)", files, src)
	}

	if _, err := l.Convert(write("bad", "/abs/key = 1\n"), ConvertOptions{}); err == nil {
		t.Error("a key starting with / must not be converted")
	}
	if _, err := l.Convert(yp, ConvertOptions{}); err == nil {
		t.Error("a YAML file must not be converted")
	}
}

// Every property file of the real-world fixture converts to YAML that
// loads to the same keys and values (Convert verifies each file).
func TestConvertFixture(t *testing.T) {
	root := "../../cmd/consul_to_json/testdata/iot"
	l := &Loader{Vars: NewVars(nil)}
	files, err := l.ConvertibleFiles([]string{root + "/common", root + "/uat", root + "/prod", root + "/outside.properties"})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 100 {
		t.Fatalf("only %d files found", len(files))
	}
	for _, f := range files {
		if _, err := l.Convert(f, ConvertOptions{}); err != nil {
			t.Error(err)
		}
	}
}

func TestConvertSorted(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "app")
	os.WriteFile(src, []byte(`app/zeta/x      = 1
app/name        = foo
# the port
app/port        = 8080
app/alpha/y     = 2
app/count       = 3
`), 0o644)
	out, err := (&Loader{Vars: NewVars(nil)}).Convert(src, ConvertOptions{Sorted: true})
	if err != nil {
		t.Fatal(err)
	}
	want := `---
app:
  count: 3
  name: foo
  # the port
  port: 8080
  alpha:
    y: 2
  zeta:
    x: 1
`
	if string(out) != want {
		t.Errorf("sorted:\n%s\nwant:\n%s", out, want)
	}
}

func TestConvertFilesIntoOne(t *testing.T) {
	root := t.TempDir()
	common, uat, outDir := filepath.Join(root, "common"), filepath.Join(root, "uat"), filepath.Join(root, "out")
	for _, d := range []string{common, uat, outDir} {
		os.Mkdir(d, 0o755)
	}
	os.WriteFile(filepath.Join(common, "ca.pem"), []byte("CERT"), 0o644)
	os.WriteFile(filepath.Join(common, "app"), []byte("app/ca = @ca.pem\napp/count = 10\napp/name = foo\n"), 0o644)
	// uat: a missing include keeps the value of common, as with -in.
	os.WriteFile(filepath.Join(uat, "app"), []byte("app/count = 12\napp/extra = 1\napp/name = @missing.txt\n+ ignored\n"), 0o644)
	target := filepath.Join(outDir, "all.yaml")
	l := &Loader{Vars: NewVars(nil)}
	out, err := l.ConvertFiles([]string{filepath.Join(common, "app"), filepath.Join(uat, "app")}, target, ConvertOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ca: '@../common/ca.pem'", "count: 12", "name: foo", "extra: 1"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(string(out), "count:") != 1 {
		t.Errorf("count must appear once (uat overrides common):\n%s", out)
	}
}

// The whole uat configuration (common, then uat) as one YAML file loads
// to the same keys and values as the property files.
func TestConvertFixtureIntoOne(t *testing.T) {
	root := "../../cmd/consul_to_json/testdata/iot"
	l := &Loader{Vars: NewVars(nil)}
	files, err := l.ConvertibleFiles([]string{root + "/common", root + "/uat"})
	if err != nil {
		t.Fatal(err)
	}
	for _, opt := range []ConvertOptions{{}, {Sorted: true}, {Grouped: true}, {Sorted: true, Grouped: true}} {
		if _, err := l.ConvertFiles(files, filepath.Join(t.TempDir(), "uat.yaml"), opt); err != nil {
			t.Errorf("%+v: %v", opt, err)
		}
	}
}

func TestConvertGrouped(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "svc")
	os.WriteFile(src, []byte(`svc/service/cpu            = 200
svc/service/image/name     = app
# registry of the image
svc/service/image/registry = registry.example.org
svc/service/image/tag      = 1.0
svc/service/name           = svc
svc/service/db/host        = db
svc/enabled                = true
`), 0o644)
	out, err := (&Loader{Vars: NewVars(nil)}).Convert(src, ConvertOptions{Grouped: true})
	if err != nil {
		t.Fatal(err)
	}
	want := `---
svc:
  service:
    cpu: 200

    image:
      name: app
      # registry of the image
      registry: registry.example.org
      tag: 1.0

    name: svc

    db:
      host: db

  enabled: true
`
	if string(out) != want {
		t.Errorf("grouped:\n%s\nwant:\n%s", out, want)
	}
}

// The whole uat configuration converted with -relative, loaded with
// -relative and -prefix, gives the same Consul keys and values as the
// property files.
func TestConvertRelativeFixture(t *testing.T) {
	root := "../../cmd/consul_to_json/testdata/iot"
	prefix := "customers/acme/iot/config/uat"
	vars := NewVars(map[string]string{"env": "uat", "path": prefix})
	inputs := []string{root + "/outside.properties", root + "/common", root + "/uat"}

	l := &Loader{Vars: NewVars(nil)}
	files, err := l.ConvertibleFiles(inputs)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "uat.yaml")
	out, err := l.ConvertFiles(files, target, ConvertOptions{Sorted: true, Grouped: true, Relative: "{PATH}"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "\n/customers:\n") || strings.Contains(string(out), "{PATH}':") {
		t.Fatalf("expected relative keys plus absolute /customers:\n%.600s", out)
	}
	os.WriteFile(target, out, 0o644)
	got, err := (&Loader{Vars: vars, KeyPrefix: prefix + "/"}).LoadPaths([]string{target})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, in := range [][]string{{inputs[0]}, inputs[1:]} {
		d, err := (&Loader{Vars: vars}).LoadPaths(in)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range d {
			want[k] = v
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d keys, want %d", len(got), len(want))
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
			break
		}
	}
}

func TestGroupBlocksKeepsBlockScalars(t *testing.T) {
	in := `---
a: 1
cert: |
  line one
    indented
  key: not a key
b:
  c: 2
d: 3
`
	want := `---
a: 1
cert: |
  line one
    indented
  key: not a key

b:
  c: 2

d: 3
`
	if got := string(GroupBlocks([]byte(in))); got != want {
		t.Errorf("GroupBlocks:\n%s\nwant:\n%s", got, want)
	}
}
