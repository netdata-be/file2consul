package main

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/netdata-be/file2consul/internal/consul"
	"github.com/netdata-be/file2consul/internal/render"
)

// consulClient reads Consul with the shared file2consul client (keep-alive,
// retries, TLS from CONSUL_CACERT / CONSUL_HTTP_SSL_VERIFY, batched
// transactions).
type consulClient struct {
	c *consul.Client
	// fallbackToken is set when the token came from Vault: if that token is
	// denied (403), reads are retried once with the token we had before.
	fallbackToken *string
	log           *logger
}

func newConsulClient(url string, log *logger) *consulClient {
	return &consulClient{c: consul.NewClient(url, ""), log: log}
}

func (c *consulClient) read(what string, fn func() (map[string]consul.Entry, error)) ([]kvPair, error) {
	m, err := fn()
	var se *consul.StatusError
	if errors.As(err, &se) && se.Status == http.StatusForbidden && c.fallbackToken != nil {
		c.log.Warnf("Consul token from Vault is not allowed to read %s, falling back to the previous token", what)
		c.c.Token = *c.fallbackToken
		c.fallbackToken = nil
		m, err = fn()
	}
	if err != nil {
		return nil, err
	}
	out := make([]kvPair, 0, len(m))
	for k, e := range m {
		p := kvPair{Key: k}
		if e.Value != "" {
			p.Value = []byte(e.Value)
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// getTree does a single recursive read: GET /v1/kv/<prefix>?recurse
func (c *consulClient) getTree(prefix string) ([]kvPair, error) {
	return c.read(prefix, func() (map[string]consul.Entry, error) { return c.c.GetTree(prefix) })
}

// getTrees reads several prefixes in as few transactions as possible.
func (c *consulClient) getTrees(prefixes []string) ([]kvPair, error) {
	return c.read(strings.Join(prefixes, ", "), func() (map[string]consul.Entry, error) { return c.c.GetTrees(prefixes) })
}

// kvStore is an in-memory cache of everything read from Consul. Every
// recursive prefix read is remembered, so later lookups that fall under an
// already-read prefix never hit Consul again.
type kvStore struct {
	client  *consulClient
	log     *logger
	keys    map[string]kvPair
	fetched []string
	reads   int
}

func newKVStore(c *consulClient, log *logger) *kvStore {
	return &kvStore{client: c, log: log, keys: map[string]kvPair{}}
}

func normalizePath(p string) string {
	return strings.Trim(strings.TrimSpace(p), "/")
}

func (s *kvStore) covered(path string) bool {
	for _, f := range s.fetched {
		if strings.HasPrefix(path, f) {
			return true
		}
	}
	return false
}

func (s *kvStore) add(prefix string, pairs []kvPair) {
	s.fetched = append(s.fetched, prefix)
	s.addPairs(pairs)
}

func (s *kvStore) addPairs(pairs []kvPair) {
	for _, p := range pairs {
		s.keys[p.Key] = p
	}
}

// prefetch makes sure all given paths are in memory, using as few Consul
// round trips as possible.
func (s *kvStore) prefetch(paths []string) error {
	var todo []string
	seen := map[string]bool{}
	for _, p := range paths {
		p = normalizePath(p)
		if !seen[p] && !s.covered(p) {
			seen[p] = true
			todo = append(todo, p)
		}
	}
	// Drop paths covered by another path in the same batch.
	sort.Strings(todo)
	var minimal []string
	for _, p := range todo {
		if len(minimal) > 0 && strings.HasPrefix(p, minimal[len(minimal)-1]) {
			continue
		}
		minimal = append(minimal, p)
	}
	if len(minimal) == 0 {
		return nil
	}
	if len(minimal) == 1 {
		return s.fetch(minimal[0])
	}
	s.reads++
	pairs, err := s.client.getTrees(minimal)
	if err != nil {
		s.log.Debugf("Consul txn read failed (%v), falling back to separate reads", err)
		for _, p := range minimal {
			if err := s.fetch(p); err != nil {
				return err
			}
		}
		return nil
	}
	s.log.Debugf("Consul txn read of %d prefixes: %v", len(minimal), minimal)
	s.fetched = append(s.fetched, minimal...)
	s.addPairs(pairs)
	return nil
}

func (s *kvStore) fetch(path string) error {
	s.reads++
	s.log.Debugf("Consul read: %s (recursive)", path)
	pairs, err := s.client.getTree(path)
	if err != nil {
		return err
	}
	s.add(path, pairs)
	return nil
}

// get returns all keys that are `path` itself or live below `path/`,
// sorted by key (same order as Consul returns them).
// Get returns all keys that are path itself or live below path/ (render.Store).
func (s *kvStore) Get(path string) ([]kvPair, error) {
	path = normalizePath(path)
	if !s.covered(path) {
		if err := s.fetch(path); err != nil {
			return nil, err
		}
	}
	return s.cached(path), nil
}

func (s *kvStore) cached(path string) []kvPair {
	var out []kvPair
	for k, p := range s.keys {
		if path == "" || k == path || strings.HasPrefix(k, path+"/") {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// consulUILinks returns render.Builder.KeyURL for the Consul UI at ui, or,
// when ui is empty, at the URL derived from the Consul API URL api (see
// uiBaseURL). The datacenter is looked up once, the first time a link is
// needed; when that fails, error messages have no links.
func consulUILinks(cc *consulClient, ui, api string, log *logger) func(string, bool) string {
	var once sync.Once
	var dc, base string
	return func(key string, folder bool) string {
		once.Do(func() {
			var err error
			if dc, err = cc.c.Datacenter(); err != nil {
				log.Warnf("Could not find the Consul datacenter for links to the Consul UI: %v", err)
				return
			}
			base = cmp.Or(ui, uiBaseURL(api, dc))
		})
		if dc == "" {
			return ""
		}
		return render.ConsulUIURL(base, dc, key, folder)
	}
}

// uiBaseURL derives the Consul UI URL from the API URL: a Consul DNS name
// without a datacenter (<name>.service.consul) gets the datacenter, so
// https://consul.service.consul:8501 in dc1 becomes
// https://consul.service.dc1.consul:8501. Any other URL is used as is.
func uiBaseURL(api, dc string) string {
	u, err := url.Parse(api)
	if err != nil {
		return api
	}
	host := u.Hostname()
	name, ok := strings.CutSuffix(host, ".service.consul")
	if !ok || name == "" {
		return api
	}
	host = name + ".service." + dc + ".consul"
	if port := u.Port(); port != "" {
		host += ":" + port
	}
	u.Host = host
	return strings.TrimRight(u.String(), "/")
}
