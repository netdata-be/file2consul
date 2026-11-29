package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/netdata-be/file2consul/internal/consul"
	"github.com/netdata-be/file2consul/internal/render"
	"github.com/netdata-be/file2consul/pkg/consulvalue"
)

// The impact of a run: how the document consul_to_json builds from the
// prefix changes. A change to a key that is included in many places (e.g.
// services/rabbitmq/hostname) shows up once per place it ends up in.

// stateStore serves a Consul state for render.Builder: keys in state are
// authoritative (the prefix and the keys outside it that this run writes);
// other keys are read from Consul, which this run does not change.
type stateStore struct {
	state  map[string]string
	prefix string // ends in "/"
	client *consul.Client
	cache  map[string]map[string]consul.Entry
}

func (s *stateStore) Get(path string) ([]render.KV, error) {
	path = render.NormalizePath(path)
	match := func(k string) bool { return path == "" || k == path || strings.HasPrefix(k, path+"/") }
	merged := map[string]string{}
	inside := s.prefix != "" && strings.HasPrefix(path+"/", s.prefix)
	if !inside && s.client != nil {
		tree, ok := s.cache[path]
		if !ok {
			var err error
			if tree, err = s.client.GetTree(path); err != nil {
				return nil, err
			}
			s.cache[path] = tree
		}
		for k, e := range tree {
			if !strings.HasPrefix(k, s.prefix) && match(k) {
				merged[k] = e.Value
			}
		}
	}
	for k, v := range s.state {
		if match(k) {
			merged[k] = v
		}
	}
	out := make([]render.KV, 0, len(merged))
	for _, k := range slices.Sorted(maps.Keys(merged)) {
		kv := render.KV{Key: k}
		if merged[k] != "" {
			kv.Value = []byte(merged[k])
		}
		out = append(out, kv)
	}
	return out, nil
}

// stubVault resolves Vault references without contacting Vault: the
// impact compares documents, the Vault check runs separately.
type stubVault struct{}

func (stubVault) Check(d consulvalue.Directive) (map[string]any, error) {
	return map[string]any{"path": d.Path}, nil
}

type quietLog struct{}

func (quietLog) Debugf(string, ...any) {}
func (quietLog) Infof(string, ...any)  {}
func (quietLog) Warnf(string, ...any)  {}
func (quietLog) Errorf(string, ...any) {}

// leaf is one value in a rendered document.
type leaf struct {
	value  string // JSON
	origin string // Consul key the value came from (from _consul_path)
}

func flatten(v any, prefix, origin string, out map[string]leaf) {
	m, ok := v.(map[string]any)
	if !ok {
		b, _ := json.Marshal(v)
		out[strings.TrimSuffix(prefix, "/")] = leaf{string(b), origin}
		return
	}
	meta, _ := m[render.ConsulPathKey].(map[string]any)
	for k, x := range m {
		if k == render.ConsulPathKey {
			continue
		}
		o := origin
		if s, ok := meta[k].(string); ok {
			o = s
		}
		flatten(x, prefix+k+"/", o, out)
	}
}

// impactChange is one output value that changes.
type impactChange struct {
	path          string
	before, after string // JSON, "" when absent
}

// impactGroup is the output values that change because of one key.
type impactGroup struct {
	cause   string // Consul key, or "" when unknown
	changes []impactChange
}

