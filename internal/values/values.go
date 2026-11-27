// Package values recognises structured Consul values (JSON, YAML, PEM
// certificates and keys, base64 text), validates them and renders them
// in a readable form for diffs and the audit trail.
package values

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Kind is the detected type of a value.
type Kind string

const (
	Plain  Kind = ""
	JSON   Kind = "json"
	YAML   Kind = "yaml"
	PEM    Kind = "pem"
	XML    Kind = "xml"
	Base64 Kind = "base64"
	TOML   Kind = "toml"
	HCL    Kind = "hcl"
	JWT    Kind = "jwt"
)

// Detect returns the kind of a value, mainly from its content, so JSON
// or YAML inside a single value is recognised too. A kind is only
// returned on strong signals, so ordinary text is never reported:
//
//   - an extension of the @include file or the key decides: .json, .yaml,
//     .yml, .toml, .hcl, .tf, .nomad, .xml, .pem, .crt, .cer, .key, .jwt,
//     .b64, .base64;
//   - a PEM block ("-----BEGIN ") is PEM;
//   - header.payload.signature with a JSON header containing "alg" is JWT;
//   - "<?xml" is XML; other <...> content only when it is well-formed XML
//     (HTML such as "<br>" is left alone);
//   - {...} or [...] is JSON when it parses, or when it has JSON structure
//     ("key": or ["...") but does not parse; "{env}" stays plain text;
//   - blocks like `job "web" {` with key = value lines (and no lines
//     ending in ";", like nginx) are HCL;
//   - [tables] and key = <TOML value> lines are TOML (INI files with
//     unquoted values are not);
//   - "---" or several lines that mostly look like YAML ("key: value",
//     "- item") is YAML.
//
// Base64 is only detected by extension: almost any word is valid base64.
func Detect(key, value, includeFile string) Kind {
	for _, name := range []string{includeFile, key} {
		switch strings.ToLower(filepath.Ext(name)) {
		case ".json":
			return JSON
		case ".yaml", ".yml":
			return YAML
		case ".toml":
			return TOML
		case ".hcl", ".tf", ".nomad":
			return HCL
		case ".pem", ".crt", ".cer", ".key":
			return PEM
		case ".xml":
			return XML
		case ".jwt":
			return JWT
		case ".b64", ".base64":
			return Base64
		}
	}
	t := strings.TrimSpace(value)
	if strings.Contains(t, "-----BEGIN ") {
		return PEM
	}
	if isJWT(t) {
		return JWT
	}
	if strings.HasPrefix(t, "<?xml") {
		return XML
	}
	if strings.HasPrefix(t, "<") && strings.HasSuffix(t, ">") && len(Validate(XML, t, time.Time{})) == 0 {
		return XML
	}
	if ((strings.HasPrefix(t, "{") && strings.HasSuffix(t, "}")) || (strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]"))) &&
		(json.Valid([]byte(t)) || jsonStructure.MatchString(t)) {
		return JSON
	}
	if strings.HasPrefix(t, "---") {
		return YAML
	}
	if looksLikeHCL(t) {
		return HCL
	}
	if looksLikeTOML(t) {
		return TOML
	}
	if looksLikeYAML(t) {
		return YAML
	}
	return Plain
}

// jsonStructure matches a quoted object key ("name":) or an array that
// starts with a string (["a", ...).
var jsonStructure = regexp.MustCompile(`"[^"\n]*"\s*:|^\[\s*"`)

// yamlLine matches "key: value", "key:" and "- item" lines.
var yamlLine = regexp.MustCompile(`^\s*(- |-$|[A-Za-z0-9_.'"/-]+:(\s|$))`)

// looksLikeYAML is true for values of at least two lines where most
// non-comment lines look like YAML.
func looksLikeYAML(t string) bool {
	var lines, matches int
	for _, l := range strings.Split(t, "\n") {
		if s := strings.TrimSpace(l); s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		lines++
		if yamlLine.MatchString(l) {
			matches++
		}
	}
	return lines >= 2 && matches*10 >= lines*7
}

// Problem is a validation result.
type Problem struct {
	Error bool   // invalid value; otherwise a warning
	Msg   string // what is wrong
}

// Validate checks a value of the given kind. now is used for certificate
// expiry: expired or expiring within 30 days gives a warning.
func Validate(kind Kind, value string, now time.Time) []Problem {
	switch kind {
	case JSON:
		var v any
		if err := json.Unmarshal([]byte(value), &v); err != nil {
			return []Problem{{true, "invalid JSON: " + err.Error()}}
		}
	case YAML:
		var v any
		dec := yaml.NewDecoder(strings.NewReader(value))
		for {
			err := dec.Decode(&v)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return []Problem{{true, "invalid YAML: " + err.Error()}}
			}
		}
	case PEM:
		return validatePEM(value, now)
	case TOML:
		return validateTOML(value)
	case HCL:
		return validateHCL(value)
	case JWT:
		return validateJWT(value, now)
	case XML:
		dec := xml.NewDecoder(strings.NewReader(value))
		depth, roots := 0, 0
		for {
			tok, err := dec.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return []Problem{{true, "invalid XML: " + err.Error()}}
			}
			switch tok.(type) {
			case xml.StartElement:
				if depth == 0 {
					roots++
				}
				depth++
			case xml.EndElement:
				depth--
			}
		}
		if roots != 1 {
			return []Problem{{true, fmt.Sprintf("invalid XML: %d root elements, want 1", roots)}}
		}
	case Base64:
		if _, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(value), "")); err != nil {
			return []Problem{{true, "invalid base64: " + err.Error()}}
		}
	}
	return nil
}

