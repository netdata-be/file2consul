package vault

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRefs(t *testing.T) {
	cases := map[string][]Ref{
		"#vaultPath /secrets/namespaces/example-infra/jobs/runner/register/ extra":  {{Path, "secrets/namespaces/example-infra/jobs/runner/register"}},
		"# comment\n#vaultSecret secrets/bootstrap/keycloak/service_account\n":      {{Secret, "secrets/bootstrap/keycloak/service_account"}},
		`{"a": "#vaultSecret kv/a", "b": ["#vaultPath kv/b", "#vaultSecret kv/a"]}`: {{Secret, "kv/a"}, {Path, "kv/b"}},
		"#base64 I3ZhdWx0U2VjcmV0IGt2L3g=":                                          {{Secret, "kv/x"}},
		"other text\n#vaultSecret kv/x":                                             nil, // invalid value, reported by consulvalue
		"#vaultSecretX nope":                                                        nil,
	}
	for in, want := range cases {
		if got := Refs(in); !reflect.DeepEqual(got, want) {
			t.Errorf("Refs(%q) = %v, want %v", in, got, want)
		}
	}
}

// fakeVault serves sys/internal/ui/mounts, KV v2 metadata and KV v1 lists.
func fakeVault(t *testing.T) *Client {
	mounts := map[string]string{"kv/team/": "2", "old/": "1"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/v1/")
		switch {
		case strings.HasPrefix(p, "sys/internal/ui/mounts/"):
			rest := strings.TrimPrefix(p, "sys/internal/ui/mounts/") + "/"
			for m, v := range mounts {
				if strings.HasPrefix(rest, m) {
					json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"path": m, "type": "kv", "options": map[string]string{"version": v}}})
					return
				}
			}
			w.WriteHeader(http.StatusBadRequest)
		case p == "kv/team/metadata/db":
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"current_version": 1, "versions": map[string]any{"1": map[string]any{}}}})
		case p == "kv/team/metadata/apps/" && r.URL.Query().Get("list") == "true":
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"keys": []string{"web"}}})
		case p == "old/apps/" && r.URL.Query().Get("list") == "true":
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"keys": []string{"web"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return &Client{Addr: srv.URL, Token: "t", HTTP: srv.Client()}
}

func TestCheck(t *testing.T) {
	c := fakeVault(t)
	cases := []struct {
		ref           Ref
		status        Status
		mount, secret string
	}{
		{Ref{Secret, "kv/team/db"}, Exists, "kv/team", "db"},
		{Ref{Path, "kv/team/apps"}, Exists, "kv/team", "apps"},
		{Ref{Secret, "kv/team/apps"}, Missing, "kv/team", "apps"}, // a folder is not a secret
		{Ref{Secret, "kv/team/nope"}, Missing, "kv/team", "nope"},
		{Ref{Secret, "old/apps/web"}, Exists, "old", "apps/web"}, // KV v1
		{Ref{Secret, "old/apps/nope"}, Missing, "old", "apps/nope"},
		{Ref{Secret, "nomount/x"}, Missing, "", ""},
	}
	for _, c2 := range cases {
		got := c.Check(c2.ref)
		if got.Status != c2.status || got.Mount != c2.mount || got.Secret != c2.secret {
			t.Errorf("Check(%v) = %+v, want status %d mount %q secret %q", c2.ref, got, c2.status, c2.mount, c2.secret)
		}
	}
}

func TestCheckAll(t *testing.T) {
	c := fakeVault(t)
	refs := []Ref{
		{Secret, "kv/team/db"}, {Secret, "kv/team/nope"}, {Path, "kv/team/apps"},
		{Secret, "old/apps/web"}, {Secret, "nomount/x"},
	}
	for range 5 { // more refs than workers, results must keep their order
		refs = append(refs, refs[:5]...)
	}
	for _, workers := range []int{0, 1, 3, 100} {
		got := c.CheckAll(refs, workers)
		if len(got) != len(refs) {
			t.Fatalf("workers=%d: %d results for %d refs", workers, len(got), len(refs))
		}
		for i, r := range refs {
			if want := c.Check(r); got[i] != want {
				t.Errorf("workers=%d: CheckAll[%d] (%v) = %+v, want %+v", workers, i, r, got[i], want)
			}
		}
	}
	if got := c.CheckAll(nil, 0); len(got) != 0 {
		t.Errorf("CheckAll(nil) = %v", got)
	}
}

