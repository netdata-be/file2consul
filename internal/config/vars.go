// Package config loads file2consul property files: key=value lines with
// {variable} interpolation, "+" continuation lines and @file includes.
package config

import (
	"regexp"
	"strings"
)

// placeholder matches {name}. It is intentionally non-greedy and does not
// nest, which keeps the historical behaviour for values containing JSON.
var placeholder = regexp.MustCompile(`\{.*?\}`)

// maxDepth limits recursive interpolation so self-referencing variables
// ({a} -> {a}) terminate instead of recursing forever.
const maxDepth = 10

// Vars holds interpolation variables. Names are case-insensitive.
type Vars map[string]string

// NewVars returns a copy of m with lower-cased names.
func NewVars(m map[string]string) Vars {
	v := make(Vars, len(m))
	for k, val := range m {
		v.Set(k, val)
	}
	return v
}

// Set defines a variable.
func (v Vars) Set(name string, value string) {
	v[strings.ToLower(name)] = value
}

// Interpolate replaces every {name} with the value of that variable.
// Unknown names are left untouched.
func (v Vars) Interpolate(s string) string {
	return v.interpolate(s, -1)
}

// InterpolateRecursive also interpolates the substituted values, up to
// maxDepth levels deep.
func (v Vars) InterpolateRecursive(s string) string {
	return v.interpolate(s, maxDepth)
}

func (v Vars) interpolate(s string, depth int) string {
	return placeholder.ReplaceAllStringFunc(s, func(m string) string {
		val, ok := v[strings.ToLower(m[1:len(m)-1])]
		if !ok {
			return m
		}
		if depth > 0 {
			return v.interpolate(val, depth-1)
		}
		return val
	})
}
