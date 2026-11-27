package values

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"
)

func makeCert(t *testing.T, cn string, notAfter time.Time) (certPEM, keyPEM string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(4242),
		Subject:      pkix.Name{CommonName: cn, Organization: []string{"Example"}},
		NotBefore:    notAfter.Add(-365 * 24 * time.Hour),
		NotAfter:     notAfter,
		DNSNames:     []string{cn, "www." + cn},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, _ := x509.MarshalECPrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}))
}

func TestDetect(t *testing.T) {
	cases := []struct {
		key, value, include string
		kind                Kind
	}{
		// By extension.
		{"app/conf", "x", "settings.json", JSON},
		{"app/conf.yaml", "a", "", YAML},
		{"app/ca", "x", "ca.crt", PEM},
		{"app/conf", "<a/>", "pom.xml", XML},
		{"app/secret.b64", "dGVzdA==", "", Base64},
		// JSON by content, also invalid JSON with clear JSON structure.
		{"app/conf", `{"a":1}`, "", JSON},
		{"app/conf", `{"a": 1,}`, "", JSON},
		{"app/list", `[1, 2]`, "", JSON},
		{"app/list", `["a", "b",]`, "", JSON},
		{"app/tmpl", "{env}", "", Plain},
		{"app/tmpl", "{ not json }", "", Plain},
		{"app/ini", "[section]", "", Plain},
		// YAML by content.
		{"app/conf", "---\na: 1", "", YAML},
		{"app/conf", "server:\n  port: 8080\n  hosts:\n    - a\n    - b", "", YAML},
		{"app/conf", "name: x", "", Plain}, // one line: plain text
		{"app/nginx", "server {\n  listen 80;\n}", "", Plain},
		{"app/props", "a=1\nb=2", "", Plain},
		// XML by content; HTML that is not well-formed stays plain.
		{"app/conf", "<?xml version=\"1.0\"?><a/>", "", XML},
		{"app/conf", "<config><a>1</a></config>", "", XML},
		{"app/html", "<p>line<br>more</p>", "", Plain},
		// PEM by content.
		{"app/ca", "-----BEGIN CERTIFICATE-----\n...", "", PEM},
		{"app/name", "plain", "", Plain},
	}
	for _, c := range cases {
		if k := Detect(c.key, c.value, c.include); k != c.kind {
			t.Errorf("Detect(%q,%q,%q) = %q want %q", c.key, c.value, c.include, k, c.kind)
		}
	}
}

func TestValidate(t *testing.T) {
	now := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	valid, _ := makeCert(t, "ok.example.com", now.AddDate(1, 0, 0))
	expired, _ := makeCert(t, "old.example.com", now.AddDate(0, 0, -1))
	soon, _ := makeCert(t, "soon.example.com", now.AddDate(0, 0, 10))
	broken := "-----BEGIN CERTIFICATE-----\nnot base64 !!\n-----END CERTIFICATE-----\n"

	check := func(name string, kind Kind, value string, wantErr, wantWarn bool) {
		t.Helper()
		var gotErr, gotWarn bool
		for _, p := range Validate(kind, value, now) {
			if p.Error {
				gotErr = true
			} else {
				gotWarn = true
			}
		}
		if gotErr != wantErr || gotWarn != wantWarn {
			t.Errorf("%s: err=%v warn=%v, want err=%v warn=%v (%v)", name, gotErr, gotWarn, wantErr, wantWarn, Validate(kind, value, now))
		}
	}
	check("json ok", JSON, `{"a":[1,2]}`, false, false)
	check("json bad", JSON, `{"a":1,}`, true, false)
	check("yaml ok", YAML, "a: 1\nb:\n  - x\n---\nc: 2\n", false, false)
	check("yaml bad", YAML, "a: 1\n\tb: 2\n", true, false)
	check("cert ok", PEM, valid, false, false)
	check("cert expired", PEM, expired, false, true)
	check("cert expires soon", PEM, soon, false, true)
	check("cert broken", PEM, broken, true, false)
	check("no pem", PEM, "just text", true, false)
	check("xml ok", XML, `<?xml version="1.0"?><a x="1"><b>t</b></a>`, false, false)
	check("xml unclosed", XML, `<?xml version="1.0"?><a><b></a>`, true, false)
	check("xml two roots", XML, `<a/><b/>`, true, false)
	check("base64 ok", Base64, "dGVz\ndA==", false, false)
	check("base64 bad", Base64, "dGVzdA=!", true, false)
}

func TestDescribeCertificateAndKey(t *testing.T) {
	cert, key := makeCert(t, "api.example.com", time.Date(2030, 1, 7, 8, 8, 34, 0, time.UTC))
	text, label := Describe("# ca bundle\n" + cert + key)
	for _, want := range []string{"# ca bundle", "Certificate 1", "Subject:    CN=api.example.com,O=Example",
		"Not after:  2030-01-07T08:08:34Z", "SANs:       api.example.com, www.api.example.com",
		"Key:        ECDSA P-256", "EC PRIVATE KEY (content hidden)"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if label != "certificate summary" || strings.Contains(text, "MII") {
		t.Fatalf("label=%q, raw PEM visible:\n%s", label, text)
	}
}

func TestDescribeBase64(t *testing.T) {
	text := "username=admin\npassword-file=/run/secret\n"
	if got, label := Describe(base64.StdEncoding.EncodeToString([]byte(text))); got != text || label != "base64, decoded" {
		t.Fatalf("text: %q %q", got, label)
	}
	cert, _ := makeCert(t, "b64.example.com", time.Now().AddDate(1, 0, 0))
	if got, label := Describe(base64.StdEncoding.EncodeToString([]byte(cert))); !strings.Contains(got, "CN=b64.example.com") || label != "base64, certificate summary" {
		t.Fatalf("cert: %q %q", got, label)
	}
	for _, plain := range []string{"test1234", "abcdefghijkl", "server1-oracle.PROD.ABC.com",
		base64.StdEncoding.EncodeToString([]byte{0, 1, 2, 3, 255, 254, 253, 252, 10, 11, 12, 13})} {
		if got, label := Describe(plain); got != plain || label != "" {
			t.Errorf("%q should be shown as is, got %q (%s)", plain, got, label)
		}
	}
}
