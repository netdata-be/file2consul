// consul_to_json generates a JSON (or YAML) document from a Consul KV tree.
// Go port of the original Python consul_to_json script, extended with the
// helpers the terraform entrypoint needs (Vault login, Consul token,
// candidate-image overrides, env file).
package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/netdata-be/file2consul/internal/consul"
)

const usage = `Usage: %[1]s [OPTIONS]
       %[1]s consul-token [--path=VAULT_PATH] [--env-file=FILE]
       %[1]s vault-login  [-r ROLE] [-t JWT] [--jwt-auth-path=PATH]   (also available as get_vault_token)
       %[1]s tf-explain   [-d DIR] [--var-file=FILE]... [-o text|json|markdown] [--module=NAME] [--only=problems]
       %[1]s tf-scaffold  [-d DIR] [--all] [--root=KEY] [-o FILE] [--force]

Generate json (or yaml) output based on consul path

  -f, --file=FILE                  Write output to this file,                             Default=stdout
                                   it content will be json or yaml
                                   depending on the -o or --output-format
      --consul-host=HOSTNAME       What is the consul hostname.                           Default=consul.service.consul
      --consul-port=PORT           What is the consul port.                               Default=8501
      --consul-scheme=SCHEME       What is the consul scheme.                             Default=https
      --vault-host=HOSTNAME        What is the vault hostname.                            Default=active.vault.service.consul
      --vault-port=PORT            What is the vault port.                                Default=8200
      --vault-scheme=SCHEME        What is the vault scheme.                              Default=https
  -b, --basepath=CONSUL_PATH       Take this consul path and traverse it recursively      Default=''
  -h, --help                       Shows this message and immediately abort execution
  -d, --debug                      Enable debug logging
      --no-color                   No colours in the log. Default: colours in a terminal and in GitLab CI
  -o, --output-format              choose what the output needs to be json or yaml        Default='json'
      --defaults=YAMLFILE          Use this yaml as a default file and deep merge the consul data into it
      --remove-vault-token         Do not add the vault token to the output json
      --set=KEY=VALUE              Replace the value of consul KEY by the literal string VALUE wherever
                                   it ends up in the output. Fails (exit 3) if KEY is not used. Repeatable.
      --set-if-present=KEY=VALUE   Same as --set, but silently ignored if KEY is not used. Repeatable.
      --consul-token-from-vault=P  Read a Consul token from Vault path P (e.g. consul/creds/tfstates)
                                   before reading Consul. Failure is a warning, not an error.
                                   Skipped when CONSUL_HTTP_TOKEN or CONSUL_TOKEN is set.
      --consul-path=MODE           Where the _consul_path metadata goes: inline (default, a _consul_path map
                                   on every level), file (a separate flat JSON file, see --consul-path-file)
                                   or off
      --consul-path-file=FILE      File for --consul-path=file. Default: next to -f, e.g.
                                   consul.auto.tfvars.json -> consul.consul_path.json
      --yaml-file=FILE             Also write the output as YAML for reading: sorted, vault token redacted,
                                   values from other Consul keys (includes) marked with "# from <key>".
                                   Default: next to -f, e.g. consul.auto.tfvars.json -> consul.vars.yaml
                                   (Terraform does not load it); "off" disables it.
      --consul-datacenter=DC       Consul datacenter to read from; also used in Consul UI links in error
                                   messages. Default: the datacenter of the Consul agent
      --consul-ui-url=URL          Base URL of the Consul UI for links in error messages. Default: the Consul URL,
                                   with the datacenter added to a <name>.service.consul host
                                   (https://consul.service.consul:8501 -> https://consul.service.DC.consul:8501)
      --env-file=FILE              Write shell exports for VAULT_ADDR (from vault.schema/address/port
                                   in the output) and CONSUL_HTTP_TOKEN (if read from Vault)

  The following environment variables are used as well:

  CONSUL_HTTP_ADDR                 Optional - If set it gets priority over the config flags consul-host / consul-port / consul-scheme
  CONSUL_HTTP_SSL                  Optional - "true" forces https for CONSUL_HTTP_ADDR without a scheme
  CONSUL_HTTP_TOKEN                Optional - Consul ACL token; when set, --consul-token-from-vault is skipped
  CONSUL_TOKEN                     Optional - Consul ACL token if CONSUL_HTTP_TOKEN is not set (same effect)
  CONSUL_HTTP_SSL_VERIFY           Optional - "false" disables TLS verification for Consul
  CONSUL_CACERT                    Optional - CA file to verify Consul
  VAULT_ADDR                       Optional - If set it gets priority over the config flags vault-host / vault-port / vault-scheme
  VAULT_SKIP_VERIFY                Optional - "1"/"true" disables TLS verification for Vault
  VAULT_CACERT                     Optional - CA file to verify Vault
  VAULT_NAMESPACE                  Optional - Vault namespace
  VAULT_TOKEN                      Required - will be used to interact with vault
  CI_ENVIRONMENT_NAME              Required - Indicates the environment used (unless --remove-vault-token)
  DEBUG                            Optional - Enable debug logging, redundant with -d flag
  NO_COLOR                         Optional - No colours in the log, like --no-color

 The output json also contains per data level a _consul_path data map
 This is the actual full resolved consul path of the data.
 So it understands the ` + "`#includeConsulKey`" + ` and resolves it to be the path.

`

