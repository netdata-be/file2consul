package config

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadYAML(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "conf/bucket_config.txt", "bucket={env}-data")
	writeFile(t, dir, "conf/infra.yaml", `# infra settings
key: value
folder:
  key: value
  nested:
    deep: "1"
version: 1.10
enabled: yes
zip: 08
empty:
nothing: ~
emptyfolder: {}
"{env}/name": "app-{env}"
host: "{env}.example.com"
trusted_ips:
  - 10.67.0.205
  - 10.67.0.206
servers:
  - name: a
    port: 80
script: |
  line one {env}
  line two
bucket: "@bucket_config.txt"
`)
	l := newLoader(map[string]string{"env": "uat"})
	got, err := l.LoadPaths([]string{filepath.Join(dir, "conf")})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"key":                "value",
		"folder/key":         "value",
		"folder/nested/deep": "1",
		"version":            "1.10",
		"enabled":            "yes",
		"zip":                "08",
		"empty":              "",
		"nothing":            "",
		"emptyfolder":        "{}", // inline {} is a JSON value
		"uat/name":           "app-uat",
		"host":               "uat.example.com",
		"trusted_ips":        `["10.67.0.205", "10.67.0.206"]`,
		"servers":            `[{"name": "a", "port": 80}]`,
		"script":             "line one uat\nline two\n",
		"bucket":             "bucket=uat-data",
	}
	if !reflect.DeepEqual(got, want) {
		for k := range want {
			if got[k] != want[k] {
				t.Errorf("%s = %q, want %q", k, got[k], want[k])
			}
		}
		for k := range got {
			if _, ok := want[k]; !ok {
				t.Errorf("unexpected key %s = %q", k, got[k])
			}
		}
	}
	if o := l.Origins["folder/nested/deep"]; filepath.Base(o.File) != "infra.yaml" || o.Line != 6 {
		t.Errorf("origin = %+v", o)
	}
}

func TestYAMLMixedWithPropertiesAndInheritance(t *testing.T) {
	dir := t.TempDir()
	common := writeFile(t, dir, "common/base.yml", "app:\n  db:\n    host: db.common\n    port: \"5432\"\n")
	uat := writeFile(t, dir, "uat/override.txt", "app/db/host=db.uat\n")
	got, err := newLoader(nil).LoadPaths([]string{filepath.Dir(common), filepath.Dir(uat)})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, map[string]string{"app/db/host": "db.uat", "app/db/port": "5432"}) {
		t.Fatalf("got %v", got)
	}
}

func TestYAMLDetection(t *testing.T) {
	dir := t.TempDir()
	// "---" without extension is YAML; a property file is never YAML.
	p := writeFile(t, dir, "conf/settings", "# comment\n---\na:\n  b: c\n---\na:\n  d: e\n")
	props := writeFile(t, dir, "conf/props", "url=http://x:80\nkey: with colon=value\n")
	got, err := newLoader(nil).LoadPaths([]string{p, props})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a/b": "c", "a/d": "e", "url": "http://x:80", "key: with colon": "value"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestYAMLErrors(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"bad.yaml":   "a:\n  b: c\n d: e\n",
		"brace.yaml": "host: {env}.example.com\n",
		"at.yaml":    "bucket: @bucket.json\n",
		"list.yaml":  "- a\n- b\n",
		"merge.yaml": "base: &b\n  x: 1\nother:\n  <<: *b\n",
	}
	for name, content := range cases {
		p := writeFile(t, dir, name, content)
		_, err := newLoader(map[string]string{"env": "uat"}).LoadPaths([]string{p})
		if err == nil {
			t.Errorf("%s: expected an error", name)
			continue
		}
		if (name == "at.yaml" || name == "brace.yaml") && !strings.Contains(err.Error(), "must be quoted") {
			t.Errorf("%s: missing quoting hint: %v", name, err)
		}
	}
}

func TestYAMLMissingIncludeAndIncludeTargets(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "conf/ca.pem", "-----BEGIN CERTIFICATE-----\nnot a property file\n-----END CERTIFICATE-----\n")
	writeFile(t, dir, "conf/app.yaml", "ca: \"@ca.pem\"\nbucket: \"@bucket_config.json\"\nok: 1\n")
	l := newLoader(nil)
	got, err := l.LoadPaths([]string{filepath.Join(dir, "conf")})
	if err != nil {
		t.Fatal(err)
	}
	// ca.pem is only used as include (not read as a property file); the
	// missing bucket_config.json is skipped.
	if len(got) != 2 || !strings.Contains(got["ca"], "BEGIN CERTIFICATE") || got["ok"] != "1" {
		t.Fatalf("got %v", got)
	}
	if len(l.Skipped) != 1 || l.Skipped[0].Key != "bucket" || l.Skipped[0].At.Line != 2 {
		t.Fatalf("skipped = %+v", l.Skipped)
	}
}

func TestYAMLInlineJSON(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "app.yaml", `---
exclude_ips: ["8.8.8.8", "1.2.3.4"]
config: {"retries": 3, "timeout": "5s", "zone": "{env}", "tls": true, "proxy": null, "ratio": 0.5}
nested_list: [[1, 2], {"b": "x", "a": "y"}]
as_string: '{"kept": "exactly as written"}'
block_json: |
  {"a": 1}
folder:
  key: value
`)
	got, err := newLoader(map[string]string{"env": "uat"}).LoadPaths([]string{p})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"exclude_ips": `["8.8.8.8", "1.2.3.4"]`,
		"config":      `{"retries": 3, "timeout": "5s", "zone": "uat", "tls": true, "proxy": null, "ratio": 0.5}`,
		"nested_list": `[[1, 2], {"b": "x", "a": "y"}]`,
		"as_string":   `{"kept": "exactly as written"}`,
		"block_json":  "{\"a\": 1}\n",
		"folder/key":  "value",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s = %q, want %q", k, got[k], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d keys: %v", len(got), got)
	}
}
