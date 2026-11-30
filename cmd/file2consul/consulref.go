package main

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/netdata-be/file2consul/internal/config"
	"github.com/netdata-be/file2consul/internal/consul"
	"github.com/netdata-be/file2consul/pkg/consulvalue"
)

// includeDirective is the directive whose target must exist in Consul.
const includeDirective = string(consulvalue.IncludeConsulKey)

// consulRef is one "#includeConsulKey <path>" line in the value of key.
type consulRef struct {
	key  string // key whose value contains the reference
	path string // referenced key or folder
}

// consulRefs returns the #includeConsulKey references in a value, with
// the directive rules of package consulvalue: the first word after the
// keyword is the path, also inside JSON/YAML values and #base64 payloads.
// An invalid value yields no references; checkInput reports it.
func consulRefs(key, value string) []consulRef {
	var refs []consulRef
	dirs, _ := consulvalue.Directives(value)
	for _, d := range dirs {
		if d.Kind == consulvalue.IncludeConsulKey {
			refs = append(refs, consulRef{key: key, path: d.Path})
		}
	}
	return refs
}

// refState answers whether a path exists after this run: it is written
// by this run, or it is in Consul and not deleted by it.
type refState struct {
	desired map[string]string
	current map[string]consul.Entry // everything read under prefix (+ outside keys)
	kept    map[string]bool         // in Consul, not compared (skipped @include), stays
	deleted map[string]bool         // pruned by this run
	prefix  string
	client  *consul.Client
	outside map[string][]string // listed keys for paths outside prefix (cache)

	fetched       []string                // outside prefixes read by prefetch
	outsideValues map[string]consul.Entry // entries below fetched
}

// prefetch reads the given paths outside -prefix in a few read-only
// transactions instead of one request per path. It is only an
// optimisation: when the transaction fails (e.g. an ACL denies one path)
// the paths are looked up one by one, which reports each failure.
func (s *refState) prefetch(paths []string) {
	var todo []string
	seen := map[string]bool{}
	for _, p := range paths {
		if strings.HasPrefix(p+"/", s.prefix) || seen[p] || s.covered(p) {
			continue
		}
		if _, cached := s.outside[p]; cached {
			continue
		}
		seen[p] = true
		todo = append(todo, p)
	}
	if len(todo) < 2 || s.client == nil {
		return
	}
	tree, err := s.client.GetTrees(todo)
	if err != nil {
		return
	}
	if s.outsideValues == nil {
		s.outsideValues = map[string]consul.Entry{}
	}
	maps.Copy(s.outsideValues, tree)
	s.fetched = append(s.fetched, todo...)
	for _, p := range todo {
		keys := []string{} // non-nil: cached, also when nothing is there
		for k := range tree {
			if strings.HasPrefix(k, p) { // a plain string prefix, like ListKeys
				keys = append(keys, k)
			}
		}
		s.outside[p] = keys
	}
}

// covered reports whether every key starting with p was read by prefetch.
func (s *refState) covered(p string) bool {
	for _, f := range s.fetched {
		if strings.HasPrefix(p, f) {
			return true
		}
	}
	return false
}

// lookup returns whether path exists as a key or folder after the run,
// and whether it only exists now because of keys this run deletes.
func (s *refState) lookup(path string) (exists, onlyPruned bool, err error) {
	return s.find(path, func(k string) bool { return k == path || strings.HasPrefix(k, path+"/") })
}

// folder returns whether path is a folder (has keys below it) after the run.
func (s *refState) folder(path string) (bool, error) {
	exists, _, err := s.find(path, func(k string) bool { return strings.HasPrefix(k, path+"/") })
	return exists, err
}

// value returns the value of a single key after the run.
func (s *refState) value(key string) (string, bool, error) {
	if v, ok := s.desired[key]; ok {
		return v, true, nil
	}
	if s.kept[key] || s.deleted[key] {
		return "", false, nil
	}
	if e, ok := s.current[key]; ok {
		return e.Value, true, nil
	}
	if strings.HasPrefix(key+"/", s.prefix) {
		return "", false, nil
	}
	if s.covered(key) {
		e, ok := s.outsideValues[key]
		return e.Value, ok, nil
	}
	entries, err := s.client.GetKeys([]string{key})
	if err != nil {
		return "", false, err
	}
	e, ok := entries[key]
	return e.Value, ok, nil
}

func (s *refState) find(path string, matches func(string) bool) (exists, onlyPruned bool, err error) {
	for k := range s.desired {
		if matches(k) {
			return true, false, nil
		}
	}
	var keys []string
	for k := range s.kept {
		if matches(k) {
			return true, false, nil
		}
	}
	if strings.HasPrefix(path+"/", s.prefix) {
		for k := range s.current {
			keys = append(keys, k)
		}
	} else {
		// Outside -prefix: not read yet. Keys there are never pruned.
		cached, ok := s.outside[path]
		if !ok && s.covered(path) {
			for k := range s.outsideValues {
				if strings.HasPrefix(k, path) {
					cached = append(cached, k)
				}
			}
			ok = true
			s.outside[path] = cached
		}
		if !ok {
			if cached, err = s.client.ListKeys(path); err != nil {
				return false, false, err
			}
			s.outside[path] = cached
		}
		keys = cached
	}
	sawPruned := false
	for _, k := range keys {
		if !matches(k) {
			continue
		}
		if !s.deleted[k] {
			return true, false, nil
		}
		sawPruned = true
	}
	return false, sawPruned, nil
}