// Integration: F2C_TEST_VAULT=http://127.0.0.1:8200 F2C_TEST_VAULT_TOKEN=root
// against `vault server -dev`. The test mounts kv-v2 at f2c-v2/ and kv-v1
// at f2c-v1/ and writes a few secrets.
func TestCheckIntegration(t *testing.T) {
	addr, token := os.Getenv("F2C_TEST_VAULT"), os.Getenv("F2C_TEST_VAULT_TOKEN")
	if addr == "" {
		t.Skip("F2C_TEST_VAULT not set")
	}
	t.Setenv("VAULT_ADDR", addr)
	t.Setenv("VAULT_TOKEN", token)
	c, err := FromEnv(Config{})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, p string, body any) {
		data, _ := json.Marshal(body)
		status, resp, err := c.request(method, p, nil, data)
		if err != nil || status/100 != 2 && status != http.StatusBadRequest {
			t.Fatalf("%s %s: %d %s %v", method, p, status, resp, err)
		}
	}
	call("POST", "/v1/sys/mounts/f2c-v2", map[string]any{"type": "kv", "options": map[string]string{"version": "2"}})
	call("POST", "/v1/sys/mounts/f2c-v1", map[string]any{"type": "kv", "options": map[string]string{"version": "1"}})
	call("POST", "/v1/f2c-v2/data/bootstrap/keycloak/service_account", map[string]any{"data": map[string]string{"user": "x"}})
	call("POST", "/v1/f2c-v2/data/namespaces/infra/jobs/runner/register", map[string]any{"data": map[string]string{"t": "x"}})
	call("POST", "/v1/f2c-v2/data/gone", map[string]any{"data": map[string]string{"a": "b"}})
	call("DELETE", "/v1/f2c-v2/data/gone", nil)
	call("POST", "/v1/f2c-v1/apps/db", map[string]string{"password": "x"})

	cases := []struct {
		ref  Ref
		want Status
	}{
		{Ref{Secret, "f2c-v2/bootstrap/keycloak/service_account"}, Exists},
		{Ref{Secret, "f2c-v2/bootstrap/keycloak/missing"}, Missing},
		{Ref{Secret, "f2c-v2/bootstrap/keycloak"}, Missing}, // a folder, not a secret
		{Ref{Path, "f2c-v2/bootstrap/keycloak"}, Exists},    // folder is fine for #vaultPath
		{Ref{Path, "f2c-v2/namespaces/infra/jobs/runner/register"}, Exists},
		{Ref{Path, "f2c-v2/namespaces/other"}, Missing},
		{Ref{Secret, "f2c-v2/gone"}, Missing}, // current version deleted
		{Ref{Secret, "f2c-v1/apps/db"}, Exists},
		{Ref{Secret, "f2c-v1/apps/cache"}, Missing},
		{Ref{Path, "f2c-v1/apps"}, Exists},
		{Ref{Secret, "no-such-mount/x"}, Missing},
		{Ref{Secret, "sys/mounts"}, Unknown}, // not a KV engine
	}
	for _, tc := range cases {
		if got := c.Check(tc.ref); got.Status != tc.want {
			t.Errorf("%s %s: got %v (%s), want %v", tc.ref.Kind, tc.ref.Path, got.Status, got.Detail, tc.want)
		}
	}

	// A token without access: cannot be checked, not "missing".
	var resp struct {
		Auth struct {
			ClientToken string `json:"client_token"`
		} `json:"auth"`
	}
	status, body, _ := c.request("POST", "/v1/auth/token/create", nil, []byte(`{"policies":["default"]}`))
	json.NewDecoder(bytes.NewReader(body)).Decode(&resp)
	if status != 200 || resp.Auth.ClientToken == "" {
		t.Fatalf("token create: %d %s", status, body)
	}
	limited := &Client{Addr: c.Addr, Token: resp.Auth.ClientToken, HTTP: c.HTTP}
	if got := limited.Check(Ref{Secret, "f2c-v2/bootstrap/keycloak/service_account"}); got.Status != Unknown {
		t.Errorf("limited token: got %v (%s), want Unknown", got.Status, got.Detail)
	}
}

// Integration: log in like a GitLab job (id_tokens) via the JWT auth
// method, with a role whose policy only allows metadata reads.
func TestJWTLoginIntegration(t *testing.T) {
	addr, token := os.Getenv("F2C_TEST_VAULT"), os.Getenv("F2C_TEST_VAULT_TOKEN")
	if addr == "" {
		t.Skip("F2C_TEST_VAULT not set")
	}
	admin := &Client{Addr: addr, Token: token, HTTP: http.DefaultClient}
	call := func(method, p string, body any) {
		data, _ := json.Marshal(body)
		status, resp, err := admin.request(method, p, nil, data)
		if err != nil || status/100 != 2 && status != http.StatusBadRequest {
			t.Fatalf("%s %s: %d %s %v", method, p, status, resp, err)
		}
	}
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pubDER, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}))

	call("POST", "/v1/sys/mounts/f2c-jwt", map[string]any{"type": "kv", "options": map[string]string{"version": "2"}})
	call("POST", "/v1/f2c-jwt/data/app/db", map[string]any{"data": map[string]string{"p": "x"}})
	call("PUT", "/v1/sys/policies/acl/f2c-reader", map[string]string{"policy": `path "f2c-jwt/metadata/*" { capabilities = ["read", "list"] }`})
	call("POST", "/v1/sys/auth/f2c-gitlab", map[string]string{"type": "jwt"})
	call("POST", "/v1/auth/f2c-gitlab/config", map[string]any{"jwt_validation_pubkeys": []string{pubPEM}})
	call("POST", "/v1/auth/f2c-gitlab/role/file2consul", map[string]any{
		"role_type": "jwt", "user_claim": "sub", "bound_audiences": []string{"https://vault.example.com"},
		"token_policies": []string{"f2c-reader"}, "token_ttl": "5m",
	})

	enc := base64.RawURLEncoding.EncodeToString
	head, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{"sub": "project_path:acme/config:ref_type:branch:ref:main",
		"aud": "https://vault.example.com", "iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix()})
	signing := enc(head) + "." + enc(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])

	t.Setenv("VAULT_ADDR", addr)
	t.Setenv("VAULT_TOKEN", "")
	t.Setenv("VAULT_ID_TOKEN", signing+"."+enc(sig))
	c, err := FromEnv(Config{Role: "file2consul", AuthPath: "f2c-gitlab"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Token == "" || c.Token == token {
		t.Fatal("no token from JWT login")
	}
	if got := c.Check(Ref{Secret, "f2c-jwt/app/db"}); got.Status != Exists {
		t.Fatalf("existing secret: %v %s", got.Status, got.Detail)
	}
	if got := c.Check(Ref{Secret, "f2c-jwt/app/nope"}); got.Status != Missing {
		t.Fatalf("missing secret: %v %s", got.Status, got.Detail)
	}
	// Without a role and without VAULT_TOKEN there is no way to log in.
	if _, err := FromEnv(Config{}); err == nil {
		t.Fatal("expected error without token and role")
	}
}
