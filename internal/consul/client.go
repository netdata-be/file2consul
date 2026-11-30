package consul

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/netdata-be/file2consul/internal/httpx"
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

// Default transaction limits of current Consul versions: 128 operations
// per transaction and a request body of at most txn_max_req_len
// (default 512 KiB). Older versions allow only 64 operations and a server
// can be configured with a smaller body limit; when Consul rejects a
// request with 413 the client adopts the limit from the error message.
const (
	DefaultTxnMaxOps   = 128
	DefaultTxnMaxBytes = 512 * 1024
)

// OnRetry, if set, is called before a transient failure (network error,
// 429, 5xx) of an idempotent request is retried.
var OnRetry func(method, url string, err error, wait time.Duration, attempt, attempts int)

var (
	sharedOnce sync.Once
	sharedHTTP *http.Client
	sharedErr  error
)

// sharedHTTPClient is reused for every Consul call so TCP (and TLS)
// connections are kept alive and re-used instead of re-dialled per key.
// TLS settings come from CONSUL_CACERT / CONSUL_HTTP_SSL_VERIFY.
func sharedHTTPClient() (*http.Client, error) {
	sharedOnce.Do(func() {
		sharedHTTP, sharedErr = httpx.NewClient(httpx.Options{
			TLS: httpx.ConsulTLSFromEnv(),
			Warn: func(method, url string, err error, wait time.Duration, attempt, attempts int) {
				if OnRetry != nil {
					OnRetry(method, url, err, wait, attempt, attempts)
				}
			},
		})
	})
	return sharedHTTP, sharedErr
}

// Client talks to one Consul server over a shared, keep-alive HTTP client.
type Client struct {
	BaseURI    string
	DataCenter string
	Token      string
	HTTP       *http.Client

	TxnMaxOps   int // operations per transaction
	TxnMaxBytes int // request body size per transaction

	initErr error
}

// NewClient returns a client for serverURI with the token from
// CONSUL_HTTP_TOKEN. Invalid TLS settings are reported by the first request.
func NewClient(serverURI string, dataCenter string) *Client {
	h, err := sharedHTTPClient()
	return &Client{
		BaseURI:    strings.TrimRight(serverURI, "/"),
		DataCenter: dataCenter,
		Token:      os.Getenv("CONSUL_HTTP_TOKEN"),
		HTTP:       h,

		TxnMaxOps:   DefaultTxnMaxOps,
		TxnMaxBytes: DefaultTxnMaxBytes,
		initErr:     err,
	}
}

// StatusError is a Consul answer with an unexpected HTTP status.
type StatusError struct {
	What   string
	Status int
	Body   string
}

func (e *StatusError) Error() string {
	msg := fmt.Sprintf("%s status=%d body=%s", e.What, e.Status, e.Body)
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		msg += " (the Consul token, CONSUL_HTTP_TOKEN, is missing or its ACL policy does not allow this)"
	}
	return msg
}

// do executes a request and always drains + closes the body, which is
// required for the underlying connection to be returned to the pool.
func (c *Client) do(method string, path string, query url.Values, body []byte) (int, http.Header, []byte, error) {
	return c.doReq(method, path, query, body, false)
}

