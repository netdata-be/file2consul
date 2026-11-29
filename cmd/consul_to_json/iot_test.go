package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	f2cconfig "github.com/netdata-be/file2consul/internal/config"
)

// The testdata/iot fixture is an anonymized real-world configuration
// (about 1400 keys per environment): file2consul inputs in common/, uat/
// and prod/, the keys outside the prefix it includes (outside.properties)
// and the output of the former Python consul_to_json for both environments
// (expected-python-*.json), generated with the pipeline call
//
//	file2consul -prune -var path=customers/acme/iot/config/$ENV -env=$ENV \
//	  -in=common::$ENV -prefix=customers/acme/iot/config/$ENV/
//	consul_to_json --remove-vault-token -b customers/acme/iot/config/$ENV
//
// The Go version must produce the same output, except for the intentional
// changes listed in intendedChanges.

// intendedChanges: path in the output -> {python, go} value.
var intendedChanges = map[string]map[string][2]any{
	"prod": {
		// A YAML 1.1 timestamp: Python turned it into a datetime and printed
		// it with a space; Go keeps the text as written.
		"/indigo-nectar/service/migration_replay_cutoff": {"2024-09-30 00:00:00+00:00", "2024-09-30T00:00:00+00:00"},
	},
}

func TestRealWorldIOTConfig(t *testing.T) {
	for _, env := range []string{"uat", "prod"} {
		t.Run(env, func(t *testing.T) {
			prefix := "customers/acme/iot/config/" + env
			vars := f2cconfig.NewVars(map[string]string{"env": env, "path": prefix})
			quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
			kv := map[string]string{}
			for _, in := range [][]string{{"testdata/iot/outside.properties"}, {"testdata/iot/common", "testdata/iot/" + env}} {
				loader := &f2cconfig.Loader{Vars: vars, Log: quiet}
				desired, err := loader.LoadPaths(in)
				if err != nil {
					t.Fatal(err)
				}
				for k, v := range desired {
					kv[k] = v
				}
			}

			srv, _ := fakeConsul(t, kv)
			b := newTestBuilder(srv)
			vs, vaultRequests := permissiveVault(t)
			b.vault.api.Addr = vs.URL
			if err := b.prefetchIncludes(prefix); err != nil {
				t.Fatal(err)
			}
			b.prefetchVault()
			if vaultRequests.Load() == 0 {
				t.Fatal("prefetchVault checked no references")
			}
			before := vaultRequests.Load()
			got, found, err := b.build(prefix)
			if err != nil || !found {
				t.Fatalf("build: found=%v err=%v", found, err)
			}
			if n := vaultRequests.Load() - before; n != 0 {
				t.Errorf("build sent %d Vault request(s) after prefetchVault, want 0", n)
			}
			if b.Warnings {
				t.Errorf("unexpected warnings (see the log above)")
			}
			rendered, err := renderJSON(got)
			if err != nil {
				t.Fatal(err)
			}

			raw, err := os.ReadFile("testdata/iot/expected-python-" + env + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var want, have any
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(rendered, &have); err != nil {
				t.Fatal(err)
			}
			diffs := map[string][2]any{}
			jsonDiff(want, have, "", diffs)
			intended := intendedChanges[env]
			for p, d := range diffs {
				if exp, ok := intended[p]; ok && fmt.Sprint(exp) == fmt.Sprint(d) {
					continue
				}
				t.Errorf("%s: python %v, go %v", p, d[0], d[1])
			}
			for p := range intended {
				if _, ok := diffs[p]; !ok {
					t.Errorf("%s: intended change not seen; update intendedChanges", p)
				}
			}
		})
	}
}

// jsonDiff records the paths where two decoded JSON documents differ.
func jsonDiff(a, b any, path string, out map[string][2]any) {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if aok && bok {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			av, ain := am[k]
			bv, bin := bm[k]
			switch {
			case !ain:
				out[path+"/"+k] = [2]any{"<missing>", bv}
			case !bin:
				out[path+"/"+k] = [2]any{av, "<missing>"}
			default:
				jsonDiff(av, bv, path+"/"+k, out)
			}
		}
		return
	}
	al, aok := a.([]any)
	bl, bok := b.([]any)
	if aok && bok && len(al) == len(bl) {
		for i := range al {
			jsonDiff(al[i], bl[i], fmt.Sprintf("%s[%d]", path, i), out)
		}
		return
	}
	if fmt.Sprintf("%T %v", a, a) != fmt.Sprintf("%T %v", b, b) {
		out[path] = [2]any{a, b}
	}
}

// permissiveVault: every path below a KV v2 mount named after its first
// segment exists as a secret (dummy Vault for the fixture).
func permissiveVault(t *testing.T) (*httptest.Server, *atomic.Int64) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		p := strings.TrimPrefix(r.URL.Path, "/v1/")
		switch {
		case strings.HasPrefix(p, "sys/internal/ui/mounts/"):
			mount, _, _ := strings.Cut(strings.TrimPrefix(p, "sys/internal/ui/mounts/"), "/")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"path": mount + "/", "type": "kv", "options": map[string]string{"version": "2"}}})
		case strings.Contains(p, "/metadata/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"current_version": 1, "versions": map[string]any{"1": map[string]any{}}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}
