// Command consul2file saves the keys and values below a Consul prefix to
// a local key=value file (one recursive request).
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/netdata-be/file2consul/internal/cli"
	"github.com/netdata-be/file2consul/internal/config"
	"github.com/netdata-be/file2consul/internal/consul"
)

const usageHeader = `Usage: consul2file -out=<file> [flags]

Saves the Consul keys below -prefix to a local key=value file, sorted by
key. Newlines in values are written as tabs unless -b64 or -urlencode is
given. The Consul token is read from CONSUL_HTTP_TOKEN.

Example:
  consul2file -out=data/consul-save-key.txt -uri=http://127.0.0.1:8500 -prefix=PROD/

Flags:
`

type options struct {
	out, uri, prefix, dc     string
	keysOnly, b64, urlEncode bool
	verbose                  bool
}

var (
	errUsage   = errors.New("usage")
	errVersion = errors.New("version printed")
)

func parseArgs(args []string, stderr io.Writer) (*options, error) {
	o := &options{}
	fs := flag.NewFlagSet("consul2file", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usageHeader)
		fs.PrintDefaults()
	}
	fs.StringVar(&o.out, "out", "", "file to write (required)")
	fs.StringVar(&o.uri, "uri", "http://127.0.0.1:8500", "Consul server URI")
	fs.StringVar(&o.prefix, "prefix", "", "key prefix to export (default: everything)")
	fs.StringVar(&o.dc, "dc", "", "Consul datacenter")
	fs.BoolVar(&o.keysOnly, "keysonly", false, "write only the key names as index=key lines")
	fs.BoolVar(&o.b64, "b64", false, "base64-encode values")
	fs.BoolVar(&o.urlEncode, "urlencode", false, "URL-encode values (takes precedence over -b64)")
	fs.BoolVar(&o.verbose, "verbose", false, "debug logging")

	showVersion := fs.Bool("version", false, "print the version and exit")

	if len(args) == 0 {
		fs.Usage()
		return nil, errUsage
	}
	if err := fs.Parse(cli.NormalizeArgs(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, err
		}
		return nil, errUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected argument %q (flags must start with -)\n", fs.Arg(0))
		return nil, errUsage
	}
	if *showVersion {
		return nil, errVersion
	}
	if o.out == "" {
		fmt.Fprintln(stderr, "-out is required")
		return nil, errUsage
	}
	if o.prefix == "/" {
		o.prefix = ""
	}
	return o, nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	o, err := parseArgs(args, stderr)
	if errors.Is(err, errVersion) {
		fmt.Fprintln(os.Stdout, "consul2file", cli.Version())
		return 0
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2
	}
	log := cli.NewLogger(stderr, o.verbose, cli.ColorEnabled(stderr))

	tree, err := consul.NewClient(o.uri, o.dc).GetTree(o.prefix)
	if err != nil {
		log.Error("reading Consul failed", "error", err)
		return 1
	}
	values := make(map[string]string, len(tree))
	for k, e := range tree {
		values[k] = e.Value
		log.Debug("key", "key", k)
	}

	switch {
	case o.keysOnly:
		err = config.WriteLines(o.out, slices.Sorted(maps.Keys(values)))
	case o.urlEncode:
		err = config.WriteDict(o.out, values, config.URLEncoded)
	case o.b64:
		err = config.WriteDict(o.out, values, config.Base64)
	default:
		err = config.WriteDict(o.out, values, config.Readable)
	}
	if err != nil {
		log.Error("writing output failed", "error", err)
		return 1
	}
	log.Info("saved", "keys", len(values), "file", o.out)
	return 0
}
