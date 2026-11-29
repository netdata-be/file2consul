package config

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Loader reads property files into a key/value map.
//
// File format, per line (leading/trailing whitespace is trimmed):
//
//	# comment
//	key=value         keys and values are interpolated with Vars
//	+more             appends "\tmore" to the previous key's value
//	key=@other.txt    value is the (interpolated) content of other.txt,
//	                  relative to the directory of the current file
type Loader struct {
	Vars       Vars
	Log        *slog.Logger
	PrintLines bool     // log every input line (diagnostics)
	Exclude    []string // glob patterns for files skipped in input directories

	// KeyPrefix makes the keys of the input files relative (-relative): it
	// is put before every key, e.g. "customers/x/uat/". A key starting
	// with "/" is absolute and taken without it. "" = keys are absolute.
	KeyPrefix string

	// Origins is filled by LoadPaths: where each key was (last) defined.
	Origins map[string]Origin

	// Skipped is filled by LoadPaths: key=@file lines whose include file
	// does not exist. Such a line is ignored as a whole (an earlier
	// definition of the key stays); the caller reports it and must not
	// prune these keys.
	Skipped []SkippedInclude

	// Unused is filled by LoadPaths: data files (JSON, certificates, ...)
	// in an input directory that no key includes with @file. They are not
	// read as property files; the caller reports them.
	Unused []string
}

// dataExtensions are file types that are never property or YAML input
// files: in an input directory they are only useful as an @include target.
var dataExtensions = map[string]bool{
	".json": true, ".pem": true, ".crt": true, ".cer": true, ".key": true, ".p12": true,
	".xml": true, ".toml": true, ".hcl": true, ".tf": true, ".nomad": true, ".jwt": true,
	".b64": true, ".base64": true, ".md": true, ".csv": true, ".sql": true, ".sh": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".svg": true, ".pdf": true,
	".zip": true, ".gz": true, ".tgz": true, ".tar": true,
}

// IsDataFile reports whether name has an extension of a data file (see
// Loader.Unused).
func IsDataFile(name string) bool {
	return dataExtensions[strings.ToLower(filepath.Ext(name))]
}

// SkippedInclude is a key=@file line skipped because file does not exist.
type SkippedInclude struct {
	Key     string
	At      Origin
	Include string
}

// Origin tells where a key was defined, for messages about its value.
type Origin struct {
	File    string // property file
	Line    int    // line in File
	Include string // @include file the value was read from, if any
}

func (o Origin) String() string {
	if o.File == "" {
		return "(unknown)"
	}
	s := fmt.Sprintf("%s:%d", o.File, o.Line)
	if o.Include != "" {
		s += " (@" + o.Include + ")"
	}
	return s
}

// excluded reports whether a file found in directory dir matches one of
// the -exclude patterns, on its name or its path relative to dir.
func (l *Loader) excluded(dir, name string) bool {
	for _, pat := range l.Exclude {
		if ok, _ := filepath.Match(pat, name); ok {
			return true
		}
		if ok, _ := filepath.Match(pat, filepath.Join(filepath.Base(dir), name)); ok {
			return true
		}
	}
	return false
}

func (l *Loader) log() *slog.Logger {
	if l.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return l.Log
}

