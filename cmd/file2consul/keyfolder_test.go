package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/netdata-be/file2consul/internal/consul"
)

// outsideConsul serves keys outside the prefix (list and single reads).
func outsideConsul(t *testing.T, kv map[string]string) *consul.Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/v1/kv/")
		if r.URL.Query().Has("keys") {
			var keys []string
			for k := range kv {
				if strings.HasPrefix(k, key) {
					keys = append(keys, k)
				}
			}
			if len(keys) == 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			json.NewEncoder(w).Encode(keys)
			return
		}
		v, ok := kv[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{{"Key": key, "Value": base64.StdEncoding.EncodeToString([]byte(v))}})
	}))
	t.Cleanup(srv.Close)
	return consul.NewClient(srv.URL, "")
}

func TestCheckKeyFolder(t *testing.T) {
	client := outsideConsul(t, map[string]string{
		"images/web/tag":  "1.2.3",
		"images/web/name": "web",
		"other/folder":    "#includeConsulKey images/web",
	})
	cases := []struct {
		name    string
		desired map[string]string
		current map[string]consul.Entry
		plan    []change
		ok      bool
		logged  string
	}{
		{"no conflict", map[string]string{"app/db": "x", "app/db-host": "y", "app/dbx/a": "z"}, nil, nil, true, ""},
		{"text and folder", map[string]string{"app/db": "x", "app/db/host": "y"}, nil, nil, false, "its value is text or a number"},
		{"text over a Consul folder", map[string]string{"app/db": "x"}, map[string]consul.Entry{"app/db/host": {Value: "y"}}, nil, false, "key is also a folder"},
		{"Consul folder pruned", map[string]string{"app/db": "x"}, map[string]consul.Entry{"app/db/host": {Value: "y"}},
			[]change{{kind: kindDelete, key: "app/db/host"}}, true, ""},
		{"empty key is ignored", map[string]string{"app/db": "", "app/db/host": "y"}, nil, nil, true, ""},
		{"folder marker is ignored", map[string]string{"app/db/host": "y"}, map[string]consul.Entry{"app/db/": {}}, nil, true, ""},
		{"only in Consul: warning", map[string]string{"app/x": "1"}, map[string]consul.Entry{"app/a": {Value: "1"}, "app/a/b": {Value: "2"}}, nil, true, "not written by this run"},
		// include and extend: the keys below are added to the included map
		{"include of a folder in the config", map[string]string{
			"app/services/rabbitmq/host": "mq", "app/svc/rabbitmq": "#includeConsulKey app/services/rabbitmq", "app/svc/rabbitmq/exchange": "events",
		}, nil, nil, true, ""},
		{"include of a folder outside the prefix", map[string]string{"app/img": "#includeConsulKey images/web", "app/img/pull": "always"}, nil, nil, true, ""},
		{"include of an include of a folder", map[string]string{"app/img": "#includeConsulKey other/folder", "app/img/pull": "always"}, nil, nil, true, ""},
		{"JSON object and folder", map[string]string{"app/cfg": `{"a": 1}`, "app/cfg/b": "2"}, nil, nil, true, ""},
		{"include of a single key", map[string]string{"app/tag": "#includeConsulKey images/web/tag", "app/tag/x": "1"}, nil, nil, false, "an include of images/web/tag, which is text or a number"},
		{"list and folder", map[string]string{"app/l": `["a"]`, "app/l/x": "1"}, nil, nil, false, "its value is a list"},
	}
	for _, c := range cases {
		var buf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&buf, nil))
		got := checkKeyFolder(newRefState(c.desired, c.current, nil, c.plan, "app/", client), nil, false, nil, log)
		if got != c.ok {
			t.Errorf("%s: ok = %v, want %v (log: %s)", c.name, got, c.ok, buf.String())
		}
		if c.logged != "" && !strings.Contains(buf.String(), c.logged) {
			t.Errorf("%s: log %q does not contain %q", c.name, buf.String(), c.logged)
		}
		if c.logged == "" && buf.Len() > 0 {
			t.Errorf("%s: unexpected log %q", c.name, buf.String())
		}
	}
}
