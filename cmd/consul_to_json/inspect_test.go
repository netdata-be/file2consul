package main

import (
	"strings"
	"testing"
)

func TestInspectYAML(t *testing.T) {
	srv, _ := fakeConsul(t, map[string]string{
		"env/uat/app/port":                   "8080",
		"env/uat/app/image/tag":              "#includeConsulKey shared/img/tag",
		"env/uat/app/rabbitmq":               "#includeConsulKey env/uat/services/rabbitmq",
		"env/uat/services/rabbitmq/hostname": "mq.example.org",
		"env/uat/services/rabbitmq/port":     "5672",
		"env/uat/vault/address":              "vault.example.org",
		"shared/img/tag":                     "1.4.2",
	})
	b := newTestBuilder(srv)
	if err := b.prefetchIncludes("env/uat"); err != nil {
		t.Fatal(err)
	}
	got, _, err := b.build("env/uat")
	if err != nil {
		t.Fatal(err)
	}
	got.(map[string]any)["vault"].(map[string]any)["token"] = "s.secret"
	paths := map[string]string{}
	collectConsulPaths(got, "", paths)
	raw := func(k string) (string, bool) { kv, ok := b.store.keys[k]; return string(kv.Value), ok }
	out, err := inspectYAML(got, paths, "env/uat", raw)
	if err != nil {
		t.Fatal(err)
	}
	y := string(out)
	for _, want := range []string{
		"app:\n  port: 8080\n",
		"    tag: 1.4.2 # from shared/img/tag\n", // include of one key
		"  rabbitmq: # from services/rabbitmq\n", // include of a folder: once, at the folder
		"    hostname: mq.example.org\n",
		"  token: '[redacted]'\n",
	} {
		if !strings.Contains(y, want) {
			t.Errorf("lacks %q:\n%s", want, y)
		}
	}
	for _, unwanted := range []string{"s.secret", "_consul_path", "hostname: mq.example.org # from"} {
		if strings.Contains(y, unwanted) {
			t.Errorf("must not contain %q:\n%s", unwanted, y)
		}
	}
	if !strings.Contains(got.(map[string]any)["vault"].(map[string]any)["token"].(string), "s.secret") {
		t.Error("the document itself must keep the token")
	}
}

func TestYAMLFileFlag(t *testing.T) {
	if got := defaultYAMLFile("stage_02/consul.auto.tfvars.json"); got != "stage_02/consul.vars.yaml" {
		t.Errorf("defaultYAMLFile = %q", got)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-b", "x", "-f", "out/consul.auto.tfvars.json"}, "out/consul.vars.yaml"},
		{[]string{"-b", "x", "-f", "out/consul.auto.tfvars.json", "--yaml-file=off"}, ""},
		{[]string{"-b", "x", "-f", "a.json", "--yaml-file=b.yaml"}, "b.yaml"},
		{[]string{"-b", "x"}, ""},                               // stdout: no extra file
		{[]string{"-b", "x", "-f", "a.yaml", "-o", "yaml"}, ""}, // already YAML
	} {
		cfg, err := parseArgs(c.args)
		if err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		if cfg.yamlFile != c.want {
			t.Errorf("%v: yamlFile = %q, want %q", c.args, cfg.yamlFile, c.want)
		}
	}
}
