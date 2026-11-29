// Package consulvalue defines how a Consul KV value written by file2consul
// is interpreted by the tools that read it, such as consul_to_json:
//
//   - which text becomes a number, a boolean, a list or a map (Decode), and
//   - which lines are directives for the reader (#includeConsulKey,
//     #vaultPath, #vaultSecret, #base64).
//
// file2consul uses it to check values before they are written; readers use
// it to interpret them, so both always agree.
//
// # Types
//
// A value is typed only when that does not change its text:
//
//   - true and false are booleans (True, yes, on, ... stay text);
//   - a number is a number when printing it back gives the same text:
//     42, -3, 1.5 and 0.25 are numbers; 1.10, 1.0, 0755, 08, 1e3, 12:30,
//     0x1F and 1_000 stay text;
//   - a YAML or JSON mapping or sequence (["a", "b"], {"a": 1}, or several
//     lines of "key: value" / "- item") becomes a map or a list; the
//     scalars inside follow the same rules, quoted scalars are always text
//     and null / ~ is null;
//   - everything else, including "null", "~" and quoted text, is the
//     value exactly as written.
//
// # Directives
//
// A text value, or a string inside a map or list, is a directive when one
// of its lines starts with a directive keyword:
//
//	#includeConsulKey <consul key or folder>
//	#vaultPath        <vault secret or folder>
//	#vaultSecret      <vault secret>
//	#base64           <base64 text>
//
// For path directives the first word after the keyword is the path
// (leading and trailing "/" removed); further words are ignored. For
// #base64 the rest of the line is the payload; its decoded text is read
// again as a directive or used as plain text.
//
// Besides the directive line, a value may only contain empty lines and
// comment lines starting with "#". Two directives in one value, a directive
// mixed with other text, a directive without argument, a directive keyword
// with the wrong case (#includeconsulkey) and a directive hidden in a YAML
// comment of a structured value are errors.
package consulvalue

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Kind is a directive keyword.
type Kind string

const (
	IncludeConsulKey Kind = "#includeConsulKey"
	VaultPath        Kind = "#vaultPath"
	VaultSecret      Kind = "#vaultSecret"
	Base64           Kind = "#base64"
)

// Kinds lists all directive keywords.
var Kinds = []Kind{IncludeConsulKey, VaultPath, VaultSecret, Base64}

// Directive is a resolved directive: one of IncludeConsulKey, VaultPath or
// VaultSecret with its path. #base64 never appears in a decoded value: it
// is decoded by Decode.
type Directive struct {
	Kind Kind
	Path string
}

func (d Directive) String() string { return string(d.Kind) + " " + d.Path }

// maxBase64Depth limits #base64 values that decode to #base64 again.
const maxBase64Depth = 8

// Decode interprets a raw Consul value. The result is one of string, bool,
// json.Number, nil (only inside a map or list), map[string]any, []any or
// Directive, nested as needed. On error the value cannot be used.
func Decode(raw string) (any, error) {
	if root := structure(raw); root != nil {
		d := &decoder{}
		v := d.node(root)
		return v, errors.Join(d.errs...)
	}
	v, err := text(raw, 0)
	if err != nil {
		return nil, err
	}
	if s, ok := v.(string); ok && s == raw {
		return Scalar(raw), nil
	}
	return v, nil
}

// Directives returns the directives in a raw value, in order, also those
// inside maps, lists and #base64 payloads. The error is the same as from
// Decode; the directives found are returned anyway.
func Directives(raw string) ([]Directive, error) {
	v, err := Decode(raw)
	var out []Directive
	Walk(v, func(d Directive) { out = append(out, d) })
	return out, err
}

// Walk calls fn for every Directive in a decoded value, in a stable order
// (map keys sorted).
func Walk(v any, fn func(Directive)) {
	switch t := v.(type) {
	case Directive:
		fn(t)
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(t)) {
			Walk(t[k], fn)
		}
	case []any:
		for _, x := range t {
			Walk(x, fn)
		}
	}
}

var (
	reInt   = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)$`)
	reFloat = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)\.[0-9]+$`)
)

// Scalar types one text value: true/false become a bool, a number whose
// text does not change when printed back becomes a json.Number, anything
// else is returned unchanged. Surrounding white space is ignored for the
// check.
func Scalar(s string) any {
	t := strings.TrimSpace(s)
	switch {
	case t == "true":
		return true
	case t == "false":
		return false
	case reInt.MatchString(t):
		if n, err := strconv.ParseInt(t, 10, 64); err == nil && strconv.FormatInt(n, 10) == t {
			return json.Number(t)
		}
	case reFloat.MatchString(t):
		if f, err := strconv.ParseFloat(t, 64); err == nil && strconv.FormatFloat(f, 'f', -1, 64) == t {
			return json.Number(t)
		}
	}
	return s
}

// structure returns the root node when raw is a single YAML/JSON document
// whose top level is a mapping or a sequence, nil otherwise.
func structure(raw string) *yaml.Node {
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil || len(doc.Content) == 0 {
		return nil
	}
	var next yaml.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		return nil // several documents or trailing garbage: text
	}
	root := doc.Content[0]
	if root.Kind == yaml.AliasNode {
		root = root.Alias
	}
	if root.Kind != yaml.MappingNode && root.Kind != yaml.SequenceNode {
		return nil
	}
	return &doc
}

