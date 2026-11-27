package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/netdata-be/file2consul/internal/cli"
	"github.com/netdata-be/file2consul/internal/consul"
	"github.com/netdata-be/file2consul/internal/diff"
)

// maxReportDiff limits the diff in a report; GitLab notes are limited to
// 1,000,000 characters.
const maxReportDiff = 200 * 1024

// report collects a Markdown summary of a run for a merge request: the
// variables, and per Consul server the plan, a table of changed keys and
// the diff in a collapsed <details> block.
type report struct {
	prefix   string
	vars     [][2]string
	dryRun   bool
	marker   string // identifies the MR comment of this env/prefix/servers
	sections []string
}

func newReport(o *options, vars [][2]string) *report {
	h := fnv.New64a()
	fmt.Fprintf(h, "%s|%s|%s|%s", o.env, o.prefix, o.uri, o.in)
	return &report{prefix: o.prefix, vars: vars, dryRun: o.dryRun, marker: fmt.Sprintf("file2consul:%x", h.Sum64())}
}

var kindLabel = map[changeKind]string{
	kindAdd:       "➕ added",
	kindUpdate:    "✏️ config changed",
	kindDrift:     "⚠️ **drift** (manual edit in Consul, restored)",
	kindUntracked: "✏️ changed (not tracked yet)",
	kindDelete:    "🗑️ **pruned**",
}

func (r *report) addServer(uri, prefix string, plan []change, current map[string]consul.Entry, summary string, pruneDryRun bool) {
	var b strings.Builder
	fmt.Fprintf(&b, "#### Consul `%s`, prefix `%s`\n\n**%s**\n\n", uri, mdEscape(prefix), summary)
	var shown []change
	for _, c := range plan {
		if c.kind != kindAdopt {
			shown = append(shown, c)
		}
	}
	if len(shown) == 0 {
		b.WriteString("No changes.\n")
		r.sections = append(r.sections, b.String())
		return
	}
	b.WriteString("| Key | Change |\n|---|---|\n")
	for _, c := range shown {
		label := kindLabel[c.kind]
		if c.kind == kindDelete && pruneDryRun {
			label = "🗑️ would be pruned (-prune-dry-run, not deleted)"
		}
		fmt.Fprintf(&b, "| `%s` | %s |\n", mdEscape(c.key), label)
	}
	var d bytes.Buffer
	printChanges(diff.NewPrinter(&d, false), shown, current, pruneDryRun)
	text := unindentDiff(d.String())
	if len(text) > maxReportDiff {
		text = text[:maxReportDiff] + "\n... (diff truncated, see the job log)\n"
	}
	fence := codeFence(text)
	fmt.Fprintf(&b, "\n<details><summary>Diff (%d key(s))</summary>\n\n%sdiff\n%s\n%s\n\n</details>\n", len(shown), fence, text, fence)
	r.sections = append(r.sections, b.String())
}

func (r *report) addResult(line string) {
	if n := len(r.sections); n > 0 {
		r.sections[n-1] += "\n" + line + "\n"
	}
}

// markdown renders the report.
func (r *report) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- %s -->\n### file2consul", r.marker)
	if r.dryRun {
		b.WriteString(" plan (dry run, nothing written)")
	} else {
		b.WriteString(" apply")
	}
	b.WriteString("\n\n")
	if len(r.vars) > 0 {
		b.WriteString("| Variable | Value |\n|---|---|\n")
		for _, v := range r.vars {
			fmt.Fprintf(&b, "| %s | `%s` |\n", mdEscape(v[0]), mdEscape(v[1]))
		}
		b.WriteString("\n")
	}
	for _, s := range r.sections {
		b.WriteString(s + "\n")
	}
	fmt.Fprintf(&b, "<sub>file2consul %s", cli.Version())
	if p := os.Getenv("CI_PIPELINE_URL"); p != "" {
		fmt.Fprintf(&b, " · [pipeline %s](%s)", os.Getenv("CI_PIPELINE_ID"), p)
	}
	if j := os.Getenv("CI_JOB_URL"); j != "" {
		fmt.Fprintf(&b, " · [job log](%s)", j)
	}
	fmt.Fprintf(&b, " · %s</sub>\n", time.Now().UTC().Format(time.RFC3339))
	return b.String()
}

