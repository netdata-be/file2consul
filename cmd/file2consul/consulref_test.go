package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/netdata-be/file2consul/internal/cli"
	"github.com/netdata-be/file2consul/internal/consul"
)

func TestConsulRefsParsing(t *testing.T) {
	cases := map[string][]consulRef{
		"#includeConsulKey customers/acme/config/uat":             {{"k", "customers/acme/config/uat"}},
		"# comment\n  #includeConsulKey /app/folder/ extra words": {{"k", "app/folder"}},
		`["#includeConsulKey a/b", "plain"]`:                      {{"k", "a/b"}},
		"#includeConsulKeyX nope":                                 nil,
		// invalid values (reported by checkInput) give no references
		"#includeConsulKey a\nother": nil,
		"#includeConsulKey":          nil,
	}
	for v, want := range cases {
		if got := consulRefs("k", v); !reflect.DeepEqual(got, want) {
			t.Errorf("consulRefs(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestRefLoops(t *testing.T) {
	desired := map[string]string{"a": "", "b": "", "c": "", "d": ""}
	refs := []consulRef{{"a", "b"}, {"b", "c"}, {"c", "a"}, {"d", "a"}, {"d", "outside"}}
	loops := refLoops(refs, desired)
	if len(loops) != 1 || strings.Join(loops[0], "->") != "a->b->c->a" {
		t.Fatalf("loops = %v", loops)
	}
}

func TestConsulRefPermissionDenied(t *testing.T) {
	// A Consul that denies reading the referenced folder (ACL).
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte("Permission denied"))
	}))
	defer srv.Close()
	var buf bytes.Buffer
	log := cli.NewLogger(&buf, false, false)
	desired := map[string]string{"app/a": "#includeConsulKey other/secret-folder"}
	o := &options{}
	if !checkConsulRefs(desired, map[string]consul.Entry{}, nil, nil, "app/", consul.NewClient(srv.URL, ""), nil, o, log) {
		t.Fatalf("permission denied must be a warning: %s", buf.String())
	}
	if !strings.Contains(buf.String(), `level=WARN msg="Consul reference could not be checked (permission denied)" key=app/a`) {
		t.Fatalf("log = %s", buf.String())
	}
	o.strict = true
	if checkConsulRefs(desired, map[string]consul.Entry{}, nil, nil, "app/", consul.NewClient(srv.URL, ""), nil, o, log) {
		t.Fatal("-strict: permission denied must be an error")
	}
}

