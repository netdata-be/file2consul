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
	cache map[string]map[string]any
	log   *logger
}

func newVaultClient(e endpoint, token string, log *logger) (*vaultClient, error) {
	api, err := vault.NewClient(e.url(), token, func(method, url string, err error, wait time.Duration, attempt, attempts int) {
		log.Warnf("%s %s failed (%v), retrying in %s (attempt %d/%d)", method, url, err, wait, attempt, attempts)
	})
	if err != nil {
		return nil, fatalf("%v", err)
	}
	return &vaultClient{api: api, cache: map[string]map[string]any{}, log: log}, nil
}

func (v *vaultClient) consulCreds(path string) (string, error) { return v.api.ConsulCreds(path) }

func (v *vaultClient) jwtLogin(mount, role, jwt string) (string, error) {
	return v.api.LoginJWT(mount, role, jwt)
}

// check verifies a #vaultPath / #vaultSecret reference with the same
// check file2consul runs before writing (package vault of file2consul):
// the mount is looked up (KV v1 and v2, mounts with several segments),
// KV v2 secrets are checked via metadata, so secret values are never read.
// #vaultSecret must be a secret, #vaultPath a secret or a folder. A
// reference that cannot be checked (permission, not KV) is an error too.
func (v *vaultClient) Check(d consulvalue.Directive) (map[string]any, error) {
	key := d.String()
	if res, ok := v.cache[key]; ok {
		return copyMap(res), nil
	}
	r := v.api.Check(vault.Ref{Kind: vault.RefKind(d.Kind), Path: d.Path})
	switch r.Status {
	case vault.Exists:
		v.log.Debugf("Vault reference exists: %s (%s)", key, r.Detail)
	case vault.Missing:
		return nil, fmt.Errorf("Vault reference does not exist: %s (%s)", key, r.Detail)
	default:
		return nil, fmt.Errorf("Vault reference could not be checked: %s (%s)", key, r.Detail)
	}
	res := map[string]any{"mount_point": r.Mount, "secret": r.Secret, "path": d.Path}
	v.cache[key] = res
	return copyMap(res), nil
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
