// Package render turns a Consul KV tree into a nested document the way
// consul_to_json does: folders become objects, values are typed and their
// directives resolved with the rules of package consulvalue, and every level
// gets a _consul_path map. file2consul uses it to show how a change affects
// that document.
package render

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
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

// VaultError is returned by Vault.Check for a reference that does not
// exist (Missing) or could not be checked.
type VaultError struct {
	Missing bool
	Detail  string
}

func (e *VaultError) Error() string {
	if e.Missing {
		return "Vault reference does not exist: " + e.Detail
	}
	return "Vault reference could not be checked: " + e.Detail
}

// Builder builds documents. Warnings is set when a value could not be used
// (missing include target, invalid value, Vault reference); the value then
// becomes an "[Err. ...]" string and Problems gets a one-line summary.
type Builder struct {
	Store     Store
	Vault     Vault
	Log       Logger
	Overrides map[string]*Override // consul key -> literal value
	Warnings  bool
	Problems  []string
	// KeyURL returns a link to a key (folder false) or to the folder
	// below a key (folder true) in the Consul UI, used in error messages.
	// Nil or an empty result means no links.
	KeyURL func(key string, folder bool) string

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
				return nil, false, b.conflictError(pairs, kv.Key)
			}
			continue
		}
		parts := strings.Split(rel, "/")
		if _, overridden := b.Overrides[kv.Key]; kv.Value == nil && !overridden {
			b.Log.Warnf("Consul key %s is empty and is left out of the output", kv.Key)
			continue
		}

		work := result
		for i, part := range parts[:len(parts)-1] {
			switch existing := work[part].(type) {
			case nil:
				m := map[string]any{}
				work[part] = m
				work = m
			case map[string]any:
				work = existing
			default:
				return nil, false, b.conflictError(pairs, joinKey(path, parts[:i+1]))
			}
		}
		last := parts[len(parts)-1]

		v, err := b.valueFor(kv)
		if err != nil {
			return nil, false, err
		}
		// work[last] can already be set (even to a map) only by an
		// #includeConsulKey above this key: keys are sorted, so a key comes
		// before the keys below it. A key below an include overrides the
		// value from the include, as in the Python version.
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

func joinKey(path string, parts []string) string {
	if path == "" {
		return strings.Join(parts, "/")
	}
	return path + "/" + strings.Join(parts, "/")
}

