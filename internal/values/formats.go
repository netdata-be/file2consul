package values

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// ---------------------------------------------------------------- TOML

var (
	tomlTable = regexp.MustCompile(`^\s*\[\[?\s*[A-Za-z0-9_.\-" ]+\s*\]\]?\s*(#.*)?$`)
	// key = <TOML value>: quoted string, number, date, bool, array, table.
	tomlKV = regexp.MustCompile(`^\s*[A-Za-z0-9_.\-"']+\s*=\s*("|'|-?[0-9+]|true\b|false\b|\[|\{|[+-]?inf\b|[+-]?nan\b)`)
)

// tomlQuoted matches key = "string" or key = 'string'.
var tomlQuoted = regexp.MustCompile(`^\s*[A-Za-z0-9_.\-"']+\s*=\s*["']`)

// looksLikeTOML is true for at least two lines where nearly all
// non-comment lines are [tables] or key = <TOML value>, with at least one
// key and a TOML-specific signal: a [table] header or a quoted string.
// Properties (a=1) and INI files with unquoted values (name = John) do
// not qualify, so they never get TOML errors.
func looksLikeTOML(t string) bool {
	var lines, matches, kv int
	specific := false
	for _, l := range strings.Split(t, "\n") {
		if s := strings.TrimSpace(l); s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		lines++
		switch {
		case tomlKV.MatchString(l):
			matches++
			kv++
			specific = specific || tomlQuoted.MatchString(l)
		case tomlTable.MatchString(l):
			matches++
			specific = true
		}
	}
	return lines >= 2 && kv > 0 && specific && matches*10 >= lines*9
}

func validateTOML(value string) []Problem {
	var v map[string]any
	if _, err := toml.Decode(value, &v); err != nil {
		return []Problem{{true, "invalid TOML: " + strings.ReplaceAll(err.Error(), "\n", " ")}}
	}
	return nil
}

// ----------------------------------------------------------------- HCL

var (
	hclBlockStart = regexp.MustCompile(`^\s*[A-Za-z_][\w-]*(\s+("[^"]*"|[A-Za-z_][\w-]*))*\s*\{\s*$`)
	hclAttr       = regexp.MustCompile(`^\s*[A-Za-z_][\w-]*\s*=\s*\S`)
)

// looksLikeHCL is true for content with at least one block
// (`name "label" {`) and one attribute (`key = value`), and no lines
// ending in ";" (which would be e.g. an nginx config).
func looksLikeHCL(t string) bool {
	var lines, blocks, attrs int
	for _, l := range strings.Split(t, "\n") {
		s := strings.TrimSpace(l)
		if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, "//") {
			continue
		}
		if strings.HasSuffix(s, ";") {
			return false
		}
		lines++
		switch {
		case hclBlockStart.MatchString(l):
			blocks++
		case hclAttr.MatchString(l):
			attrs++
		}
	}
	return lines >= 2 && blocks > 0 && attrs > 0
}

func validateHCL(value string) []Problem {
	_, diags := hclsyntax.ParseConfig([]byte(value), "value.hcl", hcl.InitialPos)
	if diags.HasErrors() {
		var msgs []string
		for _, d := range diags {
			if d.Severity == hcl.DiagError {
				msg := d.Summary
				if d.Detail != "" {
					msg += ": " + d.Detail
				}
				if d.Subject != nil {
					msg = fmt.Sprintf("line %d: %s", d.Subject.Start.Line, msg)
				}
				msgs = append(msgs, msg)
			}
		}
		return []Problem{{true, "invalid HCL: " + strings.Join(msgs, "; ")}}
	}
	return nil
}

// ----------------------------------------------------------------- JWT

var jwtShape = regexp.MustCompile(`^[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*$`)

func decodeSegment(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// isJWT is true for header.payload.signature where the header is a JSON
// object with an "alg" field.
func isJWT(t string) bool {
	if !jwtShape.MatchString(t) {
		return false
	}
	head, err := decodeSegment(strings.SplitN(t, ".", 2)[0])
	if err != nil {
		return false
	}
	var h map[string]any
	if json.Unmarshal(head, &h) != nil {
		return false
	}
	_, ok := h["alg"]
	return ok
}

func jwtParts(value string) (header, claims map[string]any, err error) {
	parts := strings.Split(strings.TrimSpace(value), ".")
	if len(parts) != 3 {
		return nil, nil, fmt.Errorf("want 3 parts, got %d", len(parts))
	}
	for i, dst := range []*map[string]any{&header, &claims} {
		raw, err := decodeSegment(parts[i])
		if err != nil {
			return nil, nil, fmt.Errorf("%s is not base64url: %v", []string{"header", "payload"}[i], err)
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			return nil, nil, fmt.Errorf("%s is not a JSON object: %v", []string{"header", "payload"}[i], err)
		}
	}
	return header, claims, nil
}

func claimTime(claims map[string]any, name string) (time.Time, bool) {
	if f, ok := claims[name].(float64); ok {
		return time.Unix(int64(f), 0).UTC(), true
	}
	return time.Time{}, false
}

// validateJWT checks the structure (the signature cannot be verified
// without the key) and warns about expired or not yet valid tokens.
func validateJWT(value string, now time.Time) []Problem {
	_, claims, err := jwtParts(value)
	if err != nil {
		return []Problem{{true, "invalid JWT: " + err.Error()}}
	}
	var problems []Problem
	if exp, ok := claimTime(claims, "exp"); ok && exp.Before(now) {
		problems = append(problems, Problem{false, "JWT expired at " + exp.Format(time.RFC3339)})
	}
	if nbf, ok := claimTime(claims, "nbf"); ok && nbf.After(now) {
		problems = append(problems, Problem{false, "JWT not valid before " + nbf.Format(time.RFC3339)})
	}
	return problems
}

// describeJWT renders header and claims; the signature is not shown.
func describeJWT(value string) (string, bool) {
	header, claims, err := jwtParts(value)
	if err != nil {
		return "", false
	}
	var b strings.Builder
	b.WriteString("JWT\n")
	var hparts []string
	for _, k := range slices.Sorted(maps.Keys(header)) {
		hparts = append(hparts, fmt.Sprintf("%s=%v", k, header[k]))
	}
	fmt.Fprintf(&b, "  header:    %s\n", strings.Join(hparts, ", "))
	standard := []string{"iss", "sub", "aud", "exp", "nbf", "iat", "jti"}
	for _, k := range standard {
		if v, ok := claims[k]; ok {
			fmt.Fprintf(&b, "  %-10s %s\n", k+":", claimString(claims, k, v))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(claims)) {
		if !slices.Contains(standard, k) {
			fmt.Fprintf(&b, "  %-10s %s\n", k+":", claimString(claims, k, claims[k]))
		}
	}
	b.WriteString("  signature: (hidden)")
	return b.String(), true
}

func claimString(claims map[string]any, k string, v any) string {
	if k == "exp" || k == "nbf" || k == "iat" {
		if t, ok := claimTime(claims, k); ok {
			return t.Format(time.RFC3339)
		}
	}
	if s, ok := v.(string); ok {
		return s
	}
	data, _ := json.Marshal(v)
	return string(data)
}
