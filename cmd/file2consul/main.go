// Command file2consul loads key/value property files, applies variable
// interpolation and inheritance, and synchronises the result to one or
// more Consul servers, writing only what changed.
package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/netdata-be/file2consul/internal/cli"
	"github.com/netdata-be/file2consul/internal/config"
	"github.com/netdata-be/file2consul/internal/consul"
	"github.com/netdata-be/file2consul/internal/diff"
	"github.com/netdata-be/file2consul/internal/values"
	"github.com/netdata-be/file2consul/pkg/consulvalue"
	"github.com/netdata-be/file2consul/pkg/vault"
)

const usageHeader = `Usage: file2consul -in=<paths> [flags]

Loads key=value property files and writes the result to Consul. Only keys
whose value differs from Consul are written; keys edited directly in
Consul are reported as DRIFT and restored.

Example:
  file2consul -env=PROD -company=ABC -appname=peopleSearch \
    -in=data/config/simple/template::data/config/simple/prod \
    -uri=http://127.0.0.1:8500 -dryrun

Placeholders like {env} in keys, values and @include files are replaced
by -env, -company, -appname and -var name=value. Flag names are
case-insensitive (-ENV works too). The Consul token is read from
CONSUL_HTTP_TOKEN.

"file2consul convert <paths>" converts property files to YAML input files
(see file2consul convert -h).

Flags:
`

// listFlag collects a repeatable flag; each value may also be a
// comma-separated list.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(s string) error {
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			if _, err := filepath.Match(v, ""); err != nil {
				return fmt.Errorf("invalid pattern %q: %v", v, err)
			}
			*l = append(*l, v)
		}
	}
	return nil
}

// varFlag collects repeatable -var name=value flags.
type varFlag map[string]string

func (v varFlag) String() string { return "" }

func (v varFlag) Set(s string) error {
	name, val, ok := strings.Cut(s, "=")
	if !ok || strings.TrimSpace(name) == "" {
		return fmt.Errorf("expected name=value, got %q", s)
	}
	v[strings.ToLower(strings.TrimSpace(name))] = val
	return nil
}

type options struct {
	in, uri, pathDelim, dc, prefix, saveReadable, cache string
	consulUI                                            string
	links                                               func(key string, folder bool) string // Consul UI links of the current server
	env, company, appName                               string
	vars                                                varFlag
	exclude                                             listFlag
	dryRun, verbose, printLines, selfInterpolate        bool
	impact, impactExplicit                              bool
	strict, relative                                    bool
	vaultCheck, consulRefCheck                          bool
	vaultRole, vaultAuthPath, vaultIDTokenEnv           string
	noColor, prune, pruneDryRun, gitlab                 bool
	context                                             int
	auditPrefix, auditKeepText                          string
	auditHistory                                        int
	lockPrefix                                          string
	reportPath                                          string
	mrComment                                           bool
	report                                              *report         // set with -report or -mr-comment
	keepKeys                                            map[string]bool // never pruned: skipped @include lines
	origins                                             map[string]config.Origin
	lockTimeout                                         time.Duration
	auditKeep                                           time.Duration
	gl                                                  *cli.GitLab // set with -gitlab
}

var (
	errUsage   = errors.New("usage")
	errVersion = errors.New("version printed")
)