func validatePEM(value string, now time.Time) []Problem {
	var problems []Problem
	rest := []byte(value)
	blocks := 0
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		blocks++
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			problems = append(problems, Problem{true, fmt.Sprintf("certificate %d: %v", blocks, err)})
			continue
		}
		switch left := cert.NotAfter.Sub(now); {
		case left < 0:
			problems = append(problems, Problem{false, fmt.Sprintf("certificate %q expired on %s", cert.Subject.String(), cert.NotAfter.UTC().Format(time.DateOnly))})
		case left < 30*24*time.Hour:
			problems = append(problems, Problem{false, fmt.Sprintf("certificate %q expires on %s", cert.Subject.String(), cert.NotAfter.UTC().Format(time.DateOnly))})
		}
	}
	if blocks == 0 {
		problems = append(problems, Problem{true, "no valid PEM block found"})
	} else if strings.Contains(string(rest), "-----BEGIN ") {
		problems = append(problems, Problem{true, fmt.Sprintf("PEM block %d is not valid", blocks+1)})
	}
	return problems
}

// Describe returns a readable rendering of a value for diffs and the
// audit trail, and a label saying what was rendered ("" = shown as is):
//   - PEM certificates: subject, issuer, validity, SANs, fingerprint;
//     private keys only by type and fingerprint (no key material);
//   - JWTs: header and claims (times readable), not the signature;
//   - base64 that decodes to text (or to PEM) is shown decoded.
func Describe(value string) (string, string) {
	if t := strings.TrimSpace(value); isJWT(t) {
		if text, ok := describeJWT(t); ok {
			return text, "JWT claims"
		}
	}
	if strings.Contains(value, "-----BEGIN ") {
		if text, ok := describePEM(value); ok {
			return text, "certificate summary"
		}
	}
	if dec, ok := decodeBase64Text(value); ok {
		if strings.Contains(dec, "-----BEGIN ") {
			if text, ok := describePEM(dec); ok {
				return text, "base64, certificate summary"
			}
		}
		return dec, "base64, decoded"
	}
	return value, ""
}

