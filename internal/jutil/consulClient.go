package jutil

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

var statRequests, statNewConns int64

// HTTPStats returns the number of HTTP requests sent and how many new
// TCP/TLS connections had to be opened for them.
func HTTPStats() (requests int64, newConns int64) {
	return atomic.LoadInt64(&statRequests), atomic.LoadInt64(&statNewConns)
}

var connTrace = &httptrace.ClientTrace{
	GotConn: func(info httptrace.GotConnInfo) {
		atomic.AddInt64(&statRequests, 1)
		if !info.Reused {
			atomic.AddInt64(&statNewConns, 1)
		}
	},
}

// Consul limits a single transaction to 64 operations and the request
// body to txn_max_req_len (default 512 KiB). Stay safely below both.
const (
	TxnMaxOps   = 64
	TxnMaxBytes = 384 * 1024
)

// sharedHTTPClient is reused for every Consul call so TCP (and TLS)
// connections are kept alive and re-used instead of re-dialled per key.
var sharedHTTPClient = &http.Client{
	Timeout: 60 * time.Second,
	Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
	},
}

// ConsulClient talks to one Consul server over a shared, keep-alive HTTP client.
type ConsulClient struct {
	BaseURI    string
	DataCenter string
	Token      string
	HTTP       *http.Client
}

func NewConsulClient(serverURI string, dataCenter string) *ConsulClient {
	return &ConsulClient{
		BaseURI:    strings.TrimRight(serverURI, "/"),
		DataCenter: dataCenter,
		Token:      os.Getenv("CONSUL_HTTP_TOKEN"),
		HTTP:       sharedHTTPClient,
	}
}

// do executes a request and always drains + closes the body, which is
// required for the underlying connection to be returned to the pool.
func (c *ConsulClient) do(method string, path string, query url.Values, body []byte) (int, http.Header, []byte, error) {
	if query == nil {
		query = url.Values{}
	}
	if c.DataCenter != "" {
		query.Set("dc", c.DataCenter)
	}
	uri := c.BaseURI + path
	if enc := query.Encode(); enc != "" {
		uri += "?" + enc
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, uri, rdr)
	if err != nil {
		return 0, nil, nil, err
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), connTrace))
	if c.Token != "" {
		req.Header.Set("X-Consul-Token", c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, data, err
}

// KVEntry is a decoded Consul KV entry.
type KVEntry struct {
	Key         string
	Value       string
	Flags       uint64
	ModifyIndex uint64
}

// Fingerprint is stored in the Consul "Flags" field of every key
// file2consul writes. Any write that does not go through file2consul
// (UI, `consul kv put`, API without ?flags=) resets Flags to 0 or leaves
// it not matching the value, which is how manual changes are detected
// without keeping a local cache/state file. Never returns 0.
func Fingerprint(val string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(val))
	if f := h.Sum64(); f != 0 {
		return f
	}
	return 1
}

// Managed reports whether the entry was last written by file2consul.
func (e KVEntry) Managed() bool {
	return e.Flags == Fingerprint(e.Value)
}

// GetTree fetches every key below prefix in a single request
// (GET /v1/kv/<prefix>?recurse) including its ModifyIndex.
func (c *ConsulClient) GetTree(prefix string) (map[string]KVEntry, error) {
	q := url.Values{}
	q.Set("recurse", "true")
	status, _, body, err := c.do("GET", "/v1/kv/"+escapeKeyPath(prefix), q, nil)
	if err != nil {
		return nil, err
	}
	out := make(map[string]KVEntry)
	if status == http.StatusNotFound {
		return out, nil // nothing under prefix yet
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("GET kv prefix=%q status=%d body=%s", prefix, status, strings.TrimSpace(string(body)))
	}
	var raw []struct {
		Key         string
		Value       *string
		Flags       uint64
		ModifyIndex uint64
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("decode kv prefix=%q: %v", prefix, err)
	}
	for _, r := range raw {
		val := ""
		if r.Value != nil {
			dec, err := base64.StdEncoding.DecodeString(*r.Value)
			if err != nil {
				return nil, fmt.Errorf("decode value key=%q: %v", r.Key, err)
			}
			val = string(dec)
		}
		out[r.Key] = KVEntry{Key: r.Key, Value: val, Flags: r.Flags, ModifyIndex: r.ModifyIndex}
	}
	return out, nil
}

// KVWrite is one desired write. Index is the ModifyIndex the key had
// when we read it (0 = key must not exist yet). It is used as a
// check-and-set guard so concurrent changes are never silently overwritten.
type KVWrite struct {
	Key   string
	Value string
	Index uint64
}

