package render

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/netdata-be/file2consul/pkg/consulvalue"
)

type mapStore map[string]string

func (s mapStore) Get(path string) ([]KV, error) {
	var out []KV
	for k, v := range s {
		if k == path || strings.HasPrefix(k, path+"/") {
			out = append(out, KV{Key: k, Value: []byte(v)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

type nopLog struct{}

func (nopLog) Debugf(string, ...any) {}
func (nopLog) Infof(string, ...any)  {}
func (nopLog) Warnf(string, ...any)  {}
func (nopLog) Errorf(string, ...any) {}

func TestKeyAndFolderError(t *testing.T) {
	store := mapStore{
		"app/db/host":                   "db1",
		"app/db/vault_path":             "#vaultPath kv/app/db",
		"app/db/vault_path/mount_point": "kv",
		"app/db/vault_path/path":        "db",
		"app/db/vault_path/secret":      "app",
		"app/db/vault_path/x/y":         "1",
		"app/db/password":               "s3cret",
		"app/db/password/old":           "x",
	}
	_, _, err := (&Builder{Store: store, Log: nopLog{}}).Build("app/db/vault_path")
	if err == nil {
		t.Fatal("no error for a key with keys below it")
	}
	msg := err.Error()
	for _, want := range []string{
		"Consul key app/db/vault_path has a value and also keys below it",
		"app/db/vault_path             = #vaultPath kv/app/db",
		"app/db/vault_path/mount_point = ...",
		"(and 1 more key(s) below it)",
		"consul kv delete app/db/vault_path\n",
		"consul kv delete -recurse app/db/vault_path/",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}

	_, _, err = (&Builder{Store: store, Log: nopLog{}}).Build("app")
	if err == nil {
		t.Fatal("no error for a nested key with keys below it")
	}
	msg = err.Error()
	if !strings.Contains(msg, "Consul key app/db/password has a value") || !strings.Contains(msg, "app/db/password     = (text)") {
		t.Errorf("unexpected message:\n%s", msg)
	}
	if strings.Contains(msg, "s3cret") {
		t.Errorf("message shows a plain value:\n%s", msg)
	}
}

func TestConsulUIURL(t *testing.T) {
	for _, c := range []struct {
		key    string
		folder bool
		want   string
	}{
		{"app/db/vault_path", false, "https://c:8501/ui/dc1/kv/app/db/vault_path/edit"},
		{"/app/db/vault_path/", true, "https://c:8501/ui/dc1/kv/app/db/vault_path/"},
		{"app/a b/c#d", false, "https://c:8501/ui/dc1/kv/app/a%20b/c%23d/edit"},
	} {
		if got := ConsulUIURL("https://c:8501/", "dc1", c.key, c.folder); got != c.want {
			t.Errorf("ConsulUIURL(%q, %v) = %q, want %q", c.key, c.folder, got, c.want)
		}
	}
}

// A key below an #includeConsulKey overrides the included value, also
// when that value is a map (e.g. a resolved #vaultPath).
func TestIncludeOverrideOfMap(t *testing.T) {
	store := mapStore{
		"shared/db/hosts":       "db1",
		"shared/db/vault_path":  `{"mount_point": "kv", "secret": "old"}`,
		"app/db":                "#includeConsulKey shared/db",
		"app/db/vault_path":     `{"mount_point": "kv", "secret": "new"}`,
		"app/db/extra/settings": "1",
	}
	v, _, err := (&Builder{Store: store, Log: nopLog{}}).Build("app")
	if err != nil {
		t.Fatal(err)
	}
	db := v.(map[string]any)["db"].(map[string]any)
	if got := db["vault_path"].(map[string]any)["secret"]; got != "new" {
		t.Errorf("vault_path.secret = %v, want new", got)
	}
	if db["hosts"] != "db1" || db["extra"].(map[string]any)["settings"] == nil {
		t.Errorf("included or extended values missing: %v", db)
	}
}

type recLog struct{ errors []string }

func (*recLog) Debugf(string, ...any) {}
func (*recLog) Infof(string, ...any)  {}
func (*recLog) Warnf(string, ...any)  {}
func (l *recLog) Errorf(f string, a ...any) {
	l.errors = append(l.errors, fmt.Sprintf(f, a...))
}

func TestMissingIncludeMessage(t *testing.T) {
	store := mapStore{
		"cfg/test/archiver/service/image/tag":   "#includeConsulKey proj/archiver/test/image_tag",
		"proj/incoming-archiver/test/image_tag": "1.2.3",
		"proj/config/x":                         "1",
	}
	log := &recLog{}
	b := &Builder{Store: store, Log: log, KeyURL: func(k string, folder bool) string {
		return ConsulUIURL("https://ui", "dc1", k, folder)
	}}
	if _, _, err := b.Build("cfg/test"); err != nil {
		t.Fatal(err)
	}
	if !b.Warnings || len(b.Problems) != 1 || len(log.errors) != 1 {
		t.Fatalf("expected one problem, got %v / %v", b.Problems, log.errors)
	}
	msg := log.errors[0]
	for _, want := range []string{
		"Consul key cfg/test/archiver/service/image/tag includes a key that does not exist in Consul:",
		"  cfg/test/archiver/service/image/tag = #includeConsulKey proj/archiver/test/image_tag\n",
		"  proj/ exists, but has no archiver; it has:\n    config/\n    incoming-archiver/\n",
		"the key with the include:  https://ui/ui/dc1/kv/cfg/test/archiver/service/image/tag/edit",
		"the folder that exists:    https://ui/ui/dc1/kv/proj/\n",
		"Fix: create proj/archiver/test/image_tag",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	if b.Problems[0] != "cfg/test/archiver/service/image/tag: includes missing key proj/archiver/test/image_tag" {
		t.Errorf("summary = %q", b.Problems[0])
	}
}

type missingVault struct{}

func (missingVault) Check(consulvalue.Directive) (map[string]any, error) {
	return nil, &VaultError{Missing: true, Detail: "secret does not exist"}
}

func TestVaultProblemMessage(t *testing.T) {
	log := &recLog{}
	b := &Builder{Store: mapStore{"app/db/pw": "#vaultSecret kv/app/db"}, Vault: missingVault{}, Log: log}
	if _, _, err := b.Build("app"); err != nil {
		t.Fatal(err)
	}
	if len(log.errors) != 1 || !strings.Contains(log.errors[0], "Consul key app/db/pw refers to a Vault path that does not exist:\n  app/db/pw = #vaultSecret kv/app/db\n  Vault: secret does not exist\n") ||
		!strings.Contains(log.errors[0], "Fix: create the secret in Vault") {
		t.Errorf("unexpected message: %v", log.errors)
	}
}
