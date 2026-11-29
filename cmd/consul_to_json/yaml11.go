package main

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The Python version used PyYAML (YAML 1.1). yaml.v3 implements YAML 1.2,
// which resolves plain scalars differently (yes/no/on/off, 0777, 1e3, 1:30,
// ...). To keep the generated tfvars identical, plain scalars are resolved
// here with the PyYAML 1.1 rules; yaml.v3 is only used for the structure.

var (
	reNull  = regexp.MustCompile(`^(?:~|null|Null|NULL|)$`)
	reBool  = regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)$`)
	reInt   = regexp.MustCompile(`^(?:[-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(?:0|[1-9][0-9_]*)|[-+]?0x[0-9a-fA-F_]+|[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+)$`)
	reFloat = regexp.MustCompile(`^(?:[-+]?(?:[0-9][0-9_]*)\.[0-9_]*(?:[eE][-+][0-9]+)?|\.[0-9_]+(?:[eE][-+][0-9]+)?|[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)
)

// pyFloat marshals like Python's repr()/json.dumps (5.0 stays "5.0").
type pyFloat float64

func (f pyFloat) String() string {
	v := float64(f)
	if v == 0 {
		if math.Signbit(v) {
			return "-0.0"
		}
		return "0.0"
	}
	exp := int(math.Floor(math.Log10(math.Abs(v))))
	if exp < -4 || exp >= 16 {
		return strconv.FormatFloat(v, 'e', -1, 64)
	}
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

func (f pyFloat) MarshalJSON() ([]byte, error) {
	if math.IsInf(float64(f), 0) || math.IsNaN(float64(f)) {
		return nil, fmt.Errorf("cannot encode %v as JSON", float64(f))
	}
	return []byte(f.String()), nil
}

func (f pyFloat) MarshalYAML() (any, error) {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: f.String()}
	switch {
	case math.IsInf(float64(f), 1):
		n.Value = ".inf"
	case math.IsInf(float64(f), -1):
		n.Value = "-.inf"
	case math.IsNaN(float64(f)):
		n.Value = ".nan"
	}
	return n, nil
}

func resolvePlain(s string) any {
	switch {
	case reNull.MatchString(s):
		return nil
	case reBool.MatchString(s):
		switch strings.ToLower(s) {
		case "yes", "true", "on":
			return true
		}
		return false
	case reInt.MatchString(s):
		if v, ok := parseYAML11Int(s); ok {
			return v
		}
		return s
	case reFloat.MatchString(s):
		return parseYAML11Float(s)
	}
	return s
}

func splitSign(s string) (int64, string) {
	if strings.HasPrefix(s, "-") {
		return -1, s[1:]
	}
	return 1, strings.TrimPrefix(s, "+")
}

func parseYAML11Int(s string) (int64, bool) {
	sign, v := splitSign(strings.ReplaceAll(s, "_", ""))
	var n int64
	var err error
	switch {
	case v == "0":
		return 0, true
	case strings.HasPrefix(v, "0b"):
		n, err = strconv.ParseInt(v[2:], 2, 64)
	case strings.HasPrefix(v, "0x"):
		n, err = strconv.ParseInt(v[2:], 16, 64)
	case strings.HasPrefix(v, "0"):
		n, err = strconv.ParseInt(v[1:], 8, 64)
	case strings.Contains(v, ":"):
		for _, part := range strings.Split(v, ":") {
			d, e := strconv.ParseInt(part, 10, 64)
			if e != nil {
				return 0, false
			}
			n = n*60 + d
		}
	default:
		n, err = strconv.ParseInt(v, 10, 64)
	}
	if err != nil {
		return 0, false // e.g. overflow: keep the original string
	}
	return sign * n, true
}

func parseYAML11Float(s string) any {
	sign, v := splitSign(strings.ToLower(strings.ReplaceAll(s, "_", "")))
	switch {
	case v == ".inf":
		return pyFloat(math.Inf(int(sign)))
	case v == ".nan":
		return pyFloat(math.NaN())
	case strings.Contains(v, ":"):
		parts := strings.Split(v, ":")
		var f float64
		for _, p := range parts {
			d, err := strconv.ParseFloat(p, 64)
			if err != nil {
				return s
			}
			f = f*60 + d
		}
		return pyFloat(float64(sign) * f)
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return s
	}
	return pyFloat(float64(sign) * f)
}

// parseYAML parses a Consul value like yaml.safe_load would.
func parseYAML(s string) (any, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(s), &doc); err != nil {
		return nil, err
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return nil, nil
	}
	return convertNode(doc.Content[0])
}

func convertNode(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return convertNode(n.Content[0])
	case yaml.AliasNode:
		return convertNode(n.Alias)
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := convertNode(c)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		out := map[string]any{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Tag == "!!merge" || (k.Value == "<<" && k.Style == 0) {
				merged, err := convertNode(v)
				if err != nil {
					return nil, err
				}
				mergeInto(out, merged)
				continue
			}
			key, err := convertNode(k)
			if err != nil {
				return nil, err
			}
			val, err := convertNode(v)
			if err != nil {
				return nil, err
			}
			out[keyString(key)] = val
		}
		return out, nil
	case yaml.ScalarNode:
		if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return n.Value, nil
		}
		if n.Style&yaml.TaggedStyle != 0 {
			switch n.ShortTag() {
			case "!!str", "!!binary":
				return n.Value, nil
			case "!!float":
				var f float64
				if err := n.Decode(&f); err != nil {
					return nil, err
				}
				return pyFloat(f), nil
			}
			var v any
			if err := n.Decode(&v); err != nil {
				return nil, err
			}
			return v, nil
		}
		return resolvePlain(n.Value), nil
	}
	return nil, fmt.Errorf("unsupported yaml node kind %d", n.Kind)
}

// mergeInto implements YAML merge keys (<<) without overriding explicit keys.
func mergeInto(dst map[string]any, src any) {
	switch s := src.(type) {
	case map[string]any:
		for k, v := range s {
			if _, ok := dst[k]; !ok {
				dst[k] = v
			}
		}
	case []any:
		for _, m := range s {
			mergeInto(dst, m)
		}
	}
}

// keyString converts a mapping key the way json.dumps does in Python.
func keyString(k any) string {
	switch v := k.(type) {
	case nil:
		return "null"
	case bool:
		if v {
			return "true"
		}
		return "false"
	case string:
		return v
	}
	return fmt.Sprint(k)
}