const exitOverrideUnused = 3

type endpoint struct{ host, port, scheme string }

func (e endpoint) url() string { return e.scheme + "://" + e.host + ":" + e.port }

// fromEnv parses CONSUL_HTTP_ADDR / VAULT_ADDR. A missing scheme falls back
// to defaultScheme, a missing port to the scheme default.
func (e endpoint) fromEnv(addr, defaultScheme string) (endpoint, error) {
	if !strings.Contains(addr, "://") {
		addr = defaultScheme + "://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || u.Hostname() == "" {
		return e, fmt.Errorf("invalid address %q", addr)
	}
	out := endpoint{host: u.Hostname(), port: u.Port(), scheme: u.Scheme}
	if out.port == "" {
		if out.scheme == "https" {
			out.port = "443"
		} else {
			out.port = "80"
		}
	}
	return out, nil
}

func consulEndpoint(def endpoint, log *logger) (endpoint, error) {
	addr := os.Getenv("CONSUL_HTTP_ADDR")
	if addr == "" {
		return def, nil
	}
	log.Debugf("CONSUL_HTTP_ADDR env var is set use this as an endpoint")
	// Same convention as the consul CLI: no scheme means http, unless CONSUL_HTTP_SSL=true.
	scheme := "http"
	if strings.EqualFold(os.Getenv("CONSUL_HTTP_SSL"), "true") {
		scheme = "https"
	}
	e, err := def.fromEnv(addr, scheme)
	if err != nil {
		return def, fatalf("CONSUL_HTTP_ADDR: %v", err)
	}
	return e, nil
}

func vaultEndpoint(def endpoint, log *logger) (endpoint, error) {
	addr := os.Getenv("VAULT_ADDR")
	if addr == "" {
		return def, nil
	}
	log.Debugf("VAULT_ADDR env var is set use this as an endpoint")
	e, err := def.fromEnv(addr, def.scheme)
	if err != nil {
		return def, fatalf("VAULT_ADDR: %v", err)
	}
	return e, nil
}

var defaultVault = endpoint{"active.vault.service.consul", "8200", "https"}

// getoptCompat rewrites getopt-style short options that Go's flag package
// does not understand: "-ojson" -> "-o json", "-df out.json" -> "-d -f out.json".
func getoptCompat(args []string, boolOpts, valueOpts string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(out, args[i:]...)
		}
		if len(a) <= 2 || a[0] != '-' || a[1] == '-' || strings.Contains(a, "=") {
			out = append(out, a)
			continue
		}
		var expanded []string
		ok := true
		for j := 1; j < len(a); j++ {
			c := a[j]
			if strings.IndexByte(boolOpts, c) >= 0 {
				expanded = append(expanded, "-"+string(c))
				continue
			}
			if strings.IndexByte(valueOpts, c) >= 0 {
				expanded = append(expanded, "-"+string(c))
				if j+1 < len(a) {
					expanded = append(expanded, a[j+1:])
				}
				break
			}
			ok = false
			break
		}
		if ok {
			out = append(out, expanded...)
		} else {
			out = append(out, a)
		}
	}
	return out
}

// listFlag collects repeated string flags.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

type config struct {
	outputFile    string
	basepath      string
	basepathSet   bool
	outputFormat  string
	defaultsFile  string
	addVaultToken bool
	debug         bool
	noColor       bool
	consul, vault endpoint
	overrides     map[string]*override
	consulTokenVP string
	consulDC      string // datacenter; "" = the one of the Consul agent
	consulUI      string // Consul UI base URL for links; "" = the Consul URL
	envFile       string
	consulPath    string // inline | file | off
	consulPathOut string
	yamlFile      string // inspection YAML: "" = default next to -f, "off" = none
}

