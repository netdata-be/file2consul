package config

import (
	"regexp"
	"slices"
)

var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// Leftovers returns the names of {placeholders} in s that were not
// replaced by interpolation, e.g. a typo such as {pth} or a missing -var.
// Only identifier-like names count, and placeholders of other syntaxes
// are ignored: ${name}, #{name}, %{name} and {{ name }} (templates).
func Leftovers(s string) []string {
	var out []string
	for _, m := range placeholder.FindAllStringIndex(s, -1) {
		start, end := m[0], m[1]
		name := s[start+1 : end-1]
		if !identifier.MatchString(name) {
			continue
		}
		if start > 0 && (s[start-1] == '$' || s[start-1] == '#' || s[start-1] == '%' || s[start-1] == '{') {
			continue
		}
		if end < len(s) && s[end] == '}' {
			continue
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}
