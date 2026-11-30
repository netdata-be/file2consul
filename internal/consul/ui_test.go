package consul

import "testing"

func TestUIURL(t *testing.T) {
	for _, c := range []struct {
		key    string
		folder bool
		want   string
	}{
		{"app/db/vault_path", false, "https://c:8501/ui/dc1/kv/app/db/vault_path/edit"},
		{"/app/db/vault_path/", true, "https://c:8501/ui/dc1/kv/app/db/vault_path/"},
		{"app/a b/c#d", false, "https://c:8501/ui/dc1/kv/app/a%20b/c%23d/edit"},
	} {
		if got := UIURL("https://c:8501/", "dc1", c.key, c.folder); got != c.want {
			t.Errorf("UIURL(%q, %v) = %q, want %q", c.key, c.folder, got, c.want)
		}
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
		if got := UIBaseURL(c.api, "dri-uat"); got != c.want {
			t.Errorf("UIBaseURL(%q) = %q, want %q", c.api, got, c.want)
		}
	}
}
