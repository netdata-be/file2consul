package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/netdata-be/file2consul/internal/consul"
)

func TestParseRetention(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "90d": 90 * 24 * time.Hour, "12h": 12 * time.Hour} {
		if got, err := parseRetention(in); err != nil || got != want {
			t.Errorf("%q: got %v %v", in, got, err)
		}
	}
	for _, bad := range []string{"0d", "-1d", "xd", "soon", "-5m"} {
		if _, err := parseRetention(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestBuildAuditRecord(t *testing.T) {
	t.Setenv("GITLAB_USER_LOGIN", "jdoe")
	t.Setenv("CI_COMMIT_SHA", "abc123")
	t.Setenv("CI_PIPELINE_URL", "https://gitlab.example/p/1")
	now := time.Date(2026, 11, 27, 15, 40, 12, 0, time.UTC)
	plan := []change{
		{kind: kindUpdate, key: "app/a", old: "secret-old", new: "secret-new"},
		{kind: kindDrift, key: "app/b"},
		{kind: kindDelete, key: "app/c"},
		{kind: kindAdd, key: "app/d"},
	}
	res := &consul.Result{
		Written:     []string{"app/a", "app/b", "app/c"},
		Conflicts:   map[string]string{"app/d": "index is stale"},
		ModifyIndex: map[string]uint64{"app/a": 101, "app/b": 102},
	}
	rec := buildAuditRecord(now, "http://consul:8500", "app/", "uat", plan, res)
	if rec.User != "jdoe" || rec.Commit != "abc123" || rec.Time != "2026-11-27T15:40:12Z" || rec.Env != "uat" {
		t.Fatalf("record = %+v", rec)
	}
	want := []auditChange{
		{Key: "app/a", Action: "config changed", Result: "written", ModifyIndex: 101},
		{Key: "app/b", Action: "drift restored", Result: "written", ModifyIndex: 102},
		{Key: "app/c", Action: "pruned", Result: "deleted"},
		{Key: "app/d", Action: "added", Result: "conflict: index is stale"},
	}
	for i, w := range want {
		if rec.Changes[i] != w {
			t.Errorf("change %d = %+v, want %+v", i, rec.Changes[i], w)
		}
	}
	if data := string(encodeAudit(rec)); strings.Contains(data, "secret") {
		t.Fatalf("values must not be stored: %s", data)
	}
}

func TestEncodeAuditTruncates(t *testing.T) {
	rec := auditRecord{}
	for range 20000 {
		rec.Changes = append(rec.Changes, auditChange{Key: strings.Repeat("k", 40), Action: "added", Result: "written"})
	}
	data := encodeAudit(rec)
	var back auditRecord
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if len(data) > maxAuditBytes || back.Truncated == 0 || len(back.Changes)+back.Truncated != 20000 {
		t.Fatalf("size=%d truncated=%d kept=%d", len(data), back.Truncated, len(back.Changes))
	}
}

func TestAuditFlagDefaults(t *testing.T) {
	in := writeInput(t, "k=v")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{}, ""},
		{[]string{"-gitlab"}, DefaultAuditPrefix},
		{[]string{"-gitlab", "-audit-prefix=NONE"}, ""},
		{[]string{"-audit-prefix=ops/audit"}, "ops/audit/"},
	} {
		o, err := parseArgs(append([]string{"-in=" + in}, tc.args...), os.Stderr)
		if err != nil || o.auditPrefix != tc.want {
			t.Errorf("%v: prefix=%q err=%v, want %q", tc.args, o.auditPrefix, err, tc.want)
		}
	}
}

// Integration: set F2C_TEST_CONSUL to run against a real Consul.
func TestAuditIntegration(t *testing.T) {
	uri := os.Getenv("F2C_TEST_CONSUL")
	if uri == "" {
		t.Skip("F2C_TEST_CONSUL not set")
	}
	t.Setenv("GITLAB_USER_LOGIN", "tester")
	t.Setenv("CI_JOB_ID", "42")
	t.Setenv("CI_PIPELINE_ID", "1234")
	t.Setenv("CI_COMMIT_SHA", "0123456789abcdef0123456789abcdef01234567")
	c := consul.NewClient(uri, "")
	req, _ := http.NewRequest(http.MethodDelete, uri+"/v1/kv/auditit?recurse=true", nil)
	http.DefaultClient.Do(req)

	// An old run record that -audit-keep must remove. The audit prefix is
	// inside -prefix, so this also proves audit keys are never pruned.
	old := "auditit/audit/runs/" + time.Now().Add(-48*time.Hour).UTC().Format(auditTimeLayout) + "_job1_0"
	if err := c.Create(old, "{}"); err != nil {
		t.Fatal(err)
	}
	in := writeInput(t, "auditit/app/k=secret-value")
	args := []string{"-in=" + in, "-uri=" + uri, "-prefix=auditit/", "-prune",
		"-audit-prefix=auditit/audit/", "-audit-keep=24h", "-nocolor"}
	code, stdout, stderr := runCmd(t, args...)
	if code != 0 || !strings.Contains(stdout, "Audit record: auditit/audit/runs/") || strings.Contains(stdout, "PRUNE") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	runs, _ := c.ListKeys("auditit/audit/runs/")
	if len(runs) != 1 || runs[0] == old || !strings.Contains(runs[0], "_job42_") {
		t.Fatalf("run records = %v", runs)
	}
	tree, _ := c.GetTree(runs[0])
	var rec auditRecord
	if err := json.Unmarshal([]byte(tree[runs[0]].Value), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.User != "tester" || rec.PipelineID != "1234" || rec.JobID != "42" || len(rec.Changes) != 1 ||
		rec.Changes[0].Key != "auditit/app/k" || rec.Changes[0].ModifyIndex == 0 {
		t.Fatalf("record = %+v", rec)
	}
	if strings.Contains(tree[runs[0]].Value, "secret-value") {
		t.Fatal("value leaked into audit record")
	}
	idx, _ := lastWriters(c, "auditit/audit/", "auditit/", []string{"auditit/app/k"})
	if e := idx["auditit/app/k"]; e.PipelineID != "1234" || e.Record != runs[0] || e.ModifyIndex != rec.Changes[0].ModifyIndex {
		t.Fatalf("index entry = %+v", e)
	}

	// No changes: no new record.
	if code, stdout, _ := runCmd(t, args...); code != 0 || strings.Contains(stdout, "Audit record") {
		t.Fatalf("second run: code=%d stdout=%q", code, stdout)
	}

	// Manual edit: the output names the pipeline that wrote the value and
	// says it was changed outside file2consul afterwards.
	req, _ = http.NewRequest(http.MethodPut, uri+"/v1/kv/auditit/app/k", strings.NewReader("manual"))
	http.DefaultClient.Do(req)
	code, stdout, _ = runCmd(t, append(args, "-dryrun")...)
	if code != 0 || !strings.Contains(stdout, "Last written by (1 changed key(s))") ||
		!strings.Contains(stdout, "by tester, pipeline 1234, commit 01234567, job 42") ||
		!strings.Contains(stdout, "changed outside file2consul afterwards") {
		t.Fatalf("third run: code=%d stdout=%q", code, stdout)
	}
}
