// Package render turns a Consul KV tree into a nested document the way
// consul_to_json does: folders become objects, values are typed and their
// directives resolved with the rules of package consulvalue, and every level
// gets a _consul_path map. file2consul uses it to show how a change affects
// that document.
package render

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/netdata-be/file2consul/pkg/consulvalue"
	"go.yaml.in/yaml/v3"
)

// ConsulPathKey is the metadata map on every object level.
const ConsulPathKey = "_consul_path"

// KV is one Consul entry. Value is nil for an empty value or folder marker.
type KV struct {
	Key   string
	Value []byte
}

// Store returns the entries that are path itself or live below path/,
// sorted by key.
type Store interface {
	Get(path string) ([]KV, error)
}

// Vault resolves #vaultPath / #vaultSecret.
type Vault interface {
	Check(consulvalue.Directive) (map[string]any, error)
}

// Logger receives the messages of a build.
type Logger interface {
	Debugf(format string, args ...any)
	Infof(format string, args ...any)
	Warnf(format string, args ...any)
	Errorf(format string, args ...any)
}

// Override replaces the value of one Consul key with a literal string,
// wherever that key ends up in the output (also via #includeConsulKey).
type Override struct {
	Value    string
	Required bool // --set (true) vs --set-if-present (false)
	Used     int
}

