package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	f2cconfig "github.com/netdata-be/file2consul/internal/config"
	"github.com/netdata-be/file2consul/pkg/consulvalue"
	"go.yaml.in/yaml/v3"
)

// defaultYAMLFile returns the inspection YAML file next to output:
// consul.auto.tfvars.json -> consul.vars.yaml (Terraform does not load it).
func defaultYAMLFile(output string) string {
	dir, base := filepath.Split(output)
	for _, suffix := range []string{".auto.tfvars.json", ".tfvars.json", ".json", ".yaml", ".yml"} {
		if strings.HasSuffix(base, suffix) {
			base = strings.TrimSuffix(base, suffix)
			break
		}
	}
	return dir + base + ".vars.yaml"
}

// collectConsulPaths records the _consul_path metadata of v as a flat map:
// output path ("a/b/c") -> Consul key, without changing v.
func collectConsulPaths(v any, prefix string, out map[string]string) {
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	if meta, ok := m[consulPathKey].(map[string]any); ok {
		for k, key := range meta {
			if s, ok := key.(string); ok {
				out[prefix+k] = s
			}
		}
	}
	for k, x := range m {
		if k != consulPathKey {
			collectConsulPaths(x, prefix+k+"/", out)
		}
	}
}

// inspectYAML renders the document for people: keys sorted (values
// first, then objects), folders separated by empty lines, vault.token
// redacted, and instead of _consul_path a comment with the Consul key on
// values that come from somewhere else than their own path (includes).
//
// raw returns the Consul value of a key; it is used to follow an include of
// a single key (#includeConsulKey a/b), whose _consul_path is the key that
// includes. It may be nil.
func inspectYAML(final any, paths map[string]string, basepath string, raw func(string) (string, bool)) ([]byte, error) {
	if m, ok := final.(map[string]any); ok {
		final = redactToken(m)
	}
	base := strings.Trim(basepath, "/")
	origins := make(map[string]string, len(paths))
	for p, key := range paths {
		origins[p] = followIncludes(key, raw)
	}
	doc := inspectNode(final, "", "", origins, base)
	var b bytes.Buffer
	b.WriteString("---\n")
	b.WriteString("# consul_to_json output of " + base + ", for reading (vault.token redacted).\n")
	b.WriteString("# '# from <key>': the value comes from another Consul key (#includeConsulKey).\n")
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return f2cconfig.GroupBlocks(b.Bytes()), nil
}

// inspectNode renders v; parent is the Consul key the enclosing object
// comes from (its children from there need no comment of their own).
func inspectNode(v any, prefix, parent string, paths map[string]string, base string) *yaml.Node {
	switch t := v.(type) {
	case map[string]any:
		n := &yaml.Node{Kind: yaml.MappingNode}
		keys := make([]string, 0, len(t))
		for k := range t {
			if k != consulPathKey {
				keys = append(keys, k)
			}
		}
		isMap := func(k string) bool { _, ok := t[k].(map[string]any); return ok }
		slices.SortFunc(keys, func(a, b string) int {
			if ma, mb := isMap(a), isMap(b); ma != mb {
				if ma {
					return 1
				}
				return -1
			}
			return strings.Compare(a, b)
		})
		for _, k := range keys {
			key := &yaml.Node{Kind: yaml.ScalarNode, Value: k}
			natural := joinKey(base, prefix+k)
			if parent != "" {
				natural = parent + "/" + k
			}
			origin, ok := paths[prefix+k]
			if !ok {
				origin = natural
			}
			if origin != natural {
				key.LineComment = "# from " + relKey(origin, base)
			}
			n.Content = append(n.Content, key, inspectNode(t[k], prefix+k+"/", origin, paths, base))
		}
		if len(n.Content) == 0 {
			n.Style = yaml.FlowStyle
		}
		return n
	case []any:
		n := &yaml.Node{Kind: yaml.SequenceNode}
		for _, x := range t {
			n.Content = append(n.Content, inspectNode(x, "", "", nil, base))
		}
		if len(n.Content) == 0 {
			n.Style = yaml.FlowStyle
		}
		return n
	case nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Value: "null", Tag: "!!null"}
	case string:
		return &yaml.Node{Kind: yaml.ScalarNode, Value: t, Tag: "!!str"}
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Value: fmt.Sprint(t), Tag: "!!bool"}
	case json.Number:
		return &yaml.Node{Kind: yaml.ScalarNode, Value: t.String()}
	default:
		var n yaml.Node
		if err := n.Encode(t); err != nil {
			return &yaml.Node{Kind: yaml.ScalarNode, Value: fmt.Sprint(t), Tag: "!!str"}
		}
		return &n
	}
}

// followIncludes returns the key a value really comes from: key itself, or
// the target of #includeConsulKey in its value (followed a few levels).
func followIncludes(key string, raw func(string) (string, bool)) string {
	if raw == nil {
		return key
	}
	for range 8 {
		v, ok := raw(key)
		if !ok {
			return key
		}
		d, err := consulvalue.Decode(v)
		dir, isDir := d.(consulvalue.Directive)
		if err != nil || !isDir || dir.Kind != consulvalue.IncludeConsulKey {
			return key
		}
		key = strings.Trim(dir.Path, "/")
	}
	return key
}

func joinKey(base, path string) string {
	if base == "" {
		return path
	}
	return base + "/" + path
}

// relKey shortens a Consul key below base to its path relative to base.
func relKey(key, base string) string {
	if base != "" {
		if rest, ok := strings.CutPrefix(key, base+"/"); ok {
			return rest
		}
	}
	return key
}
