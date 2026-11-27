package consul

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

func integrationURI(t *testing.T) string {
	t.Helper()
	uri := os.Getenv("F2C_TEST_CONSUL")
	if uri == "" {
		t.Skip("F2C_TEST_CONSUL not set")
	}
	return uri
}

// Integration test: set F2C_TEST_CONSUL=http://127.0.0.1:8500 to run.
func TestWriteCASConflictAndBatching(t *testing.T) {
	c := NewClient(integrationURI(t), "")
	var items []Op
	for i := range 150 {
		items = append(items, Op{Key: "f2ctest/k" + string(rune('a'+i%26)) + string(rune('0'+i/26)), Value: "v"})
	}
	res, err := c.WriteCAS(items)
	if err != nil || len(res.Written) != 150 || res.Requests != 2 { // 128 + 22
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

// Integration: a value too large for a transaction (base64 + JSON > 512 KiB)
// is written with a single KV PUT.
func TestWriteCASLargeValue(t *testing.T) {
	c := NewClient(integrationURI(t), "")
	big := strings.Repeat("0123456789abcdef", 400*1024/16) // 400 KiB raw, ~533 KiB in a txn
	res, err := c.WriteCAS([]Op{{Key: "f2ctest/big", Value: big}, {Key: "f2ctest/small", Value: "s"}})
	if err != nil || len(res.Written) != 2 || len(res.Conflicts) != 0 {
		t.Fatalf("err=%v written=%v conflicts=%v", err, res.Written, res.Conflicts)
	}
	tree, err := c.GetTree("f2ctest/big")
	if err != nil || tree["f2ctest/big"].Value != big || !tree["f2ctest/big"].Managed() {
		t.Fatalf("big value not stored correctly: err=%v len=%d", err, len(tree["f2ctest/big"].Value))
	}
	// Stale CAS on the single-PUT path is a conflict, not an error.
	res, err = c.WriteCAS([]Op{{Key: "f2ctest/big", Value: big + "x", Index: 1}})
	if err != nil || len(res.Conflicts) != 1 {
		t.Fatalf("expected conflict: err=%v res=%+v", err, res)
	}
}

// fakeConsul enforces small transaction limits and answers like Consul.
type fakeConsul struct {
	maxOps, maxBytes int
	mu               sync.Mutex
	kv               map[string]string
	txnCalls         []int // ops per accepted or rejected call
}

func (f *fakeConsul) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/v1/txn":
		var ops []txnOp
		if len(body) > f.maxBytes {
			f.txnCalls = append(f.txnCalls, -1)
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			fmt.Fprintf(w, "Request body(%d bytes) too large, max size: %d bytes. See https://...", len(body), f.maxBytes)
			return
		}
		json.Unmarshal(body, &ops)
		f.txnCalls = append(f.txnCalls, len(ops))
		if len(ops) > f.maxOps {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			fmt.Fprintf(w, "Transaction contains too many operations (%d > %d)", len(ops), f.maxOps)
			return
		}
		for _, op := range ops {
			f.kv[op.KV.Key] = op.KV.Value
		}
		fmt.Fprint(w, `{"Results":[]}`)
	case strings.HasPrefix(r.URL.Path, "/v1/kv/") && r.Method == http.MethodPut:
		f.kv[strings.TrimPrefix(r.URL.Path, "/v1/kv/")] = string(body)
		fmt.Fprint(w, "true")
	default:
		http.NotFound(w, r)
	}
}

func TestWriteCASAdaptsToServerLimits(t *testing.T) {
	fake := &fakeConsul{maxOps: 5, maxBytes: 1200, kv: map[string]string{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	c := NewClient(srv.URL, "")
	var items []Op
	for i := range 12 {
		items = append(items, Op{Key: fmt.Sprintf("k%02d", i), Value: "v"})
	}
	items = append(items, Op{Key: "huge", Value: strings.Repeat("x", 2000)}) // > maxBytes on its own
	res, err := c.WriteCAS(items)
	if err != nil || len(res.Written) != 13 || len(res.Conflicts) != 0 {
		t.Fatalf("err=%v written=%d conflicts=%v", err, len(res.Written), res.Conflicts)
	}
	if c.TxnMaxOps != 5 || c.TxnMaxBytes != 1200 {
		t.Fatalf("limits not adopted: ops=%d bytes=%d", c.TxnMaxOps, c.TxnMaxBytes)
	}
	if len(fake.kv) != 13 || fake.kv["huge"] != strings.Repeat("x", 2000) {
		t.Fatalf("stored %d keys", len(fake.kv))
	}
	t.Logf("txn calls (ops per call, -1 = too large): %v, total requests %d", fake.txnCalls, res.Requests)
}

func TestBatchLen(t *testing.T) {
	c := &Client{TxnMaxOps: 3, TxnMaxBytes: 2 + 10 + 1 + 10}
	enc := [][]byte{make([]byte, 10), make([]byte, 10), make([]byte, 10)}
	if n := c.batchLen(enc); n != 2 {
		t.Fatalf("size limit: got %d", n)
	}
	c.TxnMaxBytes = 1 << 20
	if n := c.batchLen(append(enc, enc...)); n != 3 {
		t.Fatalf("ops limit: got %d", n)
	}
	c.TxnMaxBytes = 5
	if n := c.batchLen(enc); n != 0 {
		t.Fatalf("oversized first op: got %d", n)
	}
}
