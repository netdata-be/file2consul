package values

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func makeJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "k1"})
	c, _ := json.Marshal(claims)
	enc := base64.RawURLEncoding.EncodeToString
	return enc(h) + "." + enc(c) + ".c2lnbmF0dXJlLWJ5dGVz"
}

func TestDetectNewFormats(t *testing.T) {
	jwt := makeJWT(t, map[string]any{"sub": "svc"})
	cases := []struct {
		name, key, value, include string
		kind                      Kind
	}{
		{"toml file", "app/c", "x", "app.toml", TOML},
		{"toml content", "app/c", "[server]\nhost = \"a\"\nport = 8080\n[server.tls]\nenabled = true", "", TOML},
		{"toml quoted only", "app/c", "name = \"x\"\nretries = 3", "", TOML},
		{"properties", "app/c", "a=1\nb=2", "", Plain},
		{"ini", "app/c", "[db]\nuser = admin\nport = 5432", "", Plain},
		{"hcl file", "app/c", "x", "job.nomad", HCL},
		{"hcl content", "app/c", "job \"web\" {\n  datacenters = [\"dc1\"]\n  group \"g\" {\n    count = 2\n  }\n}", "", HCL},
		{"nginx", "app/c", "server {\n  listen 80;\n  server_name x;\n}", "", Plain},
		{"jwt", "app/token", jwt, "", JWT},
		{"jwt file", "app/token", "x", "svc.jwt", JWT},
		{"dotted words", "app/v", "abcd.efgh.ijkl", "", Plain},
		{"version", "app/v", "1.2.3", "", Plain},
	}
	for _, c := range cases {
		if k := Detect(c.key, c.value, c.include); k != c.kind {
			t.Errorf("%s: Detect = %q, want %q", c.name, k, c.kind)
		}
	}
}

func TestValidateNewFormats(t *testing.T) {
	now := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	check := func(name string, kind Kind, value string, wantErr, wantWarn bool) {
		t.Helper()
		var gotErr, gotWarn bool
		probs := Validate(kind, value, now)
		for _, p := range probs {
			gotErr = gotErr || p.Error
			gotWarn = gotWarn || !p.Error
		}
		if gotErr != wantErr || gotWarn != wantWarn {
			t.Errorf("%s: err=%v warn=%v, want err=%v warn=%v: %v", name, gotErr, gotWarn, wantErr, wantWarn, probs)
		}
	}
	check("toml ok", TOML, "[a]\nb = \"c\"\nd = [1, 2]\n", false, false)
	check("toml bad", TOML, "[a]\nb = c\n", true, false)
	check("toml dup", TOML, "a = 1\na = 2\n", true, false)
	check("hcl ok", HCL, "job \"web\" {\n  count = 2\n  meta = { a = \"b\" }\n}\n", false, false)
	check("hcl bad", HCL, "job \"web\" {\n  count = \n}\n", true, false)
	check("hcl unclosed", HCL, "job \"web\" {\n  count = 2\n", true, false)
	check("jwt ok", JWT, makeJWT(t, map[string]any{"exp": float64(now.Add(time.Hour).Unix())}), false, false)
	check("jwt expired", JWT, makeJWT(t, map[string]any{"exp": float64(now.Add(-time.Hour).Unix())}), false, true)
	check("jwt not yet valid", JWT, makeJWT(t, map[string]any{"nbf": float64(now.Add(time.Hour).Unix())}), false, true)
	check("jwt bad payload", JWT, "eyJhbGciOiJIUzI1NiJ9.bm90IGpzb24.sig", true, false)
}

