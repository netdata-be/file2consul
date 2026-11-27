package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
	Time      string         `json:"time"`
	User      string         `json:"user,omitempty"`
	Tool      string         `json:"tool"`
	Consul    string         `json:"consul"`
	Prefix    string         `json:"prefix,omitempty"`
	Env       string         `json:"env,omitempty"`
	Project   string         `json:"project,omitempty"`
	Commit    string         `json:"commit,omitempty"`
	Ref       string         `json:"ref,omitempty"`
	Pipeline  string         `json:"pipeline,omitempty"`
	Job       string         `json:"job,omitempty"`
	Summary   map[string]int `json:"summary"`
	Changes   []auditChange  `json:"changes"`
	Truncated int            `json:"truncated,omitempty"`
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
		Time:     now.UTC().Format(time.RFC3339),
		User:     user,
		Tool:     "file2consul " + cli.Version(),
		Consul:   uri,
		Prefix:   prefix,
		Env:      env,
		Project:  os.Getenv("CI_PROJECT_PATH"),
		Commit:   os.Getenv("CI_COMMIT_SHA"),
		Ref:      os.Getenv("CI_COMMIT_REF_NAME"),
		Pipeline: os.Getenv("CI_PIPELINE_URL"),
		Job:      os.Getenv("CI_JOB_URL"),
		Summary:  map[string]int{},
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
	return fmt.Sprintf("%s%s_%s_%d", prefix, now.UTC().Format(auditTimeLayout), id, server)
}

// writeAudit stores the record and returns its key.
func writeAudit(c *consul.Client, prefix string, now time.Time, server int, rec auditRecord) (string, error) {
	key := auditKey(prefix, now, server)
	return key, c.Create(key, string(encodeAudit(rec)))
}

// cleanupAudit deletes records older than keep. Keys that do not start
// with a timestamp are left alone.
func cleanupAudit(c *consul.Client, prefix string, keep time.Duration, now time.Time) (int, error) {
	keys, err := c.ListKeys(prefix)
	if err != nil {
		return 0, err
	}
	cutoff := now.Add(-keep)
	var ops []consul.Op
	for _, k := range keys {
		stamp, _, _ := strings.Cut(strings.TrimPrefix(k, prefix), "_")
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