// checkConsulRefs verifies every #includeConsulKey reference against the
// state after this run. A missing target is an error; a target that only
// exists in Consul but is deleted by -prune is an error (a warning with
// -prune-dry-run, where nothing is deleted); a target that cannot be read
// (ACL) is a warning (error with -strict). Reference loops between keys
// are warnings. It returns false on errors.
func checkConsulRefs(desired map[string]string, current map[string]consul.Entry, kept map[string]bool, plan []change, prefix string,
	client *consul.Client, origins map[string]config.Origin, o *options, log *slog.Logger) bool {
	var refs []consulRef
	for _, k := range slices.Sorted(maps.Keys(desired)) {
		refs = append(refs, consulRefs(k, desired[k])...)
	}
	if len(refs) == 0 {
		return true
	}
	st := newRefState(desired, current, kept, plan, prefix, client)
	paths := make([]string, len(refs))
	for i, r := range refs {
		paths[i] = r.path
	}
	st.prefetch(paths)
	ok := true
	checked := 0
	for _, r := range refs {
		args := []any{"key", r.key, "ref", includeDirective + " " + r.path, "defined_at", origins[r.key].String()}
		exists, onlyPruned, err := st.lookup(r.path)
		switch {
		case err != nil && strings.Contains(err.Error(), "status=403"):
			args = append(args, "hint", "the Consul token may not read this path; give it read access to it (key_prefix), or check the reference by hand")
			if o.strict {
				log.Error("Consul reference could not be checked (permission denied)", args...)
				ok = false
			} else {
				log.Warn("Consul reference could not be checked (permission denied)", args...)
			}
		case err != nil:
			log.Error("checking Consul reference failed", append(args, "error", err, "hint", "check that Consul is reachable")...)
			ok = false
		case exists:
			checked++
		case onlyPruned:
			args = append(args, "hint", "the target is in Consul but no longer in the configuration, so -prune deletes it: add it back to the configuration, or change the reference")
			if o.pruneDryRun {
				log.Warn("Consul reference points to a key that -prune would delete", args...)
			} else {
				log.Error("Consul reference points to a key that -prune deletes", args...)
				ok = false
			}
		default:
			if folder, names := st.nearest(r.path); folder != "" {
				args = append(args, "nearest_folder", folder+"/", "folder_has", summarizeNames(names, 15))
				if o.links != nil {
					if u := o.links(folder, true); u != "" {
						args = append(args, "consul_ui", u)
					}
				}
			}
			args = append(args, "hint", "create the target key, or fix the path of the reference at defined_at")
			log.Error("Consul reference does not exist", args...)
			ok = false
		}
	}
	for _, loop := range refLoops(refs, desired) {
		log.Warn("Consul reference loop", "keys", strings.Join(loop, " -> "),
			"hint", "consul_to_json stops on this loop: change one of these references so the chain does not point back")
	}
	log.Info("Consul references checked", "references", len(refs), "exist", checked)
	return ok
}

// refLoops finds loops of references between keys of this configuration
// (a -> b -> a), each reported once.
func refLoops(refs []consulRef, desired map[string]string) [][]string {
	edges := map[string][]string{}
	for _, r := range refs {
		if _, isKey := desired[r.path]; isKey {
			edges[r.key] = append(edges[r.key], r.path)
		}
	}
	var loops [][]string
	seen := map[string]bool{}
	state := map[string]int{} // 0 new, 1 on stack, 2 done
	var stack []string
	var visit func(k string)
	visit = func(k string) {
		state[k] = 1
		stack = append(stack, k)
		for _, next := range edges[k] {
			switch state[next] {
			case 0:
				visit(next)
			case 1:
				i := slices.Index(stack, next)
				loop := append(slices.Clone(stack[i:]), next)
				id := strings.Join(slices.Sorted(slices.Values(loop[:len(loop)-1])), "|")
				if !seen[id] {
					seen[id] = true
					loops = append(loops, loop)
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[k] = 2
	}
	for _, k := range slices.Sorted(maps.Keys(edges)) {
		if state[k] == 0 {
			visit(k)
		}
	}
	return loops
}

// nearest walks up from path to the first folder that exists after this
// run (at most four levels) and returns it with the names directly below
// it ("name" for a key, "name/" for a folder).
func (s *refState) nearest(path string) (string, []string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for n := len(parts) - 1; n >= max(1, len(parts)-4); n-- {
		folder := strings.Join(parts[:n], "/")
		if exists, err := s.folder(folder); err != nil || !exists {
			continue
		}
		seen := map[string]bool{}
		var names []string
		add := func(k string) {
			rel, ok := strings.CutPrefix(k, folder+"/")
			if !ok || rel == "" {
				return
			}
			name, _, sub := strings.Cut(rel, "/")
			if sub {
				name += "/"
			}
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
		for k := range s.desired {
			add(k)
		}
		for k := range s.kept {
			add(k)
		}
		for k := range s.current {
			if !s.deleted[k] {
				add(k)
			}
		}
		for _, k := range s.outside[folder] {
			add(k)
		}
		for k := range s.outsideValues {
			add(k)
		}
		slices.Sort(names)
		return folder, names
	}
	return "", nil
}

// summarizeNames joins at most limit names, noting how many are left out.
func summarizeNames(names []string, limit int) string {
	if len(names) <= limit {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:limit], ", ") + fmt.Sprintf(", ... (%d more)", len(names)-limit)
}