// prefetchConsul serves kv for GET ?keys and txn get-tree; with denyTxn
// every transaction is refused (403), like an ACL on one of its paths.
func prefetchConsul(t *testing.T, kv map[string]string, denyTxn bool) (*httptest.Server, *atomic.Int64, *atomic.Int64) {
	var txns, gets atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		under := func(p string) []string {
			var keys []string
			for k := range kv {
				if strings.HasPrefix(k, p) {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			return keys
		}
		switch {
		case r.URL.Path == "/v1/txn":
			txns.Add(1)
			if denyTxn {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			var ops []struct{ KV struct{ Verb, Key string } }
			json.NewDecoder(r.Body).Decode(&ops)
			var results []any
			for _, op := range ops {
				for _, k := range under(op.KV.Key) {
					results = append(results, map[string]any{"KV": map[string]any{"Key": k, "Value": base64.StdEncoding.EncodeToString([]byte(kv[k]))}})
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"Results": results})
		case strings.HasPrefix(r.URL.Path, "/v1/kv/") && r.URL.Query().Has("keys"):
			gets.Add(1)
			keys := under(strings.TrimPrefix(r.URL.Path, "/v1/kv/"))
			if len(keys) == 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			json.NewEncoder(w).Encode(keys)
		default:
			gets.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &txns, &gets
}

func TestConsulRefsPrefetch(t *testing.T) {
	kv := map[string]string{
		"shared/svc-a/image_tag": "1.0",
		"shared/svc-b/image_tag": "2.0",
		"shared/folder/x":        "1",
	}
	desired := map[string]string{
		"app/a":   "#includeConsulKey shared/svc-a/image_tag",
		"app/b":   "#includeConsulKey shared/svc-b/image_tag",
		"app/c":   "#includeConsulKey shared/folder",
		"app/d":   "#includeConsulKey shared/svc-a/image_tag", // same target twice
		"app/own": "#includeConsulKey app/a",                  // inside -prefix: no request
	}
	for _, deny := range []bool{false, true} {
		srv, txns, gets := prefetchConsul(t, kv, deny)
		var buf bytes.Buffer
		log := cli.NewLogger(&buf, false, false)
		if !checkConsulRefs(desired, map[string]consul.Entry{}, nil, nil, "app/", consul.NewClient(srv.URL, ""), nil, &options{}, log) {
			t.Fatalf("denyTxn=%v: check failed: %s", deny, buf.String())
		}
		wantGets := int64(0)
		if deny {
			wantGets = 3 // fallback: one lookup per distinct outside target
		}
		if txns.Load() != 1 || gets.Load() != wantGets {
			t.Errorf("denyTxn=%v: %d txn(s), %d GET(s); want 1 txn, %d GETs", deny, txns.Load(), gets.Load(), wantGets)
		}
	}

	// A missing target is still reported after a prefetch.
	desired["app/e"] = "#includeConsulKey shared/missing"
	srv, _, gets := prefetchConsul(t, kv, false)
	var buf bytes.Buffer
	log := cli.NewLogger(&buf, false, false)
	if checkConsulRefs(desired, map[string]consul.Entry{}, nil, nil, "app/", consul.NewClient(srv.URL, ""), nil, &options{}, log) {
		t.Fatal("missing target must fail the check")
	}
	// One extra read (only on this error) finds the nearest folder.
	if !strings.Contains(buf.String(), `msg="Consul reference does not exist" key=app/e`) ||
		!strings.Contains(buf.String(), `nearest_folder=shared/ folder_has="folder/, svc-a/, svc-b/"`) || gets.Load() > 1 {
		t.Fatalf("GETs=%d log=%s", gets.Load(), buf.String())
	}
}

// Integration: F2C_TEST_CONSUL.
func TestConsulRefsIntegration(t *testing.T) {
	uri := os.Getenv("F2C_TEST_CONSUL")
	if uri == "" {
		t.Skip("F2C_TEST_CONSUL not set")
	}
	c := consul.NewClient(uri, "")
	reset := func() {
		req, _ := http.NewRequest(http.MethodDelete, uri+"/v1/kv/reftest?recurse=true", nil)
		http.DefaultClient.Do(req)
		if _, err := c.WriteCAS([]consul.Op{
			{Key: "reftest/app/existing", Value: "x"},
			{Key: "reftest/app/folder/x", Value: "x"},
			{Key: "reftest/app/stale", Value: "x"},
			{Key: "reftest/app/skipped", Value: "x"},
			{Key: "reftest/other/outside", Value: "x"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	good := "reftest/app/a=#includeConsulKey reftest/app/existing\n" +
		"reftest/app/b=#includeConsulKey reftest/app/newkey\n" +
		"reftest/app/newkey=v\n" +
		"reftest/app/c=#includeConsulKey reftest/app/folder\n" +
		"reftest/app/d=#includeConsulKey reftest/other/outside\n" +
		"reftest/app/e=#includeConsulKey reftest/app/skipped\n" +
		"reftest/app/skipped=@missing.json\n" +
		"#reftest/app/commented=#includeConsulKey reftest/app/typo\n" +
		"reftest/app/l1=#includeConsulKey reftest/app/l2\n" +
		"reftest/app/l2=#includeConsulKey reftest/app/l1\n" +
		"reftest/app/existing=x\nreftest/app/folder/x=x\n"
	base := []string{"-uri=" + uri, "-prefix=reftest/app/", "-nocolor"}

	// 1-2, 5-7, 10 and loops: everything exists after the run.
	reset()
	code, stdout, stderr := runCmd(t, append(base, "-in="+writeInput(t, good))...)
	if code != 0 || !strings.Contains(stderr, `references=7 exist=7`) ||
		!strings.Contains(stderr, `msg="Consul reference loop"`) || !strings.Contains(stderr, `keys="reftest/app/l1 -> reftest/app/l2 -> reftest/app/l1"`) {
		t.Fatalf("good: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// 4 and 9: a typo is an error, also with -dryrun, and nothing is written.
	reset()
	typo := writeInput(t, good+"reftest/app/f=#includeConsulKey reftest/app/exisitng\n")
	for _, extra := range [][]string{{"-dryrun"}, nil} {
		code, stdout, stderr = runCmd(t, append(append(base, "-in="+typo), extra...)...)
		if code != 1 || !strings.Contains(stderr, `msg="Consul reference does not exist"`) || !strings.Contains(stderr, `key=reftest/app/f ref="#includeConsulKey reftest/app/exisitng"`) ||
			strings.Contains(stdout, "Wrote") {
			t.Fatalf("typo %v: code=%d stdout=%q stderr=%q", extra, code, stdout, stderr)
		}
	}
	if tree, _ := c.GetTree("reftest/app/"); tree["reftest/app/newkey"].Value != "" {
		t.Fatal("nothing may be written when a reference is missing")
	}

	// 3: a referenced key that -prune would delete.
	reset()
	pruneRef := writeInput(t, good+"reftest/app/g=#includeConsulKey reftest/app/stale\n")
	code, _, stderr = runCmd(t, append(base, "-in="+pruneRef, "-prune")...)
	if code != 1 || !strings.Contains(stderr, `level=ERROR msg="Consul reference points to a key that -prune deletes"`) || !strings.Contains(stderr, "key=reftest/app/g") {
		t.Fatalf("-prune: code=%d stderr=%q", code, stderr)
	}
	if tree, _ := c.GetTree("reftest/app/"); tree["reftest/app/stale"].Value != "x" {
		t.Fatal("stale must not be pruned when the check fails")
	}
	code, _, stderr = runCmd(t, append(base, "-in="+pruneRef, "-prune-dry-run")...)
	if code != 0 || !strings.Contains(stderr, `level=WARN msg="Consul reference points to a key that -prune would delete"`) || !strings.Contains(stderr, "key=reftest/app/g") {
		t.Fatalf("-prune-dry-run: code=%d stderr=%q", code, stderr)
	}
	// Without pruning the key stays, so the reference is fine.
	if code, _, stderr = runCmd(t, append(base, "-in="+pruneRef)...); code != 0 {
		t.Fatalf("no prune: code=%d stderr=%q", code, stderr)
	}

	// -consul-ref-check=false turns it off.
	reset()
	if code, _, stderr = runCmd(t, append(base, "-in="+typo, "-consul-ref-check=false")...); code != 0 || strings.Contains(stderr, "Consul reference") {
		t.Fatalf("check off: code=%d stderr=%q", code, stderr)
	}
}
