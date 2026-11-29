// Package vault checks that Vault paths referenced from Consul values
// exist, without reading any secret data.
//
// Values reference Vault with lines such as
//
//	#vaultSecret secrets/bootstrap/keycloak/service_account
//	#vaultPath   secrets/namespaces/example-infra/jobs/runner/register
//
// #vaultSecret must be an existing secret; #vaultPath may be a secret or a
// folder that contains secrets. Only KV secrets engines (v1 and v2) are
// checked: v2 via the metadata endpoint, v1 via a LIST of the parent, so
// secret values never leave Vault.
package vault

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/netdata-be/file2consul/internal/httpx"
	"github.com/netdata-be/file2consul/pkg/consulvalue"
)

// RefKind is the directive used in a value.
type RefKind string

const (
	Secret = RefKind(consulvalue.VaultSecret)
	Path   = RefKind(consulvalue.VaultPath)
)

// Ref is one Vault reference found in a value.
type Ref struct {
	Kind RefKind
	Path string
}

// Refs returns the Vault references in a value, following the directive
// rules of package consulvalue (also inside JSON/YAML values and #base64
// payloads). Problems with the value itself are reported by
// consulvalue.Decode, not here.
func Refs(value string) []Ref {
	var refs []Ref
	dirs, _ := consulvalue.Directives(value)
	for _, d := range dirs {
		r := Ref{RefKind(d.Kind), d.Path}
		if (r.Kind == Secret || r.Kind == Path) && !slices.Contains(refs, r) {
			refs = append(refs, r)
		}
	}
	return refs
}

// Status is the outcome of a check.
type Status int

const (
	Exists  Status = iota
	Missing        // does not exist: an error
	Unknown        // could not be checked (permission, not KV, Vault error)
)

// Result is the outcome of checking one reference.
type Result struct {
	Status Status
	Detail string
	// Mount is the secrets engine path without trailing "/" (e.g.
	// "kv/team") and Secret the path below it; both are set once the
	// mount is known.
	Mount  string
	Secret string
}

// Doer sends HTTP requests; *http.Client implements it. Callers can
// provide their own, e.g. with retries.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Client is a minimal Vault HTTP client.
type Client struct {
	Addr      string
	Token     string
	Namespace string
	HTTP      Doer
}

// Config selects how to log in when VAULT_TOKEN is not set.
type Config struct {
	Role       string // JWT auth role; empty = no JWT login
	AuthPath   string // JWT auth mount, default "jwt"
	IDTokenEnv string // env var with the GitLab ID token, default VAULT_ID_TOKEN
}

// NewClient returns a client for addr with TLS settings from VAULT_CACERT
// and VAULT_SKIP_VERIFY and retries of transient failures (never for
// logins). warn, if not nil, is called before a retry.
func NewClient(addr, token string, warn func(method, url string, err error, wait time.Duration, attempt, attempts int)) (*Client, error) {
	h, err := httpx.NewClient(httpx.Options{TLS: httpx.VaultTLSFromEnv(), Timeout: 30 * time.Second, Warn: warn})
	if err != nil {
		return nil, fmt.Errorf("Vault TLS settings: %w", err)
	}
	return &Client{
		Addr:      strings.TrimRight(addr, "/"),
		Token:     token,
		Namespace: os.Getenv("VAULT_NAMESPACE"),
		HTTP:      h,
	}, nil
}

// FromEnv builds a client from VAULT_ADDR, VAULT_TOKEN, VAULT_NAMESPACE,
// VAULT_CACERT and VAULT_SKIP_VERIFY. Without VAULT_TOKEN it logs in with
// the JWT auth method (GitLab id_tokens) when cfg.Role is set. It returns
// nil, nil when VAULT_ADDR is not set.
func FromEnv(cfg Config) (*Client, error) {
	addr := os.Getenv("VAULT_ADDR")
	if addr == "" {
		return nil, nil
	}
	c, err := NewClient(addr, os.Getenv("VAULT_TOKEN"), nil)
	if err != nil {
		return nil, err
	}
	if c.Token == "" {
		if cfg.Role == "" {
			return nil, fmt.Errorf("VAULT_TOKEN is not set and no JWT role (-vault-role) is given")
		}
		env := cmp.Or(cfg.IDTokenEnv, "VAULT_ID_TOKEN")
		jwt := os.Getenv(env)
		if jwt == "" {
			return nil, fmt.Errorf("VAULT_TOKEN is not set and %s is empty (add id_tokens to the GitLab job)", env)
		}
		if c.Token, err = c.LoginJWT(cfg.AuthPath, cfg.Role, jwt); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// LoginJWT exchanges a JWT (e.g. a GitLab id_token) for a Vault token with
// the JWT auth method mounted at mount (default "jwt").
func (c *Client) LoginJWT(mount, role, jwt string) (string, error) {
	mount = cmp.Or(strings.Trim(mount, "/"), "jwt")
	body, _ := json.Marshal(map[string]string{"role": role, "jwt": jwt})
	status, resp, err := c.request(http.MethodPost, "/v1/auth/"+mount+"/login", nil, body)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("Vault JWT login (auth/%s, role %s): status %d: %s", mount, role, status, vaultErrors(resp))
	}
	var out struct {
		Auth struct {
			ClientToken string `json:"client_token"`
		} `json:"auth"`
	}
	if err := json.Unmarshal(resp, &out); err != nil || out.Auth.ClientToken == "" {
		return "", fmt.Errorf("Vault JWT login: no token in response")
	}
	return out.Auth.ClientToken, nil
}

// ConsulCreds reads a dynamic Consul token from the Consul secrets engine,
// e.g. path "consul/creds/tfstates".
func (c *Client) ConsulCreds(p string) (string, error) {
	p = strings.Trim(p, "/")
	status, body, err := c.request(http.MethodGet, "/v1/"+escapePath(p), nil, nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("Vault GET %s: status %d: %s", p, status, vaultErrors(body))
	}
	var out struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("Vault GET %s: decoding response: %w", p, err)
	}
	if out.Data.Token == "" {
		return "", fmt.Errorf("Vault GET %s: no data.token in response", p)
	}
	return out.Data.Token, nil
}