func TestDescribeJWT(t *testing.T) {
	exp := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	jwt := makeJWT(t, map[string]any{"iss": "https://idp.example.com", "sub": "svc-api", "exp": float64(exp.Unix()), "scope": []string{"read", "write"}})
	text, label := Describe(jwt)
	for _, want := range []string{"header:    alg=RS256, kid=k1, typ=JWT", "iss:       https://idp.example.com",
		"sub:       svc-api", "exp:       2030-01-02T03:04:05Z", `scope:     ["read","write"]`, "signature: (hidden)"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if label != "JWT claims" || strings.Contains(text, "c2lnbmF0dXJl") {
		t.Fatalf("label=%q text=\n%s", label, text)
	}
}

func TestCheckByKeyName(t *testing.T) {
	cases := []struct {
		key, value string
		warn       bool
	}{
		{"app/db_url", "postgres://db.example.com:5432/app", false},
		{"app/db_url", "db.example.com:5432", false}, // host:port without scheme is accepted
		{"app/apiEndpoint", "https://api.example.com/v1", false},
		{"app/callback-uri", "https://x.example.com:99999/cb", true},
		{"app/jdbc_url", "jdbc:postgresql://db:5432/app", false},
		{"app/db_host", "db-1.example.com", false},
		{"app/db_host", "db_1.example.com:5432", false},
		{"app/db_host", "not a host", true},
		{"app/listen_addr", ":8080", false},
		{"app/listen_addr", "[::1]:8080", false},
		{"app/listenAddr", "0.0.0.0:99999", true},
		// Real-world values that must not warn.
		{"app/consul/address", "consul.service.uat.consul", false},
		{"app/vault/address", "active.vault.service.uat.consul", false},
		{"app/registry/address", "registry.example.com:5000/team-uat", false},
		{"app/nomad/address", "https://nomad.example.com:4646", false},
		{"app/ingress/trusted_ips", `["10.67.0.205", "10.67.0.206"]`, false},
		{"app/nomad/extra_url_endpoints", `["https://n1.example.com:4646", "https://n2.example.com:4646"]`, false},
		{"app/loki/alertmanager_url", `""`, false},
		{"app/alertmanager-url", `"http://am.service.consul:9093"`, false},
		// ... but still catch real mistakes in those forms.
		{"app/ingress/trusted_ips", `["10.67.0.205", "10.67.0.999"]`, true},
		{"app/alertmanager-url", `"am.service.consul:9093"`, false},
		{"app/registry/address", "registry.example.com:http/x", true},
		// Endpoint/URL forms seen in real configuration.
		{"app/s3/endpoint", "storage.example.com", false},
		{"app/service/otlp_endpoint", "localhost", false},
		{"app/service/otlp_endpoint", "localhost:4317", false},
		{"app/service/otlp_endpoint", "alloy-otel-http.service.consul:80/v1/traces", false},
		{"app/openid/authorization_endpoint", "/protocol/openid-connect/auth", false},
		{"app/openid/jwks_uri", "/protocol/openid-connect/certs", false},
		{"app/prometheus/remote_read_url", "adapter-uat.service.uat.consul", false},
		{"app/contact_uri", "mailto:ops@example.com", false},
		// ... still caught:
		{"app/service/otlp_endpoint", "localhost:99999", true},
		{"app/service/otlp_endpoint", "https://", true},
		{"app/service/otlp_endpoint", "https://host:http/x", true},
		{"app/s3/endpoint", "not a url", true},
		{"app/s3/endpoint", "bad_host!.example.com", true},
		// #directives for other tools are not checked.
		{"app/dams-storage/service/endpoints", "#includeConsulKey customers/acme/iot/config/uat foo", false},
		{"app/db_url", "#vaultSecret secrets/app/db", false},
		{"app/node_ips", "#includeConsulKey app/ips", false},
		{"app/ingress/trusted_ips", `["10.67.0.205", "10.67.0.206",]`, false}, // invalid JSON: reported by the JSON check only
		{"app/backend_ports", `[8080, 8443, 70000]`, true},
		{"app/http_port", "8080", false},
		{"app/http_port", "80800", true},
		{"app/port", "http", true},
		{"app/allowed_cidrs", "10.0.0.0/8, 192.168.1.0/24", false},
		{"app/allowed_cidrs", "10.0.0.0/8 10.1.2.3/16", true}, // host bits
		{"app/subnet", "10.0.0.0/33", true},
		{"app/node_ips", "10.0.0.1\n10.0.0.2", false},
		{"app/node_ip", "10.0.0.256", true},
		{"app/db_url", "{{ key \"x\" }}", false}, // template: not checked
		{"app/localhost", "whatever", false},     // "localhost" is not "host"
		{"app/report", "anything", false},        // "report" is not "port"
	}
	for _, c := range cases {
		got := CheckByKeyName(c.key, c.value)
		if (len(got) > 0) != c.warn {
			t.Errorf("CheckByKeyName(%q, %q) = %v, want warning=%v", c.key, c.value, got, c.warn)
		}
	}
}
