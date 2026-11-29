package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/netdata-be/file2consul/internal/config"
)

const convertUsage = `Usage: file2consul convert [-sorted] [-grouped] [-relative] [-output=<file>] [-force] [-stdout] [-exclude=<glob>] <file or directory>...

Converts key = value property files to YAML input files with the same keys
and values, written next to them: app -> app.yaml, app.properties ->
app.yaml. With -output all files go into one YAML file instead, merged in
the order given (a later file overrides keys of an earlier one, like -in).
Directories are converted like -in reads them: YAML files, data files
(.json, .pem, ...) and @include targets are left alone.

Every result is read back and compared with the original files (keys,
values, @includes, without interpolating placeholders); a YAML file that
would differ is not written. The original files are kept: remove them
once you have checked the YAML. A property file and its YAML version must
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
	sorted := flags.Bool("sorted", false, "order every level: keys with a value first, then folders, each alphabetically (default: the order of the files)")
	grouped := flags.Bool("grouped", false, "put an empty line around every folder block, so the keys of a folder stand together")
	relative := flags.Bool("relative", false, "write keys relative for file2consul -relative: the leading -relative-prefix segment is removed, other keys get a leading / (absolute)")
	relativePrefix := flags.String("relative-prefix", "{PATH}", "key segment removed with -relative (compared without case)")
	output := flags.String("output", "", "write all files into this one YAML `file` instead of one YAML file per property file")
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
	opt := config.ConvertOptions{Sorted: *sorted, Grouped: *grouped}
	if *relative {
		opt.Relative = strings.Trim(*relativePrefix, "/")
		if opt.Relative == "" {
			fmt.Fprintln(stderr, "file2consul convert: -relative-prefix must not be empty")
			return 2
		}
	}
	files, err := l.ConvertibleFiles(flags.Args())
	if err != nil {
		fmt.Fprintln(stderr, "file2consul convert:", err)
		return 1
	}
	if len(files) == 0 {
		fmt.Fprintln(stderr, "file2consul convert: no property files found")
		return 1
	}

	// write stores out in target, or prints it with -stdout.
	write := func(target string, out []byte) error {
		if *toStdout {
			fmt.Fprintf(stdout, "# %s\n%s", target, out)
			return nil
		}
		if _, err := os.Stat(target); err == nil && !*force {
			return fmt.Errorf("%s exists (use -force to overwrite)", target)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return os.WriteFile(target, out, 0o644)
	}

	if *output != "" {
		out, err := l.ConvertFiles(files, *output, opt)
		if err == nil {
			err = write(*output, out)
		}
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if !*toStdout {
			fmt.Fprintf(stdout, "%d file(s) -> %s; remove the original files once the YAML is checked\n", len(files), *output)
		}
		return 0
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
		out, err := l.Convert(f, opt)
		if err == nil {
			err = write(target, out)
		}
		if err != nil {
			fmt.Fprintf(stderr, "skip %s: %v\n", f, err)
			failed++
			continue
		}
		if !*toStdout {
			fmt.Fprintf(stdout, "%s -> %s\n", f, target)
		}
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
