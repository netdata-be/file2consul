package config

import "testing"

func TestInterpolate(t *testing.T) {
	v := NewVars(map[string]string{"env": "PROD", "App": "search"})
	cases := map[string]string{
		"":                         "",
		"plain":                    "plain",
		"{env}":                    "PROD",
		"{env}.":                   "PROD.",
		"a{env}b":                  "aPRODb",
		"{ENV}/{app}/x":            "PROD/search/x",
		"{env}{app}":               "PRODsearch",
		"{unknown}.x":              "{unknown}.x",
		"{}":                       "{}",
		"x{env":                    "x{env",
		`{ "a": {env} }`:           `{ "a": {env} }`, // historical: matches `{ "a": {env}` which is unknown
		"tab\t{env}\nnewline{env}": "tab\tPROD\nnewlinePROD",
	}
	for in, want := range cases {
		if got := v.Interpolate(in); got != want {
			t.Errorf("Interpolate(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInterpolateRecursive(t *testing.T) {
	v := NewVars(map[string]string{"logdir": "/var/log/{env}", "env": "test", "self": "x{self}"})
	if got := v.Interpolate("{logdir}"); got != "/var/log/{env}" {
		t.Errorf("non-recursive: got %q", got)
	}
	if got := v.InterpolateRecursive("{logdir}/app"); got != "/var/log/test/app" {
		t.Errorf("recursive: got %q", got)
	}
	// Self reference must terminate.
	if got := v.InterpolateRecursive("{self}"); got == "" {
		t.Errorf("self reference: got %q", got)
	}
}
