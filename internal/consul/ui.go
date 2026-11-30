package consul

import (
	"cmp"
	"net/url"
	"strings"
	"sync"
)

// UIURL returns the link to key in the Consul UI at base (e.g.
// https://consul.example.com:8501) for datacenter dc: the edit page of the
// key, or with folder the folder below it.
func UIURL(base, dc, key string, folder bool) string {
	segs := strings.Split(strings.Trim(strings.TrimSpace(key), "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	u := strings.TrimRight(base, "/") + "/ui/" + url.PathEscape(dc) + "/kv/" + strings.Join(segs, "/") + "/"
	if !folder {
		u += "edit"
	}
	return u
}

// UIBaseURL derives the Consul UI URL from the API URL: a Consul DNS name
// without a datacenter (<name>.service.consul) gets the datacenter, so
// https://consul.service.consul:8501 in dc1 becomes
// https://consul.service.dc1.consul:8501. Any other URL is used as is.
func UIBaseURL(api, dc string) string {
	u, err := url.Parse(api)
	if err != nil {
		return api
	}
	name, ok := strings.CutSuffix(u.Hostname(), ".service.consul")
	if !ok || name == "" {
		return api
	}
	host := name + ".service." + dc + ".consul"
	if port := u.Port(); port != "" {
		host += ":" + port
	}
	u.Host = host
	return strings.TrimRight(u.String(), "/")
}

// UILinks returns a function that links to a key (folder false) or to the
// folder below it (folder true) in the Consul UI at ui, or, when ui is
// empty, at the URL derived from the client's URL (UIBaseURL). The
// datacenter is looked up once, the first time a link is needed; when that
// fails, onErr is called once and the function returns "".
func UILinks(c *Client, ui string, onErr func(error)) func(key string, folder bool) string {
	var once sync.Once
	var dc, base string
	return func(key string, folder bool) string {
		once.Do(func() {
			var err error
			if dc, err = c.Datacenter(); err != nil {
				if onErr != nil {
					onErr(err)
				}
				return
			}
			base = cmp.Or(ui, UIBaseURL(c.BaseURI, dc))
		})
		if dc == "" {
			return ""
		}
		return UIURL(base, dc, key, folder)
	}
}
