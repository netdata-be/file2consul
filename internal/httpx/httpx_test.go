package httpx

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRetry(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path == "/flaky" && calls < 3 {
			w.WriteHeader(503)
			return
		}
		if r.URL.Path == "/missing" {
			w.WriteHeader(404)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	retries := 0
	c, err := NewClient(Options{Backoff: time.Millisecond, Warn: func(string, string, error, time.Duration, int, int) { retries++ }})
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path string, idempotent bool) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader("body"))
		if idempotent {
			req = Idempotent(req)
		}
		resp, err := c.Do(req)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b := make([]byte, 10)
		n, _ := resp.Body.Read(b)
		return resp.StatusCode, string(b[:n])
	}
	if status, body := do("GET", "/flaky", false); status != 200 || body != "ok" || calls != 3 || retries != 2 {
		t.Errorf("flaky GET: %d %q calls=%d retries=%d", status, body, calls, retries)
	}
	calls = 0
	if status, _ := do("GET", "/missing", false); status != 404 || calls != 1 {
		t.Errorf("404 must not be retried: status=%d calls=%d", status, calls)
	}
	calls = 0
	if status, _ := do("POST", "/flaky", false); status != 503 || calls != 1 {
		t.Errorf("POST must not be retried: status=%d calls=%d", status, calls)
	}
	calls = 0
	if status, body := do("PUT", "/flaky", true); status != 200 || body != "ok" || calls != 3 {
		t.Errorf("idempotent PUT (body resent): %d %q calls=%d", status, body, calls)
	}
}

func TestTLSVerification(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer srv.Close()
	get := func(ts TLS) error {
		c, err := NewClient(Options{TLS: ts, Attempts: 1})
		if err != nil {
			return err
		}
		resp, err := c.Get(srv.URL)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := get(TLS{}); err == nil {
		t.Error("self-signed cert must fail by default")
	}
	if err := get(TLS{SkipVerify: true}); err != nil {
		t.Errorf("SkipVerify: %v", err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600)
	if err := get(TLS{CAFile: ca}); err != nil {
		t.Errorf("CAFile: %v", err)
	}
}

func TestTLSFromEnv(t *testing.T) {
	t.Setenv("CONSUL_HTTP_SSL_VERIFY", "false")
	t.Setenv("VAULT_SKIP_VERIFY", "1")
	if !ConsulTLSFromEnv().SkipVerify || !VaultTLSFromEnv().SkipVerify {
		t.Error("env should disable verification")
	}
	t.Setenv("CONSUL_HTTP_SSL_VERIFY", "true")
	t.Setenv("VAULT_SKIP_VERIFY", "0")
	if ConsulTLSFromEnv().SkipVerify || VaultTLSFromEnv().SkipVerify {
		t.Error("env should enable verification")
	}
}