func (c *Client) request(method, p string, q url.Values, body []byte) (int, []byte, error) {
	u := c.Addr + p
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		return 0, nil, err
	}
	if c.Token != "" {
		req.Header.Set("X-Vault-Token", c.Token)
	}
	if c.Namespace != "" {
		req.Header.Set("X-Vault-Namespace", c.Namespace)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

func vaultErrors(body []byte) string {
	var e struct{ Errors []string }
	if json.Unmarshal(body, &e) == nil && len(e.Errors) > 0 {
		return strings.Join(e.Errors, "; ")
	}
	return strings.TrimSpace(string(body))
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

type mountInfo struct {
	path    string // e.g. "secrets/"
	kind    string // e.g. "kv"
	version string // "1" or "2"
}

// mount finds the secrets engine serving p.
func (c *Client) mount(p string) (*mountInfo, *Result) {
	status, body, err := c.request(http.MethodGet, "/v1/sys/internal/ui/mounts/"+escapePath(p), nil, nil)
	switch {
	case err != nil:
		return nil, &Result{Status: Unknown, Detail: "Vault not reachable: " + err.Error()}
	case status == http.StatusForbidden:
		// Vault answers 403 both for paths the token may not access and
		// for paths without a mount. If the token does have capabilities
		// on the path, there is no mount.
		if caps := c.capabilities(p); len(caps) > 0 && !slices.Contains(caps, "deny") {
			return nil, &Result{Status: Missing, Detail: "no secrets engine is mounted at this path"}
		}
		return nil, &Result{Status: Unknown, Detail: "permission denied (token has no access to this path)"}
	case status == http.StatusBadRequest || status == http.StatusNotFound:
		return nil, &Result{Status: Missing, Detail: "no secrets engine is mounted at this path"}
	case status != http.StatusOK:
		return nil, &Result{Status: Unknown, Detail: fmt.Sprintf("Vault status %d: %s", status, vaultErrors(body))}
	}
	var out struct {
		Data struct {
			Path    string            `json:"path"`
			Type    string            `json:"type"`
			Options map[string]string `json:"options"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Data.Path == "" {
		return nil, &Result{Status: Unknown, Detail: "unexpected response from sys/internal/ui/mounts"}
	}
	version := out.Data.Options["version"]
	if version == "" {
		version = "1"
	}
	return &mountInfo{path: out.Data.Path, kind: out.Data.Type, version: version}, nil
}

// capabilities returns the token's capabilities on p, or nil.
func (c *Client) capabilities(p string) []string {
	body, _ := json.Marshal(map[string][]string{"paths": {p}})
	status, resp, err := c.request(http.MethodPost, "/v1/sys/capabilities-self", nil, body)
	if err != nil || status != http.StatusOK {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(resp, &out) != nil {
		return nil
	}
	var caps []string
	if list, ok := out[p].([]any); ok {
		for _, c := range list {
			if s, ok := c.(string); ok {
				caps = append(caps, s)
			}
		}
	}
	return caps
}

// list returns the entries of a folder; ok is false when it does not exist.
func (c *Client) list(p string) ([]string, bool, *Result) {
	status, body, err := c.request(http.MethodGet, "/v1/"+escapePath(strings.TrimSuffix(p, "/"))+"/", url.Values{"list": {"true"}}, nil)
	switch {
	case err != nil:
		return nil, false, &Result{Status: Unknown, Detail: "Vault not reachable: " + err.Error()}
	case status == http.StatusNotFound:
		return nil, false, nil
	case status == http.StatusForbidden:
		return nil, false, &Result{Status: Unknown, Detail: "permission denied (token cannot list " + p + ")"}
	case status != http.StatusOK:
		return nil, false, &Result{Status: Unknown, Detail: fmt.Sprintf("Vault status %d: %s", status, vaultErrors(body))}
	}
	var out struct {
		Data struct {
			Keys []string `json:"keys"`
		} `json:"data"`
	}
	json.Unmarshal(body, &out)
	return out.Data.Keys, len(out.Data.Keys) > 0, nil
}

// Check verifies one reference. #vaultSecret must be a secret, #vaultPath
// a secret or a non-empty folder.
func (c *Client) Check(ref Ref) Result {
	m, res := c.mount(ref.Path)
	if res != nil {
		return *res
	}
	r := c.check(ref, m)
	r.Mount = strings.TrimSuffix(m.path, "/")
	r.Secret = strings.Trim(strings.TrimPrefix(ref.Path+"/", m.path), "/")
	return r
}

// DefaultWorkers is the number of references CheckAll checks at once.
const DefaultWorkers = 8

// CheckAll checks refs with up to workers concurrent checks (<= 0:
// DefaultWorkers) and returns the results in the order of refs. Each
// check takes a few round trips, so on a remote Vault this is what makes
// checking many references fast.
func (c *Client) CheckAll(refs []Ref, workers int) []Result {
	if workers <= 0 {
		workers = DefaultWorkers
	}
	workers = min(workers, len(refs))
	out := make([]Result, len(refs))
	next := make(chan int)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for i := range next {
				out[i] = c.Check(refs[i])
			}
		})
	}
	for i := range refs {
		next <- i
	}
	close(next)
	wg.Wait()
	return out
}

func (c *Client) check(ref Ref, m *mountInfo) Result {
	if m.kind != "kv" && m.kind != "generic" {
		return Result{Status: Unknown, Detail: fmt.Sprintf("%s is a %q secrets engine; only KV paths are checked", m.path, m.kind)}
	}
	rel := strings.Trim(strings.TrimPrefix(ref.Path+"/", m.path), "/")
	base := strings.TrimSuffix(m.path, "/")
	if m.version == "2" {
		base += "/metadata"
	}
	isSecret, res := c.secretExists(m, base, rel)
	if res != nil {
		return *res
	}
	if isSecret.Status == Exists || ref.Kind == Secret {
		return isSecret
	}
	// #vaultPath: also accept a folder with secrets below it.
	if rel == "" {
		return Result{Status: Exists, Detail: "mount " + m.path}
	}
	_, folder, res := c.list(base + "/" + rel)
	if res != nil {
		return *res
	}
	if folder {
		return Result{Status: Exists, Detail: "folder"}
	}
	return Result{Status: Missing, Detail: "no secret or folder at this path"}
}

func (c *Client) secretExists(m *mountInfo, base, rel string) (Result, *Result) {
	if rel == "" {
		return Result{Status: Missing, Detail: "path is the mount itself, not a secret"}, nil
	}
	if m.version == "2" {
		status, body, err := c.request(http.MethodGet, "/v1/"+escapePath(base+"/"+rel), nil, nil)
		switch {
		case err != nil:
			return Result{}, &Result{Status: Unknown, Detail: "Vault not reachable: " + err.Error()}
		case status == http.StatusOK:
			return deletedState(body), nil
		case status == http.StatusNotFound:
			return Result{Status: Missing, Detail: "secret does not exist"}, nil
		case status != http.StatusForbidden:
			return Result{}, &Result{Status: Unknown, Detail: fmt.Sprintf("Vault status %d: %s", status, vaultErrors(body))}
		}
		// No metadata read permission: fall back to listing the parent.
	}
	parent, name := path.Split(rel)
	keys, _, res := c.list(base + "/" + strings.TrimSuffix(parent, "/"))
	if res != nil {
		return Result{}, res
	}
	if slices.Contains(keys, name) {
		return Result{Status: Exists, Detail: "secret"}, nil
	}
	return Result{Status: Missing, Detail: "secret does not exist"}, nil
}

// deletedState reports a KV v2 secret whose current version is deleted
// or destroyed as missing.
func deletedState(body []byte) Result {
	var out struct {
		Data struct {
			CurrentVersion int `json:"current_version"`
			Versions       map[string]struct {
				DeletionTime string `json:"deletion_time"`
				Destroyed    bool   `json:"destroyed"`
			} `json:"versions"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &out) != nil {
		return Result{Status: Exists, Detail: "secret"}
	}
	v, ok := out.Data.Versions[fmt.Sprint(out.Data.CurrentVersion)]
	switch {
	case ok && v.Destroyed:
		return Result{Status: Missing, Detail: fmt.Sprintf("current version %d of the secret is destroyed", out.Data.CurrentVersion)}
	case ok && v.DeletionTime != "":
		// A deletion time in the future (delete_version_after) means the
		// secret still exists.
		if t, err := time.Parse(time.RFC3339Nano, v.DeletionTime); err != nil || !t.After(time.Now()) {
			return Result{Status: Missing, Detail: fmt.Sprintf("current version %d of the secret is deleted", out.Data.CurrentVersion)}
		}
	}
	return Result{Status: Exists, Detail: "secret"}
}
