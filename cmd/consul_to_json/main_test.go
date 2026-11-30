package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestResolvePlainYAML11(t *testing.T) {
	cases := map[string]any{
		"5": int64(5), "010": int64(8), "0x1f": int64(31), "1:30": int64(90), "08": "08",
		"yes": true, "Off": false, "true": true, "~": nil, "null": nil,
		"1.20": pyFloat(1.2), "5.0": pyFloat(5), "1e3": "1e3", "foo": "foo",
		"99999999999999999999": "99999999999999999999",
	}
	for in, want := range cases {
		if got := resolvePlain(in); !reflect.DeepEqual(got, want) {
			t.Errorf("resolvePlain(%q) = %#v, want %#v", in, got, want)
		}
	}
}

func TestPyFloat(t *testing.T) {
	for f, want := range map[float64]string{5: "5.0", 1.2: "1.2", 1e16: "1e+16", 1234567: "1234567.0", 0.0001: "0.0001", 0.00001: "1e-05"} {
		if got := pyFloat(f).String(); got != want {
			t.Errorf("pyFloat(%v) = %s, want %s", f, got, want)
		}
	}
}

func TestRenderJSON(t *testing.T) {
	out, err := renderJSON(map[string]any{"b": "é<&>", "a": []any{pyFloat(5)}})
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n    \"a\": [\n        5.0\n    ],\n    \"b\": \"\\u00e9<&>\"\n}"
	if string(out) != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
}

func TestDeepMergeAppendsLists(t *testing.T) {
	got := deepMerge(
		map[string]any{"l": []any{"a"}, "m": map[string]any{"x": 1, "y": 1}},
		map[string]any{"l": []any{"b"}, "m": map[string]any{"y": 2}},
	)
	want := map[string]any{"l": []any{"a", "b"}, "m": map[string]any{"x": 1, "y": 2}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
}

// fakeConsul serves /v1/kv/<prefix>?recurse and /v1/txn from a map, and
// datacenter dc-test.
func fakeConsul(t *testing.T, kv map[string]string) (*httptest.Server, *int) {
	reads := 0
	tree := func(prefix string) []map[string]any {
		var keys []string
		for k := range kv {
			if strings.HasPrefix(k, prefix) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		var out []map[string]any
		for _, k := range keys {
			// Consul returns null for an empty value.
			var v any
			if kv[k] != "" {
				v = base64.StdEncoding.EncodeToString([]byte(kv[k]))
			}
			out = append(out, map[string]any{"Key": k, "Value": v})
		}
		return out
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads++
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/kv/"):
			res := tree(strings.TrimPrefix(r.URL.Path, "/v1/kv/"))
			if len(res) == 0 {
				w.WriteHeader(404)
				return
			}
			_ = json.NewEncoder(w).Encode(res)
		case r.URL.Path == "/v1/txn":
			var ops []struct{ KV struct{ Key string } }
			_ = json.NewDecoder(r.Body).Decode(&ops)
			var results []map[string]any
			for _, op := range ops {
				for _, e := range tree(op.KV.Key) {
					results = append(results, map[string]any{"KV": e})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Results": results})
		case r.URL.Path == "/v1/catalog/datacenters":
			_ = json.NewEncoder(w).Encode([]string{"dc-test", "dc-far"})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &reads
}

func newTestBuilder(srv *httptest.Server) *builder {
	log := &logger{}
	v, err := newVaultClient(endpoint{}, "", log)
	if err != nil {
		panic(err)
	}
	return newBuilder(newKVStore(newConsulClient(srv.URL, log), log), v, log, nil)
}

func TestBuild(t *testing.T) {
	srv, reads := fakeConsul(t, map[string]string{
		"app/a":         "1",
		"app/sub/only":  "x",
		"app/inc":       "#includeConsulKey shared/one",
		"app/inc2":      "#includeConsulKey shared/two",
		"app/b64":       "#base64 aGk=",
		"app2/leak":     "nope",
		"shared/one/k":  "v",
		"shared/two/k2": "#includeConsulKey shared/one",
	})
	b := newTestBuilder(srv)
	if err := b.prefetchIncludes("app"); err != nil {
		t.Fatal(err)
	}
	got, found, err := b.build("app")
	if err != nil || !found {
		t.Fatal(found, err)
	}
	m := got.(map[string]any)
	if _, leak := m["2"]; leak {
		t.Error("app2/* leaked into app")
	}
	if !reflect.DeepEqual(m["sub"], map[string]any{"only": "x", "_consul_path": map[string]any{"only": "app/sub/only"}}) {
		t.Errorf("single-key dir collapsed: %#v", m["sub"])
	}
	if m["b64"] != "hi" || m["a"] != int64(1) {
		t.Errorf("unexpected values: %#v", m)
	}
	inc2 := m["inc2"].(map[string]any)["k2"].(map[string]any)
	if inc2["k"] != "v" {
		t.Errorf("nested include: %#v", inc2)
	}
	if *reads != 2 {
		t.Errorf("expected 2 consul round trips, got %d", *reads)
	}
	if b.Warnings {
		t.Error("unexpected warnings")
	}
}

func TestBuildMissingIncludeSetsWarning(t *testing.T) {
	srv, _ := fakeConsul(t, map[string]string{"app/x": "#includeConsulKey nope"})
	b := newTestBuilder(srv)
	if _, _, err := b.build("app"); err != nil {
		t.Fatal(err)
	}
	if !b.Warnings {
		t.Error("missing include should set warnings (exit code 1)")
	}
}

func TestBuildIncludeLoop(t *testing.T) {
	srv, _ := fakeConsul(t, map[string]string{"a/x": "#includeConsulKey b", "b/y": "#includeConsulKey a"})
	b := newTestBuilder(srv)
	if _, _, err := b.build("a"); err == nil || !strings.Contains(err.Error(), "loop") {
		t.Errorf("expected loop error, got %v", err)
	}
}

func TestGetoptCompat(t *testing.T) {
	cases := map[string]string{
		"-ojson -b app":        "-o json -b app",
		"-df out.json":         "-d -f out.json",
		"-bapp/x --defaults=d": "-b app/x --defaults=d",
		"--file out -o yaml":   "--file out -o yaml",
		"-b=app":               "-b=app",
		"-x":                   "-x",
	}
	for in, want := range cases {
		if got := strings.Join(getoptCompat(strings.Fields(in), "dh", "fbo"), " "); got != want {
			t.Errorf("getoptCompat(%q) = %q, want %q", in, got, want)
		}
	}
	cfg, err := parseArgs([]string{"-oyaml", "-bapp", "-df", "out"})
	if err != nil || cfg.outputFormat != "yaml" || cfg.basepath != "app" || !cfg.debug || cfg.outputFile != "out" {
		t.Errorf("parseArgs: %+v %v", cfg, err)
	}
}

func TestEndpointFromEnv(t *testing.T) {
	def := endpoint{"h", "8501", "https"}
	for in, want := range map[string]endpoint{
		"https://vault.example.com":  {"vault.example.com", "443", "https"},
		"http://127.0.0.1:8500":      {"127.0.0.1", "8500", "http"},
		"consul.service.consul:8501": {"consul.service.consul", "8501", "https"},
	} {
		got, err := def.fromEnv(in, "https")
		if err != nil || got != want {
			t.Errorf("fromEnv(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
}
