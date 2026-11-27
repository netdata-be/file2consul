package consul

import (
	"os"
	"testing"
)

// Integration test: set F2C_TEST_CONSUL=http://127.0.0.1:8500 to run.
func TestWriteCASConflictAndBatching(t *testing.T) {
	uri := os.Getenv("F2C_TEST_CONSUL")
	if uri == "" {
		t.Skip("F2C_TEST_CONSUL not set")
	}
	c := NewClient(uri, "")
	var items []Op
	for i := range 150 {
		items = append(items, Op{Key: "f2ctest/k" + string(rune('a'+i%26)) + string(rune('0'+i/26)), Value: "v"})
	}
	res, err := c.WriteCAS(items)
	if err != nil || len(res.Written) != 150 || res.Requests != 3 {
		t.Fatalf("batch write: err=%v written=%d requests=%d conflicts=%v", err, len(res.Written), res.Requests, res.Conflicts)
	}
	tree, err := c.GetTree("f2ctest/")
	if err != nil || len(tree) != 150 {
		t.Fatalf("GetTree: err=%v n=%d", err, len(tree))
	}
	if !tree["f2ctest/ka0"].Managed() {
		t.Fatalf("expected fingerprint on written key")
	}
	// Stale index for one key, valid for another: one conflict, one write.
	stale := Op{Key: "f2ctest/ka0", Value: "x", Index: tree["f2ctest/ka0"].ModifyIndex - 1}
	good := Op{Key: "f2ctest/kb0", Value: "y", Index: tree["f2ctest/kb0"].ModifyIndex}
	res, err = c.WriteCAS([]Op{stale, good})
	if err != nil || len(res.Written) != 1 || res.Written[0] != good.Key || res.Conflicts[stale.Key] == "" {
		t.Fatalf("cas: err=%v written=%v conflicts=%v", err, res.Written, res.Conflicts)
	}
	t.Logf("conflict reason: %s", res.Conflicts[stale.Key])
}

func TestCommonKeyPrefix(t *testing.T) {
	if p := CommonKeyPrefix([]string{"PROD/a/b", "PROD/a/c", "PROD/x"}); p != "PROD/" {
		t.Fatalf("got %q", p)
	}
	if p := CommonKeyPrefix([]string{"a", "b"}); p != "" {
		t.Fatalf("got %q", p)
	}
}
