package main

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/netdata-be/file2consul/internal/consul"
)

func runCmd(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func writeInput(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNoArgumentsPrintsUsageAndDoesNothing(t *testing.T) {
	code, _, stderr := runCmd(t)
	if code != 2 || !strings.Contains(stderr, "Usage: file2consul") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestHelpExitsZero(t *testing.T) {
	if code, _, _ := runCmd(t, "-h"); code != 0 {
		t.Fatalf("code=%d", code)
	}
}

func TestUnknownFlagIsRejected(t *testing.T) {
	in := writeInput(t, "k=v")
	code, _, stderr := runCmd(t, "-in="+in, "-uri=NONE", "-dryrn")
	if code != 2 || !strings.Contains(stderr, "-dryrn") || !strings.Contains(stderr, "-var name=value") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestPositionalArgumentIsRejected(t *testing.T) {
	in := writeInput(t, "k=v")
	if code, _, _ := runCmd(t, "-in="+in, "-uri=NONE", "oops"); code != 2 {
		t.Fatalf("code=%d", code)
	}
}

func TestInRequired(t *testing.T) {
	code, _, stderr := runCmd(t, "-uri=NONE")
	if code != 2 || !strings.Contains(stderr, "-in is required") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

func TestInputErrorExitsOneBeforeConsul(t *testing.T) {
	in := writeInput(t, "k=@missing.txt")
	// The URI points nowhere: the run must stop before contacting Consul.
	code, stdout, stderr := runCmd(t, "-in="+in, "-uri=http://127.0.0.1:1")
	if code != 1 || !strings.Contains(stderr, "nothing written") || strings.Contains(stdout, "===") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestCaseInsensitiveFlagsVarsAndSaveReadable(t *testing.T) {
	in := writeInput(t, "{env}/b={region}\n{env}/a={company}\n")
	out := filepath.Join(t.TempDir(), "{env}.txt")
	code, stdout, stderr := runCmd(t, "-ENV=PROD", "-Company=ACME", "-var", "Region=eu",
		"-IN="+in, "-URI=NONE", "-SAVEREADABLE="+out)
	if code != 0 || !strings.Contains(stdout, "-uri=NONE") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	got, err := os.ReadFile(filepath.Join(filepath.Dir(out), "PROD.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "PROD/a=ACME\nPROD/b=eu\n" {
		t.Fatalf("savereadable = %q", got)
	}
}

func TestVarFlagValidation(t *testing.T) {
	in := writeInput(t, "k=v")
	if code, _, _ := runCmd(t, "-in="+in, "-uri=NONE", "-var=novalue"); code != 2 {
		t.Fatalf("code=%d", code)
	}
}

func TestBuildPlan(t *testing.T) {
	managed := func(v string, idx uint64) consul.Entry {
		return consul.Entry{Value: v, Flags: consul.Fingerprint(v), ModifyIndex: idx}
	}
	desired := map[string]string{
		"new":       "1",
		"same":      "2",
		"changed":   "3",
		"drifted":   "4",
		"untracked": "5",
	}
	current := map[string]consul.Entry{
		"same":      managed("2", 10),
		"changed":   managed("old", 11),
		"drifted":   {Value: "manual", Flags: 0, ModifyIndex: 12},
		"untracked": {Value: "5", Flags: 0, ModifyIndex: 13},
		"extra":     managed("x", 14),
	}
	plan := buildPlan(desired, current, "", false)
	got := map[string]change{}
	for _, c := range plan {
		got[c.key] = c
	}
	want := map[string]change{
		"new":       {kind: kindAdd, key: "new", new: "1"},
		"changed":   {kind: kindUpdate, key: "changed", old: "old", new: "3", index: 11},
		"drifted":   {kind: kindDrift, key: "drifted", old: "manual", new: "4", index: 12},
		"untracked": {kind: kindAdopt, key: "untracked", old: "5", new: "5", index: 13},
	}
	if len(got) != len(want) {
		t.Fatalf("plan = %+v", plan)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got %+v want %+v", k, got[k], w)
		}
	}
	for i := 1; i < len(plan); i++ {
		if plan[i-1].key > plan[i].key {
			t.Errorf("plan not sorted: %v", plan)
		}
	}
}

func TestBuildPlanPrune(t *testing.T) {
	desired := map[string]string{"app/a": "1"}
	current := map[string]consul.Entry{
		"app/a":       {Value: "1", Flags: consul.Fingerprint("1"), ModifyIndex: 1},
		"app/old":     {Value: "x", ModifyIndex: 7},
		"app/folder/": {Value: "", ModifyIndex: 8},
	}
	if plan := buildPlan(desired, current, "", false); len(plan) != 0 {
		t.Fatalf("without prune: %+v", plan)
	}
	plan := buildPlan(desired, current, "app/", true)
	if len(plan) != 1 || plan[0] != (change{kind: kindDelete, key: "app/old", old: "x", index: 7}) {
		t.Fatalf("with prune: %+v", plan)
	}
}

func TestPruneRequiresPrefix(t *testing.T) {
	in := writeInput(t, "app/k=v")
	for _, args := range [][]string{
		{"-in=" + in, "-uri=NONE", "-prune"},
		{"-in=" + in, "-uri=NONE", "-prune", "-prefix=/"},
		{"-in=" + in, "-uri=NONE", "-prune", "-prefix=app"},
	} {
		code, _, stderr := runCmd(t, args...)
		if code != 2 || !strings.Contains(stderr, "-prune requires") {
			t.Errorf("%v: code=%d stderr=%q", args, code, stderr)
		}
	}
}

func TestPruneOnlyInsidePrefix(t *testing.T) {
	desired := map[string]string{"app/a": "1", "infra-base-path": "x"}
	current := map[string]consul.Entry{
		"app/a":           {Value: "1", Flags: consul.Fingerprint("1")},
		"infra-base-path": {Value: "x", Flags: consul.Fingerprint("x")},
		"other-root-key":  {Value: "keep me"},
		"app/stale":       {Value: "old"},
	}
	plan := buildPlan(desired, current, "app/", true)
	if len(plan) != 1 || plan[0].key != "app/stale" || plan[0].kind != kindDelete {
		t.Fatalf("plan = %+v", plan)
	}
	if got := keysOutside(desired, "app/"); len(got) != 1 || got[0] != "infra-base-path" {
		t.Fatalf("keysOutside = %v", got)
	}
}

func TestGitLabOutput(t *testing.T) {
	in := writeInput(t, "app/k=v\nno equals sign\n")
	code, stdout, stderr := runCmd(t, "-in="+in, "-uri=NONE", "-gitlab", "-verbose")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	// Info/debug go to the collapsed details section on stdout, at the end.
	start := strings.Index(stdout, "section_start:")
	if start < 0 || !strings.Contains(stdout[start:], "file2consul_details[collapsed=true]") ||
		!strings.Contains(stdout[start:], `msg="input loaded"`) || !strings.Contains(stdout, "section_end:") {
		t.Fatalf("stdout = %q", stdout)
	}
	// Warnings stay visible on stderr and are not in the details.
	if !strings.Contains(stderr, "ignored lines") || strings.Contains(stdout, "ignored lines") || strings.Contains(stderr, "input loaded") {
		t.Fatalf("stderr = %q stdout = %q", stderr, stdout)
	}
}

func TestVersionFlag(t *testing.T) {
	code, stdout, _ := runCmd(t, "-version")
	if code != 0 || stdout != "file2consul dev\n" {
		t.Fatalf("code=%d stdout=%q", code, stdout)
	}
}

func TestBuildPlanUntrackedVsDrift(t *testing.T) {
	fp := consul.Fingerprint
	desired := map[string]string{"a": "new-a", "b": "new-b", "c": "c"}

	// First run: nothing has a fingerprint, so differences are untracked.
	first := map[string]consul.Entry{
		"a": {Value: "old-a"},
		"b": {Value: "old-b"},
		"c": {Value: "c"},
	}
	for _, c := range buildPlan(desired, first, "", false) {
		if c.key != "c" && c.kind != kindUntracked {
			t.Errorf("first run %s: kind %d, want untracked", c.key, c.kind)
		}
	}

	// Tracking established (c has a fingerprint): a key with Flags 0 was
	// reset by a manual edit (drift); a key with its own fingerprint
	// changed in the config.
	later := map[string]consul.Entry{
		"a": {Value: "manual"},                    // consul kv put resets Flags
		"b": {Value: "old-b", Flags: fp("old-b")}, // untouched since our write
		"c": {Value: "c", Flags: fp("c")},
	}
	got := map[string]changeKind{}
	for _, c := range buildPlan(desired, later, "", false) {
		got[c.key] = c.kind
	}
	if got["a"] != kindDrift || got["b"] != kindUpdate {
		t.Errorf("later run: %v", got)
	}

	// A fingerprint that does not match the value is always drift.
	mismatch := map[string]consul.Entry{"a": {Value: "manual", Flags: fp("old-a")}}
	if plan := buildPlan(map[string]string{"a": "new-a"}, mismatch, "", false); plan[0].kind != kindDrift {
		t.Errorf("mismatch: %+v", plan)
	}
}

func TestGitLabBanner(t *testing.T) {
	in := writeInput(t, "app/k=v")
	code, stdout, stderr := runCmd(t, "-in="+in, "-uri=NONE", "-gitlab", "-env=uat", "-var", "path=customers/acme/x", "-var", "Region=eu", "-prefix=app/")
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	want := "#### File2consul prefix: app/  ##\n" +
		"# env    : uat                 ##\n" +
		"# path   : customers/acme/x    ##\n" +
		"# region : eu                  ##\n" +
		"#################################\n"
	if !strings.HasPrefix(stdout, want) {
		t.Fatalf("stdout =\n%s\nwant prefix\n%s", stdout, want)
	}
}

func TestExcludeFlagValidation(t *testing.T) {
	in := writeInput(t, "k=v")
	if code, _, _ := runCmd(t, "-in="+in, "-uri=NONE", "-exclude=[bad"); code != 2 {
		t.Fatalf("invalid pattern: code=%d", code)
	}
	o, err := parseArgs([]string{"-in=" + in, "-exclude=*.md, *.bak", "-exclude", "x/*"}, os.Stderr)
	if err != nil || strings.Join(o.exclude, "|") != "*.md|*.bak|x/*" {
		t.Fatalf("exclude = %v err=%v", o.exclude, err)
	}
}

func TestUnresolvedPlaceholders(t *testing.T) {
	in := writeInput(t, "{env}/a={pth}/x\n{env}/b=${HOME} {{ .Name }}\n")
	code, _, stderr := runCmd(t, "-in="+in, "-uri=NONE", "-env=uat")
	if code != 0 || !strings.Contains(stderr, "level=WARN msg=\"unresolved placeholder\" key=uat/a placeholders=pth") ||
		!strings.Contains(stderr, "in.txt:1") || strings.Contains(stderr, "uat/b") {
		t.Fatalf("warning: code=%d stderr=%q", code, stderr)
	}
	code, stdout, stderr := runCmd(t, "-in="+in, "-uri=http://127.0.0.1:1", "-env=uat", "-strict")
	if code != 1 || !strings.Contains(stderr, "level=ERROR") || !strings.Contains(stderr, "nothing written") || stdout != "" {
		t.Fatalf("strict: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestValueValidation(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("bad.json", `{"a": 1,}`)
	write("bad.yaml", "a: 1\n\tb: 2\n")
	// Certain type (include extension): always an error.
	in := write("a.txt", "app/conf=@bad.json\napp/other=@bad.yaml\n")
	code, _, stderr := runCmd(t, "-in="+in, "-uri=NONE")
	if code != 1 || !strings.Contains(stderr, `msg="invalid value" key=app/conf type=json`) ||
		!strings.Contains(stderr, "key=app/other type=yaml") || !strings.Contains(stderr, "a.txt:1 (@") {
		t.Fatalf("certain: code=%d stderr=%q", code, stderr)
	}
	// JSON inside a single value is recognised from its content.
	in = write("b.txt", "app/conf={\"name\": \"x\",}\napp/tmpl={not json}\n")
	code, _, stderr = runCmd(t, "-in="+in, "-uri=NONE")
	if code != 1 || !strings.Contains(stderr, `msg="invalid value" key=app/conf type=json`) || strings.Contains(stderr, "app/tmpl") {
		t.Fatalf("inline json: code=%d stderr=%q", code, stderr)
	}
}

func TestKeyNameChecksAreWarnings(t *testing.T) {
	in := writeInput(t, "app/db_url=db.example.com:5432\napp/http_port=8080\n")
	code, _, stderr := runCmd(t, "-in="+in, "-uri=NONE")
	if code != 0 || !strings.Contains(stderr, `level=WARN msg="value does not match its key name" key=app/db_url`) || strings.Contains(stderr, "http_port") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if code, _, _ := runCmd(t, "-in="+in, "-uri=NONE", "-strict"); code != 1 {
		t.Fatalf("-strict: code=%d", code)
	}
}

func TestVaultReferencesWithoutVault(t *testing.T) {
	t.Setenv("VAULT_ADDR", "")
	in := writeInput(t, "app/runner=#vaultPath secrets/namespaces/example-infra/jobs/runner/register\n")
	code, _, stderr := runCmd(t, "-in="+in, "-uri=NONE")
	if code != 0 || !strings.Contains(stderr, "level=WARN msg=\"Vault references not verified: VAULT_ADDR is not set\" count=1") {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if code, _, _ := runCmd(t, "-in="+in, "-uri=NONE", "-strict"); code != 1 {
		t.Fatalf("-strict: code=%d", code)
	}
	if code, _, stderr := runCmd(t, "-in="+in, "-uri=NONE", "-vault-check=false"); code != 0 || strings.Contains(stderr, "Vault") {
		t.Fatalf("-vault-check=false: code=%d stderr=%q", code, stderr)
	}
}

// Integration: F2C_TEST_VAULT / F2C_TEST_VAULT_TOKEN, see internal/vault.
func TestVaultReferencesIntegration(t *testing.T) {
	addr := os.Getenv("F2C_TEST_VAULT")
	if addr == "" {
		t.Skip("F2C_TEST_VAULT not set")
	}
	token := os.Getenv("F2C_TEST_VAULT_TOKEN")
	t.Setenv("VAULT_ADDR", addr)
	t.Setenv("VAULT_TOKEN", token)
	put := func(p, body string) {
		req, _ := http.NewRequest(http.MethodPost, addr+p, strings.NewReader(body))
		req.Header.Set("X-Vault-Token", token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	put("/v1/sys/mounts/f2c-cmd", `{"type":"kv","options":{"version":"2"}}`) // 400 if it exists: fine
	put("/v1/f2c-cmd/data/bootstrap/keycloak/service_account", `{"data":{"user":"x"}}`)
	in := writeInput(t, "app/ok=#vaultSecret f2c-cmd/bootstrap/keycloak/service_account\n"+
		"app/folder=#vaultPath f2c-cmd/bootstrap\n"+
		"app/typo=#vaultSecret f2c-cmd/bootstrap/keycloak/service_acount\n")
	code, stdout, stderr := runCmd(t, "-in="+in, "-uri=http://127.0.0.1:1")
	if code != 1 || !strings.Contains(stderr, `msg="Vault reference does not exist" ref="#vaultSecret f2c-cmd/bootstrap/keycloak/service_acount"`) ||
		!strings.Contains(stderr, "keys=app/typo") || !strings.Contains(stderr, "nothing written") || stdout != "" ||
		strings.Contains(stderr, "app/ok") || strings.Contains(stderr, "app/folder") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}
