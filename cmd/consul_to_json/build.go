package main

import (
	"errors"
	"regexp"

	"github.com/netdata-be/file2consul/internal/render"
	"github.com/netdata-be/file2consul/pkg/consulvalue"
)

// Used only to discover include targets up front (prefetch). Over-matching
// is harmless; a miss just falls back to a lazy read.
var reIncludeScan = regexp.MustCompile(`#includeConsulKey\s+([^\s"',\]}]+)`)

const consulPathKey = render.ConsulPathKey

type (
	kvPair   = render.KV
	override = render.Override
	rawFloat = render.RawFloat
)

// builder is the render.Builder plus the Consul cache it reads from.
type builder struct {
	*render.Builder
	store *kvStore
	vault *vaultClient
	log   *logger
}

func newBuilder(store *kvStore, vault *vaultClient, log *logger, overrides map[string]*override) *builder {
	return &builder{
		Builder: &render.Builder{Store: store, Vault: vault, Log: log, Overrides: overrides},
		store:   store, vault: vault, log: log,
	}
}

// build is render.Builder.Build with its errors as fatal errors (exit 2).
func (b *builder) build(path string) (any, bool, error) {
	v, found, err := b.Build(path)
	var re *render.Error
	if errors.As(err, &re) {
		return nil, false, fatalf("%s", re.Msg)
	}
	return v, found, err
}

func typeName(v any) string {
	if _, ok := v.(pyFloat); ok {
		return "float"
	}
	return render.TypeName(v)
}

// prefetchVault checks every Vault reference in the Consul entries loaded
// so far in one concurrent round, instead of one by one during the build.
// Run it after prefetchIncludes; references in entries read lazily later
// are still checked when the build needs them.
func (b *builder) prefetchVault() {
	if b.vault == nil {
		return
	}
	var dirs []consulvalue.Directive
	for _, kv := range b.store.keys {
		ds, _ := consulvalue.Directives(string(kv.Value)) // invalid values are reported by the build
		for _, d := range ds {
			if d.Kind == consulvalue.VaultPath || d.Kind == consulvalue.VaultSecret {
				dirs = append(dirs, d)
			}
		}
	}
	b.vault.prefetch(dirs)
}

// prefetchIncludes walks the include graph starting at base and loads every
// referenced prefix in as few Consul round trips as possible (one txn per
// level of nesting). Afterwards build() normally runs fully from memory.
func (b *builder) prefetchIncludes(base string) error {
	if err := b.store.prefetch([]string{base}); err != nil {
		return err
	}
	seen := map[string]bool{normalizePath(base): true}
	frontier := []string{normalizePath(base)}
	for len(frontier) > 0 {
		var next []string
		for _, p := range frontier {
			for _, kv := range b.store.cached(p) {
				for _, m := range reIncludeScan.FindAllSubmatch(kv.Value, -1) {
					t := normalizePath(string(m[1]))
					if !seen[t] {
						seen[t] = true
						next = append(next, t)
					}
				}
			}
		}
		if err := b.store.prefetch(next); err != nil {
			return err
		}
		frontier = next
	}
	return nil
}
