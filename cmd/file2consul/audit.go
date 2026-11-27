package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/netdata-be/file2consul/internal/cli"
	"github.com/netdata-be/file2consul/internal/consul"
)

// DefaultAuditPrefix is used with -gitlab when -audit-prefix is not given.
const DefaultAuditPrefix = "file2consul/audit/"

// auditTimeLayout is used in record key names: sortable, no colons.
const auditTimeLayout = "2006-01-02T15-04-05.000Z"

// maxAuditBytes keeps a record below Consul's default 512 KiB value limit.
const maxAuditBytes = 500 * 1024

// auditRecord is stored as JSON under the audit prefix for every run that
// changed something. Values are deliberately not stored: they may hold
// secrets and are in Git and the job log anyway.
type auditRecord struct {
	Time       string         `json:"time"`
	User       string         `json:"user,omitempty"`
	Tool       string         `json:"tool"`
	Consul     string         `json:"consul"`
	Prefix     string         `json:"prefix,omitempty"`
	Env        string         `json:"env,omitempty"`
	Project    string         `json:"project,omitempty"`
	Commit     string         `json:"commit,omitempty"`
	Ref        string         `json:"ref,omitempty"`
	PipelineID string         `json:"pipeline_id,omitempty"`
	Pipeline   string         `json:"pipeline,omitempty"`
	JobID      string         `json:"job_id,omitempty"`
	Job        string         `json:"job,omitempty"`
	Runner     string         `json:"runner,omitempty"`
	Summary    map[string]int `json:"summary"`
	Changes    []auditChange  `json:"changes"`
	Truncated  int            `json:"truncated,omitempty"`
}

type auditChange struct {
	Key         string `json:"key"`
	Action      string `json:"action"`
	Result      string `json:"result"`
	ModifyIndex uint64 `json:"modify_index,omitempty"`
}

func actionName(k changeKind) string {
	switch k {
	case kindAdd:
		return "added"
	case kindUpdate:
		return "config changed"
	case kindDrift:
		return "drift restored"
	case kindUntracked:
		return "changed (not tracked yet)"
	case kindAdopt:
		return "tracking started"
	case kindDelete:
		return "pruned"
	}
	return "unknown"
}

// buildAuditRecord describes the outcome of one run against one server.
// GitLab CI variables identify who and what triggered it; outside GitLab
// the local user name is used.
func buildAuditRecord(now time.Time, uri, prefix, env string, plan []change, res *consul.Result) auditRecord {
	user := os.Getenv("GITLAB_USER_LOGIN")
	if user == "" {
		user = os.Getenv("USER")
	}
	rec := auditRecord{
		Time:       now.UTC().Format(time.RFC3339),
		User:       user,
		Tool:       "file2consul " + cli.Version(),
		Consul:     uri,
		Prefix:     prefix,
		Env:        env,
		Project:    os.Getenv("CI_PROJECT_PATH"),
		Commit:     os.Getenv("CI_COMMIT_SHA"),
		Ref:        os.Getenv("CI_COMMIT_REF_NAME"),
		PipelineID: os.Getenv("CI_PIPELINE_ID"),
		Pipeline:   os.Getenv("CI_PIPELINE_URL"),
		JobID:      os.Getenv("CI_JOB_ID"),
		Job:        os.Getenv("CI_JOB_URL"),
		Runner:     strings.TrimSpace(os.Getenv("CI_RUNNER_ID") + " " + os.Getenv("CI_RUNNER_DESCRIPTION")),
		Summary:    map[string]int{},
	}
	written := make(map[string]bool, len(res.Written))
	for _, k := range res.Written {
		written[k] = true
	}
	for _, c := range plan {
		result := "not written"
		switch {
		case written[c.key]:
			result = "written"
			if c.kind == kindDelete {
				result = "deleted"
			}
		case res.Conflicts[c.key] != "":
			result = "conflict: " + res.Conflicts[c.key]
		}
		rec.Summary[actionName(c.kind)]++
		rec.Changes = append(rec.Changes, auditChange{
			Key: c.key, Action: actionName(c.kind), Result: result, ModifyIndex: res.ModifyIndex[c.key],
		})
	}
	return rec
}

// encodeAudit returns the JSON, dropping changes from the end (counted in
// Truncated) if the record would exceed the Consul value size limit.
func encodeAudit(rec auditRecord) []byte {
	for {
		data, _ := json.MarshalIndent(rec, "", "  ")
		if len(data) <= maxAuditBytes || len(rec.Changes) == 0 {
			return data
		}
		drop := max(len(rec.Changes)/10, 1)
		rec.Truncated += drop
		rec.Changes = rec.Changes[:len(rec.Changes)-drop]
	}
}

// Layout below the audit prefix:
//
//	runs/<time>_<job>_<server>   one record per run that changed something
//	keys/<consul key>            last writer of each key (keyIndexEntry)
func runsPrefix(auditPrefix string) string  { return auditPrefix + "runs/" }
func indexPrefix(auditPrefix string) string { return auditPrefix + "keys/" }