// parseArgs parses the command line. It returns flag.ErrHelp for -h and
// errUsage for any other usage error (already reported on stderr).
func parseArgs(args []string, stderr io.Writer) (*options, error) {
	o := &options{vars: varFlag{}}
	fs := flag.NewFlagSet("file2consul", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usageHeader)
		fs.PrintDefaults()
	}
	fs.StringVar(&o.in, "in", "", "input files or directories, separated by -pathdelim; later inputs override earlier ones (required)")
	fs.StringVar(&o.uri, "uri", "http://127.0.0.1:8500", "Consul server URI(s), separated by -pathdelim; NONE = do not contact Consul")
	fs.StringVar(&o.pathDelim, "pathdelim", "::", "separator for lists in -in and -uri")
	fs.StringVar(&o.dc, "dc", "", "Consul datacenter")
	fs.StringVar(&o.consulUI, "consul-ui-url", "", "base URL of the Consul UI for links in messages (default: the Consul URI; a <name>.service.consul host gets the datacenter)")
	fs.StringVar(&o.prefix, "prefix", "", "key prefix read from Consul to compare against (default: longest common folder of all keys)")
	fs.BoolVar(&o.relative, "relative", false, "keys in the input files are relative to -prefix; a key starting with / is absolute (requires -prefix)")
	fs.StringVar(&o.saveReadable, "savereadable", "", "also write the resulting keys/values, sorted, to this file (interpolated, e.g. data/{env}.txt)")
	fs.StringVar(&o.env, "env", "", "value for {env}")
	fs.StringVar(&o.company, "company", "", "value for {company}")
	fs.StringVar(&o.appName, "appname", "", "value for {appname}")
	fs.Var(o.vars, "var", "interpolation variable `name=value` (repeatable)")
	fs.Var(&o.exclude, "exclude", "glob `pattern` for files to skip in input directories, e.g. '*.md' (repeatable or comma-separated)")
	fs.BoolVar(&o.dryRun, "dryrun", false, "show the changes but do not write to Consul")
	fs.BoolVar(&o.consulRefCheck, "consul-ref-check", true, "check that #includeConsulKey references point to a key or folder that exists in Consul after this run")
	fs.BoolVar(&o.vaultCheck, "vault-check", true, "check that #vaultSecret/#vaultPath references in values exist in Vault (VAULT_ADDR, VAULT_TOKEN or -vault-role)")
	fs.StringVar(&o.vaultRole, "vault-role", "", "Vault JWT auth role for logging in with the GitLab ID token when VAULT_TOKEN is not set")
	fs.StringVar(&o.vaultAuthPath, "vault-auth-path", "jwt", "mount path of the Vault JWT auth method")
	fs.StringVar(&o.vaultIDTokenEnv, "vault-id-token-env", "VAULT_ID_TOKEN", "environment variable holding the GitLab ID token (id_tokens)")
	fs.BoolVar(&o.strict, "strict", false, "treat input warnings (unresolved {placeholders}, suspicious values) as errors: nothing is written")
	fs.BoolVar(&o.prune, "prune", false, "delete keys under -prefix that are not in the config (requires -prefix)")
	fs.BoolVar(&o.pruneDryRun, "prune-dry-run", false, "like -prune, but only show the keys that would be deleted; all other changes are written (requires -prefix)")
	fs.BoolVar(&o.selfInterpolate, "selfinterpolate", false, "also use the loaded properties as variables (after inheritance)")
	fs.BoolVar(&o.verbose, "verbose", false, "debug logging")
	fs.BoolVar(&o.printLines, "printlines", false, "log every input line")
	fs.BoolVar(&o.noColor, "nocolor", false, "disable coloured diff output (NO_COLOR is honoured too)")
	fs.StringVar(&o.auditPrefix, "audit-prefix", "", "write an audit record (user, time, pipeline, changed keys) under this Consul prefix for every run that changes something; default with -gitlab: "+DefaultAuditPrefix+", NONE = off")
	fs.StringVar(&o.auditKeepText, "audit-keep", "", "delete audit records older than this, e.g. 90d or 12h (default: keep all)")
	fs.StringVar(&o.lockPrefix, "lock-prefix", "", "lock each -prefix in Consul under this prefix: dry runs take a shared read lock, writes an exclusive write lock; default with -gitlab: "+DefaultLockPrefix+", NONE = off")
	fs.StringVar(&o.reportPath, "report", "", "write a Markdown summary (plan, changed keys, diff) to this file, e.g. for a merge request (interpolated)")
	fs.BoolVar(&o.mrComment, "mr-comment", false, "post the Markdown summary as a comment on the merge request of the GitLab pipeline (needs GITLAB_TOKEN with api scope); later runs update the same comment")
	fs.DurationVar(&o.lockTimeout, "lock-timeout", 10*time.Minute, "how long to wait for a Consul lock")
	fs.IntVar(&o.auditHistory, "audit-history", DefaultAuditHistory, "number of changes kept per key in the audit trail")
	fs.IntVar(&o.context, "context", diff.DefaultContext, "unchanged lines shown around each change in multi-line values")
	fs.BoolVar(&o.impact, "impact", false, "show how the consul_to_json output of -prefix changes (per changed key, also through includes); default on with -gitlab or -report")
	fs.BoolVar(&o.gitlab, "gitlab", false, "GitLab CI output: diff, plan, warnings and errors visible; info/debug logs in a collapsed section; colours on")
	fs.StringVar(&o.cache, "cache", "", "deprecated and ignored")

	showVersion := fs.Bool("version", false, "print the version and exit")

	if len(args) == 0 {
		fs.Usage()
		return nil, errUsage
	}
	if err := fs.Parse(cli.NormalizeArgs(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, err
		}
		if strings.Contains(err.Error(), "not defined") {
			fmt.Fprintln(stderr, "hint: interpolation variables are passed as -var name=value")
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
	if o.in == "" {
		fmt.Fprintln(stderr, "-in is required")
		return nil, errUsage
	}
	if o.prune && o.pruneDryRun {
		fmt.Fprintln(stderr, "use either -prune or -prune-dry-run, not both")
		return nil, errUsage
	}
	if (o.prune || o.pruneDryRun) && (strings.Trim(o.prefix, "/") == "" || !strings.HasSuffix(o.prefix, "/")) {
		// Consul prefixes are plain string prefixes: "PROD" also matches
		// "PRODUCTION/...", so pruning requires a folder ending in "/".
		fmt.Fprintln(stderr, "-prune requires -prefix to be a folder ending in \"/\" (e.g. -prefix=PROD/); refusing to prune the whole KV store or sibling keys")
		return nil, errUsage
	}
	if o.relative && strings.Trim(o.prefix, "/") == "" {
		fmt.Fprintln(stderr, "-relative requires -prefix: keys in the input files are relative to it")
		return nil, errUsage
	}
	auditPrefixSet, lockPrefixSet, impactSet := false, false, false
	fs.Visit(func(f *flag.Flag) {
		auditPrefixSet = auditPrefixSet || f.Name == "audit-prefix"
		lockPrefixSet = lockPrefixSet || f.Name == "lock-prefix"
		impactSet = impactSet || f.Name == "impact"
	})
	o.impactExplicit = impactSet && o.impact
	if !impactSet && (o.gitlab || o.reportPath != "" || o.mrComment) {
		o.impact = true
	}
	switch {
	case strings.EqualFold(o.lockPrefix, "NONE"):
		o.lockPrefix = ""
	case !lockPrefixSet && o.gitlab:
		o.lockPrefix = DefaultLockPrefix
	}
	if o.lockPrefix != "" && !strings.HasSuffix(o.lockPrefix, "/") {
		o.lockPrefix += "/"
	}
	switch {
	case strings.EqualFold(o.auditPrefix, "NONE"):
		o.auditPrefix = ""
	case !auditPrefixSet && o.gitlab:
		o.auditPrefix = DefaultAuditPrefix
	}
	if o.auditPrefix != "" && !strings.HasSuffix(o.auditPrefix, "/") {
		o.auditPrefix += "/"
	}
	keep, err := parseRetention(o.auditKeepText)
	if err != nil {
		fmt.Fprintln(stderr, "-audit-keep:", err)
		return nil, errUsage
	}
	o.auditKeep = keep
	if o.saveReadable == "NONE" {
		o.saveReadable = ""
	}
	return o, nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes file2consul and returns the process exit code:
// 0 success, 1 failure, 2 usage error.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "convert" {
		return runConvert(args[1:], stdout, stderr)
	}
	o, err := parseArgs(args, stderr)
	if errors.Is(err, errVersion) {
		fmt.Fprintln(stdout, "file2consul", cli.Version())
		return 0
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2
	}
	// GitLab renders ANSI colours although its log is not a terminal.
	logColor := !o.noColor && (cli.ColorEnabled(stderr) || (o.gitlab && os.Getenv("NO_COLOR") == ""))
	var gl *cli.GitLab
	var log *slog.Logger
	if o.gitlab {
		// Info/debug logs are collected and shown at the end in a
		// collapsed section; warnings and errors appear immediately.
		gl = &cli.GitLab{W: stdout}
		o.gl = gl
		var details strings.Builder
		log = cli.NewSplitLogger(stderr, &details, o.verbose, logColor)
		defer func() {
			if details.Len() > 0 {
				gl.Start("file2consul_details", "Details: info/debug log", true)
				io.WriteString(stdout, details.String())
				gl.End("file2consul_details")
			}
		}()
	} else {
		log = cli.NewLogger(stderr, o.verbose, logColor)
	}
	consul.OnRetry = func(method, url string, err error, wait time.Duration, attempt, attempts int) {
		log.Warn("Consul request failed, retrying", "method", method, "url", url, "error", err, "wait", wait, "attempt", fmt.Sprintf("%d/%d", attempt, attempts))
	}
	if o.cache != "" {
		log.Warn("-cache is deprecated and ignored; changes are computed against the live Consul state")
	}

	vars := config.NewVars(o.vars)
	for name, val := range map[string]string{"env": o.env, "company": o.company, "appname": o.appName} {
		if val != "" {
			vars.Set(name, val)
		}
	}
	if o.gitlab {
		for _, line := range cli.Banner("File2consul prefix: "+cmp.Or(o.prefix, "(auto)"), bannerRows(vars)) {
			fmt.Fprintln(stdout, line)
		}
	}

	start := time.Now()
	loader := &config.Loader{Vars: vars, Log: log, PrintLines: o.printLines, Exclude: o.exclude}
	if o.relative {
		loader.KeyPrefix = strings.Trim(o.prefix, "/") + "/"
	}
	desired, err := loader.LoadPaths(strings.Split(o.in, o.pathDelim))
	if err != nil {
		for _, line := range strings.Split(err.Error(), "\n") {
			log.Error(line)
		}
		log.Error("errors in the input files; nothing written to Consul")
		return 1
	}
	if o.selfInterpolate {
		desired = config.SelfInterpolate(desired, vars)
	}
	o.origins = loader.Origins
	if !reportUnused(loader.Unused, o, log) || !reportSkipped(loader.Skipped, o, log) {
		log.Error("input check failed; nothing written to Consul")
		return 1
	}
	// Log in to Vault first, so a missing token or failed login is the
	// first thing reported; the Vault validation is then skipped.
	var vc *vaultCheck
	if o.vaultCheck {
		vc = prepareVault(desired, o, log)
	}
	if !checkInput(desired, loader.Origins, o.strict, log) || !vc.check(loader.Origins, o.strict, log) {
		log.Error("input check failed; nothing written to Consul")
		return 1
	}
	log.Debug("input loaded", "keys", len(desired), "duration", time.Since(start).Round(time.Microsecond))

	if o.saveReadable != "" {
		path := vars.Interpolate(o.saveReadable)
		if err := config.WriteDict(path, desired, config.Readable); err != nil {
			log.Error("writing -savereadable file", "error", err)
			return 1
		}
		log.Info("wrote readable copy", "path", path)
	}

	if strings.EqualFold(o.uri, "NONE") {
		fmt.Fprintln(stdout, "NOTE: -uri=NONE, nothing sent to Consul")
		return 0
	}

	if o.reportPath != "" || o.mrComment {
		o.report = newReport(o, bannerRows(vars))
		defer func() {
			if o.reportPath != "" {
				path := vars.Interpolate(o.reportPath)
				if err := os.WriteFile(path, []byte(o.report.markdown()), 0o644); err != nil {
					log.Error("writing -report failed", "error", err)
				} else {
					log.Info("wrote report", "path", path)
				}
			}
			if o.mrComment {
				postMRComment(o.report, log)
			}
		}()
	}
	color := !o.noColor && (cli.ColorEnabled(stdout) || (o.gitlab && os.Getenv("NO_COLOR") == ""))
	printer := diff.NewPrinter(stdout, color)
	printer.Context = max(o.context, 0)
	ok := true
	uris := strings.Split(o.uri, o.pathDelim)
	for i, uri := range uris {
		if len(uris) == 1 {
			// One server: no header, the output is about that server.
			ok = syncServer(i, uri, desired, o, printer, stdout, log)
			continue
		}
		if gl != nil {
			name := fmt.Sprintf("file2consul_consul_%d", i+1)
			gl.Start(name, "Consul "+uri, false)
			if !syncServer(i, uri, desired, o, printer, stdout, log) {
				ok = false
			}
			gl.End(name)
			continue
		}
		fmt.Fprintf(stdout, "\n=== %s ===\n", uri)
		if !syncServer(i, uri, desired, o, printer, stdout, log) {
			ok = false
		}
	}
	reqs, conns := consul.HTTPStats()
	log.Info("done", "http_requests", reqs, "connections", conns, "duration", time.Since(start).Round(time.Millisecond))
	if !ok {
		return 1
	}
	return 0
}