// conflictError explains a key that has a value and also keys below it.
// pairs are the entries the build read; they hold the key and its
// children. Only directives are shown literally: other values may be
// confidential and are described by their type.
func (b *Builder) conflictError(pairs []KV, key string) error {
	var value []byte
	var below []string
	for _, kv := range pairs {
		switch {
		case kv.Key == key:
			value = kv.Value
		case strings.HasPrefix(kv.Key, key+"/") && kv.Value != nil && !strings.HasSuffix(kv.Key, "/"):
			below = append(below, kv.Key)
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Consul key %s has a value and also keys below it:\n", key)
	width := len(key)
	for _, k := range below[:min(len(below), 3)] {
		width = max(width, len(k))
	}
	fmt.Fprintf(&sb, "  %-*s = %s\n", width, key, describeValue(value))
	for _, k := range below[:min(len(below), 3)] {
		fmt.Fprintf(&sb, "  %-*s = ...\n", width, k)
	}
	if n := len(below) - 3; n > 0 {
		fmt.Fprintf(&sb, "  (and %d more key(s) below it)\n", n)
	}
	if b.KeyURL != nil {
		if keyURL, folderURL := b.KeyURL(key, false), b.KeyURL(key, true); keyURL != "" && folderURL != "" {
			fmt.Fprintf(&sb, "In the Consul UI:\n  the value:          %s\n  the keys below it:  %s\n", keyURL, folderURL)
		}
	}
	fmt.Fprintf(&sb, `consul_to_json turns the keys below it into a JSON object, so the key cannot also hold this value.
A key may only have keys below it when its value is a JSON/YAML map or an #includeConsulKey of a folder.
Fix: keep only one of the two, both in Consul and in the configuration that file2consul writes:
  - remove the value:          consul kv delete %s
  - or remove the keys below:  consul kv delete -recurse %s/
If the configuration no longer has one of them, run file2consul with -prune to remove the leftover keys.`, key, key)
	return errorf("%s", sb.String())
}

// ConsulUIURL returns the link to key in the Consul UI at base (e.g.
// https://consul.example.com:8501) for datacenter dc: the edit page of the
// key, or with folder the folder below it.
func ConsulUIURL(base, dc, key string, folder bool) string {
	segs := strings.Split(NormalizePath(key), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	u := strings.TrimRight(base, "/") + "/ui/" + url.PathEscape(dc) + "/kv/" + strings.Join(segs, "/") + "/"
	if !folder {
		u += "edit"
	}
	return u
}

// describeValue shows a directive as is and any other value as its type.
func describeValue(raw []byte) string {
	v, err := consulvalue.Decode(string(raw))
	if err != nil {
		return "(an invalid value)"
	}
	switch d := v.(type) {
	case consulvalue.Directive:
		return string(d.Kind) + " " + d.Path
	case []any:
		return "(a list)"
	case map[string]any:
		return "(a map)"
	case string:
		return "(text)"
	case bool:
		return "(a boolean)"
	case nil:
		return "(null)"
	}
	return "(a number)"
}

// parseValue interprets a raw Consul value with the rules file2consul
// checks against (package consulvalue): types only when the text does not
// change, maps and lists from JSON/YAML, and directives. An invalid value
// is logged and ends up as an [Err. ...] string; the run then exits 1.
func (b *Builder) parseValue(raw, ctx string) (any, error) {
	v, err := consulvalue.Decode(raw)
	if err != nil {
		var sb strings.Builder
		fmt.Fprintf(&sb, "Consul key %s has an invalid value:\n", ctx)
		for _, line := range strings.Split(err.Error(), "\n") {
			fmt.Fprintf(&sb, "  %s\n", line)
		}
		b.uiLinks(&sb, ctx)
		sb.WriteString("The value becomes \"[Err. INVALID VALUE ...]\" in the output and consul_to_json exits with 1.\n" +
			"Fix: correct the value in the configuration that file2consul writes (or in Consul).")
		b.problem(sb.String(), ctx+": invalid value")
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
				return nil, errorf(`#includeConsulKey loop: following the includes leads back to a key that is already being included.
  found at key:  %s
  include chain: %s -> %s
Fix: change one of these includes so the chain does not point back.`, ctx, strings.Join(b.stack, " -> "), target)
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
			b.missingInclude(ctx, target)
			return "[Err. KEY REFERENCE NOT FOUND IN CONSUL: " + target + "]", nil
		}
		return v, nil
	case consulvalue.VaultPath, consulvalue.VaultSecret:
		b.Log.Debugf("%s - %s found checking if it exists", ctx, d)
		res, err := b.Vault.Check(d)
		if err != nil {
			b.vaultProblem(ctx, d, err)
			return "[Err. " + err.Error() + "]", nil
		}
		return res, nil
	}
	return d.String(), nil
}

// problem logs a problem that makes the run fail (exit 1) and remembers
// its summary for the end of the run.
func (b *Builder) problem(msg, summary string) {
	b.Log.Errorf("%s", msg)
	b.Warnings = true
	b.Problems = append(b.Problems, summary)
}

// uiLinks adds the Consul UI link of key, when links are available.
func (b *Builder) uiLinks(sb *strings.Builder, key string) {
	if b.KeyURL == nil {
		return
	}
	if u := b.KeyURL(key, false); u != "" {
		fmt.Fprintf(sb, "  Consul UI: %s\n", u)
	}
}

// missingInclude reports an #includeConsulKey whose target does not exist,
// with the nearest folder above the target that does exist.
func (b *Builder) missingInclude(key, target string) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Consul key %s includes a key that does not exist in Consul:\n", key)
	fmt.Fprintf(&sb, "  %s = #includeConsulKey %s\n", key, target)
	folder, names := b.nearestFolder(target)
	if folder != "" {
		missing, _, _ := strings.Cut(strings.TrimPrefix(target, folder+"/"), "/")
		fmt.Fprintf(&sb, "  %s/ exists, but has no %s; it has:\n", folder, missing)
		for _, n := range names[:min(len(names), 15)] {
			fmt.Fprintf(&sb, "    %s\n", n)
		}
		if len(names) > 15 {
			fmt.Fprintf(&sb, "    (and %d more)\n", len(names)-15)
		}
	}
	if b.KeyURL != nil {
		if u := b.KeyURL(key, false); u != "" {
			fmt.Fprintf(&sb, "  Consul UI, the key with the include:  %s\n", u)
			if folder != "" {
				fmt.Fprintf(&sb, "  Consul UI, the folder that exists:    %s\n", b.KeyURL(folder, true))
			}
		}
	}
	fmt.Fprintf(&sb, `The value becomes "[Err. KEY REFERENCE NOT FOUND IN CONSUL: ...]" in the output and consul_to_json exits with 1.
Fix: create %s, or let the include point to a key that exists.
If it does exist, the Consul token is probably not allowed to read it.`, target)
	b.problem(sb.String(), key+": includes missing key "+target)
}

// nearestFolder walks up from target to the first folder that exists (at
// most four levels) and returns it with the names directly below it.
func (b *Builder) nearestFolder(target string) (string, []string) {
	parts := strings.Split(target, "/")
	for n := len(parts) - 1; n >= max(1, len(parts)-4); n-- {
		folder := strings.Join(parts[:n], "/")
		pairs, err := b.Store.Get(folder)
		if err != nil || len(pairs) == 0 {
			continue
		}
		seen := map[string]bool{}
		var names []string
		for _, kv := range pairs {
			rel, ok := strings.CutPrefix(kv.Key, folder+"/")
			if !ok || rel == "" {
				continue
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
		return folder, names
	}
	return "", nil
}

// vaultProblem reports a Vault reference that does not exist or could not
// be checked.
func (b *Builder) vaultProblem(key string, d consulvalue.Directive, err error) {
	what := "a Vault path that could not be checked"
	fix := "check that Vault is reachable and that the Vault token may list the mounts (sys/internal/ui/mounts) and read the metadata of this path."
	detail := err.Error()
	var ve *VaultError
	if errors.As(err, &ve) {
		detail = ve.Detail
		if ve.Missing {
			what, fix = "a Vault path that does not exist", "create the secret in Vault, or correct the path in the key."
		}
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Consul key %s refers to %s:\n", key, what)
	fmt.Fprintf(&sb, "  %s = %s\n", key, d)
	fmt.Fprintf(&sb, "  Vault: %s\n", detail)
	b.uiLinks(&sb, key)
	fmt.Fprintf(&sb, "The value becomes \"[Err. ...]\" in the output and consul_to_json exits with 1.\nFix: %s", fix)
	b.problem(sb.String(), fmt.Sprintf("%s: %s (%s)", key, d, detail))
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