// unindentDiff turns the printer's indented "    - x" lines into "- x"
// so GitLab colours them in a ```diff block.
func unindentDiff(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimPrefix(l, "    ")
	}
	return strings.Join(lines, "\n")
}

// codeFence returns a backtick fence longer than any backtick run in s.
func codeFence(s string) string {
	longest, run := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", max(3, longest+1))
}

func mdEscape(s string) string {
	return strings.NewReplacer("|", "\\|", "`", "'", "\n", " ").Replace(s)
}

// postMRComment creates or updates the comment of this report on the
// merge request of the current GitLab pipeline. It needs GITLAB_TOKEN
// (or F2C_GITLAB_TOKEN) with api scope; outside a merge request pipeline
// it does nothing.
func postMRComment(r *report, log *slog.Logger) {
	api, project, mr := os.Getenv("CI_API_V4_URL"), os.Getenv("CI_PROJECT_ID"), os.Getenv("CI_MERGE_REQUEST_IID")
	if api == "" || project == "" || mr == "" {
		log.Debug("not a merge request pipeline, no MR comment")
		return
	}
	token := os.Getenv("F2C_GITLAB_TOKEN")
	if token == "" {
		token = os.Getenv("GITLAB_TOKEN")
	}
	if token == "" {
		log.Warn("-mr-comment needs GITLAB_TOKEN (api scope); no MR comment posted")
		return
	}
	g := &gitlabAPI{base: strings.TrimRight(api, "/"), token: token, hc: &http.Client{Timeout: 30 * time.Second}}
	notes := fmt.Sprintf("/projects/%s/merge_requests/%s/notes", url.PathEscape(project), url.PathEscape(mr))
	body := r.markdown()
	marker := "<!-- " + r.marker + " -->"

	id, err := g.findNote(notes, marker)
	if err != nil {
		log.Warn("reading MR comments failed", "error", err)
		return
	}
	if id != 0 {
		err = g.send(http.MethodPut, fmt.Sprintf("%s/%d", notes, id), body)
	} else {
		err = g.send(http.MethodPost, notes, body)
	}
	if err != nil {
		log.Warn("posting MR comment failed", "error", err)
		return
	}
	log.Info("MR comment updated", "merge_request", mr, "updated_existing", id != 0)
}

type gitlabAPI struct {
	base, token string
	hc          *http.Client
}

func (g *gitlabAPI) do(method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(method, g.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("PRIVATE-TOKEN", g.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return g.hc.Do(req)
}

// findNote returns the ID of the note containing marker, or 0.
func (g *gitlabAPI) findNote(notes, marker string) (int, error) {
	for page := 1; page <= 10; page++ {
		resp, err := g.do(http.MethodGet, fmt.Sprintf("%s?per_page=100&page=%d&sort=desc&order_by=updated_at", notes, page), nil)
		if err != nil {
			return 0, err
		}
		var list []struct {
			ID   int    `json:"id"`
			Body string `json:"body"`
		}
		err = json.NewDecoder(resp.Body).Decode(&list)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return 0, fmt.Errorf("GET notes: status %d", resp.StatusCode)
		}
		if err != nil {
			return 0, err
		}
		for _, n := range list {
			if strings.Contains(n.Body, marker) {
				return n.ID, nil
			}
		}
		if len(list) < 100 {
			return 0, nil
		}
	}
	return 0, nil
}

func (g *gitlabAPI) send(method, path, body string) error {
	data, _ := json.Marshal(map[string]string{"body": body})
	resp, err := g.do(method, path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s %s: status %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}