// syncServer reads the current state of one Consul server, prints the
// diff and writes the changes. Returns false on any error.
func syncServer(server int, uri string, desired map[string]string, o *options, p *diff.Printer, stdout io.Writer, log *slog.Logger) bool {
	log = log.With("consul", uri)
	client := consul.NewClient(uri, o.dc)
	o.links = consul.UILinks(client, o.consulUI, func(err error) {
		log.Debug("no Consul UI links: datacenter unknown", "error", err)
	})
	prefix := o.prefix
	if prefix == "" {
		prefix = consul.CommonKeyPrefix(slices.Collect(maps.Keys(desired)))
	}
	if o.lockPrefix != "" {
		lock, err := takeLock(client, o, prefix, log)
		if err != nil {
			log.Error("Consul lock not acquired; nothing read or written", "error", err,
				"hint", "another file2consul run holds the lock on this prefix: wait for it, or check the lock keys below "+o.lockPrefix)
			return false
		}
		defer lock.Release()
	}
	log.Debug("reading current state", "prefix", prefix)
	current, err := client.GetTree(prefix)
	if err != nil {
		log.Error("reading current values failed; nothing written to Consul", "prefix", prefix, "error", err,
			"hint", "check that Consul is reachable (-uri) and that the Consul token (CONSUL_HTTP_TOKEN) may read this prefix")
		return false
	}
	// Keys outside the prefix are read one by one so they are compared
	// like all others. They are never pruned.
	if outside := keysOutside(desired, prefix); len(outside) > 0 {
		log.Debug("keys outside -prefix, read individually", "prefix", prefix, "count", len(outside), "keys", outside)
		extra, err := client.GetKeys(outside)
		if err != nil {
			log.Error("reading current values failed; nothing written to Consul", "keys_outside_prefix", len(outside), "error", err,
				"hint", "check that the Consul token (CONSUL_HTTP_TOKEN) may read the keys outside -prefix, or move them below -prefix")
			return false
		}
		maps.Copy(current, extra)
	}

	// Audit records and lock keys are never compared or pruned, even
	// when they are inside -prefix.
	for _, own := range []string{o.auditPrefix, o.lockPrefix} {
		if own == "" {
			continue
		}
		for k := range current {
			if _, wanted := desired[k]; !wanted && strings.HasPrefix(k, own) {
				delete(current, k)
			}
		}
	}

	// Keys whose line was skipped (missing @include) keep their value in
	// Consul: they are not compared and never pruned.
	kept := map[string]bool{} // skipped keys that exist in Consul and stay
	for k := range o.keepKeys {
		if _, wanted := desired[k]; !wanted {
			if _, exists := current[k]; exists {
				kept[k] = true
			}
			delete(current, k)
		}
	}

	pruning := o.prune || o.pruneDryRun
	plan := buildPlan(desired, current, prefix, pruning)
	if !pruning {
		if extra := extraKeys(desired, current, prefix); len(extra) > 0 {
			log.Info("keys in Consul not in the config (use -prune to delete)", "prefix", prefix, "count", len(extra))
		}
	}
	if o.consulRefCheck && !checkConsulRefs(desired, current, kept, plan, prefix, client, o.origins, o, log) {
		log.Error("Consul reference check failed; nothing written to Consul")
		return false
	}
	if !checkKeyFolder(newRefState(desired, current, kept, plan, prefix, client), o.origins, o.strict, o.links, log) {
		log.Error("key/folder check failed; nothing written to Consul")
		return false
	}
	var ops []consul.Op
	for _, c := range plan {
		if c.kind == kindAdopt {
			log.Debug("start tracking unchanged key", "key", c.key)
		}
		if c.kind == kindDelete && o.pruneDryRun {
			continue // shown, not deleted
		}
		ops = append(ops, consul.Op{Key: c.key, Value: c.new, Index: c.index, Delete: c.kind == kindDelete})
	}
	printChanges(p, plan, current, o.pruneDryRun)
	n := countKinds(plan)
	summary := planSummary(n, len(desired), o.prune, o.pruneDryRun)
	fmt.Fprintln(stdout, summary)
	if o.report != nil {
		o.report.addServer(uri, prefix, plan, current, summary, o.pruneDryRun)
	}
	if o.impact && prefix != "" {
		groups, total, err := computeImpact(desired, current, plan, prefix, client)
		switch {
		case err != nil:
			log.Warn("consul_to_json impact not computed", "error", err)
		case o.impactExplicit || total > 0 || n[kindAdd]+n[kindUpdate]+n[kindDrift]+n[kindUntracked]+n[kindDelete] > 0:
			if o.gl != nil {
				o.gl.Start(fmt.Sprintf("file2consul_impact_%d", server), fmt.Sprintf("consul_to_json output: %d value(s) change", total), total > 20)
			}
			printImpact(stdout, groups, total, prefix)
			if o.gl != nil {
				o.gl.End(fmt.Sprintf("file2consul_impact_%d", server))
			}
			if o.report != nil {
				o.report.addResult(impactMarkdown(groups, total, prefix))
			}
		}
	}
	if n[kindUntracked] > 0 {
		fmt.Fprintln(stdout, "NOTE: these keys have no file2consul fingerprint yet, so a change in the files cannot be told apart from a manual edit in Consul. "+
			"After the first run without -dryrun all keys are tracked and manual edits are reported as DRIFT.")
	}
	if o.auditPrefix != "" {
		printAuditTrail(server, client, o, prefix, plan, current, stdout, log)
	}
	var pruned []string
	for _, c := range plan {
		if c.kind == kindDelete {
			pruned = append(pruned, c.key)
		}
	}
	switch {
	case o.pruneDryRun:
		p.PruneSummary(pruned, "would be deleted (-prune-dry-run, not deleted)")
	case o.dryRun:
		p.PruneSummary(pruned, "would be deleted (dry run)")
	default:
		p.PruneSummary(pruned, "will be deleted")
	}
	if o.pruneDryRun {
		// The audit trail only records what is really written.
		plan = slices.DeleteFunc(plan, func(c change) bool { return c.kind == kindDelete })
	}

	switch {
	case len(ops) == 0:
		fmt.Fprintln(stdout, "NOTE: Consul is up to date, nothing to write")
		if !o.dryRun {
			cleanupAuditRecords(client, o, log)
		}
		return true
	case o.dryRun:
		p.Notice("NOTE: -dryrun specified, nothing written")
		return true
	}

	now := time.Now()
	res, err := client.WriteCAS(ops)
	ok := err == nil
	if res != nil {
		fmt.Fprintf(stdout, "Wrote %d keys in %d request(s)\n", len(res.Written), res.Requests)
		if o.report != nil {
			result := fmt.Sprintf("✅ Wrote %d key(s).", len(res.Written))
			if len(res.Conflicts) > 0 {
				result += fmt.Sprintf(" ❌ %d key(s) not written (changed in Consul during the run).", len(res.Conflicts))
			}
			o.report.addResult(result)
		}
		for _, k := range slices.Sorted(maps.Keys(res.Conflicts)) {
			log.Error("key not written", "key", k, "reason", res.Conflicts[k],
				"hint", "the key changed in Consul during this run; run file2consul again")
			ok = false
		}
	}
	if err != nil {
		log.Error("writing failed", "prefix", prefix, "error", err,
			"hint", "check that Consul is reachable and that the Consul token (CONSUL_HTTP_TOKEN) may write below this prefix")
	}
	if o.auditPrefix != "" && res != nil && len(res.Written)+len(res.Conflicts) > 0 {
		values := make(map[string]string, len(plan))
		for _, c := range plan {
			if c.kind == kindDelete {
				values[c.key] = c.old // the value that was deleted
			} else {
				values[c.key] = c.new
			}
		}
		key, err := writeAudit(client, o.auditPrefix, prefix, now, server, buildAuditRecord(now, uri, prefix, o.env, plan, res), values, o.auditHistory)
		if err != nil {
			log.Error("writing audit record failed", "prefix", o.auditPrefix, "error", err)
			ok = false
		} else {
			fmt.Fprintf(stdout, "Audit record: %s\n", key)
		}
	}
	cleanupAuditRecords(client, o, log)
	return ok
}

