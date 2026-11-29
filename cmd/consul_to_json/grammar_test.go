package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Values are interpreted like file2consul checks them (consulvalue).
func TestBuildFollowsFile2consulGrammar(t *testing.T) {
	srv, _ := fakeConsul(t, map[string]string{
		"app/version":   "1.10",
		"app/ratio":     "1.5",
		"app/count":     "3",
		"app/flag":      "yes",
		"app/enabled":   "true",
		"app/mode":      "0755",
		"app/time":      "12:30",
		"app/cfg":       `{"v": 1.10, "n": 2, "inc": "#includeConsulKey shared/x"}`,
		"app/inc":       "#includeConsulKey shared/x extra words are ignored",
		"app/commented": "# shared settings\n#includeConsulKey shared/x\n",
		"app/mixed":     "text\n#includeConsulKey shared/x",
		"shared/x/k":    "v",
	})
	b := newTestBuilder(srv)
	got, _, err := b.build("app")
	if err != nil {
		t.Fatal(err)
	}
	out, err := renderJSON(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"version": "1.10"`, `"ratio": 1.5`, `"count": 3`, `"flag": "yes"`, `"enabled": true`,
		`"mode": "0755"`, `"time": "12:30"`, `"v": "1.10"`, `"n": 2`,
		`"mixed": "[Err. INVALID VALUE`,
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output does not contain %s:\n%s", want, out)
		}
	}
	m := got.(map[string]any)
	for _, k := range []string{"inc", "commented"} {
		if inc, ok := m[k].(map[string]any); !ok || inc["k"] != "v" {
			t.Errorf("%s: include not resolved: %#v", k, m[k])
		}
	}
	if inc, ok := m["cfg"].(map[string]any)["inc"].(map[string]any); !ok || inc["k"] != "v" {
		t.Errorf("include inside JSON not resolved: %#v", m["cfg"])
	}
	if !b.Warnings {
		t.Error("an invalid value must make the run fail (exit 1)")
	}
	if y, err := renderYAML(map[string]any{"r": rawFloat("1.5")}); err != nil || !strings.Contains(string(y), "r: 1.5") {
		t.Errorf("yaml: %s %v", y, err)
	}
}

// fakeVault: kv/team/ is a KV v2 mount, old/ a KV v1 mount.
func fakeVault(t *testing.T) *httptest.Server {
	mounts := map[string]string{"kv/team/": "2", "old/": "1"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/v1/")
		switch {
		case strings.HasPrefix(p, "sys/internal/ui/mounts/"):
			rest := strings.TrimPrefix(p, "sys/internal/ui/mounts/") + "/"
			for m, v := range mounts {
				if strings.HasPrefix(rest, m) {
					_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"path": m, "type": "kv", "options": map[string]string{"version": v}}})
					return
				}
			}
			w.WriteHeader(http.StatusBadRequest)
		case p == "kv/team/metadata/db":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"current_version": 1, "versions": map[string]any{"1": map[string]any{}}}})
		case strings.HasPrefix(p, "kv/team/data/"):
			t.Errorf("secret data must not be read: %s", p)
			w.WriteHeader(http.StatusForbidden)
		case p == "old/apps/" && r.URL.Query().Get("list") == "true":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"keys": []string{"web"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestVaultReferences(t *testing.T) {
	srv, _ := fakeConsul(t, map[string]string{
		"app/db":      "#vaultSecret kv/team/db",
		"app/web":     "#vaultSecret /old/apps/web/",
		"app/missing": "#vaultSecret kv/team/nope",
	})
	b := newTestBuilder(srv)
	vs := fakeVault(t)
	b.vault.api.Addr = vs.URL
	got, _, err := b.build("app")
	if err != nil {
		t.Fatal(err)
	}
	m := got.(map[string]any)
	if db := m["db"].(map[string]any); db["mount_point"] != "kv/team" || db["secret"] != "db" || db["path"] != "kv/team/db" {
		t.Errorf("multi-segment KV v2 mount: %#v", db)
	}
	if web := m["web"].(map[string]any); web["mount_point"] != "old" || web["secret"] != "apps/web" {
		t.Errorf("KV v1: %#v", web)
	}
	if s, _ := m["missing"].(string); !strings.Contains(s, "does not exist") || !b.Warnings {
		t.Errorf("missing secret: %#v warnings=%v", m["missing"], b.Warnings)
	}
}
