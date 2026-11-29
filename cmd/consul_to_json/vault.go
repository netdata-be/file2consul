package main

import (
	"fmt"
	"time"

	"github.com/netdata-be/file2consul/pkg/consulvalue"
	"github.com/netdata-be/file2consul/pkg/vault"
)

// vaultClient is the file2consul Vault client plus a cache of checked
// references.
type vaultClient struct {
	api   *vault.Client
	cache map[string]vault.Result // Directive.String() -> result
	log   *logger
}

func newVaultClient(e endpoint, token string, log *logger) (*vaultClient, error) {
	api, err := vault.NewClient(e.url(), token, func(method, url string, err error, wait time.Duration, attempt, attempts int) {
		log.Warnf("%s %s failed (%v), retrying in %s (attempt %d/%d)", method, url, err, wait, attempt, attempts)
	})
	if err != nil {
		return nil, fatalf("%v", err)
	}
	return &vaultClient{api: api, cache: map[string]vault.Result{}, log: log}, nil
}

func (v *vaultClient) consulCreds(path string) (string, error) { return v.api.ConsulCreds(path) }

func (v *vaultClient) jwtLogin(mount, role, jwt string) (string, error) {
	return v.api.LoginJWT(mount, role, jwt)
}

// prefetch checks the references that are not cached yet concurrently
// (vault.Client.CheckAll) and caches the results, so that Check, called
// one by one while the document is built, no longer waits for Vault.
// Results are only reported when Check asks for them: a reference in a
// value that the build does not use is checked but never reported.
func (v *vaultClient) prefetch(dirs []consulvalue.Directive) {
	var refs []vault.Ref
	var keys []string
	seen := map[string]bool{}
	for _, d := range dirs {
		key := d.String()
		if _, cached := v.cache[key]; cached || seen[key] {
			continue
		}
		seen[key] = true
		refs = append(refs, vault.Ref{Kind: vault.RefKind(d.Kind), Path: d.Path})
		keys = append(keys, key)
	}
	if len(refs) == 0 {
		return
	}
	start := time.Now()
	for i, r := range v.api.CheckAll(refs, 0) {
		v.cache[keys[i]] = r
	}
	v.log.Debugf("Checked %d Vault reference(s) in %s", len(refs), time.Since(start).Round(time.Millisecond))
}

// Check verifies a #vaultPath / #vaultSecret reference with the same
// check file2consul runs before writing (package vault of file2consul):
// the mount is looked up (KV v1 and v2, mounts with several segments),
// KV v2 secrets are checked via metadata, so secret values are never read.
// #vaultSecret must be a secret, #vaultPath a secret or a folder. A
// reference that cannot be checked (permission, not KV) is an error too.
func (v *vaultClient) Check(d consulvalue.Directive) (map[string]any, error) {
	key := d.String()
	r, ok := v.cache[key]
	if !ok {
		r = v.api.Check(vault.Ref{Kind: vault.RefKind(d.Kind), Path: d.Path})
		v.cache[key] = r
	}
	switch r.Status {
	case vault.Exists:
		v.log.Debugf("Vault reference exists: %s (%s)", key, r.Detail)
	case vault.Missing:
		return nil, fmt.Errorf("Vault reference does not exist: %s (%s)", key, r.Detail)
	default:
		return nil, fmt.Errorf("Vault reference could not be checked: %s (%s)", key, r.Detail)
	}
	return map[string]any{"mount_point": r.Mount, "secret": r.Secret, "path": d.Path}, nil
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