func parseArgs(args []string) (*config, error) {
	args = getoptCompat(args, "dh", "fbo")
	cfg := &config{
		outputFormat:  "json",
		addVaultToken: true,
		consul:        endpoint{"consul.service.consul", "8501", "https"},
		vault:         defaultVault,
		overrides:     map[string]*override{},
	}
	fs := flag.NewFlagSet("consul_to_json", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintf(os.Stdout, usage, filepath.Base(os.Args[0])) }
	str := func(p *string, names ...string) {
		for _, n := range names {
			fs.StringVar(p, n, *p, "")
		}
	}
	str(&cfg.outputFile, "f", "file")
	str(&cfg.basepath, "b", "basepath")
	str(&cfg.outputFormat, "o", "output-format")
	str(&cfg.defaultsFile, "defaults")
	str(&cfg.consul.host, "consul-host")
	str(&cfg.consul.port, "consul-port")
	str(&cfg.consul.scheme, "consul-scheme")
	str(&cfg.vault.host, "vault-host")
	str(&cfg.vault.port, "vault-port")
	str(&cfg.vault.scheme, "vault-scheme")
	str(&cfg.consulTokenVP, "consul-token-from-vault")
	str(&cfg.consulDC, "consul-datacenter")
	str(&cfg.consulUI, "consul-ui-url")
	str(&cfg.envFile, "env-file")
	str(&cfg.consulPath, "consul-path")
	str(&cfg.consulPathOut, "consul-path-file")
	str(&cfg.yamlFile, "yaml-file")
	fs.BoolVar(&cfg.debug, "d", false, "")
	fs.BoolVar(&cfg.debug, "debug", false, "")
	fs.BoolVar(&cfg.noColor, "no-color", false, "")
	fs.BoolVar(&cfg.noColor, "nocolor", false, "")
	removeToken := fs.Bool("remove-vault-token", false, "")
	var sets, setsIfPresent listFlag
	fs.Var(&sets, "set", "")
	fs.Var(&setsIfPresent, "set-if-present", "")

	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "b" || f.Name == "basepath" {
			cfg.basepathSet = true
		}
	})
	switch {
	case cfg.yamlFile == "off" || cfg.yamlFile == "none":
		cfg.yamlFile = ""
	case cfg.yamlFile == "" && cfg.outputFile != "" && cfg.outputFormat != "yaml":
		cfg.yamlFile = defaultYAMLFile(cfg.outputFile)
	}
	switch cfg.consulPath {
	case "", "inline":
		cfg.consulPath = "inline"
	case "file":
		if cfg.consulPathOut == "" {
			if cfg.outputFile == "" {
				return nil, fmt.Errorf("--consul-path=file needs -f or --consul-path-file")
			}
			cfg.consulPathOut = defaultConsulPathFile(cfg.outputFile)
		}
	case "off":
	default:
		return nil, fmt.Errorf("--consul-path needs to be one of these: [ inline | file | off ]")
	}
	if cfg.outputFormat != "json" && cfg.outputFormat != "yaml" {
		return nil, fmt.Errorf("--output-format needs to be one of these: [ json | yaml ]")
	}
	for _, group := range []struct {
		list     listFlag
		required bool
	}{{sets, true}, {setsIfPresent, false}} {
		for _, s := range group.list {
			k, v, ok := strings.Cut(s, "=")
			k = normalizePath(k)
			if !ok || k == "" {
				return nil, fmt.Errorf("--set expects KEY=VALUE, got %q", s)
			}
			cfg.overrides[k] = &override{Value: v, Required: group.required}
		}
	}
	cfg.addVaultToken = !*removeToken
	if _, ok := os.LookupEnv("DEBUG"); ok {
		cfg.debug = true
	}
	return cfg, nil
}

func main() {
	name := filepath.Base(os.Args[0])
	args := os.Args[1:]
	switch {
	case name == "get_vault_token":
		os.Exit(cmdVaultLogin(args))
	case len(args) > 0 && args[0] == "vault-login":
		os.Exit(cmdVaultLogin(args[1:]))
	case len(args) > 0 && args[0] == "consul-token":
		os.Exit(cmdConsulToken(args[1:]))
	case len(args) > 0 && args[0] == "tf-explain":
		os.Exit(cmdTFExplain(args[1:]))
	case len(args) > 0 && args[0] == "tf-scaffold":
		os.Exit(runTFScaffold(args[1:], os.Stdout, os.Stderr))
	}

	cfg, err := parseArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		os.Exit(0)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Invalid parameters. %v\nUse --help to get usage help\n", err)
		os.Exit(2)
	}
	log := newLogger(cfg.debug, cfg.noColor)
	code, err := run(cfg, log)
	os.Exit(exitCode(log, code, err))
}