// LoadPaths loads files and directories in order; later keys override
// earlier ones (inheritance). Files in a directory are read in name order;
// hidden files, sub-directories and files that are the target of an
// @include (e.g. a certificate next to the property files) are skipped.
//
// All errors are collected and returned together. When the error is not
// nil the map is incomplete and must not be written to Consul.
func (l *Loader) LoadPaths(paths []string) (map[string]string, error) {
	type input struct {
		path    string
		fromDir bool
		group   int // index in paths: files of one directory are one group
	}
	var inputs []input
	var errs []error
	for group, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			errs = append(errs, fmt.Errorf("input path: %w", err))
			continue
		}
		if !fi.IsDir() {
			inputs = append(inputs, input{p, false, group})
			continue
		}
		entries, err := os.ReadDir(p) // sorted by name
		if err != nil {
			errs = append(errs, fmt.Errorf("input directory: %w", err))
			continue
		}
		for _, e := range entries {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				l.log().Debug("skipping", "path", filepath.Join(p, e.Name()))
				continue
			}
			if l.excluded(p, e.Name()) {
				l.log().Debug("skipping excluded file", "path", filepath.Join(p, e.Name()))
				continue
			}
			inputs = append(inputs, input{filepath.Join(p, e.Name()), true, group})
		}
	}

	files := make([]string, len(inputs))
	for i, in := range inputs {
		files[i] = in.path
	}
	includes := l.includeTargets(files)

	dict := make(map[string]string)
	type keyOwner struct {
		group int
		Origin
	}
	owner := make(map[string]keyOwner)
	l.Origins = make(map[string]Origin)
	l.Skipped = nil
	l.Unused = nil
	for _, in := range inputs {
		if in.fromDir && includes[filepath.Clean(in.path)] {
			l.log().Debug("skipping file used as @include", "path", in.path)
			continue
		}
		if in.fromDir && IsDataFile(in.path) {
			l.Unused = append(l.Unused, in.path)
			continue
		}
		// Later inputs override earlier ones. Within one directory a key
		// defined by two files wins by file name order: a warning, and an
		// error for a property file and its YAML version (app and
		// app.yaml), which must not overlap.
		fileDict := make(map[string]string)
		errs = append(errs, l.LoadFile(in.path, fileDict))
		for _, k := range slices.Sorted(maps.Keys(fileDict)) {
			if prev, ok := owner[k]; ok && in.fromDir && prev.group == in.group && prev.File != in.path {
				if YAMLName(prev.File) == in.path || YAMLName(in.path) == prev.File {
					errs = append(errs, fmt.Errorf("%s: key %s is also defined in %s; a property file and its YAML version must not define the same key (remove it from one of them)",
						l.Origins[k], k, prev.Origin))
				} else {
					l.log().Warn("key defined in two files of one input directory; the last file wins",
						"key", k, "used", l.Origins[k].String(), "ignored", prev.Origin.String())
				}
			}
			owner[k] = keyOwner{in.group, l.Origins[k]}
			dict[k] = fileDict[k]
		}
	}
	return dict, errors.Join(errs...)
}

// includeTargets returns the cleaned paths of all files referenced as
// key=@file in the given property files.
func (l *Loader) includeTargets(files []string) map[string]bool {
	targets := make(map[string]bool)
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue // reported when the file is loaded
		}
		if isYAMLFile(f, data) {
			for _, inc := range yamlIncludeTargets(data) {
				targets[filepath.Clean(filepath.Join(filepath.Dir(f), l.Vars.Interpolate(inc)))] = true
			}
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			_, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if !ok {
				continue
			}
			if inc, isInclude := strings.CutPrefix(strings.TrimSpace(l.Vars.Interpolate(v)), "@"); isInclude {
				targets[filepath.Clean(filepath.Join(filepath.Dir(f), inc))] = true
			}
		}
	}
	return targets
}

// LoadFile adds the keys of one property file to dict.
//
// Files ending in .yaml/.yml, or starting with "---", are read as YAML
// (see loadYAML); all others as key=value lines.
func (l *Loader) LoadFile(path string, dict map[string]string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if isYAMLFile(path, data) {
		l.log().Debug("loading YAML file", "path", path)
		return l.loadYAML(path, data, dict)
	}
	return l.loadProperties(path, data, dict)
}

// include resolves a value "@file" (relative to the directory of the
// defining file). skip is true when the file does not exist: the key is
// then recorded in l.Skipped and must not be set.
func (l *Loader) include(key, val string, origin *Origin) (result string, skip bool, err error) {
	inc, isInclude := strings.CutPrefix(val, "@")
	if !isInclude {
		return val, false, nil
	}
	incPath := filepath.Join(filepath.Dir(origin.File), inc)
	origin.Include = incPath
	data, err := readInclude(incPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		l.Skipped = append(l.Skipped, SkippedInclude{Key: key, At: *origin, Include: incPath})
		return "", true, nil
	case err != nil:
		return "", false, fmt.Errorf("%s:%d: include: %w", origin.File, origin.Line, err)
	}
	l.log().Debug("included file", "key", key, "path", incPath, "bytes", len(data))
	return l.Vars.Interpolate(string(data)), false, nil
}

