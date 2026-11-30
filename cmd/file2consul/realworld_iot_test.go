package main

import (
	"bytes"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/netdata-be/file2consul/internal/config"
)

// The anonymized real-world configuration in cmd/consul_to_json/testdata/iot
// (see the test there) must pass all input checks and the key/folder
// check; it uses "include and extend" (a key that is an include of a folder
// with keys below it) in several places.
func TestRealWorldIOTConfig(t *testing.T) {
	const dir = "../consul_to_json/testdata/iot"
	for _, env := range []string{"uat", "prod"} {
		t.Run(env, func(t *testing.T) {
			prefix := "customers/acme/iot/config/" + env
			code, _, stderr := runCmd(t, "-nocolor", "-prune", "-var", "path="+prefix, "-env="+env,
				"-in="+dir+"/common::"+dir+"/"+env, "-uri=NONE", "-prefix="+prefix+"/", "-vault-check=false")
			if code != 0 || strings.Contains(stderr, "level=ERROR") {
				t.Fatalf("code=%d\n%s", code, stderr)
			}

			desired := map[string]string{}
			vars := config.NewVars(map[string]string{"env": env, "path": prefix})
			quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
			for _, in := range [][]string{{dir + "/outside.properties"}, {dir + "/common", dir + "/" + env}} {
				l := &config.Loader{Vars: vars, Log: quiet}
				d, err := l.LoadPaths(in)
				if err != nil {
					t.Fatal(err)
				}
				for k, v := range d {
					desired[k] = v
				}
			}
			var buf bytes.Buffer
			log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			if !checkKeyFolder(newRefState(desired, nil, nil, nil, prefix+"/", nil), nil, true, nil, log) {
				t.Fatalf("key/folder check failed:\n%s", buf.String())
			}
			if n := strings.Count(buf.String(), "keys below are added to its map"); n < 3 {
				t.Errorf("expected at least 3 include-and-extend keys, got %d:\n%s", n, buf.String())
			}
		})
	}
}
