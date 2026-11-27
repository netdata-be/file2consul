package main

import (
	"encoding/json"
	"fmt"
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
	hist, _ := keyHistories(c, "auditit/audit/", "auditit/", []string{"auditit/app/k"})
	if h := hist["auditit/app/k"]; len(h) != 1 || h[0].PipelineID != "1234" || h[0].Record != runs[0] ||
		h[0].ModifyIndex != rec.Changes[0].ModifyIndex || h[0].Action != "added" {
		t.Fatalf("history = %+v", h)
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
	if code != 0 || !strings.Contains(stdout, "Audit trail (1 changed key(s))") ||
		!strings.Contains(stdout, "added by tester, pipeline 1234, commit 01234567, job 42") ||
		!strings.Contains(stdout, "changed outside file2consul after the last entry") {
		t.Fatalf("third run: code=%d stdout=%q", code, stdout)
	}

	// History: each real change prepends an entry, capped by -audit-history.
	for i, val := range []string{"v2", "v3", "v4"} {
		t.Setenv("CI_PIPELINE_ID", fmt.Sprint(2000+i))
		in := writeInput(t, "auditit/app/k="+val)
		hargs := append([]string{"-in=" + in}, args[1:]...)
		if code, stdout, stderr := runCmd(t, append(hargs, "-audit-history=3")...); code != 0 {
			t.Fatalf("history run %d: code=%d stdout=%q stderr=%q", i, code, stdout, stderr)
		}
	}
	hist, _ = keyHistories(c, "auditit/audit/", "auditit/", []string{"auditit/app/k"})
	h := hist["auditit/app/k"]
	if len(h) != 3 || h[0].PipelineID != "2002" || h[1].PipelineID != "2001" || h[2].PipelineID != "2000" {
		t.Fatalf("history after 3 changes, cap 3 = %+v", h)
	}
	if h[0].Value == nil || *h[0].Value != "v4" || h[2].Value == nil || *h[2].Value != "v2" {
		t.Fatalf("values not stored in history: %+v", h)
	}
}

func TestParseHistoryReadsOldSingleEntry(t *testing.T) {
	old := `{"time":"2026-11-27T15:40:51Z","user":"jdoe","action":"added","record":"r"}`
	if h := parseHistory(old); len(h) != 1 || h[0].User != "jdoe" {
		t.Fatalf("single entry: %+v", h)
	}
	list := `[{"time":"t2","action":"config changed"},{"time":"t1","action":"added"}]`
	if h := parseHistory(list); len(h) != 2 || h[0].Time != "t2" {
		t.Fatalf("list: %+v", h)
	}
	if h := parseHistory("garbage"); h != nil {
		t.Fatalf("garbage: %+v", h)
	}
}

func TestCapHistoryDropsOldestValuesFirst(t *testing.T) {
	big := strings.Repeat("x", 200*1024)
	var h []keyIndexEntry
	for i := range 4 {
		v := big
		h = append(h, keyIndexEntry{Time: fmt.Sprint(i), Action: "config changed", Value: &v})
	}
	var back []keyIndexEntry
	data := capHistory(h)
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if len(data) > maxAuditBytes || len(back) != 4 {
		t.Fatalf("size=%d entries=%d", len(data), len(back))
	}
	// Newest values kept, oldest dropped and marked.
	if back[0].Value == nil || back[1].Value == nil || back[3].Value != nil || !back[3].ValueDropped {
		t.Fatalf("got %+v", back)
	}
}

// Integration: a run waits for (and reports) a lock held by another run.
func TestLockIntegration(t *testing.T) {
	uri := os.Getenv("F2C_TEST_CONSUL")
	if uri == "" {
		t.Skip("F2C_TEST_CONSUL not set")
	}
	c := consul.NewClient(uri, "")
	holder, err := c.AcquireLock("locktest/locks/locktest/app/", consul.WriteLock, "other pipeline 999", time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	in := writeInput(t, "locktest/app/k=v")
	args := []string{"-in=" + in, "-uri=" + uri, "-prefix=locktest/app/", "-lock-prefix=locktest/locks/", "-dryrun", "-nocolor"}
	code, stdout, stderr := runCmd(t, append(args, "-lock-timeout=2s")...)
	if code != 1 || !strings.Contains(stderr, `msg="waiting for Consul lock"`) || !strings.Contains(stderr, `by="other pipeline 999"`) ||
		!strings.Contains(stderr, "timed out") || strings.Contains(stdout, "Plan:") {
		t.Fatalf("while locked: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	holder.Release()
	if code, stdout, stderr := runCmd(t, args...); code != 0 || !strings.Contains(stdout, "Plan:") {
		t.Fatalf("after release: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// Integration: a key whose @include file is missing is not pruned.
func TestSkippedIncludeNotPruned(t *testing.T) {
	uri := os.Getenv("F2C_TEST_CONSUL")
	if uri == "" {
		t.Skip("F2C_TEST_CONSUL not set")
	}
	c := consul.NewClient(uri, "")
	req, _ := http.NewRequest(http.MethodDelete, uri+"/v1/kv/skiptest?recurse=true", nil)
	http.DefaultClient.Do(req)
	if _, err := c.WriteCAS([]consul.Op{{Key: "skiptest/bucket", Value: "existing"}, {Key: "skiptest/stale", Value: "x"}}); err != nil {
		t.Fatal(err)
	}
	in := writeInput(t, "skiptest/bucket=@bucket_config.json\nskiptest/ok=1\n")
	code, stdout, stderr := runCmd(t, "-in="+in, "-uri="+uri, "-prefix=skiptest/", "-prune", "-nocolor")
	if code != 0 || !strings.Contains(stdout, "PRUNE") || strings.Contains(stdout, "skiptest/bucket") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	tree, _ := c.GetTree("skiptest/")
	if tree["skiptest/bucket"].Value != "existing" || tree["skiptest/ok"].Value != "1" {
		t.Fatalf("tree = %+v", tree)
	}
	if _, pruned := tree["skiptest/stale"]; pruned {
		t.Fatal("stale key should have been pruned")
	}
}

// Integration: -prune-dry-run writes changes but only shows deletes.
func TestPruneDryRunIntegration(t *testing.T) {
	uri := os.Getenv("F2C_TEST_CONSUL")
	if uri == "" {
		t.Skip("F2C_TEST_CONSUL not set")
	}
	c := consul.NewClient(uri, "")
	req, _ := http.NewRequest(http.MethodDelete, uri+"/v1/kv/prunedry?recurse=true", nil)
	http.DefaultClient.Do(req)
	if _, err := c.WriteCAS([]consul.Op{{Key: "prunedry/app/changed", Value: "old"}, {Key: "prunedry/app/stale", Value: "keep me"}}); err != nil {
		t.Fatal(err)
	}
	in := writeInput(t, "prunedry/app/changed=new\n")
	code, stdout, stderr := runCmd(t, "-in="+in, "-uri="+uri, "-prefix=prunedry/app/", "-prune-dry-run",
		"-audit-prefix=prunedry/audit/", "-nocolor")
	if code != 0 || !strings.Contains(stdout, "[ PRUNE ] prunedry/app/stale") || !strings.Contains(stdout, "not deleted (-prune-dry-run)") ||
		!strings.Contains(stdout, "1 would be deleted (-prune-dry-run)") || !strings.Contains(stdout, "Wrote 1 keys") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	tree, _ := c.GetTree("prunedry/app/")
	if tree["prunedry/app/changed"].Value != "new" || tree["prunedry/app/stale"].Value != "keep me" {
		t.Fatalf("tree = %+v", tree)
	}
	hist, _ := keyHistories(c, "prunedry/audit/", "prunedry/app/", []string{"prunedry/app/stale", "prunedry/app/changed"})
	if len(hist["prunedry/app/stale"]) != 0 || len(hist["prunedry/app/changed"]) != 1 {
		t.Fatalf("audit should only record the written key: %+v", hist)
	}
}
