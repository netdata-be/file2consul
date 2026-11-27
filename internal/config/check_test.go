package config

import (
	"reflect"
	"testing"
)

func TestLeftovers(t *testing.T) {
	cases := map[string][]string{
		"plain":                        nil,
		"{pth}/x":                      {"pth"},
		"a{x}b{y}c{x}":                 {"x", "y"},
		"{app.name}-{a_b-c}":           {"app.name", "a_b-c"},
		"${HOME}/x #{bean} %{haproxy}": nil,
		`{{ key "a/b" }} {{.Name}}`:    nil,
		`{"a": 1, "b": {"c": 2}}`:      nil,
		"{ spaced }":                   nil,
		"{}":                           nil,
		"{1abc}":                       nil,
	}
	for in, want := range cases {
		if got := Leftovers(in); !reflect.DeepEqual(got, want) {
			t.Errorf("Leftovers(%q) = %v, want %v", in, got, want)
		}
	}
}
