package config

import (
	"bufio"
	"errors"
	"fmt"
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
	PrintLines bool // log every input line (diagnostics)
}

func (l *Loader) log() *slog.Logger {
	if l.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return l.Log
}

// LoadPaths loads files and directories in order; later keys override
// earlier ones (inheritance). Files in a directory are read in name order;
// hidden files and sub-directories are skipped.
//
// All errors are collected and returned together. When the error is not
// nil the map is incomplete and must not be written to Consul.
func (l *Loader) LoadPaths(paths []string) (map[string]string, error) {
	dict := make(map[string]string)
	var errs []error
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			errs = append(errs, fmt.Errorf("input path: %w", err))
			continue
		}
		if !fi.IsDir() {
			errs = append(errs, l.LoadFile(p, dict))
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
			errs = append(errs, l.LoadFile(filepath.Join(p, e.Name()), dict))
		}
	}
	return dict, errors.Join(errs...)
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
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if l.PrintLines {
			log.Info("input", "file", path, "line", lineNo, "text", line)
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "+") && len(line) > 1 && lastKey != "" {
			dict[lastKey] += "\t" + l.Vars.Interpolate(strings.TrimSpace(line[1:]))
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			log.Warn("ignoring line without '='", "file", path, "line", lineNo, "text", line)
			continue
		}
		key := strings.TrimSpace(l.Vars.Interpolate(k))
		val := strings.TrimSpace(l.Vars.Interpolate(v))
		dict[key] = val
		if inc, isInclude := strings.CutPrefix(val, "@"); isInclude {
			incPath := filepath.Join(filepath.Dir(path), inc)
			data, err := readInclude(incPath)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s:%d: include: %w", path, lineNo, err))
			} else {
				dict[key] = l.Vars.Interpolate(string(data))
				log.Debug("included file", "key", key, "path", incPath, "bytes", len(data))
			}
		}
		lastKey = key
		log.Debug("set", "key", key)
	}
	if err := sc.Err(); err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", path, err))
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
