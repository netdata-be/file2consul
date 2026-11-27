package values

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// netKind is what a key name says its value should be.
type netKind string

const (
	netURL  netKind = "URL"
	netHost netKind = "host name"
	netAddr netKind = "host:port"
	netPort netKind = "port"
	netCIDR netKind = "CIDR"
	netIP   netKind = "IP address"
)

// netKinds maps the last word of a key name to the expected format. The
// plural forms accept a list (comma, space or newline separated).
var netKinds = map[string]netKind{
	"url": netURL, "uri": netURL, "endpoint": netURL, "href": netURL,
	"host": netHost, "hostname": netHost, "fqdn": netHost,
	"addr": netAddr, "address": netAddr, "hostport": netAddr,
	"port": netPort,
	"cidr": netCIDR, "subnet": netCIDR,
	"ip": netIP,
}

// keyWords splits the last segment of a key into lower-case words on
// "_", "-", "." and camelCase: "db/listenAddr" -> [listen addr].
func keyWords(key string) []string {
	seg := key[strings.LastIndex(key, "/")+1:]
	var words []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, strings.ToLower(cur.String()))
			cur.Reset()
		}
	}
	prev := rune(0)
	for _, r := range seg {
		switch {
		case r == '_' || r == '-' || r == '.':
			flush()
		case unicode.IsUpper(r) && unicode.IsLower(prev):
			flush()
			cur.WriteRune(r)
		default:
			cur.WriteRune(r)
		}
		prev = r
	}
	flush()
	return words
}

// expectedNetKind returns the format a key name asks for and whether the
// value is a list (plural name).
func expectedNetKind(key string) (netKind, bool, bool) {
	words := keyWords(key)
	if len(words) == 0 {
		return "", false, false
	}
	last := words[len(words)-1]
	if k, ok := netKinds[last]; ok {
		return k, false, true
	}
	for _, plural := range []string{"es", "s"} {
		if k, ok := netKinds[strings.TrimSuffix(last, plural)]; ok && strings.HasSuffix(last, plural) {
			return k, true, true
		}
	}
	return "", false, false
}

// CheckByKeyName checks values whose key name says what they are: URLs
// (…_url, …/endpoint), host names (…/host), host:port (…_addr), ports,
// CIDRs (…/cidr, …/subnet) and IP addresses (…_ip). Plural names accept
// a list. Problems are warnings, since a key name is only a hint. Values
// with templates or placeholders are not checked.
func CheckByKeyName(key, value string) []Problem {
	kind, list, ok := expectedNetKind(key)
	if !ok {
		return nil
	}
	items := netItems(value, list)
	if len(items) == 0 {
		return nil
	}
	var problems []Problem
	for _, item := range items {
		if msg := checkNet(kind, item); msg != "" {
			problems = append(problems, Problem{false, fmt.Sprintf("%q is not a valid %s: %s", item, kind, msg)})
		}
	}
	return problems
}

// netItems returns the values to check (none for a #directive value): a
// JSON array of strings is read
// as a list, a JSON string ("…") is unquoted, plural names may hold a
// comma/space separated list. Empty values and values with templates or
// placeholders are not checked.
func netItems(value string, list bool) []string {
	v := strings.TrimSpace(value)
	if directive.MatchString(v) {
		return nil // e.g. #includeConsulKey or #vaultPath: handled by other tools
	}
	var items []string
	var arr []any
	var str string
	switch {
	case strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]"):
		// A JSON array: check its elements. If it is not valid JSON,
		// the JSON validation already reports that; splitting it on
		// commas would only add confusing warnings.
		if json.Unmarshal([]byte(v), &arr) != nil {
			return nil
		}
		for _, a := range arr {
			items = append(items, strings.TrimSpace(fmt.Sprint(a)))
		}
	case strings.HasPrefix(v, `"`) && json.Unmarshal([]byte(v), &str) == nil:
		items = []string{strings.TrimSpace(str)}
	case list:
		items = strings.FieldsFunc(v, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	default:
		items = []string{v}
	}
	var out []string
	for _, it := range items {
		if it != "" && !strings.ContainsAny(it, "{}$%") {
			out = append(out, it)
		}
	}
	return out
}

// directive matches values that start with a "#word" directive for
// another tool, such as #includeConsulKey, #vaultPath or #vaultSecret.
var directive = regexp.MustCompile(`^#[A-Za-z]`)

var hostnameRe = regexp.MustCompile(`^(?i)[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?)*\.?$`)

func checkHost(h string) string {
	if net.ParseIP(strings.Trim(h, "[]")) != nil {
		return ""
	}
	if len(h) > 253 || !hostnameRe.MatchString(h) {
		return "invalid host name"
	}
	return ""
}

func checkPort(p string) string {
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 {
		return "port must be a number from 1 to 65535"
	}
	return ""
}

func checkNet(kind netKind, v string) string {
	switch kind {
	case netURL:
		u, err := url.Parse(v)
		switch {
		case err != nil:
			return err.Error()
		case u.Scheme == "",
			// "host:5432" parses as scheme "host" with opaque "5432".
			strings.Contains(u.Scheme, "."), u.Opaque != "" && checkPort(u.Opaque) == "":
			return "no scheme (e.g. https://)"
		case u.Host == "" && u.Opaque == "" && u.Scheme != "file" && u.Scheme != "unix":
			return "no host"
		case u.Port() != "":
			return checkPort(u.Port())
		}
	case netHost:
		if h, p, err := net.SplitHostPort(v); err == nil {
			if msg := checkHost(h); msg != "" {
				return msg
			}
			return checkPort(p)
		}
		return checkHost(v)
	case netAddr:
		// An address may be a host, host:port, host:port/path (e.g. a
		// registry), a URL or a unix socket.
		switch {
		case strings.HasPrefix(v, "unix:") || strings.HasPrefix(v, "/"):
			return ""
		case strings.Contains(v, "://"):
			return checkNet(netURL, v)
		}
		hostport, _, _ := strings.Cut(v, "/")
		h, p, err := net.SplitHostPort(hostport)
		if err != nil {
			return checkHost(hostport)
		}
		if h != "" {
			if msg := checkHost(h); msg != "" {
				return msg
			}
		}
		return checkPort(p)
	case netPort:
		return checkPort(v)
	case netCIDR:
		ip, network, err := net.ParseCIDR(v)
		if err != nil {
			return "expected address/prefix, e.g. 10.0.0.0/16"
		}
		if !ip.Equal(network.IP) {
			return "host bits set, did you mean " + network.String() + "?"
		}
	case netIP:
		if net.ParseIP(v) == nil {
			return "invalid IP address"
		}
	}
	return ""
}