// ParseError describes a problem with a directive.
type ParseError struct {
	Line string // the offending line, or empty
	Msg  string
}

func (e *ParseError) Error() string {
	if e.Line == "" {
		return e.Msg
	}
	return fmt.Sprintf("%s: %q", e.Msg, e.Line)
}

// parsed is a directive line as written, before #base64 is decoded.
type parsed struct {
	kind Kind
	arg  string
	line string
}

// parse finds the directive line of a text value. It returns nil when the
// text has no directive.
func parse(s string) (*parsed, error) {
	var found *parsed
	var other string
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		kind, ok := keyword(f[0])
		if !ok {
			for _, k := range Kinds {
				if strings.EqualFold(f[0], string(k)) {
					return nil, &ParseError{strings.TrimSpace(line), fmt.Sprintf("unknown directive %s, did you mean %s", f[0], k)}
				}
			}
			if !strings.HasPrefix(f[0], "#") && other == "" {
				other = strings.TrimSpace(line)
			}
			continue
		}
		if found != nil {
			return nil, &ParseError{strings.TrimSpace(line), "more than one directive in one value (first: " + found.line + ")"}
		}
		p := &parsed{kind: kind, line: strings.TrimSpace(line)}
		if kind == Base64 {
			p.arg = strings.Join(f[1:], "")
		} else if len(f) > 1 {
			p.arg = strings.Trim(f[1], "/")
		}
		if p.arg == "" {
			return nil, &ParseError{p.line, string(kind) + " needs an argument"}
		}
		found = p
	}
	if found != nil && other != "" {
		return nil, &ParseError{other, found.line + " is mixed with other text; a value with a directive may only contain empty lines and # comments besides it"}
	}
	return found, nil
}

func keyword(w string) (Kind, bool) {
	for _, k := range Kinds {
		if w == string(k) {
			return k, true
		}
	}
	return "", false
}

var reBase64Junk = regexp.MustCompile(`[^A-Za-z0-9+/=]`)

// DecodeBase64 decodes a #base64 payload (characters outside the base64
// alphabet are ignored). The result must be valid UTF-8 text.
func DecodeBase64(payload string) (string, error) {
	clean := reBase64Junk.ReplaceAllString(payload, "")
	if clean == "" {
		return "", errors.New("#base64: invalid base64: no base64 characters")
	}
	dec, err := base64.StdEncoding.DecodeString(clean)
	if err != nil {
		return "", fmt.Errorf("#base64: invalid base64: %v", err)
	}
	if !utf8.Valid(dec) {
		return "", errors.New("#base64: decoded value is not UTF-8 text")
	}
	return string(dec), nil
}

// text interprets a string that is not a structure: a Directive, the
// decoded #base64 text, or s itself.
func text(s string, depth int) (any, error) {
	p, err := parse(s)
	if err != nil || p == nil {
		return s, err
	}
	if p.kind != Base64 {
		return Directive{p.kind, p.arg}, nil
	}
	if depth >= maxBase64Depth {
		return nil, &ParseError{p.line, "#base64 nested too deeply"}
	}
	dec, err := DecodeBase64(p.arg)
	if err != nil {
		return nil, err
	}
	return text(dec, depth+1)
}

type decoder struct {
	errs []error
}

func (d *decoder) node(n *yaml.Node) any {
	d.comments(n)
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil
		}
		return d.node(n.Content[0])
	case yaml.AliasNode:
		return d.node(n.Alias)
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			out = append(out, d.node(c))
		}
		return out
	case yaml.MappingNode:
		out := map[string]any{}
		var merges []any
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			d.comments(k)
			if k.Tag == "!!merge" || (k.Value == "<<" && k.Style == 0) {
				merges = append(merges, d.node(v))
				continue
			}
			out[k.Value] = d.node(v)
		}
		for _, m := range merges {
			mergeInto(out, m)
		}
		return out
	case yaml.ScalarNode:
		return d.scalar(n)
	}
	return nil
}

func (d *decoder) scalar(n *yaml.Node) any {
	quoted := n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0
	if !quoted && n.Tag == "!!null" {
		return nil
	}
	if !quoted && n.ShortTag() != "!!str" && n.ShortTag() != "!!binary" {
		if v := Scalar(n.Value); v != n.Value {
			return v
		}
	}
	v, err := text(n.Value, 0)
	if err != nil {
		d.errs = append(d.errs, err)
	}
	return v
}

// comments reports directives that YAML reads as a comment, e.g.
// "key: #vaultSecret x" (the value is null, the directive is lost).
func (d *decoder) comments(n *yaml.Node) {
	for _, c := range []string{n.HeadComment, n.LineComment, n.FootComment} {
		for _, line := range strings.Split(c, "\n") {
			f := strings.Fields(strings.TrimSpace(line))
			if len(f) == 0 {
				continue
			}
			if _, ok := keyword(f[0]); ok {
				d.errs = append(d.errs, &ParseError{strings.TrimSpace(line), "directive inside a YAML comment is ignored; quote it as a string"})
			}
		}
	}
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