// doReq is do with idempotent marking a request (e.g. a read-only
// transaction) as safe to retry.
func (c *Client) doReq(method string, path string, query url.Values, body []byte, idempotent bool) (int, http.Header, []byte, error) {
	if c.initErr != nil {
		return 0, nil, nil, fmt.Errorf("Consul TLS settings: %w", c.initErr)
	}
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
	if idempotent {
		req = httpx.Idempotent(req)
	}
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

// Entry is a decoded Consul KV entry.
type Entry struct {
	Key         string
	Value       string
	Flags       uint64
	ModifyIndex uint64
	Session     string // session holding the key as a lock, if any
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
func (e Entry) Managed() bool {
	return e.Flags == Fingerprint(e.Value)
}

// GetTree fetches every key below prefix in a single request
// (GET /v1/kv/<prefix>?recurse) including its ModifyIndex.
func (c *Client) GetTree(prefix string) (map[string]Entry, error) {
	out := make(map[string]Entry)
	return out, c.get(prefix, true, out)
}

// GetKeys fetches the given keys, in as few transactions as possible.
// Keys that do not exist are absent from the result.
func (c *Client) GetKeys(keys []string) (map[string]Entry, error) {
	trees, err := c.GetTrees(keys)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Entry, len(keys))
	for _, k := range keys {
		if e, ok := trees[k]; ok {
			out[k] = e
		}
	}
	return out, nil
}

// GetTrees reads every key below each prefix (Consul prefixes are plain
// string prefixes) with read-only transactions of up to TxnMaxOps
// "get-tree" operations. A single prefix is read with one GET.
func (c *Client) GetTrees(prefixes []string) (map[string]Entry, error) {
	out := make(map[string]Entry)
	if len(prefixes) == 1 {
		return out, c.get(prefixes[0], true, out)
	}
	limit := max(c.TxnMaxOps, 1)
	for start := 0; start < len(prefixes); start += limit {
		chunk := prefixes[start:min(start+limit, len(prefixes))]
		ops := make([]txnOp, len(chunk))
		for i, p := range chunk {
			ops[i] = txnOp{KV: txnKV{Verb: "get-tree", Key: p}}
		}
		body, _ := json.Marshal(ops)
		status, _, resp, err := c.doReq("PUT", "/v1/txn", nil, body, true)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, &StatusError{What: "consul txn get-tree", Status: status, Body: strings.TrimSpace(string(resp))}
		}
		var r struct {
			Results []struct{ KV *rawEntry }
		}
		if err := json.Unmarshal(resp, &r); err != nil {
			return nil, fmt.Errorf("decode txn get-tree: %v", err)
		}
		var raw []rawEntry
		for _, res := range r.Results {
			if res.KV != nil {
				raw = append(raw, *res.KV)
			}
		}
		if err := decodeEntries(raw, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// get reads one key, or with recurse all keys below it, into out.
func (c *Client) get(key string, recurse bool, out map[string]Entry) error {
	q := url.Values{}
	if recurse {
		q.Set("recurse", "true")
	}
	status, _, body, err := c.do("GET", "/v1/kv/"+escapeKeyPath(key), q, nil)
	if err != nil {
		return err
	}
	if status == http.StatusNotFound {
		return nil // key or prefix does not exist yet
	}
	if status != http.StatusOK {
		return &StatusError{What: fmt.Sprintf("GET kv key=%q", key), Status: status, Body: strings.TrimSpace(string(body))}
	}
	var raw []rawEntry
	if err := json.Unmarshal(body, &raw); err != nil {
		return fmt.Errorf("decode kv key=%q: %v", key, err)
	}
	return decodeEntries(raw, out)
}

type rawEntry struct {
	Key         string
	Value       *string
	Flags       uint64
	ModifyIndex uint64
	Session     string
}

func decodeEntries(raw []rawEntry, out map[string]Entry) error {
	for _, r := range raw {
		val := ""
		if r.Value != nil {
			dec, err := base64.StdEncoding.DecodeString(*r.Value)
			if err != nil {
				return fmt.Errorf("decode value key=%q: %v", r.Key, err)
			}
			val = string(dec)
		}
		out[r.Key] = Entry{Key: r.Key, Value: val, Flags: r.Flags, ModifyIndex: r.ModifyIndex, Session: r.Session}
	}
	return nil
}

// Op is one desired write. Index is the ModifyIndex the key had
// when we read it (0 = key must not exist yet). It is used as a
// check-and-set guard so concurrent changes are never silently overwritten.
// With Delete set the key is removed (only if its ModifyIndex still matches).
type Op struct {
	Key    string
	Value  string
	Index  uint64
	Delete bool
	Force  bool // write or delete without check-and-set
}

// Result summarises the outcome of WriteCAS.
type Result struct {
	Written     []string          // keys successfully written or deleted
	Conflicts   map[string]string // key -> reason (CAS mismatch, ...)
	Requests    int               // number of HTTP requests sent
	ModifyIndex map[string]uint64 // new ModifyIndex of written keys, when Consul returns it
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

const conflictHint = " (changed in Consul while running; re-run to apply)"

func encodeOp(op Op) []byte {
	if op.Delete && op.Force {
		b, _ := json.Marshal(txnOp{KV: txnKV{Verb: "delete", Key: op.Key}})
		return b
	}
	if op.Delete {
		b, _ := json.Marshal(txnOp{KV: txnKV{Verb: "delete-cas", Key: op.Key, Index: op.Index}})
		return b
	}
	verb := "cas"
	if op.Force {
		verb = "set"
	}
	b, _ := json.Marshal(txnOp{KV: txnKV{
		Verb:  verb,
		Key:   op.Key,
		Value: base64.StdEncoding.EncodeToString([]byte(op.Value)),
		Flags: Fingerprint(op.Value),
		Index: op.Index,
	}})
	return b
}

// WriteCAS writes all items using the transaction API (PUT /v1/txn), as
// many operations per request as the server limits allow. Each op is a
// "cas" against the ModifyIndex we read, so a key changed by someone else
// in the meantime is reported as a conflict instead of being overwritten.
// Consul rolls back a whole transaction when one op fails; conflicting ops
// are removed and the remainder of that batch is retried once. A value
// too large for any transaction is written with a single check-and-set
// KV PUT instead.
func (c *Client) WriteCAS(items []Op) (*Result, error) {
	res := &Result{Conflicts: make(map[string]string), ModifyIndex: make(map[string]uint64)}
	encoded := make([][]byte, len(items))
	for i, it := range items {
		encoded[i] = encodeOp(it)
	}
	for len(items) > 0 {
		n := c.batchLen(encoded)
		if n == 0 { // first op alone exceeds the transaction size limit
			if err := c.putSingle(items[0], res); err != nil {
				return res, err
			}
			items, encoded = items[1:], encoded[1:]
			continue
		}
		resplit, err := c.writeBatch(items[:n], encoded[:n], res, true)
		if err != nil {
			return res, err
		}
		if resplit {
			continue // limits lowered: build the batch again
		}
		items, encoded = items[n:], encoded[n:]
	}
	return res, nil
}

// batchLen returns how many leading ops fit in one transaction.
func (c *Client) batchLen(encoded [][]byte) int {
	size := 2 // [ ]
	for i, e := range encoded {
		add := len(e)
		if i > 0 {
			add++ // comma
		}
		if i >= c.TxnMaxOps || size+add > c.TxnMaxBytes {
			return i
		}
		size += add
	}
	return len(encoded)
}

var (
	reTooManyOps = regexp.MustCompile(`too many operations \((\d+) > (\d+)\)`)
	reTooLarge   = regexp.MustCompile(`max size: (\d+) bytes`)
)

// adoptLimit lowers the batch limits from a 413 response. It returns
// false when the message holds no lower limit (to avoid looping).
func (c *Client) adoptLimit(body string) bool {
	if m := reTooManyOps.FindStringSubmatch(body); m != nil {
		if n, _ := strconv.Atoi(m[2]); n > 0 && n < c.TxnMaxOps {
			c.TxnMaxOps = n
			return true
		}
	}
	if m := reTooLarge.FindStringSubmatch(body); m != nil {
		if n, _ := strconv.Atoi(m[1]); n > 0 && n < c.TxnMaxBytes {
			c.TxnMaxBytes = n
			return true
		}
	}
	return false
}

func joinOps(encoded [][]byte) []byte {
	return append(append([]byte{'['}, bytes.Join(encoded, []byte{','})...), ']')
}

// writeBatch sends one transaction. resplit is true when the server
// reported lower limits and the batch must be rebuilt.
func (c *Client) writeBatch(batch []Op, encoded [][]byte, res *Result, retry bool) (resplit bool, err error) {
	status, _, body, err := c.do("PUT", "/v1/txn", nil, joinOps(encoded))
	res.Requests++
	if err != nil {
		return false, err
	}
	switch status {
	case http.StatusOK:
		for _, it := range batch {
			res.Written = append(res.Written, it.Key)
		}
		var ok struct {
			Results []struct {
				KV *struct {
					Key         string
					ModifyIndex uint64
				}
			}
		}
		if json.Unmarshal(body, &ok) == nil {
			for _, r := range ok.Results {
				if r.KV != nil {
					res.ModifyIndex[r.KV.Key] = r.KV.ModifyIndex
				}
			}
		}
		return false, nil
	case http.StatusRequestEntityTooLarge:
		if c.adoptLimit(string(body)) {
			return true, nil
		}
		return false, fmt.Errorf("txn rejected: %s", strings.TrimSpace(string(body)))
	case http.StatusConflict:
		var tr txnResponse
		if err := json.Unmarshal(body, &tr); err != nil {
			return false, fmt.Errorf("txn rolled back, cannot decode errors: %s", strings.TrimSpace(string(body)))
		}
		failed := make(map[int]bool)
		for _, e := range tr.Errors {
			if e.OpIndex >= 0 && e.OpIndex < len(batch) {
				failed[e.OpIndex] = true
				res.Conflicts[batch[e.OpIndex].Key] = e.What + conflictHint
			}
		}
		if !retry || len(failed) == 0 {
			// Nothing we can isolate: report the whole batch as failed.
			for i, it := range batch {
				if !failed[i] {
					res.Conflicts[it.Key] = "transaction rolled back"
				}
			}
			return false, nil
		}
		var restOps []Op
		var restEnc [][]byte
		for i := range batch {
			if !failed[i] {
				restOps = append(restOps, batch[i])
				restEnc = append(restEnc, encoded[i])
			}
		}
		if len(restOps) == 0 {
			return false, nil
		}
		return c.writeBatch(restOps, restEnc, res, false)
	default:
		return false, fmt.Errorf("txn status=%d body=%s", status, strings.TrimSpace(string(body)))
	}
}

// putSingle writes one key with PUT /v1/kv/<key>?cas=<index>&flags=<fp>.
// The KV endpoint takes the raw value, so it fits values that are too
// large for a transaction once base64-encoded.
func (c *Client) putSingle(op Op, res *Result) error {
	q := url.Values{}
	q.Set("cas", strconv.FormatUint(op.Index, 10))
	q.Set("flags", strconv.FormatUint(Fingerprint(op.Value), 10))
	status, _, body, err := c.do("PUT", "/v1/kv/"+escapeKeyPath(op.Key), q, []byte(op.Value))
	res.Requests++
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("PUT key=%q status=%d body=%s", op.Key, status, strings.TrimSpace(string(body)))
	}
	if strings.TrimSpace(string(body)) != "true" {
		res.Conflicts[op.Key] = "check-and-set failed" + conflictHint
		return nil
	}
	res.Written = append(res.Written, op.Key)
	return nil
}

// ListKeys returns the key names below prefix (GET /v1/kv/<prefix>?keys).
func (c *Client) ListKeys(prefix string) ([]string, error) {
	q := url.Values{}
	q.Set("keys", "true")
	status, _, body, err := c.do("GET", "/v1/kv/"+escapeKeyPath(prefix), q, nil)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, &StatusError{What: fmt.Sprintf("GET kv keys prefix=%q", prefix), Status: status, Body: strings.TrimSpace(string(body))}
	}
	var keys []string
	if err := json.Unmarshal(body, &keys); err != nil {
		return nil, fmt.Errorf("decode keys prefix=%q: %v", prefix, err)
	}
	return keys, nil
}

// Datacenter returns the datacenter the client reads from: DataCenter when
// set, else the datacenter of the agent (GET /v1/agent/self, needs
// agent:read), else the nearest one (GET /v1/catalog/datacenters, sorted
// by round trip time, no ACL needed).
func (c *Client) Datacenter() (string, error) {
	if c.DataCenter != "" {
		return c.DataCenter, nil
	}
	status, _, body, err := c.do("GET", "/v1/agent/self", nil, nil)
	if err == nil && status == http.StatusOK {
		var self struct{ Config struct{ Datacenter string } }
		if json.Unmarshal(body, &self) == nil && self.Config.Datacenter != "" {
			return self.Config.Datacenter, nil
		}
	}
	status, _, body, err = c.do("GET", "/v1/catalog/datacenters", nil, nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", &StatusError{What: "GET catalog datacenters", Status: status, Body: strings.TrimSpace(string(body))}
	}
	var dcs []string
	if err := json.Unmarshal(body, &dcs); err != nil {
		return "", fmt.Errorf("decode datacenters: %v", err)
	}
	if len(dcs) == 0 {
		return "", fmt.Errorf("Consul returned no datacenters")
	}
	return dcs[0], nil
}

// Create writes a new key; it fails with an error if the key exists.
func (c *Client) Create(key string, value string) error {
	res := &Result{Conflicts: make(map[string]string)}
	if err := c.putSingle(Op{Key: key, Value: value, Index: 0}, res); err != nil {
		return err
	}
	if len(res.Conflicts) > 0 {
		return fmt.Errorf("key %q already exists", key)
	}
	return nil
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
