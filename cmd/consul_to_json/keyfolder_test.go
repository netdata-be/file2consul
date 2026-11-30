package main

import (
	"strings"
	"testing"
)

func TestKeyAndFolderErrorLinks(t *testing.T) {
	srv, _ := fakeConsul(t, map[string]string{
		"app/db/vault_path":             "#vaultPath kv/app/db",
		"app/db/vault_path/mount_point": "kv",
	})
	b := newTestBuilder(srv)
	b.KeyURL = consulUILinks(b.store.client, "", "https://consul.example:8501", b.log)
	_, _, err := b.build("app")
	if err == nil {
		t.Fatal("no error for a key with keys below it")
	}
	for _, want := range []string{
		"the value:          https://consul.example:8501/ui/dc-test/kv/app/db/vault_path/edit\n",
		"the keys below it:  https://consul.example:8501/ui/dc-test/kv/app/db/vault_path/\n",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message lacks %q:\n%v", want, err)
		}
	}

	// A datacenter that is given is used as is.
	b = newTestBuilder(srv)
	b.store.client.c.DataCenter = "dc-given"
	b.KeyURL = consulUILinks(b.store.client, "https://ui.example/", "https://consul.service.consul:8501", b.log)
	if _, _, err = b.build("app"); err == nil || !strings.Contains(err.Error(), "https://ui.example/ui/dc-given/kv/app/db/vault_path/edit") {
		t.Errorf("expected a link with dc-given:\n%v", err)
	}
}

func TestUIBaseURL(t *testing.T) {
	for _, c := range []struct{ api, want string }{
		{"https://consul.service.consul:8501", "https://consul.service.dri-uat.consul:8501"},
		{"https://consul.service.consul", "https://consul.service.dri-uat.consul"},
		{"https://consul.service.other.consul:8501", "https://consul.service.other.consul:8501"},
		{"https://consul.example.com:8501", "https://consul.example.com:8501"},
		{"http://10.0.0.1:8500", "http://10.0.0.1:8500"},
	} {
		if got := uiBaseURL(c.api, "dri-uat"); got != c.want {
			t.Errorf("uiBaseURL(%q) = %q, want %q", c.api, got, c.want)
		}
	}
}
