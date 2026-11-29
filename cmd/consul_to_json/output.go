package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"unicode/utf16"

	"go.yaml.in/yaml/v3"
)

// deepMerge mirrors deepmerge.always_merger.merge(base, next):
// dicts are merged recursively, lists are appended (base first), anything
// else is overridden by next.
func deepMerge(base, next any) any {
	switch n := next.(type) {
	case map[string]any:
		b, ok := base.(map[string]any)
		if !ok {
			return n
		}
		for k, v := range n {
			if bv, exists := b[k]; exists {
				b[k] = deepMerge(bv, v)
			} else {
				b[k] = v
			}
		}
		return b
	case []any:
		if b, ok := base.([]any); ok {
			return append(append([]any{}, b...), n...)
		}
		return n
	}
	return next
}

// renderJSON produces the same text as Python's
// json.dumps(obj, indent=4, sort_keys=True) (ensure_ascii included).
func renderJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "    ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	out := bytes.TrimRight(buf.Bytes(), "\n")
	return asciiEscape(out), nil
}

func asciiEscape(b []byte) []byte {
	var out bytes.Buffer
	for _, r := range string(b) {
		switch {
		case r < 0x80:
			out.WriteRune(r)
		case r > 0xFFFF:
			r1, r2 := utf16.EncodeRune(r)
			fmt.Fprintf(&out, `\u%04x\u%04x`, r1, r2)
		default:
			fmt.Fprintf(&out, `\u%04x`, r)
		}
	}
	return out.Bytes()
}

func renderYAML(v any) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("---\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	_ = enc.Close()
	return buf.Bytes(), nil
}

// redactToken returns a copy of output with vault.token masked, for debug
// printing to the job log.
func redactToken(output map[string]any) map[string]any {
	cp := copyMap(output)
	if v, ok := cp["vault"].(map[string]any); ok {
		if _, has := v["token"]; has {
			vc := copyMap(v)
			vc["token"] = "[redacted]"
			cp["vault"] = vc
		}
	}
	return cp
}
