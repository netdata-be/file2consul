package main

import (
	"maps"
	"slices"
	"strings"

	"github.com/netdata-be/file2consul/internal/consul"
)

type changeKind int

const (
	kindAdd    changeKind = iota // key does not exist in Consul
	kindUpdate                   // value changed in the input files
	kindDrift                    // value was changed outside file2consul
	kindAdopt                    // same value, but no fingerprint yet
	kindDelete                   // in Consul under the prefix, not in the config (-prune)
)

type change struct {
	kind  changeKind
	key   string
	old   string
	new   string
	index uint64 // ModifyIndex for check-and-set (0 = must not exist)
}

// buildPlan compares the desired values with the current Consul state and
// returns the changes, sorted by key. Unchanged keys are not included.
// With prune, keys under prefix that are in current but not desired are
// deleted, except folder entries (keys ending in "/").
func buildPlan(desired map[string]string, current map[string]consul.Entry, prefix string, prune bool) []change {
	var plan []change
	for _, k := range slices.Sorted(maps.Keys(desired)) {
		want := desired[k]
		cur, exists := current[k]
		switch {
		case !exists:
			plan = append(plan, change{kind: kindAdd, key: k, new: want})
		case cur.Value != want && cur.Managed():
			plan = append(plan, change{kind: kindUpdate, key: k, old: cur.Value, new: want, index: cur.ModifyIndex})
		case cur.Value != want:
			plan = append(plan, change{kind: kindDrift, key: k, old: cur.Value, new: want, index: cur.ModifyIndex})
		case !cur.Managed():
			plan = append(plan, change{kind: kindAdopt, key: k, old: cur.Value, new: want, index: cur.ModifyIndex})
		}
	}
	if prune {
		for _, k := range extraKeys(desired, current, prefix) {
			plan = append(plan, change{kind: kindDelete, key: k, old: current[k].Value, index: current[k].ModifyIndex})
		}
		slices.SortFunc(plan, func(a, b change) int { return strings.Compare(a.key, b.key) })
	}
	return plan
}

// extraKeys returns the keys under prefix in Consul that are not in the
// config, ignoring folder entries, sorted.
func extraKeys(desired map[string]string, current map[string]consul.Entry, prefix string) []string {
	var out []string
	for k := range current {
		if _, ok := desired[k]; !ok && strings.HasPrefix(k, prefix) && !strings.HasSuffix(k, "/") {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// keysOutside returns the desired keys that do not start with prefix, sorted.
func keysOutside(desired map[string]string, prefix string) []string {
	var out []string
	for k := range desired {
		if !strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func countKinds(plan []change) map[changeKind]int {
	n := make(map[changeKind]int)
	for _, c := range plan {
		n[c.kind]++
	}
	return n
}