// TxnResult summarises the outcome of WriteCAS.
type TxnResult struct {
	Written   []string          // keys successfully written
	Conflicts map[string]string // key -> reason (CAS mismatch, ...)
	Requests  int               // number of HTTP transactions sent
}

type txnKV struct {
	Verb  string
	Key   string
	Value string `json:",omitempty"`
	Flags uint64
	Index uint64
}

type txnOp struct {
	KV txnKV
}

type txnResponse struct {
	Errors []struct {
		OpIndex int
		What    string
	}
}

// WriteCAS writes all items using the transaction API (PUT /v1/txn),
// batching up to TxnMaxOps operations per HTTP request. Each op is a
// "cas" against the ModifyIndex we read, so a key changed by someone else
// in the meantime is reported as a conflict instead of being overwritten.
// Consul rolls back a whole transaction when one op fails; conflicting ops
// are removed and the remainder of that batch is retried once.
func (c *ConsulClient) WriteCAS(items []KVWrite) (*TxnResult, error) {
	res := &TxnResult{Conflicts: make(map[string]string)}
	for _, batch := range splitBatches(items) {
		if err := c.writeBatch(batch, res, true); err != nil {
			return res, err
		}
	}
	return res, nil
}

func (c *ConsulClient) writeBatch(batch []KVWrite, res *TxnResult, retry bool) error {
	if len(batch) == 0 {
		return nil
	}
	ops := make([]txnOp, len(batch))
	for i, it := range batch {
		ops[i] = txnOp{KV: txnKV{
			Verb:  "cas",
			Key:   it.Key,
			Value: base64.StdEncoding.EncodeToString([]byte(it.Value)),
			Flags: Fingerprint(it.Value),
			Index: it.Index,
		}}
	}
	payload, err := json.Marshal(ops)
	if err != nil {
		return err
	}
	status, _, body, err := c.do("PUT", "/v1/txn", nil, payload)
	res.Requests++
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
		for _, it := range batch {
			res.Written = append(res.Written, it.Key)
		}
		return nil
	case http.StatusConflict:
		var tr txnResponse
		if err := json.Unmarshal(body, &tr); err != nil {
			return fmt.Errorf("txn rolled back, cannot decode errors: %s", strings.TrimSpace(string(body)))
		}
		failed := make(map[int]bool)
		for _, e := range tr.Errors {
			if e.OpIndex >= 0 && e.OpIndex < len(batch) {
				failed[e.OpIndex] = true
				res.Conflicts[batch[e.OpIndex].Key] = e.What + " (changed in Consul while running; re-run to apply)"
			}
		}
		if !retry || len(failed) == 0 {
			// Nothing we can isolate: report the whole batch as failed.
			for i, it := range batch {
				if !failed[i] {
					res.Conflicts[it.Key] = "transaction rolled back"
				}
			}
			return nil
		}
		rest := make([]KVWrite, 0, len(batch)-len(failed))
		for i, it := range batch {
			if !failed[i] {
				rest = append(rest, it)
			}
		}
		return c.writeBatch(rest, res, false)
	default:
		return fmt.Errorf("txn status=%d body=%s", status, strings.TrimSpace(string(body)))
	}
}

// splitBatches groups writes so each transaction respects both the
// operation count and request size limits of Consul.
func splitBatches(items []KVWrite) [][]KVWrite {
	var out [][]KVWrite
	var cur []KVWrite
	size := 0
	for _, it := range items {
		// base64 overhead + JSON framing
		opSize := len(it.Key) + base64.StdEncoding.EncodedLen(len(it.Value)) + 64
		if len(cur) > 0 && (len(cur) >= TxnMaxOps || size+opSize > TxnMaxBytes) {
			out = append(out, cur)
			cur = nil
			size = 0
		}
		cur = append(cur, it)
		size += opSize
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// escapeKeyPath escapes each path segment of a key but keeps the slashes.
func escapeKeyPath(key string) string {
	parts := strings.Split(key, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// CommonKeyPrefix returns the longest common prefix of all keys, cut back
// to the last "/" so it is a folder. Used to limit the recursive read.
func CommonKeyPrefix(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	prefix := keys[0]
	for _, k := range keys[1:] {
		for !strings.HasPrefix(k, prefix) {
			prefix = prefix[:len(prefix)-1]
			if prefix == "" {
				return ""
			}
		}
	}
	if i := strings.LastIndex(prefix, "/"); i >= 0 {
		return prefix[:i+1]
	}
	return ""
}
