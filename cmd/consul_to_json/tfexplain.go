package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/netdata-be/file2consul/pkg/tfexplain"
)

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// cmdTFExplain implements "consul_to_json tf-explain": explain where the
// variables of a Terraform/OpenTofu root module get their values from.
// Exit codes: 0 no problems, 1 problems, 2 usage or parse errors.
func cmdTFExplain(args []string) int {
	return runTFExplain(args, os.Environ(), os.Stdout, os.Stderr)
}

func runTFExplain(args, env []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tf-explain", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var varFiles stringList
	dir := fs.String("d", ".", "Root module directory")
	fs.Var(&varFiles, "var-file", "Extra tfvars file, applied after the auto-loaded ones (repeatable)")
	pathFile := fs.String("consul-path-file", "", "Flat JSON file mapping output paths (a/b/c) to Consul keys")
	output := fs.String("o", "text", "Output format: text, json or markdown")
	module := fs.String("module", "", "Only show this module (name or module.address)")
	only := fs.String("only", "", "Set to 'problems' to only show problems and unused values")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: consul_to_json tf-explain [-d DIR] [--var-file FILE]... [--consul-path-file FILE] [-o text|json|markdown] [--module NAME] [--only problems]\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "tf-explain: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *only != "" && *only != "problems" {
		fmt.Fprintf(stderr, "tf-explain: --only accepts only \"problems\"\n")
		return 2
	}

	report, err := tfexplain.Analyze(*dir, tfexplain.Options{VarFiles: varFiles, ConsulPathFile: *pathFile, Env: env})
	if err != nil {
		fmt.Fprintf(stderr, "tf-explain: %v\n", err)
		return 2
	}
	report = report.Filter(*module, *only == "problems")

	switch *output {
	case "text":
		err = report.WriteText(stdout)
	case "json":
		err = report.WriteJSON(stdout)
	case "markdown", "md":
		err = report.WriteMarkdown(stdout)
	default:
		fmt.Fprintf(stderr, "tf-explain: unknown output format %q\n", *output)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "tf-explain: %v\n", err)
		return 2
	}
	if report.HasProblems() {
		return 1
	}
	return 0
}
