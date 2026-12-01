package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// With a Consul token in the environment, --consul-token-from-vault does
// not ask Vault; without one it does.
func TestConsulTokenFromVaultSkippedWithTokenEnv(t *testing.T) {
	srv, _ := fakeConsul(t, map[string]string{"proj/a": "1"})
	var creds atomic.Int64
	vlt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/consul/creds/") {
			creds.Add(1)
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(vlt.Close)
	for _, tc := range []struct {
		env, val  string
		wantCreds int64
		wantLog   string
	}{
		{"CONSUL_HTTP_TOKEN", "tok", 0, "CONSUL_HTTP_TOKEN is set, so using it as the Consul token"},
		{"CONSUL_TOKEN", "tok", 0, "CONSUL_TOKEN is set, so using it as the Consul token"},
		{"CONSUL_TOKEN", "", 1, "Could not read a Consul token from Vault"},
	} {
		creds.Store(0)
		t.Setenv("CONSUL_HTTP_ADDR", srv.URL)
		t.Setenv("VAULT_ADDR", vlt.URL)
		t.Setenv("VAULT_TOKEN", "v")
		t.Setenv("CONSUL_HTTP_TOKEN", "")
		t.Setenv("CONSUL_TOKEN", "")
		t.Setenv(tc.env, tc.val)
		cfg, err := parseArgs([]string{"-b", "proj", "-f", filepath.Join(t.TempDir(), "out.json"),
			"--yaml-file", "off", "--remove-vault-token", "--consul-token-from-vault", "consul/creds/x"})
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if code, err := run(cfg, &logger{out: &buf}); code != 0 || err != nil {
			t.Fatalf("%s=%q: code=%d err=%v log=%s", tc.env, tc.val, code, err, buf.String())
		}
		if creds.Load() != tc.wantCreds || !strings.Contains(buf.String(), tc.wantLog) {
			t.Errorf("%s=%q: %d Vault creds request(s), want %d; log=%s", tc.env, tc.val, creds.Load(), tc.wantCreds, buf.String())
		}
	}
}
