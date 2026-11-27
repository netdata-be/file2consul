package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/netdata-be/file2consul/internal/cli"
	"github.com/netdata-be/file2consul/internal/consul"
)

func sampleReport() *report {
	r := newReport(&options{env: "uat", prefix: "app/", uri: "http://c:8500", in: "common::uat", dryRun: true},
		[][2]string{{"env", "uat"}, {"path", "a|b"}})
	plan := []change{
		{kind: kindUpdate, key: "app/customer", old: "acme-foo", new: "acme-bar", index: 7},
		{kind: kindDrift, key: "app/infra", old: "manual", new: "x", index: 8},
		{kind: kindAdopt, key: "app/same", old: "s", new: "s"},
		{kind: kindDelete, key: "app/old", old: "gone"},
	}
	r.addServer("http://c:8500", "app/", plan, map[string]consul.Entry{}, "Plan: 0 to add, 1 changed in config, 1 drifted", false)
	return r
}

func TestReportMarkdown(t *testing.T) {
	md := sampleReport().markdown()
	for _, want := range []string{
		"<!-- file2consul:", "### file2consul plan (dry run, nothing written)",
		"| path | `a\\|b` |", "#### Consul `http://c:8500`, prefix `app/`",
		"| `app/customer` | ✏️ config changed |", "| `app/infra` | ⚠️ **drift**", "| `app/old` | 🗑️ **pruned** |",
		"<summary>Diff (3 key(s))</summary>", "```diff\n~ app/customer", "- acme-[-foo-]", "+ acme-{+bar+}",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
	if !strings.Contains(md, "\n```\n\n</details>") {
		t.Errorf("closing fence must be on its own line:\n%s", md)
	}
	if strings.Contains(md, "app/same") {
		t.Errorf("unchanged (tracking only) key listed:\n%s", md)
	}
}

func TestCodeFence(t *testing.T) {
	if f := codeFence("no ticks"); f != "```" {
		t.Errorf("got %q", f)
	}
	if f := codeFence("has ```` four"); f != "`````" {
		t.Errorf("got %q", f)
	}
}

// fakeGitLab keeps MR notes in memory.
type fakeGitLab struct {
	mu    sync.Mutex
	notes map[int]string
	next  int
	token string
}

func (f *fakeGitLab) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("PRIVATE-TOKEN") != f.token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	const base = "/api/v4/projects/42/merge_requests/7/notes"
	var body struct{ Body string }
	data, _ := io.ReadAll(r.Body)
	json.Unmarshal(data, &body)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == base:
		var list []map[string]any
		for id, b := range f.notes {
			list = append(list, map[string]any{"id": id, "body": b})
		}
		json.NewEncoder(w).Encode(list)
	case r.Method == http.MethodPost && r.URL.Path == base:
		f.next++
		f.notes[f.next] = body.Body
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, base+"/"):
		var id int
		json.Unmarshal([]byte(strings.TrimPrefix(r.URL.Path, base+"/")), &id)
		if _, ok := f.notes[id]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		f.notes[id] = body.Body
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestPostMRCommentCreatesThenUpdates(t *testing.T) {
	gl := &fakeGitLab{notes: map[int]string{1: "an unrelated comment"}, next: 1, token: "secret"}
	srv := httptest.NewServer(gl)
	defer srv.Close()
	t.Setenv("CI_API_V4_URL", srv.URL+"/api/v4")
	t.Setenv("CI_PROJECT_ID", "42")
	t.Setenv("CI_MERGE_REQUEST_IID", "7")
	t.Setenv("GITLAB_TOKEN", "secret")
	log := cli.NewLogger(io.Discard, false, false)

	postMRComment(sampleReport(), log)
	postMRComment(sampleReport(), log) // second pipeline: update, not a new comment
	if len(gl.notes) != 2 || !strings.Contains(gl.notes[2], "file2consul plan") || gl.notes[1] != "an unrelated comment" {
		t.Fatalf("notes = %v", gl.notes)
	}
	// Another environment gets its own comment.
	r := newReport(&options{env: "prod", prefix: "app/", uri: "http://c:8500"}, nil)
	postMRComment(r, log)
	if len(gl.notes) != 3 {
		t.Fatalf("notes after prod = %d", len(gl.notes))
	}
}

func TestPostMRCommentOutsideMergeRequest(t *testing.T) {
	os.Unsetenv("CI_MERGE_REQUEST_IID")
	postMRComment(sampleReport(), cli.NewLogger(io.Discard, false, false)) // must not panic or call anything
}
