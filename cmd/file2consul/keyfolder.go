package main

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/netdata-be/file2consul/internal/config"
	"github.com/netdata-be/file2consul/internal/consul"
	"github.com/netdata-be/file2consul/pkg/consulvalue"
)

// checkKeyFolder reports keys that are also a folder after this run and
// that readers which build a tree from the keys (consul_to_json) cannot
// handle.
//
// A key with keys below it is fine when its value becomes a map: a JSON or
// YAML mapping, or an #includeConsulKey of a folder. The keys below are
// then added to that map ("include and extend"):
//
//	app/svc/rabbitmq          = #includeConsulKey app/services/rabbitmq
//	app/svc/rabbitmq/exchange = events
//
// Any other value (text, a number, an include of a single key) cannot
// also be a folder. Like consul_to_json, keys with an empty value and
// folder markers (keys ending in "/") are ignored. A conflict involving a
// key from the configuration is an error; a conflict between two keys that
// are only in Consul (not written by this run) is a warning. An include
// target that cannot be read (ACL) is a warning, an error with -strict.
func checkKeyFolder(st *refState, origins map[string]config.Origin, strict bool, links func(string, bool) string, log *slog.Logger) bool {
	final := map[string]bool{} // key after this run -> comes from the configuration
	add := func(k, value string, fromConfig bool) {
		if value == "" || strings.HasSuffix(k, "/") {
			return
		}
		final[k] = final[k] || fromConfig
	}
	for k, v := range st.desired {
		add(k, v, true)
	}
	for k, e := range st.current {
		if _, wanted := st.desired[k]; !wanted && !st.deleted[k] {
			add(k, e.Value, false)
		}
	}

	keys := slices.Sorted(maps.Keys(final))
	ok := true
	for _, k := range keys {
		i := sort.SearchStrings(keys, k+"/")
		var children []string
		fromConfig := final[k]
		for ; i < len(keys) && strings.HasPrefix(keys[i], k+"/"); i++ {
			children = append(children, keys[i])
			fromConfig = fromConfig || final[keys[i]]
		}
		if len(children) == 0 {
			continue
		}
		value, _, _ := st.value(k)
		isMap, why, err := becomesMap(st, value, 0)
		args := []any{"key", k, "folder_keys", len(children), "example", children[0]}
		if at := cmpOrigin(origins, append([]string{k}, children...)); at != "" {
			args = append(args, "defined_at", at)
		}
		if links != nil {
			if u := links(k, false); u != "" {
				args = append(args, "consul_ui", u)
			}
		}
		switch {
		case err != nil:
			args = append(args, "error", err)
			if strict {
				log.Error("key is also a folder and its include target could not be read", args...)
				ok = false
			} else {
				log.Warn("key is also a folder and its include target could not be read", args...)
			}
		case isMap:
			log.Debug("key is also a folder: keys below are added to its map", args...)
		case fromConfig:
			args = append(args, "hint", "keep only one of the two in the configuration: the value or the keys below it (or make the value a JSON/YAML map); leftover keys in Consul are removed with -prune")
			log.Error("key is also a folder, but its value is "+why+": consul_to_json cannot turn this into JSON", args...)
			ok = false
		default:
			args = append(args, "hint", "remove one of the two in Consul: consul kv delete "+k+", or consul kv delete -recurse "+k+"/")
			log.Warn("key is also a folder in Consul (not written by this run), but its value is "+why+": consul_to_json cannot turn this into JSON", args...)
		}
	}
	return ok
}

// becomesMap reports whether consul_to_json turns value into a map. why
// describes the value when it does not.
func becomesMap(st *refState, value string, depth int) (isMap bool, why string, err error) {
	v, decErr := consulvalue.Decode(value)
	switch d := v.(type) {
	case map[string]any:
		return true, "", nil
	case consulvalue.Directive:
		if d.Kind != consulvalue.IncludeConsulKey {
			return false, "a Vault reference", nil
		}
		folder, err := st.folder(d.Path)
		if err != nil || folder {
			return folder, "", err
		}
		target, found, err := st.value(d.Path)
		if err != nil || !found {
			return false, "an include of a missing key", err
		}
		if depth >= 8 {
			return false, "an include loop", nil
		}
		isMap, why, err := becomesMap(st, target, depth+1)
		if !isMap && why != "" {
			why = fmt.Sprintf("an include of %s, which is %s", d.Path, why)
		}
		return isMap, why, err
	case []any:
		return false, "a list", nil
	}
	if decErr != nil {
		return false, "an invalid value", nil
	}
	return false, "text or a number", nil
}

// cmpOrigin returns the origin of the first key that comes from the
// configuration.
func cmpOrigin(origins map[string]config.Origin, keys []string) string {
	for _, k := range keys {
		if o, found := origins[k]; found {
			return o.String()
		}
	}
	return ""
}

// newRefState describes the state after this run.
func newRefState(desired map[string]string, current map[string]consul.Entry, kept map[string]bool, plan []change, prefix string, client *consul.Client) *refState {
	st := &refState{desired: desired, current: current, kept: kept, deleted: map[string]bool{}, prefix: prefix, client: client, outside: map[string][]string{}}
	for _, c := range plan {
		if c.kind == kindDelete {
			st.deleted[c.key] = true
		}
	}
	return st
}