// resolveKey applies KeyPrefix to a top-level key of an input file. With
// relative keys, a key that already starts with the prefix (e.g. a
// forgotten {path}/) is an error: it would end up below the prefix twice.
func (l *Loader) resolveKey(key string, origin Origin) (string, error) {
	if l.KeyPrefix == "" {
		return key, nil
	}
	if abs, ok := strings.CutPrefix(key, "/"); ok {
		return strings.TrimLeft(abs, "/"), nil
	}
	if strings.HasPrefix(key+"/", l.KeyPrefix) {
		return "", fmt.Errorf("%s: key %s already starts with the prefix %s; with -relative, keys are relative to -prefix (remove the prefix, or write the key absolute with a leading /)",
			origin, key, l.KeyPrefix)
	}
	return l.KeyPrefix + key, nil
}

// set stores a key and where it came from.
func (l *Loader) set(dict map[string]string, key, val string, origin Origin) {
	dict[key] = val
	if l.Origins != nil {
		l.Origins[key] = origin
	}
	l.log().Debug("set", "key", key)
}

// loadProperties reads key=value lines.
func (l *Loader) loadProperties(path string, data []byte, dict map[string]string) error {
	log := l.log()
	log.Debug("loading file", "path", path)

	var errs []error
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024) // allow long lines
	lineNo := 0
	lastKey := ""
	skipping := false // after a skipped line: ignore its + continuation lines
	ignored, firstIgnored := 0, 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if l.PrintLines {
			log.Info("input", "file", path, "line", lineNo, "text", line)
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "+") && len(line) > 1 && skipping {
			continue
		}
		skipping = false
		if strings.HasPrefix(line, "+") && len(line) > 1 && lastKey != "" {
			dict[lastKey] += "\t" + l.Vars.Interpolate(strings.TrimSpace(line[1:]))
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			if ignored == 0 {
				firstIgnored = lineNo
			}
			ignored++
			log.Debug("ignoring line without '='", "file", path, "line", lineNo, "text", line)
			continue
		}
		key := strings.TrimSpace(l.Vars.Interpolate(k))
		val := strings.TrimSpace(l.Vars.Interpolate(v))
		origin := Origin{File: path, Line: lineNo}
		key, kerr := l.resolveKey(key, origin)
		if kerr != nil {
			errs = append(errs, kerr)
			skipping, lastKey = true, ""
			continue
		}
		val, skip, err := l.include(key, val, &origin)
		if err != nil {
			errs = append(errs, err)
		}
		if skip {
			// Skip the whole line; an earlier definition stays.
			skipping = true
			lastKey = ""
			continue
		}
		l.set(dict, key, val, origin)
		lastKey = key
	}
	if err := sc.Err(); err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", path, err))
	}
	if ignored > 0 {
		log.Warn("ignored lines without '='", "file", path, "count", ignored, "first_line", firstIgnored)
	}
	return errors.Join(errs...)
}

func readInclude(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("%s is a directory", path)
	}
	return os.ReadFile(path)
}

// SelfInterpolate interpolates keys and values using the loaded
// properties themselves as variables (recursively), so a placeholder
// defined in one file can be filled in from another. Command-line
// variables take precedence over loaded properties.
func SelfInterpolate(dict map[string]string, cmdVars Vars) map[string]string {
	vars := NewVars(dict)
	for k, v := range cmdVars {
		vars[k] = v
	}
	out := make(map[string]string, len(dict))
	for _, k := range slices.Sorted(maps.Keys(dict)) {
		out[vars.InterpolateRecursive(k)] = vars.InterpolateRecursive(dict[k])
	}
	return out
}