// computeImpact renders the prefix before and after the run and groups the
// differences by the changed key that causes them.
func computeImpact(desired map[string]string, current map[string]consul.Entry, plan []change, prefix string, client *consul.Client) ([]impactGroup, int, error) {
	before := map[string]string{}
	for k, e := range current {
		before[k] = e.Value
	}
	after := maps.Clone(before)
	changed := map[string]bool{}
	for _, c := range plan {
		switch c.kind {
		case kindDelete:
			delete(after, c.key)
			changed[c.key] = true
		case kindAdopt:
		default:
			after[c.key] = c.new
			changed[c.key] = true
		}
	}
	if len(changed) == 0 {
		return nil, 0, nil
	}
	root := strings.TrimSuffix(prefix, "/")
	cache := map[string]map[string]consul.Entry{}
	render1 := func(state map[string]string) (map[string]leaf, error) {
		b := &render.Builder{Store: &stateStore{state: state, prefix: prefix, client: client, cache: cache}, Vault: stubVault{}, Log: quietLog{}}
		v, found, err := b.Build(root)
		out := map[string]leaf{}
		if err != nil || !found {
			return out, err
		}
		flatten(v, "", "", out)
		return out, nil
	}
	old, err := render1(before)
	if err != nil {
		return nil, 0, fmt.Errorf("before this run: %w", err)
	}
	cur, err := render1(after)
	if err != nil {
		return nil, 0, fmt.Errorf("after this run: %w", err)
	}

	groups := map[string]*impactGroup{}
	total := 0
	for _, p := range slices.Sorted(maps.Keys(mergeKeys(old, cur))) {
		o, inOld := old[p]
		n, inNew := cur[p]
		if inOld && inNew && o.value == n.value {
			continue
		}
		origin := n.origin
		if !inNew {
			origin = o.origin
		}
		cause := findCause(origin, changed, after, before)
		g := groups[cause]
		if g == nil {
			g = &impactGroup{cause: cause}
			groups[cause] = g
		}
		ch := impactChange{path: p}
		if inOld {
			ch.before = o.value
		}
		if inNew {
			ch.after = n.value
		}
		g.changes = append(g.changes, ch)
		total++
	}
	out := make([]impactGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i].changes) != len(out[j].changes) {
			return len(out[i].changes) > len(out[j].changes)
		}
		return out[i].cause < out[j].cause
	})
	return out, total, nil
}

func mergeKeys(a, b map[string]leaf) map[string]bool {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	return keys
}

// findCause returns the changed key behind a value: the key itself, or the
// target of an include of a single key (followed up to a few levels).
func findCause(key string, changed map[string]bool, states ...map[string]string) string {
	for range 8 {
		if key == "" || changed[key] {
			return key
		}
		var value string
		for _, s := range states {
			if v, ok := s[key]; ok {
				value = v
				break
			}
		}
		d, err := consulvalue.Decode(value)
		dir, ok := d.(consulvalue.Directive)
		if err != nil || !ok || dir.Kind != consulvalue.IncludeConsulKey {
			return ""
		}
		key = dir.Path
	}
	return ""
}

const impactExamples = 5

// printImpact writes the impact as text; prefix is cut from keys and paths.
func printImpact(w io.Writer, groups []impactGroup, total int, prefix string) {
	root := strings.TrimSuffix(prefix, "/")
	if total == 0 {
		fmt.Fprintf(w, "consul_to_json output of %s: no values change\n", root)
		return
	}
	fmt.Fprintf(w, "consul_to_json output of %s: %d value(s) change\n", root, total)
	for _, g := range groups {
		cause := strings.TrimPrefix(g.cause, prefix)
		if g.cause == "" {
			cause = "(other)"
		}
		fmt.Fprintf(w, "  ~ %s  -> %d value(s)\n", cause, len(g.changes))
		for i, c := range g.changes {
			if i == impactExamples {
				fmt.Fprintf(w, "      ... %d more\n", len(g.changes)-impactExamples)
				break
			}
			fmt.Fprintf(w, "      %s: %s -> %s\n", c.path, shortJSON(c.before), shortJSON(c.after))
		}
	}
}

func shortJSON(s string) string {
	if s == "" {
		return "(absent)"
	}
	if len(s) > 80 {
		return s[:77] + "..."
	}
	return s
}

// impactMarkdown renders the impact for the merge-request summary.
func impactMarkdown(groups []impactGroup, total int, prefix string) string {
	root := strings.TrimSuffix(prefix, "/")
	var b strings.Builder
	fmt.Fprintf(&b, "**consul_to_json output of `%s`: %d value(s) change**\n\n", mdEscape(root), total)
	if total == 0 {
		return b.String()
	}
	b.WriteString("| Changed key | Values affected | Examples |\n|---|---|---|\n")
	for _, g := range groups {
		cause := "(other)"
		if g.cause != "" {
			cause = "`" + mdEscape(strings.TrimPrefix(g.cause, prefix)) + "`"
		}
		var ex []string
		for i, c := range g.changes {
			if i == 3 {
				ex = append(ex, "…")
				break
			}
			ex = append(ex, "`"+mdEscape(c.path)+"`")
		}
		fmt.Fprintf(&b, "| %s | %d | %s |\n", cause, len(g.changes), strings.Join(ex, "<br>"))
	}
	return b.String()
}