// keyIndexEntry records which run last wrote (or pruned) a key.
type keyIndexEntry struct {
	Time        string `json:"time"`
	User        string `json:"user,omitempty"`
	Commit      string `json:"commit,omitempty"`
	Ref         string `json:"ref,omitempty"`
	PipelineID  string `json:"pipeline_id,omitempty"`
	Pipeline    string `json:"pipeline,omitempty"`
	JobID       string `json:"job_id,omitempty"`
	Job         string `json:"job,omitempty"`
	Runner      string `json:"runner,omitempty"`
	Action      string `json:"action"`
	ModifyIndex uint64 `json:"modify_index,omitempty"`
	Record      string `json:"record"`
}

// auditKey returns a unique, time-sortable key for a record.
func auditKey(prefix string, now time.Time, server int) string {
	id := os.Getenv("CI_JOB_ID")
	if id == "" {
		b := make([]byte, 4)
		rand.Read(b)
		id = hex.EncodeToString(b)
	} else {
		id = "job" + id
	}
	return fmt.Sprintf("%s%s_%s_%d", runsPrefix(prefix), now.UTC().Format(auditTimeLayout), id, server)
}

// writeAudit stores the run record and updates the per-key index for
// every key that was written or deleted. It returns the record key.
func writeAudit(c *consul.Client, prefix string, now time.Time, server int, rec auditRecord) (string, error) {
	key := auditKey(prefix, now, server)
	if err := c.Create(key, string(encodeAudit(rec))); err != nil {
		return key, err
	}
	var ops []consul.Op
	for _, ch := range rec.Changes {
		if ch.Result != "written" && ch.Result != "deleted" {
			continue
		}
		entry, _ := json.Marshal(keyIndexEntry{
			Time: rec.Time, User: rec.User, Commit: rec.Commit, Ref: rec.Ref,
			PipelineID: rec.PipelineID, Pipeline: rec.Pipeline, JobID: rec.JobID, Job: rec.Job,
			Runner: rec.Runner, Action: ch.Action, ModifyIndex: ch.ModifyIndex, Record: key,
		})
		ops = append(ops, consul.Op{Key: indexPrefix(prefix) + ch.Key, Value: string(entry), Force: true})
	}
	if len(ops) == 0 {
		return key, nil
	}
	res, err := c.WriteCAS(ops)
	if err == nil && len(res.Conflicts) > 0 {
		err = fmt.Errorf("updating key index: %d entries not written", len(res.Conflicts))
	}
	return key, err
}

// lastWriters returns the index entries of the given keys. keysPrefix is
// the -prefix; entries below it are read in one request, others one by one.
func lastWriters(c *consul.Client, auditPrefix, keysPrefix string, keys []string) (map[string]keyIndexEntry, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	ip := indexPrefix(auditPrefix)
	raw, err := c.GetTree(ip + keysPrefix)
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, k := range keys {
		if _, ok := raw[ip+k]; !ok && !strings.HasPrefix(k, keysPrefix) {
			missing = append(missing, ip+k)
		}
	}
	if len(missing) > 0 {
		more, err := c.GetKeys(missing)
		if err != nil {
			return nil, err
		}
		maps.Copy(raw, more)
	}
	out := make(map[string]keyIndexEntry, len(keys))
	for _, k := range keys {
		if e, ok := raw[ip+k]; ok {
			var entry keyIndexEntry
			if json.Unmarshal([]byte(e.Value), &entry) == nil {
				out[k] = entry
			}
		}
	}
	return out, nil
}

// describeWriter formats an index entry for the output, e.g.
// "2026-11-27T15:40:51Z by jdoe, pipeline 1234, commit 97847be, job 98765".
func describeWriter(e keyIndexEntry) string {
	parts := []string{e.Time}
	if e.User != "" {
		parts[0] += " by " + e.User
	}
	if e.PipelineID != "" {
		parts = append(parts, "pipeline "+e.PipelineID)
	}
	if e.Commit != "" {
		parts = append(parts, "commit "+e.Commit[:min(len(e.Commit), 8)])
	}
	if e.JobID != "" {
		parts = append(parts, "job "+e.JobID)
	}
	if e.Runner != "" {
		parts = append(parts, "runner "+e.Runner)
	}
	if e.Pipeline != "" {
		parts = append(parts, e.Pipeline)
	}
	return strings.Join(parts, ", ")
}

// cleanupAudit deletes records older than keep. Keys that do not start
// with a timestamp are left alone.
func cleanupAudit(c *consul.Client, prefix string, keep time.Duration, now time.Time) (int, error) {
	keys, err := c.ListKeys(runsPrefix(prefix))
	if err != nil {
		return 0, err
	}
	cutoff := now.Add(-keep)
	var ops []consul.Op
	for _, k := range keys {
		stamp, _, _ := strings.Cut(strings.TrimPrefix(k, runsPrefix(prefix)), "_")
		t, err := time.Parse(auditTimeLayout, stamp)
		if err == nil && t.Before(cutoff) {
			ops = append(ops, consul.Op{Key: k, Delete: true, Force: true})
		}
	}
	if len(ops) == 0 {
		return 0, nil
	}
	res, err := c.WriteCAS(ops)
	if err != nil {
		return 0, err
	}
	return len(res.Written), nil
}

// parseRetention parses durations like "90d", "12h" or "30m"; "" is 0.
func parseRetention(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("invalid number of days %q", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid duration %q (use e.g. 90d or 12h)", s)
	}
	return d, nil
}
