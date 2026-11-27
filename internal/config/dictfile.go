package config

import (
	"bufio"
	"encoding/base64"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Encoding selects how values are written by WriteDict.
type Encoding int

const (
	// Readable replaces newlines by tabs and carriage returns by spaces
	// so every key stays on one line.
	Readable Encoding = iota
	Base64
	URLEncoded
)

// WriteDict writes key=value lines sorted by key, so the output is
// stable between runs and easy to diff.
func WriteDict(path string, dict map[string]string, enc Encoding) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	for _, k := range slices.Sorted(maps.Keys(dict)) {
		w.WriteString(k + "=" + encodeValue(dict[k], enc) + "\n")
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// WriteLines writes "index=line" entries, one per line.
func WriteLines(path string, lines []string) error {
	var sb strings.Builder
	for i, l := range lines {
		sb.WriteString(strconv.Itoa(i) + "=" + encodeValue(l, Readable) + "\n")
	}
	return os.WriteFile(path, []byte(sb.String()), 0o644)
}

func encodeValue(v string, enc Encoding) string {
	switch enc {
	case Base64:
		return base64.StdEncoding.EncodeToString([]byte(v))
	case URLEncoded:
		return url.QueryEscape(v)
	default:
		return strings.NewReplacer("\n", "\t", "\r", " ").Replace(v)
	}
}