// consulTokenEnv returns the environment variable that already holds a
// Consul token (CONSUL_HTTP_TOKEN, else CONSUL_TOKEN), or "".
func consulTokenEnv() string {
	for _, k := range []string{"CONSUL_HTTP_TOKEN", "CONSUL_TOKEN"} {
		if os.Getenv(k) != "" {
			return k
		}
	}
	return ""
}

// exitCode logs a run error and maps it to the process exit code.
func exitCode(log *logger, code int, err error) int {
	if err == nil {
		return code
	}
	var fe *fatalError
	if errors.As(err, &fe) {
		log.Criticalf("%s", fe.msg)
		return fe.code
	}
	log.Errorf("%v", err)
	return 2
}

func run(cfg *config, log *logger) (int, error) {
	var err error
	if cfg.consul, err = consulEndpoint(cfg.consul, log); err != nil {
		return 2, err
	}
	if cfg.vault, err = vaultEndpoint(cfg.vault, log); err != nil {
		return 2, err
	}

	consul.OnRetry = func(method, url string, err error, wait time.Duration, attempt, attempts int) {
		log.Warnf("%s %s failed (%v), retrying in %s (attempt %d/%d)", method, url, err, wait, attempt, attempts)
	}
	cc := newConsulClient(cfg.consul.url(), log)
	cc.c.DataCenter = cfg.consulDC
	if cc.c.Token == "" {
		cc.c.Token = os.Getenv("CONSUL_TOKEN")
	}
	log.Infof("Consul connection string: %s", cfg.consul.url())

	vaultToken, ok := os.LookupEnv("VAULT_TOKEN")
	if !ok {
		return 2, fatalf(`VAULT_TOKEN is not set.
consul_to_json needs a Vault token to check the #vaultPath / #vaultSecret references and to add it to the output.
In GitLab CI the token comes from the Vault JWT login (consul_to_json vault-login, also called get_vault_token):
check that this step ran without errors and that the job has id_tokens with VAULT_ID_TOKEN.`)
	}
	log.Infof("VAULT_TOKEN env var is set, so using this as a token")
	vault, err := newVaultClient(cfg.vault, vaultToken, log)
	if err != nil {
		return 2, err
	}

	env := os.Getenv("CI_ENVIRONMENT_NAME")
	if cfg.addVaultToken && env == "" {
		return 2, fatalf(`CI_ENVIRONMENT_NAME is not set.
consul_to_json writes it to the output as "env", next to the Vault token (vault.token).
Fix: give the GitLab job an environment (environment: name), or pass --remove-vault-token to leave both out.`)
	}
	if !cfg.basepathSet {
		log.Warnf("No --basepath given: reading the full Consul KV store. Pass --basepath to read only the configuration of this project")
	}

	// Get the Consul token before reading Consul, so the reads use it too.
	consulTokenFromVault := ""
	if env := consulTokenEnv(); cfg.consulTokenVP != "" && env != "" {
		log.Infof("%s is set, so using it as the Consul token instead of reading one from Vault (%s)", env, cfg.consulTokenVP)
	} else if cfg.consulTokenVP != "" {
		tok, err := vault.consulCreds(cfg.consulTokenVP)
		if err != nil {
			log.Warnf("Could not read a Consul token from Vault %s at %s, reading Consul with CONSUL_HTTP_TOKEN instead: %v", cfg.vault.url(), cfg.consulTokenVP, err)
		} else {
			log.Infof("Consul token found in Vault (%s), using it", cfg.consulTokenVP)
			previous := cc.c.Token
			cc.fallbackToken = &previous
			cc.c.Token = tok
			consulTokenFromVault = tok
		}
	}

	store := newKVStore(cc, log)
	b := newBuilder(store, vault, log, cfg.overrides)
	b.KeyURL = consulUILinks(cc, cfg.consulUI, log)

	// Prefetching is only an optimisation: if it fails (e.g. ACL denies a
	// guessed include target), build() reads lazily and reports real errors.
	if err := b.prefetchIncludes(cfg.basepath); err != nil {
		log.Debugf("Prefetch failed, falling back to lazy reads: %v", err)
	}
	b.prefetchVault()
	built, found, err := b.build(cfg.basepath)
	if err != nil {
		var fe *fatalError
		if errors.As(err, &fe) {
			return 2, err
		}
		return 2, fatalf(`Could not read %s from Consul %s:
  %v
Check that Consul is reachable (CONSUL_HTTP_ADDR, --consul-host) and that the Consul token may read this path.`, cmp.Or(cfg.basepath, "the KV store"), cfg.consul.url(), err)
	}
	if !found {
		return 2, fatalf(`Consul %s has nothing at --basepath %s.
Check the path (no typo, right environment), and that the Consul token may read it:
Consul answers "not found" for keys the token is not allowed to read.`, cfg.consul.url(), cfg.basepath)
	}
	log.Debugf("Consul reads: %d", store.reads)

	output, ok := built.(map[string]any)
	if !ok {
		return 2, fatalf(`--basepath %s is a single key, not a folder: consul_to_json builds an object from the keys below a folder.
Fix: pass the folder above it as --basepath.`, cfg.basepath)
	}

	if err := checkOverrides(cfg.overrides, log); err != nil {
		return exitOverrideUnused, err
	}

	// The Vault address terraform will use, as configured in Consul.
	dataVaultAddr, vaultAddrErr := vaultAddrFromOutput(output)

	// For the inspection YAML: where every value comes from.
	origins := map[string]string{}
	if cfg.yamlFile != "" {
		collectConsulPaths(output, "", origins)
	}

	if cfg.consulPath != "inline" {
		paths := map[string]string{}
		stripConsulPath(output, "", paths)
		if cfg.consulPath == "file" {
			raw, err := json.MarshalIndent(paths, "", "    ")
			if err != nil {
				return 2, fatalf("Rendering %s: %v", cfg.consulPathOut, err)
			}
			log.Infof("Writing _consul_path metadata (%d keys) to : %s", len(paths), cfg.consulPathOut)
			if err := writeFileAtomic(cfg.consulPathOut, append(raw, '\n'), 0o644); err != nil {
				return 2, fatalf("Writing %s: %v", cfg.consulPathOut, err)
			}
		}
	}

	if cfg.addVaultToken {
		switch v := output["vault"].(type) {
		case nil:
			log.Debugf("vault list not present in the output, adding it")
			output["vault"] = map[string]any{"token": vaultToken}
		case map[string]any:
			log.Debugf("Adding vault token to vault list")
			v["token"] = vaultToken
		default:
			log.Warnf("Cannot add the Vault token to the output: %s/vault is %s, not a folder. Make vault a folder (keys below it) so vault.token can be added", cfg.basepath, typeName(v))
		}
		output["env"] = env
	}

	var final any = output
	if cfg.defaultsFile != "" {
		raw, err := os.ReadFile(cfg.defaultsFile)
		if err != nil {
			return 2, fatalf("Reading defaults file: %v", err)
		}
		defaults, err := parseYAML(string(raw))
		if err != nil {
			return 2, fatalf("Parsing defaults file %s: %v", cfg.defaultsFile, err)
		}
		final = deepMerge(defaults, output)
	}

	render := renderJSON
	if cfg.outputFormat == "yaml" {
		render = renderYAML
	}
	rendered, err := render(final)
	if err != nil {
		return 2, fatalf("Rendering %s: %v", cfg.outputFormat, err)
	}

	if cfg.outputFile != "" {
		log.Infof("Writing %s file to : %s", cfg.outputFormat, cfg.outputFile)
		if err := writeFileAtomic(cfg.outputFile, rendered, 0o600); err != nil {
			return 2, fatalf("Writing output: %v", err)
		}
		if cfg.debug {
			log.Debugf("Also print the %s to STDOUT (vault token redacted)", cfg.outputFormat)
			dbg := final
			if m, ok := final.(map[string]any); ok {
				dbg = redactToken(m)
			}
			if out, err := render(dbg); err == nil {
				fmt.Println(string(out))
			}
		}
	} else {
		fmt.Println(string(rendered))
	}

	if cfg.yamlFile != "" {
		raw := func(key string) (string, bool) {
			kv, ok := store.keys[key]
			return string(kv.Value), ok
		}
		y, err := inspectYAML(final, origins, cfg.basepath, raw)
		if err != nil {
			return 2, fatalf("Rendering %s: %v", cfg.yamlFile, err)
		}
		log.Infof("Writing YAML for inspection (vault token redacted) to : %s", cfg.yamlFile)
		if err := writeFileAtomic(cfg.yamlFile, y, 0o600); err != nil {
			return 2, fatalf("Writing %s: %v", cfg.yamlFile, err)
		}
	}

	if cfg.envFile != "" {
		exports := map[string]string{}
		if vaultAddrErr != nil {
			log.Warnf("VAULT_ADDR is not written to %s: %v. Set vault/schema, vault/address and vault/port below --basepath in Consul", cfg.envFile, vaultAddrErr)
		} else {
			exports["VAULT_ADDR"] = dataVaultAddr
		}
		if consulTokenFromVault != "" {
			exports["CONSUL_HTTP_TOKEN"] = consulTokenFromVault
		}
		if err := writeEnvFile(cfg.envFile, exports); err != nil {
			return 2, fatalf("Writing env file: %v", err)
		}
	}

	if b.Warnings {
		var sb strings.Builder
		fmt.Fprintf(&sb, "Finished with %d problem(s): the output is written, but consul_to_json exits with 1.\n", len(b.Problems))
		for _, p := range b.Problems {
			fmt.Fprintf(&sb, "  - %s\n", p)
		}
		sb.WriteString("See the ERROR lines above for the details and how to fix each one.")
		log.Errorf("%s", sb.String())
		return 1, nil
	}
	return 0, nil
}