// Error is a problem that makes the whole document unusable (key that is
// also a folder, include loop).
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func errorf(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// Builder builds documents. Warnings is set when a value could not be used
// (missing include target, invalid value, Vault reference); the value then
// becomes an "[Err. ...]" string.
type Builder struct {
	Store     Store
	Vault     Vault
	Log       Logger
	Overrides map[string]*Override // consul key -> literal value
	Warnings  bool

	stack []string // include chain, for cycle detection
}

// NormalizePath trims white space and slashes.
func NormalizePath(p string) string {
	return strings.Trim(strings.TrimSpace(p), "/")
}

// valueFor returns the parsed value of a key, honouring overrides.
func (b *Builder) valueFor(kv KV) (any, error) {
	if ov, ok := b.Overrides[kv.Key]; ok {
		ov.Used++
		b.Log.Infof("%s - overridden with %q", kv.Key, ov.Value)
		return ov.Value, nil
	}
	return b.parseValue(string(kv.Value), kv.Key)
}

// Build turns everything under path into a nested structure. found is
// false when the store has nothing at that path.
func (b *Builder) Build(path string) (value any, found bool, err error) {
	path = NormalizePath(path)
	pairs, err := b.Store.Get(path)
	if err != nil {
		return nil, false, err
	}
	if len(pairs) == 0 {
		return nil, false, nil
	}

	// Leaf: the path itself is a key and nothing lives below it.
	if len(pairs) == 1 && pairs[0].Key == path {
		v, err := b.valueFor(pairs[0])
		return v, true, err
	}

	result := map[string]any{}
	for _, kv := range pairs {
		rel := kv.Key
		if path != "" {
			rel = strings.TrimPrefix(kv.Key, path)
			rel = strings.TrimPrefix(rel, "/")
		}
		if rel == "" || strings.HasSuffix(rel, "/") {
			// Folder marker (e.g. created via the Consul UI) or the base key itself.
			if kv.Value != nil && rel == "" {
				return nil, false, errorf("Consul key %q is both a key and a directory", kv.Key)
			}
			continue
		}
		parts := strings.Split(rel, "/")
		if _, overridden := b.Overrides[kv.Key]; kv.Value == nil && !overridden {
			b.Log.Warnf("The value of the key %s is empty, skipping this key...", rel)
			continue
		}

		work := result
		for _, part := range parts[:len(parts)-1] {
			switch existing := work[part].(type) {
			case nil:
				m := map[string]any{}
				work[part] = m
				work = m
			case map[string]any:
				work = existing
			default:
				return nil, false, conflictError(path, parts)
			}
		}
		last := parts[len(parts)-1]

		v, err := b.valueFor(kv)
		if err != nil {
			return nil, false, err
		}
		if _, isMap := work[last].(map[string]any); isMap {
			return nil, false, conflictError(path, parts)
		}
		b.Log.Debugf("%s - Parsed as: %s", rel, TypeName(v))
		work[last] = v

		// Metadata: original Consul key per value, usable as base path elsewhere.
		meta, ok := work[ConsulPathKey].(map[string]any)
		if !ok {
			meta = map[string]any{}
			work[ConsulPathKey] = meta
		}
		meta[last] = kv.Key
	}
	return result, true, nil
}

func conflictError(path string, parts []string) error {
	return errorf(`There is something wrong with this consul key
          It looks like there is duplicate key / directory entry.

          Consul allows this:
            key1/key2        = "foo"
            key1/key2/config = "bar"

          So here key2 is 2 times "defined" one time as a key and the other as a directory

          Since we parse consul to json it's not allowed to have a key which is both a string and a dict

          Check the following key: %s/%s`, path, strings.Join(parts, "/"))
}

// parseValue interprets a raw Consul value with the rules file2consul
// checks against (package consulvalue): types only when the text does not
// change, maps and lists from JSON/YAML, and directives. An invalid value
// is logged and ends up as an [Err. ...] string; the run then exits 1.
func (b *Builder) parseValue(raw, ctx string) (any, error) {
	v, err := consulvalue.Decode(raw)
	if err != nil {
		for _, line := range strings.Split(err.Error(), "\n") {
			b.Log.Errorf("%s - invalid value: %s", ctx, line)
		}
		b.Warnings = true
		return "[Err. INVALID VALUE, SEE LOG: " + strings.ReplaceAll(err.Error(), "\n", "; ") + "]", nil
	}
	return b.resolve(v, ctx)
}

// resolve replaces directives in a decoded value and converts numbers.
func (b *Builder) resolve(v any, ctx string) (any, error) {
	switch t := v.(type) {
	case consulvalue.Directive:
		return b.directive(t, ctx)
	case map[string]any:
		for k, x := range t {
			r, err := b.resolve(x, ctx)
			if err != nil {
				return nil, err
			}
			t[k] = r
		}
		return t, nil
	case []any:
		for i, x := range t {
			r, err := b.resolve(x, ctx)
			if err != nil {
				return nil, err
			}
			t[i] = r
		}
		return t, nil
	case json.Number:
		if !strings.Contains(string(t), ".") {
			if n, err := t.Int64(); err == nil {
				return n, nil
			}
		}
		return RawFloat(t), nil
	}
	return v, nil
}

// directive resolves #includeConsulKey, #vaultPath and #vaultSecret
// (#base64 is already decoded by consulvalue).
func (b *Builder) directive(d consulvalue.Directive, ctx string) (any, error) {
	switch d.Kind {
	case consulvalue.IncludeConsulKey:
		target := NormalizePath(d.Path)
		for _, s := range b.stack {
			if s == target {
				return nil, errorf("%s - #includeConsulKey loop detected: %s -> %s", ctx, strings.Join(b.stack, " -> "), target)
			}
		}
		b.Log.Debugf("%s - #includeConsulKey found recursively including: %s", ctx, target)
		b.stack = append(b.stack, target)
		v, found, err := b.Build(target)
		b.stack = b.stack[:len(b.stack)-1]
		if err != nil {
			return nil, err
		}
		if !found {
			b.Log.Warnf("Cant find the requested path: %s in consul, configured at path: %s", target, ctx)
			b.Warnings = true
			return "[Err. KEY REFERENCE NOT FOUND IN CONSUL: " + target + "]", nil
		}
		return v, nil
	case consulvalue.VaultPath, consulvalue.VaultSecret:
		b.Log.Debugf("%s - %s found checking if it exists", ctx, d)
		res, err := b.Vault.Check(d)
		if err != nil {
			b.Log.Errorf("%s - %v", ctx, err)
			b.Warnings = true
			return "[Err. " + err.Error() + "]", nil
		}
		return res, nil
	}
	return d.String(), nil
}

// RawFloat is a number from Consul, rendered exactly as written (1.5).
type RawFloat string

func (f RawFloat) MarshalJSON() ([]byte, error) { return []byte(f), nil }

func (f RawFloat) MarshalYAML() (any, error) {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: string(f)}, nil
}

func TypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case string:
		return "str"
	case bool:
		return "bool"
	case int64:
		return "int"
	case RawFloat:
		return "float"
	case map[string]any:
		return "dict"
	case []any:
		return "list"
	}
	return "unknown"
}
