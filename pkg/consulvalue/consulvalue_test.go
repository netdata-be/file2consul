package consulvalue

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestScalar(t *testing.T) {
	cases := map[string]any{
		"true": true, "false": false, "42": json.Number("42"), "-3": json.Number("-3"), "0": json.Number("0"),
		"1.5": json.Number("1.5"), "0.25": json.Number("0.25"), " 7\n": json.Number("7"),
		// text: printing the number back would change it
		"1.10": "1.10", "1.0": "1.0", "0755": "0755", "08": "08", "1e3": "1e3", "12:30": "12:30",
		"0x1F": "0x1F", "1_000": "1_000", "-0": "-0", "+1": "+1", ".5": ".5",
		"99999999999999999999": "99999999999999999999",
		// text: only lowercase true/false are booleans
		"True": "True", "TRUE": "TRUE", "yes": "yes", "on": "on", "off": "off",
		"null": "null", "~": "~", "": "", "2026-11-28": "2026-11-28", `"quoted"`: `"quoted"`,
	}
	for in, want := range cases {
		if got := Scalar(in); !reflect.DeepEqual(got, want) {
			t.Errorf("Scalar(%q) = %#v, want %#v", in, got, want)
		}
	}
}

func TestDecode(t *testing.T) {
	cases := []struct {
		in   string
		want any
	}{
		{"1.10", "1.10"},
		{"5", json.Number("5")},
		{"null", "null"},
		{`""`, `""`},
		{"plain text", "plain text"},
		{`["10.0.0.1", "10.0.0.2"]`, []any{"10.0.0.1", "10.0.0.2"}},
		{`{"version": 1.10, "n": 3, "on": yes, "q": "true", "x": null}`,
			map[string]any{"version": "1.10", "n": json.Number("3"), "on": "yes", "q": "true", "x": nil}},
		{"a: 1\nb: 0755\n", map[string]any{"a": json.Number("1"), "b": "0755"}},
		{"- 1.5\n- '2'\n", []any{json.Number("1.5"), "2"}},
		{"base: &b {x: 1}\nm:\n  <<: *b\n  y: 2\n", map[string]any{"base": map[string]any{"x": json.Number("1")}, "m": map[string]any{"x": json.Number("1"), "y": json.Number("2")}}},
		// directives
		{"#includeConsulKey app/shared/", Directive{IncludeConsulKey, "app/shared"}},
		{"#includeConsulKey /app/shared extra words", Directive{IncludeConsulKey, "app/shared"}},
		{"#vaultSecret kv/team/db\n", Directive{VaultSecret, "kv/team/db"}},
		{"# the database\n\n#vaultPath kv/team\n", Directive{VaultPath, "kv/team"}},
		{"#base64 aGk=", "hi"},
		{"#base64 " + "I3ZhdWx0U2VjcmV0IGt2L3g=", Directive{VaultSecret, "kv/x"}}, // "#vaultSecret kv/x"
		{`["#includeConsulKey a", "b"]`, []any{Directive{IncludeConsulKey, "a"}, "b"}},
		{`{"k": "#vaultPath kv/a"}`, map[string]any{"k": Directive{VaultPath, "kv/a"}}},
		{"#ffffff", "#ffffff"},
	}
	for _, c := range cases {
		got, err := Decode(c.in)
		if err != nil {
			t.Errorf("Decode(%q): %v", c.in, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("Decode(%q) = %#v, want %#v", c.in, got, c.want)
		}
	}
}

func TestDecodeErrors(t *testing.T) {
	cases := map[string]string{
		"text\n#vaultSecret kv/x":                          "mixed with other text",
		"#vaultSecret kv/x\n#vaultPath kv/y":               "more than one directive",
		"#includeConsulKey":                                "needs an argument",
		"#includeConsulKey /":                              "needs an argument",
		"#includeconsulkey a":                              "did you mean #includeConsulKey",
		"#base64 !!!notbase64":                             "invalid base64",
		"#base64 /w==":                                     "not UTF-8",
		"a: 1\nb: #vaultSecret kv/x\n":                     "YAML comment",
		"a: 1\n#includeConsulKey x\n":                      "YAML comment",
		`["#vaultSecret kv/a", "x\n#vaultPath kv/b"]`:      "mixed with other text",
		"#base64 " + "I2Jhc2U2NCAhISE=" /* #base64 !!! */ : "invalid base64",
	}
	for in, want := range cases {
		_, err := Decode(in)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Decode(%q) error = %v, want %q", in, err, want)
		}
	}
}

func TestDirectives(t *testing.T) {
	got, err := Directives(`{"a": "#includeConsulKey x/y", "b": ["#vaultSecret kv/s"], "c": "#base64 I3ZhdWx0UGF0aCBrdi9w"}`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[Directive]bool{{IncludeConsulKey, "x/y"}: true, {VaultSecret, "kv/s"}: true, {VaultPath, "kv/p"}: true}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for _, d := range got {
		if !want[d] {
			t.Errorf("unexpected %v", d)
		}
	}
}