// cleanupAuditRecords applies -audit-keep. Failures are only warned about.
func cleanupAuditRecords(c *consul.Client, o *options, log *slog.Logger) {
	if o.auditPrefix == "" || o.auditKeep == 0 {
		return
	}
	n, err := cleanupAudit(c, o.auditPrefix, o.auditKeep, time.Now())
	if err != nil {
		log.Warn("cleaning up old audit records failed", "prefix", o.auditPrefix, "error", err)
		return
	}
	log.Debug("old audit records deleted", "count", n, "older_than", o.auditKeepText)
}

// auditShown is the number of history entries shown per changed key.
const auditShown = 5

// printAuditTrail shows, for every existing key that changes, its most
// recent changes from the audit trail. With -gitlab it is a collapsed
// section.
func printAuditTrail(server int, c *consul.Client, o *options, prefix string, plan []change, current map[string]consul.Entry, stdout io.Writer, log *slog.Logger) {
	var keys []string
	for _, ch := range plan {
		if ch.kind != kindAdd && ch.kind != kindAdopt {
			keys = append(keys, ch.key)
		}
	}
	if len(keys) == 0 {
		return
	}
	histories, err := keyHistories(c, o.auditPrefix, prefix, keys)
	if err != nil {
		log.Warn("reading audit trail failed", "error", err)
		return
	}
	header := fmt.Sprintf("Audit trail (%d changed key(s))", len(keys))
	name := fmt.Sprintf("file2consul_audit_trail_%d", server+1)
	if o.gl != nil {
		o.gl.Start(name, header, true)
		defer o.gl.End(name)
	} else {
		fmt.Fprintln(stdout, header+":")
	}
	for i, k := range keys {
		h := histories[k]
		switch {
		case len(h) == 0:
			fmt.Fprintf(stdout, "  %s: no audit entries yet\n", k)
			continue
		case h[0].ModifyIndex != 0 && current[k].ModifyIndex != h[0].ModifyIndex:
			fmt.Fprintf(stdout, "  %s: changed outside file2consul after the last entry (ModifyIndex %d, was %d)\n", k, current[k].ModifyIndex, h[0].ModifyIndex)
		default:
			fmt.Fprintf(stdout, "  %s:\n", k)
		}
		for j, e := range h[:min(len(h), auditShown)] {
			fmt.Fprintf(stdout, "    %s\n", describeWriter(e))
			printAuditValue(stdout, o.gl, fmt.Sprintf("%s_%d_%d", name, i, j), e)
		}
		if len(h) > auditShown {
			fmt.Fprintf(stdout, "    ... %d older change(s) in %s%s\n", len(h)-auditShown, indexPrefix(o.auditPrefix), k)
		}
	}
}

