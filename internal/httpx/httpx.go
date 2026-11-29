// Package httpx holds the HTTP plumbing shared by the Consul and Vault
// clients: TLS settings from the usual environment variables, keep-alive
// transports and retries of transient failures.
package httpx

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"
)

// TLS describes how to verify a server certificate.
type TLS struct {
	SkipVerify bool
	CAFile     string
}

// ConsulTLSFromEnv reads CONSUL_HTTP_SSL_VERIFY ("false" disables
// verification) and CONSUL_CACERT, like the consul CLI.
func ConsulTLSFromEnv() TLS {
	t := TLS{CAFile: os.Getenv("CONSUL_CACERT")}
	if v, ok := os.LookupEnv("CONSUL_HTTP_SSL_VERIFY"); ok {
		if b, err := strconv.ParseBool(v); err == nil {
			t.SkipVerify = !b
		}
	}
	return t
}

// VaultTLSFromEnv reads VAULT_SKIP_VERIFY and VAULT_CACERT, like the vault
// CLI and the Terraform provider.
func VaultTLSFromEnv() TLS {
	t := TLS{CAFile: os.Getenv("VAULT_CACERT")}
	if b, err := strconv.ParseBool(os.Getenv("VAULT_SKIP_VERIFY")); err == nil {
		t.SkipVerify = b
	}
	return t
}

// Config returns the tls.Config for t.
func (t TLS) Config() (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if t.SkipVerify {
		cfg.InsecureSkipVerify = true //nolint:gosec // explicitly requested via env
		return cfg, nil
	}
	if t.CAFile != "" {
		pem, err := os.ReadFile(t.CAFile)
		if err != nil {
			return nil, fmt.Errorf("reading CA file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificates found in %s", t.CAFile)
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

// Options configure NewClient.
type Options struct {
	TLS      TLS
	Timeout  time.Duration // per attempt; 0 = 60s
	Attempts int           // 0 = 3; 1 disables retries
	Backoff  time.Duration // first wait between attempts; 0 = 500ms, doubled each time
	// Warn, if set, is called before every retry.
	Warn func(method, url string, err error, wait time.Duration, attempt, attempts int)
}

// NewClient returns a keep-alive HTTP client (HTTP/2 when offered) that
// retries network errors, 429 and 5xx for idempotent requests: GET, HEAD,
// LIST and requests marked with Idempotent. Other requests (writes,
// logins) are never resent.
func NewClient(o Options) (*http.Client, error) {
	tlsCfg, err := o.TLS.Config()
	if err != nil {
		return nil, err
	}
	if o.Timeout == 0 {
		o.Timeout = 60 * time.Second
	}
	if o.Attempts == 0 {
		o.Attempts = 3
	}
	if o.Backoff == 0 {
		o.Backoff = 500 * time.Millisecond
	}
	base := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     tlsCfg,
		ForceAttemptHTTP2:   true,
	}
	return &http.Client{Transport: &retryTransport{base: base, o: o}}, nil
}

type idempotentKey struct{}

// Idempotent marks a request as safe to resend (e.g. a read-only Consul
// transaction sent as PUT).
func Idempotent(req *http.Request) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), idempotentKey{}, true))
}

type retryTransport struct {
	base http.RoundTripper
	o    Options
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	retry := req.Method == http.MethodGet || req.Method == http.MethodHead || req.Method == "LIST" ||
		req.Context().Value(idempotentKey{}) != nil
	attempts := t.o.Attempts
	if !retry {
		attempts = 1
	}
	var body []byte
	if req.Body != nil && attempts > 1 {
		b, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
		body = b
	}
	wait := t.o.Backoff
	for attempt := 1; ; attempt++ {
		r := req
		ctx, cancel := context.WithTimeout(req.Context(), t.o.Timeout)
		r = req.WithContext(ctx)
		if body != nil {
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
		}
		resp, err := t.base.RoundTrip(r)
		transient := err != nil || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		if !transient || attempt >= attempts {
			if err != nil {
				cancel()
				return nil, err
			}
			// Read the body before the per-attempt timeout is cancelled.
			data, rerr := io.ReadAll(resp.Body)
			resp.Body.Close()
			cancel()
			if rerr != nil {
				return nil, rerr
			}
			resp.Body = io.NopCloser(bytes.NewReader(data))
			return resp, nil
		}
		if err == nil {
			data, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			err = fmt.Errorf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(data))
		}
		cancel()
		if t.o.Warn != nil {
			t.o.Warn(req.Method, req.URL.String(), err, wait, attempt+1, attempts)
		}
		select {
		case <-time.After(wait):
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
		wait *= 2
	}
}
