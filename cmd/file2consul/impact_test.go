package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/netdata-be/file2consul/internal/consul"
)

func TestComputeImpact(t *testing.T) {
	current := map[string]consul.Entry{
		"app/services/mq/host": {Value: "old"},
		"app/services/mq/port": {Value: "5672"},
		"app/shared/tag":       {Value: "1.0"},
		"app/a/mq":             {Value: "#includeConsulKey app/services/mq"},
		"app/b/mq":             {Value: "#includeConsulKey app/services/mq"},
		"app/b/tag":            {Value: "#includeConsulKey app/shared/tag"},
		"app/c/enabled":        {Value: "true"},
		"app/gone":             {Value: "x"},
	}
	desired := map[string]string{}
	for k, e := range current {
		desired[k] = e.Value
	}
	desired["app/services/mq/host"] = "new"
	desired["app/shared/tag"] = "2.0"
	desired["app/c/enabled"] = "false"
	delete(desired, "app/gone")
	plan := buildPlan(desired, current, "app/", true)

	groups, total, err := computeImpact(desired, current, plan, "app/", nil)
	if err != nil {
		t.Fatal(err)
	}
	// host: services, a, b (3); tag: shared, b/tag via a leaf include (2); enabled (1); gone (1)
	if total != 7 {
		t.Errorf("total = %d, want 7", total)
	}
	got := map[string]int{}
	for _, g := range groups {
		got[g.cause] = len(g.changes)
	}
	want := map[string]int{"app/services/mq/host": 3, "app/shared/tag": 2, "app/c/enabled": 1, "app/gone": 1}
	for k, n := range want {
		if got[k] != n {
			t.Errorf("cause %s: %d values, want %d (all: %v)", k, got[k], n, got)
		}
	}
	var buf bytes.Buffer
	printImpact(&buf, groups, total, "app/")
	for _, s := range []string{"7 value(s) change", "~ services/mq/host  -> 3 value(s)", `a/mq/host: "old" -> "new"`, "gone: \"x\" -> (absent)"} {
		if !strings.Contains(buf.String(), s) {
			t.Errorf("output does not contain %q:\n%s", s, buf.String())
		}
	}
	if md := impactMarkdown(groups, total, "app/"); !strings.Contains(md, "| `services/mq/host` | 3 |") {
		t.Errorf("markdown:\n%s", md)
	}
}

func TestComputeImpactNoChanges(t *testing.T) {
	current := map[string]consul.Entry{"app/x": {Value: "1", Flags: consul.Fingerprint("1")}}
	groups, total, err := computeImpact(map[string]string{"app/x": "1"}, current, buildPlan(map[string]string{"app/x": "1"}, current, "app/", false), "app/", nil)
	if err != nil || total != 0 || len(groups) != 0 {
		t.Errorf("groups=%v total=%d err=%v", groups, total, err)
	}
}
