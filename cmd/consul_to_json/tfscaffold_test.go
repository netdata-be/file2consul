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
	if !strings.Contains(out.String(), "'{PATH}':\n  env: ~ # string, required\n") {
		t.Errorf("stdout:\n%s", out.String())
	}

	target := filepath.Join(t.TempDir(), "vars.yaml")
	if code := runTFScaffold([]string{"-d", dir, "--all", "--root=", "-o", target}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	data, _ := os.ReadFile(target)
	if !strings.Contains(string(data), "\nconsul_base_path: default/base\n") {
		t.Errorf("%s:\n%s", target, data)
	}
	if code := runTFScaffold([]string{"-d", dir, "-o", target}, &out, &errb); code != 1 {
		t.Errorf("existing -o without --force: exit %d", code)
	}
	if code := runTFScaffold([]string{"-d", "does-not-exist"}, &out, &errb); code != 2 {
		t.Errorf("missing dir: exit %d", code)
	}
}
