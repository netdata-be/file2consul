package config

import (
	"bufio"
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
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

// ConvertOptions tune Convert and ConvertFiles.
type ConvertOptions struct {
	// Sorted orders every level: keys with a value first, then folders,
	// each alphabetically. Otherwise the order of the files is kept.
	Sorted bool
	// Grouped puts an empty line around every folder block, so that the
	// keys of a folder (e.g. image: name, registry, tag) stand together.
	Grouped bool
	// Relative writes keys relative to file2consul -relative: this leading
	// key segment (e.g. "{PATH}", compared without case) is removed, other
	// keys are written absolute with a leading "/". "" keeps keys as is.
	Relative string
}

// Convert turns the key = value file at path into a YAML input file with
// the same keys and values, to be written to YAMLName(path): key paths
// become nested mappings, values are quoted only where YAML needs it,
// comment lines are kept above the next key.
func (l *Loader) Convert(path string, opt ConvertOptions) ([]byte, error) {
	return l.ConvertFiles([]string{path}, YAMLName(path), opt)
}

// ConvertFiles converts several property files into one YAML file, to be
// written to target. Files are merged in order; a later file overrides
// keys of an earlier one, like -in. @include paths are rewritten relative
// to the directory of target.
//
// The result is read back with the YAML loader and compared with the
// property files (both without interpolation, includes resolved); any
// difference is an error.
func (l *Loader) ConvertFiles(files []string, target string, opt ConvertOptions) ([]byte, error) {
	root := &keyNode{index: map[string]*keyNode{}}
	var trailing []string
	raw := &Loader{Vars: NewVars(nil), Log: l.Log}
	want := map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		if isYAMLFile(f, data) {
			return nil, fmt.Errorf("%s is already a YAML file", f)
		}
		rest, err := parseProperties(root, data, filepath.Dir(f), includeRewriter(f, target), opt.Relative)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		trailing = append(trailing, rest...)
		if err := raw.loadProperties(f, data, want); err != nil {
			return nil, err
		}
	}
	out, err := emitYAML(root, trailing, opt)
	if err != nil {
		return nil, err
	}

	if opt.Relative != "" {
		// Read back relative to the same prefix, written canonically.
		want = canonicalPrefix(want, opt.Relative)
		raw.KeyPrefix = opt.Relative + "/"
	}
	wantSkipped := skippedKeys(raw.Skipped, want)
	raw.Skipped = nil
	got := map[string]string{}
	name := files[0]
	if len(files) > 1 {
		name = fmt.Sprintf("%d files", len(files))
	}
	if err := raw.loadYAML(target, out, got); err != nil {
		return nil, fmt.Errorf("%s: converted YAML does not load: %w", name, err)
	}
	if !maps.Equal(want, got) || !maps.Equal(wantSkipped, skippedKeys(raw.Skipped, got)) {
		return nil, fmt.Errorf("%s: converted YAML gives other keys or values: %s", name, firstDifference(want, got))
	}
	return out, nil
}

// includeRewriter returns how an "@file" value of src is written in
// target: unchanged in the same directory, otherwise relative to target.
func includeRewriter(src, target string) func(string) string {
	from, err1 := filepath.Abs(filepath.Dir(src))
	to, err2 := filepath.Abs(filepath.Dir(target))
	if err1 != nil || err2 != nil || from == to {
		return func(inc string) string { return inc }
	}
	return func(inc string) string {
		rel, err := filepath.Rel(to, filepath.Join(from, inc))
		if err != nil {
			return inc // the check after converting reports it
		}
		return filepath.ToSlash(rel)
	}
}

// canonicalPrefix writes the leading segment prefix of the keys of dict
// in one spelling ({path}/x -> {PATH}/x).
func canonicalPrefix(dict map[string]string, prefix string) map[string]string {
	out := make(map[string]string, len(dict))
	for k, v := range dict {
		if rest, ok := cutPrefixFold(k, prefix+"/"); ok {
			k = prefix + "/" + rest
		}
		out[k] = v
	}
	return out
}

func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

// skippedKeys returns the keys of skipped @include lines that have no
// value from another line: those are not written and never pruned.
func skippedKeys(skipped []SkippedInclude, dict map[string]string) map[string]bool {
	out := map[string]bool{}
	for _, sk := range skipped {
		if _, set := dict[sk.Key]; !set {
			out[sk.Key] = true
		}
	}
	return out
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

// parseProperties parses key = value lines like loadProperties does
// (without interpolation and includes) into root. It returns the comment
// lines after the last key.
func parseProperties(root *keyNode, data []byte, dir string, include func(string) string, relative string) ([]string, error) {
	var last *keyNode
	var comments []string
	skipping := false // after a skipped line: ignore its + continuation lines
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
		case strings.HasPrefix(line, "+") && len(line) > 1 && skipping:
			continue
		case strings.HasPrefix(line, "+") && len(line) > 1 && last != nil:
			*last.value += "\t" + strings.TrimSpace(line[1:])
			continue
		}
		skipping = false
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
		parts := strings.Split(key, "/")
		if relative != "" {
			if rest, ok := cutPrefixFold(key, relative+"/"); ok && rest != "" {
				parts = strings.Split(rest, "/")
			} else {
				parts[0] = "/" + parts[0] // absolute: outside the prefix
			}
		}
		n := root
		for _, part := range parts {
			n = n.child(part)
		}
		val := strings.TrimSpace(v)
		if inc, ok := strings.CutPrefix(val, "@"); ok {
			// A missing include file skips the line and an earlier
			// definition stays (loadProperties); without one, the
			// include is written and skipped by the YAML loader too.
			if _, err := os.Stat(filepath.Join(dir, inc)); err != nil && n.value != nil {
				skipping, last = true, nil
				continue
			}
			val = "@" + include(inc)
		}
		n.value = &val // a repeated key: the last value wins, as in loadProperties
		if len(comments) > 0 {
			n.comment = strings.Join(comments, "\n")
			comments = nil
		}
		last = n
	}
	return comments, sc.Err()
}

