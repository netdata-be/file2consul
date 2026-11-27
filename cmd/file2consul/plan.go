package main

import (
	"maps"
	"slices"

	"github.com/joeatbayes/file2consul/internal/consul"
)

type changeKind int

const (
	kindAdd    changeKind = iota // key does not exist in Consul
	kindUpdate                   // value changed in the input files
	kindDrift                    // value was changed outside file2consul
	kindAdopt                    // same value, but no fingerprint yet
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
func buildPlan(desired map[string]string, current map[string]consul.Entry) []change {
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
	return plan
}

func countKinds(plan []change) map[changeKind]int {
	n := make(map[changeKind]int)
	for _, c := range plan {
		n[c.kind]++
	}
	return n
}