func describePEM(value string) (string, bool) {
	var b strings.Builder
	rest := []byte(value)
	n := 0
	for {
		var block *pem.Block
		before := rest
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		// Keep text around the blocks (comments, other lines) visible.
		if idx := bytes.Index(before, []byte("-----BEGIN ")); idx > 0 {
			if pre := strings.TrimSpace(string(before[:idx])); pre != "" {
				b.WriteString(pre + "\n")
			}
		}
		n++
		sum := sha256.Sum256(block.Bytes)
		fp := fingerprint(sum[:])
		if block.Type != "CERTIFICATE" {
			if strings.Contains(block.Type, "PRIVATE KEY") {
				fmt.Fprintf(&b, "%s (content hidden)\n  SHA-256: %s\n", block.Type, fp)
			} else {
				fmt.Fprintf(&b, "%s\n  SHA-256: %s\n", block.Type, fp)
			}
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			fmt.Fprintf(&b, "CERTIFICATE (unparsable: %v)\n  SHA-256: %s\n", err, fp)
			continue
		}
		fmt.Fprintf(&b, "Certificate %d\n", n)
		fmt.Fprintf(&b, "  Subject:    %s\n", cert.Subject.String())
		fmt.Fprintf(&b, "  Issuer:     %s\n", cert.Issuer.String())
		fmt.Fprintf(&b, "  Serial:     %s\n", cert.SerialNumber.Text(16))
		fmt.Fprintf(&b, "  Not before: %s\n", cert.NotBefore.UTC().Format(time.RFC3339))
		fmt.Fprintf(&b, "  Not after:  %s\n", cert.NotAfter.UTC().Format(time.RFC3339))
		if sans := subjectAltNames(cert); sans != "" {
			fmt.Fprintf(&b, "  SANs:       %s\n", sans)
		}
		fmt.Fprintf(&b, "  Key:        %s\n", keyDescription(cert))
		if cert.IsCA {
			fmt.Fprintf(&b, "  CA:         true\n")
		}
		fmt.Fprintf(&b, "  SHA-256:    %s\n", fp)
	}
	if n == 0 {
		return "", false
	}
	if tail := strings.TrimSpace(string(rest)); tail != "" {
		b.WriteString(tail + "\n")
	}
	return strings.TrimSuffix(b.String(), "\n"), true
}

func subjectAltNames(c *x509.Certificate) string {
	var sans []string
	sans = append(sans, c.DNSNames...)
	for _, ip := range c.IPAddresses {
		sans = append(sans, ip.String())
	}
	sans = append(sans, c.EmailAddresses...)
	for _, u := range c.URIs {
		sans = append(sans, u.String())
	}
	return strings.Join(sans, ", ")
}

func keyDescription(c *x509.Certificate) string {
	switch k := c.PublicKey.(type) {
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA %d", k.N.BitLen())
	case *ecdsa.PublicKey:
		return "ECDSA " + k.Curve.Params().Name
	case ed25519.PublicKey:
		return "Ed25519"
	}
	return c.PublicKeyAlgorithm.String()
}

func fingerprint(b []byte) string {
	parts := make([]string, len(b))
	for i, x := range b {
		parts[i] = fmt.Sprintf("%02X", x)
	}
	return strings.Join(parts, ":")
}

// decodeBase64Text decodes value when it is (standard or URL-safe,
// possibly line-wrapped) base64 of at least 12 characters whose result is
// readable UTF-8 text.
func decodeBase64Text(value string) (string, bool) {
	compact := strings.Join(strings.Fields(value), "")
	if len(compact) < 12 || len(compact)%4 != 0 {
		return "", false
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		dec, err := enc.DecodeString(compact)
		if err != nil || len(dec) == 0 || !utf8.Valid(dec) {
			continue
		}
		readable := true
		for _, r := range string(dec) {
			if !unicode.IsPrint(r) && !unicode.IsSpace(r) {
				readable = false
				break
			}
		}
		if readable {
			return string(dec), true
		}
	}
	return "", false
}
