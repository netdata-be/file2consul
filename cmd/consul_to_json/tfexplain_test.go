package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestTFExplainExitCodes(t *testing.T) {
	const basic = "../../pkg/tfexplain/testdata/basic"
	tests := []struct {
		name string
		args []string
		want int
		out  string
	}{
		{"problems", []string{"-d", basic}, 1, "Summary:"},
		{"module without problems", []string{"-d", basic, "--module", "app", "-o", "markdown"}, 0, "module.app"},
		{"tofu ok", []string{"-d", "../../pkg/tfexplain/testdata/tofu", "-o", "json"}, 0, `"flavour"`},
		{"bad format", []string{"-d", basic, "-o", "xml"}, 2, ""},
		{"bad only", []string{"-d", basic, "--only", "all"}, 2, ""},
		{"missing dir", []string{"-d", "does-not-exist"}, 2, ""},
		{"extra argument", []string{"-d", basic, "oops"}, 2, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if got := runTFExplain(tt.args, nil, &stdout, &stderr); got != tt.want {
				t.Fatalf("exit = %d, want %d; stderr: %s", got, tt.want, stderr.String())
			}
			if !strings.Contains(stdout.String(), tt.out) {
				t.Errorf("output lacks %q:\n%s", tt.out, stdout.String())
			}
		})
	}
}

func TestTFExplainJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	runTFExplain([]string{"-d", "../../pkg/tfexplain/testdata/basic", "-o", "json"}, []string{"TF_VAR_region=x"}, &stdout, &stderr)
	var r struct {
		Summary struct{ Problems int } `json:"summary"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &r); err != nil || r.Summary.Problems != 2 {
		t.Errorf("json: %v, problems %d", err, r.Summary.Problems)
	}
}
