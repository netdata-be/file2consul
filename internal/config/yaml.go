package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// isYAMLFile reports whether an input file is YAML: a .yaml/.yml
// extension, or a first non-comment line "---". Other files are read as
// key=value lines, so existing property files are never misread.
func isYAMLFile(path string, data []byte) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml":
		return true
	}
	for _, line := range strings.Split(string(data), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		return t == "---" || strings.HasPrefix(t, "--- ")
	}
	return false
}

// loadYAML reads a YAML input file. Nested mappings become key paths
// ("folder: {key: value}" -> folder/key), scalars are taken exactly as
// written (1.10 stays "1.10", yes stays "yes"), null becomes "", and
// sequences become a JSON array. Keys and string values are interpolated
// after parsing, so a value or key starting with {placeholder} must be
// quoted. "@file" values are includes, as in property files. Documents
// separated by "---" are read in order.
func (l *Loader) loadYAML(path string, data []byte, dict map[string]string) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var errs []error
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			msg := fmt.Sprintf("%s: invalid YAML: %v", path, err)
			if strings.Contains(err.Error(), "cannot start any") || strings.Contains(string(data), ": {") {
				msg += ` (values or keys starting with @ or a {placeholder} must be quoted: key: "@file.json", host: "{env}.example.com")`
			}
			return errors.New(msg)
		}
		if len(doc.Content) == 0 {
			continue
		}
		root := doc.Content[0]
		switch {
		case root.Kind == yaml.MappingNode:
			errs = append(errs, l.yamlMapping(path, "", root, dict)...)
		case root.Tag == "!!null":
			// empty document
		default:
			errs = append(errs, fmt.Errorf("%s:%d: the top level of a YAML input file must be a mapping (key: value)", path, root.Line))
		}
	}
	return errors.Join(errs...)
}

func (l *Loader) yamlMapping(path, prefix string, m *yaml.Node, dict map[string]string) []error {
	var errs []error
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], resolveAlias(m.Content[i+1])
		if k.Value == "<<" {
			errs = append(errs, fmt.Errorf("%s:%d: YAML merge keys (<<) are not supported", path, k.Line))
			continue
		}
		raw := strings.TrimSpace(l.Vars.Interpolate(k.Value))
		origin := Origin{File: path, Line: k.Line}
		key := prefix + strings.Trim(raw, "/")
		if l.KeyPrefix != "" {
			switch {
			case prefix == "":
				// Top level: relative to -prefix, or absolute with a leading /.
				resolved, err := l.resolveKey(strings.TrimRight(raw, "/"), origin)
				if err != nil {
					errs = append(errs, err)
					continue
				}
				key = resolved
			case strings.HasPrefix(raw, "/"):
				errs = append(errs, fmt.Errorf("%s: key %s: an absolute key (leading /) is only allowed at the top level", origin, raw))
				continue
			}
		}
		switch {
		case v.Kind == yaml.MappingNode && v.Style&yaml.FlowStyle == 0:
			// Block mapping: a folder.
			if len(v.Content) == 0 {
				continue // empty folder: nothing to write
			}
			errs = append(errs, l.yamlMapping(path, key+"/", v, dict)...)
		case v.Kind == yaml.MappingNode || v.Kind == yaml.SequenceNode:
			// A list, or an inline {...} mapping: a JSON value.
			var b strings.Builder
			if err := l.writeJSON(&b, v); err != nil {
				errs = append(errs, fmt.Errorf("%s:%d: value of %s cannot be written as JSON: %v", path, v.Line, key, err))
				continue
			}
			l.set(dict, key, b.String(), origin)
		default: // scalar
			val := v.Value
			if v.Tag == "!!null" {
				val = ""
			}
			val, skip, err := l.include(key, l.Vars.Interpolate(val), &origin)
			if err != nil {
				errs = append(errs, err)
			}
			if !skip && err == nil {
				l.set(dict, key, val, origin)
			}
		}
	}
	return errs
}

func resolveAlias(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

// writeJSON writes a YAML node as JSON in the usual hand-written style
// (`["a", "b"]`, `{"k": 1}`), keeping the key order of the file. Strings
// are interpolated; numbers, booleans and null keep their YAML meaning.
func (l *Loader) writeJSON(b *strings.Builder, n *yaml.Node) error {
	n = resolveAlias(n)
	switch n.Kind {
	case yaml.SequenceNode:
		b.WriteString("[")
		for i, item := range n.Content {
			if i > 0 {
				b.WriteString(", ")
			}
			if err := l.writeJSON(b, item); err != nil {
				return err
			}
		}
		b.WriteString("]")
	case yaml.MappingNode:
		b.WriteString("{")
		for i := 0; i+1 < len(n.Content); i += 2 {
			if i > 0 {
				b.WriteString(", ")
			}
			k, _ := json.Marshal(l.Vars.Interpolate(n.Content[i].Value))
			b.Write(k)
			b.WriteString(": ")
			if err := l.writeJSON(b, n.Content[i+1]); err != nil {
				return err
			}
		}
		b.WriteString("}")
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!null":
			b.WriteString("null")
		case "!!bool", "!!int", "!!float":
			var v any
			if err := n.Decode(&v); err != nil {
				return err
			}
			data, err := json.Marshal(v)
			if err != nil {
				return err
			}
			b.Write(data)
		default:
			data, _ := json.Marshal(l.Vars.Interpolate(n.Value))
			b.Write(data)
		}
	default:
		return fmt.Errorf("unsupported YAML node")
	}
	return nil
}

// yamlInclude matches `key: "@file"` (quoted, as YAML requires) and list
// items `- "@file"`.
var yamlInclude = regexp.MustCompile(`(?m)(?::|^\s*-)\s*["']@([^"'\s]+)["']`)

// yamlIncludeTargets returns the @file names referenced in a YAML file.
func yamlIncludeTargets(data []byte) []string {
	var out []string
	for _, m := range yamlInclude.FindAllSubmatch(data, -1) {
		out = append(out, string(m[1]))
	}
	return out
}
