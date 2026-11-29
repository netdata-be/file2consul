package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/netdata-be/file2consul/internal/config"
)

const convertUsage = `Usage: file2consul convert [-force] [-stdout] [-exclude=<glob>] <file or directory>...

Converts key = value property files to YAML input files with the same keys
and values, written next to them: app -> app.yaml, app.properties ->
app.yaml. Directories are converted like -in reads them: YAML files, data
files (.json, .pem, ...) and @include targets are left alone.

Every converted file is read back and compared with the original (keys,
values, @includes, without interpolating placeholders); a file whose YAML
would differ is not written. The original files are kept: remove them
once you have checked the YAML: a property file and its YAML version must
not define the same key, -in reports that as an error.

Flags:
`

// runConvert implements "file2consul convert". Exit codes: 0 all files
// converted, 1 a file could not be converted, 2 usage error.
func runConvert(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("file2consul convert", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), convertUsage)
		flags.PrintDefaults()
	}
	force := flags.Bool("force", false, "overwrite existing .yaml files")
	toStdout := flags.Bool("stdout", false, "print the YAML instead of writing files")
	var exclude listFlag
	flags.Var(&exclude, "exclude", "glob `pattern` for files to skip in directories (repeatable or comma-separated)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() == 0 {
		flags.Usage()
		return 2
	}

	l := &config.Loader{Vars: config.NewVars(nil), Exclude: exclude}
	files, err := l.ConvertibleFiles(flags.Args())
	if err != nil {
		fmt.Fprintln(stderr, "file2consul convert:", err)
		return 1
	}
	if len(files) == 0 {
		fmt.Fprintln(stderr, "file2consul convert: no property files found")
		return 1
	}
	targets := map[string]string{}
	failed, written := 0, 0
	for _, f := range files {
		target := config.YAMLName(f)
		if prev, dup := targets[target]; dup {
			fmt.Fprintf(stderr, "skip %s: %s converts to the same %s\n", f, prev, target)
			failed++
			continue
		}
		targets[target] = f
		out, err := l.Convert(f)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			failed++
			continue
		}
		if *toStdout {
			fmt.Fprintf(stdout, "# %s\n%s", target, out)
			continue
		}
		if _, err := os.Stat(target); err == nil && !*force {
			fmt.Fprintf(stderr, "skip %s: %s exists (use -force to overwrite)\n", f, target)
			failed++
			continue
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintln(stderr, "error:", err)
			failed++
			continue
		}
		if err := os.WriteFile(target, out, 0o644); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			failed++
			continue
		}
		fmt.Fprintf(stdout, "%s -> %s\n", f, target)
		written++
	}
	if !*toStdout {
		fmt.Fprintf(stdout, "%d file(s) converted, %d failed", written, failed)
		if written > 0 {
			fmt.Fprint(stdout, "; remove the original files once the YAML is checked (-in refuses keys defined in both)")
		}
		fmt.Fprintln(stdout)
	}
	if failed > 0 {
		return 1
	}
	return 0
}