// checkOverrides fails when a --set key never ended up in the output, so a
// candidate plan can never silently contain the old value.
func checkOverrides(overrides map[string]*override, log *logger) error {
	var missing []string
	for k, ov := range overrides {
		switch {
		case ov.Used > 0:
			log.Infof("Override %s applied (%d time(s))", k, ov.Used)
		case ov.Required:
			missing = append(missing, k)
		default:
			log.Infof("Override %s not used: key not present in the output", k)
		}
	}
	if len(missing) > 0 {
		return &fatalError{code: exitOverrideUnused, msg: fmt.Sprintf(
			"--set key(s) not found in the output: %s. Refusing to continue with the original value(s)", strings.Join(missing, ", "))}
	}
	return nil
}

// vaultAddrFromOutput builds schema://address:port from the vault map.
func vaultAddrFromOutput(output map[string]any) (string, error) {
	v, ok := output["vault"].(map[string]any)
	if !ok {
		return "", fmt.Errorf("there is no vault folder in Consul")
	}
	var parts []string
	for _, k := range []string{"schema", "address", "port"} {
		val, ok := v[k]
		if !ok || val == nil {
			return "", fmt.Errorf("vault/%s is missing in Consul", k)
		}
		parts = append(parts, fmt.Sprint(val))
	}
	return parts[0] + "://" + parts[1] + ":" + parts[2], nil
}