// printAuditValue prints the value stored with a history entry: inline
// when it is one line, otherwise in a collapsed GitLab section (or
// indented without -gitlab).
func printAuditValue(stdout io.Writer, gl *cli.GitLab, section string, e keyIndexEntry) {
	label := "value"
	if e.Action == actionName(kindDelete) {
		label = "deleted value"
	}
	switch {
	case e.ValueDropped:
		fmt.Fprintf(stdout, "      %s: (not kept, history too large)\n", label)
		return
	case e.Value == nil:
		return
	}
	text, shown := values.Describe(*e.Value)
	if shown != "" {
		label += " (" + shown + ")"
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) == 1 {
		fmt.Fprintf(stdout, "      %s: %s\n", label, lines[0])
		return
	}
	header := fmt.Sprintf("      %s (%d lines)", label, len(lines))
	if gl != nil {
		gl.Start(section, header, true)
		defer gl.End(section)
	} else {
		fmt.Fprintln(stdout, header+":")
	}
	for _, l := range lines {
		fmt.Fprintln(stdout, "        "+l)
	}
}

// bannerRows lists all interpolation variables: env, company and appname
// first, then the -var variables by name.
func bannerRows(vars config.Vars) [][2]string {
	var rows [][2]string
	for _, name := range []string{"env", "company", "appname"} {
		if v, ok := vars[name]; ok {
			rows = append(rows, [2]string{name, v})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		if name != "env" && name != "company" && name != "appname" {
			rows = append(rows, [2]string{name, vars[name]})
		}
	}
	return rows
}

// checkInput reports problems in the loaded keys and values. Warnings
// become errors with -strict. It returns false when there are errors.
func checkInput(desired map[string]string, origins map[string]config.Origin, strict bool, log *slog.Logger) bool {
	ok := true
	report := func(msg string, args ...any) {
		if strict {
			log.Error(msg, args...)
			ok = false
		} else {
			log.Warn(msg, args...)
		}
	}
	now := time.Now()
	for _, k := range slices.Sorted(maps.Keys(desired)) {
		at := origins[k].String()
		if names := append(config.Leftovers(k), config.Leftovers(desired[k])...); len(names) > 0 {
			report("unresolved placeholder", "key", k, "placeholders", strings.Join(names, ","), "defined_at", at,
				"hint", "define it with -var name=value (or -env, -company, -appname), or fix a typo in the name")
		}
		// Directives and #base64 must be readable by consul_to_json.
		if _, err := consulvalue.Decode(desired[k]); err != nil {
			for _, line := range strings.Split(err.Error(), "\n") {
				log.Error("invalid directive", "key", k, "problem", line, "defined_at", at,
					"hint", "fix the value at defined_at; a directive is #includeConsulKey <path>, #vaultPath <path>, #vaultSecret <path> or #base64 <data>")
			}
			ok = false
		}
		kind := values.Detect(k, desired[k], origins[k].Include)
		for _, p := range values.Validate(kind, desired[k], now) {
			if p.Error {
				// Detection only returns a type on strong signals, so an
				// invalid value is always an error.
				log.Error("invalid value", "key", k, "type", string(kind), "problem", p.Msg, "defined_at", at,
					"hint", "fix the value at defined_at")
				ok = false
			} else {
				report("value warning", "key", k, "type", string(kind), "problem", p.Msg, "defined_at", at)
			}
		}
		for _, p := range values.CheckByKeyName(k, desired[k]) {
			report("value does not match its key name", "key", k, "problem", p.Msg, "defined_at", at)
		}
	}
	return ok
}

// DefaultLockPrefix is used with -gitlab when -lock-prefix is not given.
const DefaultLockPrefix = "file2consul/locks/"

// takeLock takes the Consul lock for prefix: a shared read lock for a
// dry run, an exclusive write lock otherwise.
func takeLock(c *consul.Client, o *options, prefix string, log *slog.Logger) (*consul.Lock, error) {
	dir := o.lockPrefix + strings.TrimSuffix(cmp.Or(prefix, "_root"), "/") + "/"
	mode := consul.WriteLock
	if o.dryRun {
		mode = consul.ReadLock
	}
	who := cmp.Or(os.Getenv("GITLAB_USER_LOGIN"), os.Getenv("USER"))
	if id := os.Getenv("CI_PIPELINE_ID"); id != "" {
		who += " pipeline " + id
	}
	if job := os.Getenv("CI_JOB_URL"); job != "" {
		who += " " + job
	}
	start := time.Now()
	lock, err := c.AcquireLock(dir, mode, who, o.lockTimeout, func(h consul.Holder) {
		log.Warn("waiting for Consul lock", "lock", dir, "want", mode.String(), "held", h.Mode, "by", h.Who, "since", h.Since)
	})
	if err == nil {
		log.Debug("Consul lock acquired", "lock", dir, "mode", mode.String(), "waited", time.Since(start).Round(time.Millisecond))
	}
	return lock, err
}

// printChanges prints the diff of every change in the plan. With
// pruneDryRun, deletes are marked as not deleted.
func printChanges(p *diff.Printer, plan []change, current map[string]consul.Entry, pruneDryRun bool) {
	for _, c := range plan {
		switch c.kind {
		case kindAdd:
			p.Added(c.key, c.new)
		case kindUpdate:
			p.Changed(c.key, c.old, c.new, fmt.Sprintf("(config changed, ModifyIndex %d)", c.index))
		case kindUntracked:
			p.Changed(c.key, c.old, c.new, fmt.Sprintf("(changed, not tracked yet: file change or manual edit, ModifyIndex %d)", c.index))
		case kindDrift:
			p.Changed(c.key, c.old, c.new, fmt.Sprintf("(DRIFT: modified outside file2consul, ModifyIndex %d)", c.index))
		case kindDelete:
			note := "(not in config)"
			if !current[c.key].Managed() {
				note = "(not in config, not written by file2consul)"
			}
			if pruneDryRun {
				note += " - not deleted (-prune-dry-run)"
			}
			p.Removed(c.key, c.old, note)
		}
	}
}

// planSummary is the "Plan: ..." line.
func planSummary(n map[changeKind]int, total int, prune, pruneDryRun bool) string {
	unchanged := total - n[kindAdd] - n[kindUpdate] - n[kindDrift] - n[kindUntracked]
	s := fmt.Sprintf("Plan: %d to add, %d changed in config, %d drifted (manual edit in Consul, will be restored)",
		n[kindAdd], n[kindUpdate], n[kindDrift])
	if n[kindUntracked] > 0 {
		s += fmt.Sprintf(", %d changed but not tracked yet", n[kindUntracked])
	}
	s += fmt.Sprintf(", %d unchanged", unchanged)
	if n[kindAdopt] > 0 {
		s += fmt.Sprintf(" (%d of which get a tracking fingerprint)", n[kindAdopt])
	}
	switch {
	case prune:
		s += fmt.Sprintf(", %d to delete", n[kindDelete])
	case pruneDryRun:
		s += fmt.Sprintf(", %d would be deleted (-prune-dry-run)", n[kindDelete])
	}
	return s
}

// vaultCheck holds the Vault references found in the values and a
// logged-in client to check them with.
type vaultCheck struct {
	client *vault.Client
	refs   []vault.Ref
	usedBy map[vault.Ref][]string // keys that use each reference
}

// prepareVault collects the #vaultSecret / #vaultPath references and logs
// in to Vault. When there are references but no way to log in (no
// VAULT_ADDR, no VAULT_TOKEN and no -vault-role, or the JWT login fails)
// it warns and returns nil: the Vault validation is skipped.
func prepareVault(desired map[string]string, o *options, log *slog.Logger) *vaultCheck {
	vc := &vaultCheck{usedBy: map[vault.Ref][]string{}}
	for _, k := range slices.Sorted(maps.Keys(desired)) {
		for _, r := range vault.Refs(desired[k]) {
			if _, seen := vc.usedBy[r]; !seen {
				vc.refs = append(vc.refs, r)
			}
			vc.usedBy[r] = append(vc.usedBy[r], k)
		}
	}
	if len(vc.refs) == 0 {
		return nil
	}
	client, err := vault.FromEnv(vault.Config{Role: o.vaultRole, AuthPath: o.vaultAuthPath, IDTokenEnv: o.vaultIDTokenEnv})
	switch {
	case err != nil:
		log.Warn("skipping Vault validation: cannot log in to Vault", "references", len(vc.refs), "error", err,
			"hint", "set VAULT_TOKEN, or a JWT role (-vault-role) with the GitLab id_token; -vault-check=false skips the check without this warning")
		return nil
	case client == nil:
		log.Warn("skipping Vault validation: VAULT_ADDR is not set", "references", len(vc.refs),
			"hint", "set VAULT_ADDR (and VAULT_TOKEN or -vault-role) to check the references; -vault-check=false skips the check without this warning")
		return nil
	}
	vc.client = client
	return vc
}

// check verifies that every reference exists in Vault. A missing secret
// or path is an error; a reference that cannot be checked (no
// permission, not a KV engine, Vault error) is a warning, an error with
// -strict. A nil vaultCheck (nothing to check, or no login) passes.
func (vc *vaultCheck) check(origins map[string]config.Origin, strict bool, log *slog.Logger) bool {
	if vc == nil {
		return true
	}
	ok := true
	verified := 0
	results := vc.client.CheckAll(vc.refs, 0)
	for i, r := range vc.refs {
		res := results[i]
		keys := vc.usedBy[r]
		args := []any{"ref", string(r.Kind) + " " + r.Path, "detail", res.Detail, "keys", strings.Join(keys, ","), "defined_at", origins[keys[0]].String()}
		switch res.Status {
		case vault.Missing:
			log.Error("Vault reference does not exist", append(args, "hint", "create the secret in Vault, or fix the path in the value at defined_at")...)
			ok = false
		case vault.Unknown:
			args = append(args, "hint", "the Vault token must be able to list the mounts (sys/internal/ui/mounts) and read the metadata of this path; check that Vault is reachable")
			if strict {
				log.Error("Vault reference could not be checked", args...)
				ok = false
			} else {
				log.Warn("Vault reference could not be checked", args...)
			}
		default:
			verified++
			log.Debug("Vault reference exists", args...)
		}
	}
	log.Info("Vault references checked", "references", len(vc.refs), "verified", verified)
	return ok
}

// reportUnused warns about data files (JSON, certificates, ...) in input
// directories that no key includes: they are not read (errors with
// -strict). Use -exclude to skip them silently.
func reportUnused(unused []string, o *options, log *slog.Logger) bool {
	for _, f := range unused {
		args := []any{"file", f, "hint", "include it with key=@file, remove it, or skip it with -exclude"}
		if o.strict {
			log.Error("data file in an input directory is not used by any key", args...)
		} else {
			log.Warn("data file in an input directory is not used by any key; skipped", args...)
		}
	}
	return !o.strict || len(unused) == 0
}

// reportSkipped warns about key=@file lines that were skipped because the
// include file does not exist (errors with -strict), and remembers the
// keys so they are never pruned. It returns false with -strict.
func reportSkipped(skipped []config.SkippedInclude, o *options, log *slog.Logger) bool {
	o.keepKeys = make(map[string]bool, len(skipped))
	ok := true
	for _, sk := range skipped {
		o.keepKeys[sk.Key] = true
		args := []any{"key", sk.Key, "include", sk.Include, "defined_at", fmt.Sprintf("%s:%d", sk.At.File, sk.At.Line),
			"hint", "create the file or fix the path after @; until then the key keeps its current value in Consul"}
		if o.strict {
			log.Error("include file does not exist", args...)
			ok = false
		} else {
			log.Warn("skipping key: include file does not exist", args...)
		}
	}
	return ok
}
