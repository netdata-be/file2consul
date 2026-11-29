package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunTFScaffold(t *testing.T) {
	dir := "../../pkg/tfexplain/testdata/basic"
	var out, errb bytes.Buffer
	if code := runTFScaffold([]string{"-d", dir}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "\nenv: ~ # string\n") {
		t.Errorf("stdout:\n%s", out.String())
	}

	target := filepath.Join(t.TempDir(), "vars.yaml")
	if code := runTFScaffold([]string{"-d", dir, "--all", "-o", target}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	data, _ := os.ReadFile(target)
	if !strings.Contains(string(data), "\nconsul_base_path: default/base\n") {
		t.Errorf("%s:\n%s", target, data)
	}
	out.Reset()
	if code := runTFScaffold([]string{"-d", dir, "--root={PATH}"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "'{PATH}':\n  env: ~ # string\n") {
		t.Errorf("--root={PATH}: exit %d\n%s", code, out.String())
	}
	if code := runTFScaffold([]string{"-d", dir, "-o", target}, &out, &errb); code != 1 {
		t.Errorf("existing -o without --force: exit %d", code)
	}
	if code := runTFScaffold([]string{"-d", "does-not-exist"}, &out, &errb); code != 2 {
		t.Errorf("missing dir: exit %d", code)
	}
}