// defaultConsulPathFile derives the metadata file name from the output
// file; it must not end in .auto.tfvars.json, or Terraform would load it.
func defaultConsulPathFile(output string) string {
	dir, base := filepath.Split(output)
	for _, suffix := range []string{".auto.tfvars.json", ".tfvars.json", ".json", ".yaml", ".yml"} {
		if strings.HasSuffix(base, suffix) {
			base = strings.TrimSuffix(base, suffix)
			break
		}
	}
	return dir + base + ".consul_path.json"
}

// stripConsulPath removes the _consul_path maps from v and records them
// in out as a flat map: output path ("a/b/c") -> Consul key. Maps inside
// lists are stripped but not recorded.
func stripConsulPath(v any, prefix string, out map[string]string) {
	switch t := v.(type) {
	case map[string]any:
		if meta, ok := t[consulPathKey].(map[string]any); ok {
			if out != nil {
				for k, key := range meta {
					if s, ok := key.(string); ok {
						out[prefix+k] = s
					}
				}
			}
			delete(t, consulPathKey)
		}
		for k, x := range t {
			stripConsulPath(x, prefix+k+"/", out)
		}
	case []any:
		for _, x := range t {
			stripConsulPath(x, "", nil)
		}
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func writeEnvFile(path string, exports map[string]string) error {
	var sb strings.Builder
	for _, k := range []string{"VAULT_ADDR", "CONSUL_HTTP_TOKEN"} {
		if v, ok := exports[k]; ok {
			fmt.Fprintf(&sb, "export %s=%s\n", k, shellQuote(v))
		}
	}
	return writeFileAtomic(path, []byte(sb.String()), 0o600)
}
