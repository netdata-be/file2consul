package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestOverrides(t *testing.T) {
	srv, _ := fakeConsul(t, map[string]string{
		"app/svc/image_tag":    "1.0",
		"app/svc/image_name":   "web",
		"app/inc":              "#includeConsulKey shared/img",
		"shared/img/image_tag": "2.0",
	})
	b := newTestBuilder(srv)
	b.Overrides = map[string]*override{
		"app/svc/image_tag":      {Value: "1.20", Required: true},
		"shared/img/image_tag":   {Value: "cand", Required: true},
		"app/svc/image_registry": {Value: "reg", Required: false},
		"app/nope":               {Value: "x", Required: true},
	}
	got, _, err := b.build("app")
	if err != nil {
		t.Fatal(err)
	}
	m := got.(map[string]any)
	if v := m["svc"].(map[string]any)["image_tag"]; v != "1.20" {
		t.Errorf("override must be a literal string, got %#v", v)
	}
	if v := m["inc"].(map[string]any)["image_tag"]; v != "cand" {
		t.Errorf("override via include: got %#v", v)
	}
	err = checkOverrides(b.Overrides, b.log)
	var fe *fatalError
	if !errors.As(err, &fe) || fe.code != exitOverrideUnused || !strings.Contains(fe.msg, "app/nope") || strings.Contains(fe.msg, "image_registry") {
		t.Errorf("checkOverrides: %v", err)
	}
}

func TestParseSetFlags(t *testing.T) {
	cfg, err := parseArgs([]string{"--set", "/a/b=x=y", "--set-if-present=c=", "--env-file", "e", "--consul-token-from-vault", "consul/creds/x"})
	if err != nil {
		t.Fatal(err)
	}
	if ov := cfg.overrides["a/b"]; ov == nil || ov.Value != "x=y" || !ov.Required {
		t.Errorf("--set: %#v", ov)
	}
	if ov := cfg.overrides["c"]; ov == nil || ov.Value != "" || ov.Required {
		t.Errorf("--set-if-present: %#v", ov)
	}
	if cfg.envFile != "e" || cfg.consulTokenVP != "consul/creds/x" {
		t.Errorf("cfg: %+v", cfg)
	}
	if _, err := parseArgs([]string{"--set", "novalue"}); err == nil {
		t.Error("expected error for --set without =")
	}
}

func TestConsulTokenFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Consul-Token") == "from-vault" {
			w.WriteHeader(403)
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{{"Key": "app/a", "Value": "MQ=="}})
	}))
	defer srv.Close()
	log := &logger{}
	prev := ""
	c := newConsulClient(srv.URL, log)
	c.c.Token, c.fallbackToken = "from-vault", &prev
	pairs, err := c.getTree("app")
	if err != nil || len(pairs) != 1 || c.c.Token != "" {
		t.Errorf("fallback: %v %v token=%q", pairs, err, c.c.Token)
	}
}

func TestVaultCredsAndLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/consul/creds/tfstates" && r.Header.Get("X-Vault-Token") == "vt":
			w.Write([]byte(`{"data":{"token":"ct"}}`))
		case r.Method == "POST" && r.URL.Path == "/v1/auth/jwt/login":
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["role"] == "proj" && body["jwt"] == "jwt" {
				w.Write([]byte(`{"auth":{"client_token":"s.new"}}`))
				return
			}
			w.WriteHeader(400)
		default:
			w.WriteHeader(403)
		}
	}))
	defer srv.Close()
	log := &logger{}
	v, err := newVaultClient(endpoint{}, "vt", log)
	if err != nil {
		t.Fatal(err)
	}
	v.api.Addr = srv.URL
	if tok, err := v.consulCreds("/consul/creds/tfstates"); err != nil || tok != "ct" {
		t.Errorf("consulCreds: %q %v", tok, err)
	}
	v.api.Token = ""
	if tok, err := v.jwtLogin("jwt", "proj", "jwt"); err != nil || tok != "s.new" {
		t.Errorf("jwtLogin: %q %v", tok, err)
	}
	if _, err := v.jwtLogin("jwt", "other", "jwt"); err == nil {
		t.Error("expected login failure")
	}
}

func TestEnvFile(t *testing.T) {
	if _, err := vaultAddrFromOutput(map[string]any{"vault": map[string]any{"schema": "https"}}); err == nil {
		t.Error("expected error for incomplete vault map")
	}
	addr, err := vaultAddrFromOutput(map[string]any{"vault": map[string]any{"schema": "https", "address": "v.example", "port": int64(8200)}})
	if err != nil || addr != "https://v.example:8200" {
		t.Fatalf("vaultAddrFromOutput: %q %v", addr, err)
	}
	f := filepath.Join(t.TempDir(), "env")
	weird := `to'k"en $HOME`
	if err := writeEnvFile(f, map[string]string{"VAULT_ADDR": addr, "CONSUL_HTTP_TOKEN": weird}); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(f); st.Mode().Perm() != 0o600 {
		t.Errorf("env file mode %v", st.Mode().Perm())
	}
	out, err := exec.Command("sh", "-c", `. "$1" && printf '%s|%s' "$VAULT_ADDR" "$CONSUL_HTTP_TOKEN"`, "_", f).Output()
	if err != nil || string(out) != addr+"|"+weird {
		t.Errorf("sourced env: %q %v", out, err)
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "out.json")
	os.WriteFile(f, []byte("old"), 0o644)
	if err := writeFileAtomic(f, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f)
	entries, _ := os.ReadDir(dir)
	if string(b) != "new" || len(entries) != 1 {
		t.Errorf("content %q, %d files left", b, len(entries))
	}
}

func TestConsulPathModes(t *testing.T) {
	if got := defaultConsulPathFile("/terraform/consul.auto.tfvars.json"); got != "/terraform/consul.consul_path.json" {
		t.Errorf("default file: %s", got)
	}
	out := map[string]any{
		"_consul_path": map[string]any{"a": "base/a"},
		"a":            "x",
		"svc":          map[string]any{"_consul_path": map[string]any{"port": "base/svc/port"}, "port": int64(1)},
		"list":         []any{map[string]any{"_consul_path": map[string]any{"k": "inc/k"}, "k": "v"}},
	}
	paths := map[string]string{}
	stripConsulPath(out, "", paths)
	want := map[string]string{"a": "base/a", "svc/port": "base/svc/port"}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("paths = %v, want %v", paths, want)
	}
	rendered, _ := renderJSON(out)
	if strings.Contains(string(rendered), "_consul_path") {
		t.Errorf("_consul_path not stripped:\n%s", rendered)
	}
	for _, args := range [][]string{{"--consul-path=bogus"}, {"--consul-path=file"}} {
		if _, err := parseArgs(args); err == nil {
			t.Errorf("parseArgs(%v): expected error", args)
		}
	}
	cfg, err := parseArgs([]string{"--consul-path=file", "-f", "out/consul.auto.tfvars.json"})
	if err != nil || cfg.consulPathOut != "out/consul.consul_path.json" {
		t.Errorf("parseArgs: %+v %v", cfg, err)
	}
}
