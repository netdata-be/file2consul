package config

import (
	"bufio"
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// propertyExtensions are replaced by .yaml when a file is converted; other
// names get .yaml appended (app -> app.yaml, app.example.org ->
// app.example.org.yaml).
var propertyExtensions = map[string]bool{
	".properties": true, ".props": true, ".prop": true, ".txt": true,
	".conf": true, ".cfg": true, ".ini": true, ".env": true,
}

// YAMLName returns the name of the YAML file a property file converts to.
func YAMLName(path string) string {
	if ext := filepath.Ext(path); propertyExtensions[strings.ToLower(ext)] {
		return strings.TrimSuffix(path, ext) + ".yaml"
	}
	return path + ".yaml"
}

// ConvertibleFiles expands paths to the property files among them. Files
// are taken as given; directories contribute the files LoadPaths would
// read as key = value lines: no YAML, data or hidden files, no @include
// targets and nothing matched by Exclude.
func (l *Loader) ConvertibleFiles(paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			out = append(out, p)
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, err
		}
		var files []string
		for _, e := range entries {
			if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") && !l.excluded(p, e.Name()) {
				files = append(files, filepath.Join(p, e.Name()))
			}
		}
		includes := l.includeTargets(files)
		for _, f := range files {
			if includes[filepath.Clean(f)] || IsDataFile(f) {
				continue
			}
			data, err := os.ReadFile(f)
			if err != nil {
				return nil, err
			}
			if !isYAMLFile(f, data) {
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// Convert turns the key = value file at path into a YAML input file with
// the same keys and values: key paths become nested mappings, values are
// quoted only where YAML needs it, comment lines are kept above the next
// key. The result is read back with the YAML loader and compared with the
// property file (both without interpolation, includes resolved relative
// to the same directory); any difference is an error.
func (l *Loader) Convert(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if isYAMLFile(path, data) {
		return nil, fmt.Errorf("%s is already a YAML file", path)
	}
	out, err := propertiesToYAML(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	raw := &Loader{Vars: NewVars(nil), Log: l.Log}
	want := map[string]string{}
	if err := raw.loadProperties(path, data, want); err != nil {
		return nil, err
	}
	wantSkipped := len(raw.Skipped)
	raw.Skipped = nil
	got := map[string]string{}
	if err := raw.loadYAML(YAMLName(path), out, got); err != nil {
		return nil, fmt.Errorf("%s: converted YAML does not load: %w", path, err)
	}
	if !maps.Equal(want, got) || len(raw.Skipped) != wantSkipped {
		return nil, fmt.Errorf("%s: converted YAML gives other keys or values: %s", path, firstDifference(want, got))
	}
	return out, nil
}

func firstDifference(want, got map[string]string) string {
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if g, ok := got[k]; !ok {
			return fmt.Sprintf("key %q is missing", k)
		} else if g != want[k] {
			return fmt.Sprintf("key %q is %q instead of %q", k, g, want[k])
		}
	}
	for _, k := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[k]; !ok {
			return fmt.Sprintf("extra key %q", k)
		}
	}
	return "skipped @includes differ"
}

// keyNode is one segment of a key path, in the order of the file.
type keyNode struct {
	name     string
	value    *string
	comment  string // comment lines above the key (with "#")
	children []*keyNode
	index    map[string]*keyNode
}

func (n *keyNode) child(name string) *keyNode {
	if c, ok := n.index[name]; ok {
		return c
	}
	c := &keyNode{name: name, index: map[string]*keyNode{}}
	n.index[name] = c
	n.children = append(n.children, c)
	return c
}

// propertiesToYAML parses key = value lines like loadProperties does
// (without interpolation and includes) and writes them as YAML.
func propertiesToYAML(data []byte) ([]byte, error) {
	root := &keyNode{index: map[string]*keyNode{}}
	var last *keyNode
	var comments []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, "#"):
			comments = append(comments, line)
			continue
		case strings.HasPrefix(line, "+") && len(line) > 1 && last != nil:
			*last.value += "\t" + strings.TrimSpace(line[1:])
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			// loadProperties ignores such lines; keep them visible.
			comments = append(comments, "# "+line)
			continue
		}
		key := strings.TrimSpace(k)
		if key == "" || strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") || strings.Contains(key, "//") {
			return nil, fmt.Errorf("line %d: key %q cannot be written as YAML key path", lineNo, key)
		}
		n := root
		for _, part := range strings.Split(key, "/") {
			n = n.child(part)
		}
		val := strings.TrimSpace(v)
		n.value = &val // a repeated key: the last value wins, as in loadProperties
		if len(comments) > 0 {
			n.comment = strings.Join(comments, "\n")
			comments = nil
		}
		last = n
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	doc := &yaml.Node{Kind: yaml.MappingNode}
	writeKeyNodes(doc, root.children, "")
	if len(comments) > 0 {
		doc.FootComment = strings.Join(comments, "\n")
	}
	var b bytes.Buffer
	b.WriteString("---\n")
	if len(root.children) == 0 {
		b.WriteString(doc.FootComment + "\n")
		return b.Bytes(), nil
	}
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{doc}}); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// writeKeyNodes adds nodes to the mapping m, one nesting level per key
// segment. A key that has a value and keys below it (e.g. an
// #includeConsulKey that is extended) is written as a value plus
// "key/child" entries, because a YAML key cannot be both.
func writeKeyNodes(m *yaml.Node, nodes []*keyNode, prefix string) {
	for _, n := range nodes {
		name := prefix + n.name
		if n.value != nil {
			k := &yaml.Node{Kind: yaml.ScalarNode, Value: name, HeadComment: n.comment}
			// No tag: plain style unless YAML needs quotes. The loader
			// takes every scalar as written, so true/1.10 stay text.
			v := &yaml.Node{Kind: yaml.ScalarNode, Value: *n.value}
			m.Content = append(m.Content, k, v)
			if len(n.children) > 0 {
				writeKeyNodes(m, n.children, name+"/")
			}
			continue
		}
		sub := &yaml.Node{Kind: yaml.MappingNode}
		writeKeyNodes(sub, n.children, "")
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: name, HeadComment: n.comment}, sub)
	}
}
