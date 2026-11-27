package jutil

import "testing"

func TestInterpolate(t *testing.T) {
	p := ParseCommandLine([]string{"x", "-env=PROD", "-App=search"})
	cases := map[string]string{
		"":              "",
		"plain":         "plain",
		"{env}":         "PROD",
		"{env}.":        "PROD.",
		"a{env}b":       "aPRODb",
		"{ENV}/{app}/x": "PROD/search/x",
		"{env}{app}":    "PRODsearch",
		"{unknown}.x":   "{unknown}.x",
		"{}":            "{}",
		"x{env":         "x{env",
	}
	for in, want := range cases {
		if got := p.Interpolate(in); got != want {
			t.Errorf("Interpolate(%q) = %q, want %q", in, got, want)
		}
	}
}
