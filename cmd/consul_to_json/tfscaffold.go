package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/netdata-be/file2consul/pkg/tfexplain"
)

// runTFScaffold implements "consul_to_json tf-scaffold": write a
// file2consul YAML input file with the variables of a Terraform/OpenTofu
// root module. Exit codes: 0 written, 1 output file exists, 2 usage or
// parse errors.
func runTFScaffold(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("tf-scaffold", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("d", ".", "Root module directory")
	all := flags.Bool("all", false, "Also write optional attributes and variables with a default, filled with their defaults")
	root := flags.String("root", "", "Key that holds the variables, e.g. '{PATH}' for absolute file2consul keys (default: top level, for file2consul -relative)")
	output := flags.String("o", "", "Write the YAML to this file instead of stdout")
	force := flags.Bool("force", false, "Overwrite the -o file when it exists")
	flags.Usage = func() {
		fmt.Fprint(stderr, `Usage: consul_to_json tf-scaffold [-d DIR] [--all] [--root=KEY] [-o FILE] [--force]

Writes a file2consul YAML input file for the variables of a Terraform or
OpenTofu root module. An untyped variable gets the structure of the module
inputs it is passed to (settings = var.x). By default only the values that
have to be set, and the attributes the root module reads (such as
job_enabled); with --all every attribute, filled with its default.

Values that still have to be filled in are ~ with the Terraform type as a
comment. _consul_path and vault.token are left out: consul_to_json adds them.

`)
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "tf-scaffold: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	out, err := tfexplain.Scaffold(*dir, tfexplain.ScaffoldOptions{All: *all, Root: *root})
	if err != nil {
		fmt.Fprintf(stderr, "tf-scaffold: %v\n", err)
		return 2
	}
	if *output == "" {
		_, err = stdout.Write(out)
		if err != nil {
			fmt.Fprintf(stderr, "tf-scaffold: %v\n", err)
			return 2
		}
		return 0
	}
	if _, err := os.Stat(*output); err == nil && !*force {
		fmt.Fprintf(stderr, "tf-scaffold: %s exists (use --force to overwrite)\n", *output)
		return 1
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(stderr, "tf-scaffold: %v\n", err)
		return 2
	}
	if err := writeFileAtomic(*output, out, 0o644); err != nil {
		fmt.Fprintf(stderr, "tf-scaffold: %v\n", err)
		return 2
	}
	return 0
}
