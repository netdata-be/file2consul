package config

import (
	"bufio"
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

	// Origins is filled by LoadPaths: where each key was (last) defined.
	Origins map[string]Origin

	// Skipped is filled by LoadPaths: key=@file lines whose include file
	// does not exist. Such a line is ignored as a whole (an earlier
	// definition of the key stays); the caller reports it and must not
	// prune these keys.
	Skipped []SkippedInclude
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
	}
	var inputs []input
	var errs []error
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			errs = append(errs, fmt.Errorf("input path: %w", err))
			continue
		}
		if !fi.IsDir() {
			inputs = append(inputs, input{p, false})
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
			inputs = append(inputs, input{filepath.Join(p, e.Name()), true})
		}
	}

	files := make([]string, len(inputs))
	for i, in := range inputs {
		files[i] = in.path
	}
	includes := l.includeTargets(files)

	dict := make(map[string]string)
	l.Origins = make(map[string]Origin)
	l.Skipped = nil
	for _, in := range inputs {
		if in.fromDir && includes[filepath.Clean(in.path)] {
			l.log().Debug("skipping file used as @include", "path", in.path)
			continue
		}
		errs = append(errs, l.LoadFile(in.path, dict))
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
func (l *Loader) LoadFile(path string, dict map[string]string) error {
	log := l.log()
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	log.Debug("loading file", "path", path)

	var errs []error
	sc := bufio.NewScanner(f)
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
		if inc, isInclude := strings.CutPrefix(val, "@"); isInclude {
			incPath := filepath.Join(filepath.Dir(path), inc)
			origin.Include = incPath
			data, err := readInclude(incPath)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				// Skip the whole line; an earlier definition stays.
				l.Skipped = append(l.Skipped, SkippedInclude{Key: key, At: origin, Include: incPath})
				skipping = true
				lastKey = ""
				continue
			case err != nil:
				errs = append(errs, fmt.Errorf("%s:%d: include: %w", path, lineNo, err))
			default:
				val = l.Vars.Interpolate(string(data))
				log.Debug("included file", "key", key, "path", incPath, "bytes", len(data))
			}
		}
		dict[key] = val
		if l.Origins != nil {
			l.Origins[key] = origin
		}
		lastKey = key
		log.Debug("set", "key", key)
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