func emitYAML(root *keyNode, trailing []string, opt ConvertOptions) ([]byte, error) {
	doc := &yaml.Node{Kind: yaml.MappingNode}
	writeKeyNodes(doc, root.children, "", opt.Sorted)
	if len(trailing) > 0 {
		doc.FootComment = strings.Join(trailing, "\n")
	}
	var b bytes.Buffer
	b.WriteString("---\n")
	if len(root.children) == 0 {
		if doc.FootComment != "" {
			b.WriteString(doc.FootComment + "\n")
		}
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
	if opt.Grouped {
		return GroupBlocks(b.Bytes()), nil
	}
	return b.Bytes(), nil
}

// GroupBlocks inserts an empty line before every folder (a key whose
// next line is indented deeper) and after the end of every folder block,
// except at the start of a block. Comment lines stay with their key.
func GroupBlocks(data []byte) []byte {
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }
	isComment := func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "#") }
	// keyLine returns the index of the key line a unit starting at i
	// belongs to (skipping its comment lines).
	keyLine := func(i int) int {
		for i < len(lines) && isComment(lines[i]) {
			i++
		}
		return i
	}
	isFolder := func(k int) bool {
		if k >= len(lines) || !strings.HasSuffix(lines[k], ":") {
			return false
		}
		next := keyLine(k + 1)
		return next < len(lines) && indent(lines[next]) > indent(lines[k])
	}
	// blockScalar reports whether line k starts a literal or folded block
	// (key: |, key: >-, - |2): its content lines are copied as they are.
	blockScalar := regexp.MustCompile(`(^|:|-)\s+[|>][-+0-9]*\s*(#.*)?$`)
	var out []string
	prevKey := -1 // key line of the previous unit
	for i := 0; i < len(lines); {
		if lines[i] == "---" || strings.TrimSpace(lines[i]) == "" {
			out = append(out, lines[i])
			i++
			continue
		}
		k := keyLine(i)
		if k >= len(lines) { // trailing comments
			out = append(out, lines[i:]...)
			break
		}
		if prevKey >= 0 {
			pi, ki := indent(lines[prevKey]), indent(lines[k])
			blockEnded := pi > ki
			sibling := pi == ki && (isFolder(k) || isFolder(prevKey))
			if (blockEnded || sibling) && out[len(out)-1] != "" {
				out = append(out, "")
			}
		}
		out = append(out, lines[i:k+1]...)
		prevKey, i = k, k+1
		if blockScalar.MatchString(lines[k]) {
			// Copy the block content: deeper indented or empty lines.
			for i < len(lines) && (strings.TrimSpace(lines[i]) == "" || indent(lines[i]) > indent(lines[k])) {
				out = append(out, lines[i])
				i++
			}
		}
	}
	return []byte(strings.Join(out, "\n") + "\n")
}

// sortedKeyNodes orders one level for ConvertOptions.Sorted: keys with a
// value (and nothing below them) first, then folders, each alphabetically.
func sortedKeyNodes(nodes []*keyNode) []*keyNode {
	out := slices.Clone(nodes)
	isFolder := func(n *keyNode) bool { return len(n.children) > 0 }
	slices.SortStableFunc(out, func(a, b *keyNode) int {
		if fa, fb := isFolder(a), isFolder(b); fa != fb {
			if fa {
				return 1
			}
			return -1
		}
		return strings.Compare(a.name, b.name)
	})
	return out
}

// writeKeyNodes adds nodes to the mapping m, one nesting level per key
// segment. A key that has a value and keys below it (e.g. an
// #includeConsulKey that is extended) is written as a value plus
// "key/child" entries, because a YAML key cannot be both.
func writeKeyNodes(m *yaml.Node, nodes []*keyNode, prefix string, sorted bool) {
	if sorted {
		nodes = sortedKeyNodes(nodes)
	}
	for _, n := range nodes {
		name := prefix + n.name
		if n.value != nil {
			k := &yaml.Node{Kind: yaml.ScalarNode, Value: name, HeadComment: n.comment}
			// No tag: plain style unless YAML needs quotes. The loader
			// takes every scalar as written, so true/1.10 stay text.
			v := &yaml.Node{Kind: yaml.ScalarNode, Value: *n.value}
			m.Content = append(m.Content, k, v)
			if len(n.children) > 0 {
				writeKeyNodes(m, n.children, name+"/", sorted)
			}
			continue
		}
		sub := &yaml.Node{Kind: yaml.MappingNode}
		writeKeyNodes(sub, n.children, "", sorted)
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: name, HeadComment: n.comment}, sub)
	}
}
