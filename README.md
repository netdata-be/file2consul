# file2consul - Loads config file contents into consul. 

Mirror key, values from property files into consul.       Reduce cost of maintaining larger configuration sets for multiple environments by reducing re-statement and manual editing.  It provides  variable expansion, interpolation, inheritance style overrides and the ability to update multiple consul servers.

> See Also: [Devops with lxd for micro services](https://bitbucket.org/joexdobs/devops_lxd_containers/src/master/documentation/devops-with-lxd.md?fileviewer=file-view-default)  file2consul is a component designed to enable my DevOps vision in.  [Guiding principals for devops](https://bitbucket.org/joexdobs/devops_lxd_containers/src/master/documentation/guiding-principals.md?fileviewer=file-view-default) 

#### Environments are actually quite similar
When building complex software that run on more than one computer we call an environment the set of computers required to run 1 full copy. 

In most companies there is a PROD environment where the production software runs.  A UAT environment where the complete set is tested prior to release into production and TEST where developers can test their modules to be sure they work with other components planned to be released.   In larger companies it is not uncommon to have over a dozen of these environments.

 Building and maintaining the environments can be labor intensive because of all the configuration values that are slightly different between the environments.  This software seeks to make it easier to maintain multiple environments at a lower cost and with less effort. 

In many cases a new environment is actually identical to an existing environment except for a small number of changed parameters. In other instances a configuration value may only changed based on a predictable value such as a environment name such. For example in a TST environment the DB server may be at test-orcle-main.abc.com while in the PROD environment it may be at prod-orcle-main.abc.com. 

#### Minimize Cost & Opportunity for errors 
file2Consul uses interpolation and inheritance to allow a smaller set of configuration parameters to be used whenever values or keys change in predictable ways between environments. 

**Interpolation** allows a single setting to be changed automatically between 
environments.  

**Inheritance**  supports easier derived environments when the differences can not be easily handled by interpolation.     Values are processed from each parent sequentially building a new tree where subsequent derived environments may replace a subset of the configured environments.

## Basic Operation

  Simple example showing building of the Prod settings using a template with mostly variable interpolation.   It uses inheritance override for a few values such as changing the number of network listeners.

> Look at the sample configuration files in [data/config/simple](data/config/simple) they are the best way to learn about how to use file2consule to reduce manual work. 

```sh
file2consul -ENV=PROD -COMPANY=ABC -APPNAME=peopleSearch -IN=data/config/simple/template::data/config/simple/prod -uri=http://127.0.0.1:8500 -savereadable=data/{env}.lastrun.txt.ini -dryrun

#Command may be shown as wrapped but it is really one longer command.

# If current directory is not in search path then you
#   may need to modify to change from file2consul to 
#   ./fileconsul on linux or .\file2consul on windows.
```

Flag names are case-insensitive (`-ENV` and `-env` both work). Run `file2consul -h` for the full list.

| Flag | Meaning |
|---|---|
| `-in` | **Required.** Input files or directories, separated by `-pathdelim`. Processed in order; later keys override earlier ones (inheritance). Directories are read in file-name order; hidden files, sub-directories and files used as an `@include` target (e.g. a certificate) are skipped. Data files (`.json`, `.pem`, `.crt`, `.key`, `.xml`, `.toml`, `.md`, …) in a directory that no key includes are skipped with a warning (an error with `-strict`). |
| `-exclude` | Glob pattern for files to skip in input directories, matched on the file name or `dir/name`, e.g. `-exclude='*.md' -exclude='*.bak'`. Repeatable or comma-separated. Files named directly in `-in` are always read. |
| `-uri` | Consul server(s), separated by `-pathdelim`. Default `http://127.0.0.1:8500`. `NONE` loads and checks the input without contacting Consul. |
| `-env`, `-company`, `-appname` | Values for `{env}`, `{company}`, `{appname}`. |
| `-var name=value` | Any other interpolation variable; repeatable. |
| `-consul-ref-check` | Check that `#includeConsulKey` references exist in Consul after the run (default `true`; see [Consul references](#consul-references)). |
| `-vault-check` | Check `#vaultSecret` / `#vaultPath` references against Vault (default `true`; see [Vault references](#vault-references)). |
| `-vault-role` | Vault JWT auth role, to log in with the GitLab ID token when `VAULT_TOKEN` is not set. |
| `-vault-auth-path` | Mount path of the JWT auth method. Default `jwt`. |
| `-vault-id-token-env` | Environment variable with the GitLab ID token. Default `VAULT_ID_TOKEN`. |
| `-strict` | Treat input warnings (unresolved placeholders, invalid values) as errors: the run stops before anything is written. |
| `-dryrun` | Show the diff but write nothing. |
| `-prune` | Delete keys under `-prefix` that are not in the config. Requires `-prefix` to be a folder ending in `/`. See [Pruning](#pruning). |
| `-prune-dry-run` | Like `-prune`, but only show the keys that would be deleted; all other changes are written. Same `-prefix` rules; not together with `-prune`. |
| `-prefix` | Key prefix read from Consul to compare against. Default: longest common folder of all keys. Keys outside the prefix are read one by one and compared as usual; they are never pruned. |
| `-selfinterpolate` | Also use the loaded properties as variables (after inheritance). Command-line variables take precedence. |
| `-savereadable=file` | Also write the resulting keys/values, sorted by key, to this file (the name is interpolated). |
| `-dc` | Consul datacenter. |
| `-consul-ui-url` | Base URL of the Consul UI for links in messages. Default: the Consul URI; a `<name>.service.consul` host gets the datacenter (`https://consul.service.consul:8501` in `dc1` → `https://consul.service.dc1.consul:8501`). |
| `-pathdelim` | Separator for `-in` and `-uri`. Default `::`. |
| `-gitlab` | GitLab CI output, see [GitLab CI](#gitlab-ci). Also enables audit records and locking. |
| `-audit-prefix` | Write an [audit record](#audit-records) under this Consul prefix for every run that changes something. Default with `-gitlab`: `file2consul/audit/`; `NONE` turns it off. |
| `-impact` | Show how the [consul_to_json output](#consul_to_json-impact) of `-prefix` changes, per changed key (default on with `-gitlab`, `-report` or `-mr-comment`; `-impact=false` turns it off). |
| `-report=file` | Write a Markdown summary for a merge request (see [Merge-request summary](#merge-request-summary)). The file name is interpolated. |
| `-mr-comment` | Post that summary as a comment on the merge request (GitLab, needs `GITLAB_TOKEN`). |
| `-lock-prefix` | Lock each `-prefix` in Consul under this prefix (see [Locking](#locking)). Default with `-gitlab`: `file2consul/locks/`; `NONE` turns it off. |
| `-lock-timeout` | How long to wait for a lock. Default `10m`. |
| `-audit-history` | Number of changes kept per key in the audit trail. Default 20. |
| `-audit-keep` | Delete audit records older than this, e.g. `90d` or `12h`. Default: keep all. |
| `-context=N` | Unchanged lines shown around each change in multi-line values (default 0). |
| `-nocolor` | No colours in the diff (`NO_COLOR` is honoured too). |
| `-verbose` | Debug logging. |
| `-printlines` | Log every input line. |
| `-version` | Print the version and exit. |
| `-cache` | Deprecated, ignored. |

The Consul token is read from `CONSUL_HTTP_TOKEN`. TLS: `CONSUL_CACERT` adds a CA, `CONSUL_HTTP_SSL_VERIFY=false` disables verification (for Vault: `VAULT_CACERT`, `VAULT_SKIP_VERIFY`). Reads are retried 3 times on network errors, 429 and 5xx (with a warning); writes and logins never.

**Exit codes:** `0` success, `1` error (input errors, Consul errors, conflicts), `2` usage error.

**Unresolved placeholders.** After interpolation, any `{name}` left in a key or value (a typo such as `{pth}`, or a missing `-var`) is reported with the file and line it comes from. Other syntaxes are ignored: `${name}`, `#{name}`, `%{name}`, `{{ … }}` templates and JSON. It is a warning; with `-strict` the run stops.

**Value validation.** The type of each value is recognised from its content (so also JSON or YAML inside a single value) or from the extension of the key or `@include` file. A type is only assumed on strong signals, so ordinary text is never reported:

| Type | Recognised by | Check |
|---|---|---|
| JSON | `{…}`/`[…]` that parses, or has JSON structure (`"key":`); `.json` | must parse |
| YAML | `---`, or several lines that mostly look like `key: value` / `- item`; `.yaml`, `.yml` | must parse (all documents) |
| XML | `<?xml`, or `<…>` that is well-formed; `.xml` | well-formed, one root element |
| TOML | `[table]` and `key = <TOML value>` lines with a quoted string or table header; `.toml` (INI files with unquoted values are not TOML) | must parse |
| HCL | blocks like `job "web" {` with `key = value` and no lines ending in `;` (nginx); `.hcl`, `.tf`, `.nomad` | must parse |
| JWT | `header.payload.signature` with a JSON header containing `alg`; `.jwt` | header and claims must parse; expired (`exp`) or not yet valid (`nbf`) is a warning |
| PEM | `-----BEGIN …`; `.pem`, `.crt`, `.cer`, `.key` | every certificate must parse; expired or expiring within 30 days is a warning |
| Base64 | `.b64`, `.base64` only (almost any word is valid base64) | must decode |

An invalid value is an error: the run stops before anything is written. 

**Checks by key name** (warnings; errors with `-strict`): the last word of a key name says what its value should be. A JSON array (`["10.0.0.1", "10.0.0.2"]`) is checked item by item and a JSON string (`"…"`) is unquoted first; plural names (`…_cidrs`, `…_hosts`) also accept a comma, space or newline separated list. Empty values, values with templates or placeholders, and values starting with a `#directive` for another tool (`#includeConsulKey`, `#vaultPath`, `#vaultSecret`, …) are skipped.

| Key name ends in | Value must be |
|---|---|
| `url`, `uri`, `endpoint`, `href` | a URL (`https://…`, `postgres://…`, `jdbc:…`, `mailto:…`), an absolute path (`/protocol/openid-connect/auth`) or `host[:port][/path]` without a scheme (`localhost:4317`) |
| `host`, `hostname`, `fqdn` | a host name or IP, optionally with `:port` |
| `addr`, `address`, `hostport` | a host, `host:port`, `:port`, `host:port/path` (e.g. a registry), a URL or a unix socket |
| `port` | a number from 1 to 65535 |
| `cidr`, `subnet` | a network like `10.0.0.0/16` (host bits set is reported) |
| `ip` | an IPv4 or IPv6 address |

Words are split on `_`, `-`, `.` and camelCase, so `db_url`, `apiEndpoint` and `listen-addr` match, but `localhost` and `report` do not. `{env}`-style text, nginx configs, `a=b` lines and HTML (`<br>`) stay plain text.

**Readable diffs.** Certificates are shown as a summary (subject, issuer, serial, validity, SANs, key type, SHA-256 fingerprint), so a renewal shows only the new serial, expiry date and fingerprint. Private keys are shown only by type and fingerprint, never their content. JWTs are shown as header and claims (with readable times), without the signature. Base64 values that decode to text (or to a certificate) are shown decoded. The header says so, e.g. `(shown as certificate summary)`; Consul always gets the value unchanged. The audit trail uses the same rendering.

### Consul references

A value `#includeConsulKey <path>` refers to a key or folder in the same Consul (further words are ignored); it may also be a string inside a JSON/YAML value or the decoded text of `#base64`. file2consul checks every reference against the state **after this run**, before anything is written (also with `-dryrun`):

| Referenced path | Result |
|---|---|
| a key or a folder with keys that exists and stays | ok |
| does not exist yet, but this run creates it (it is in the configuration) | ok |
| exists now, but this run deletes it with `-prune` | **error** (nothing is written, nothing is pruned) |
| same with `-prune-dry-run` | warning |
| does not exist and is not created | **error**, with the key, the reference and file:line |
| outside `-prefix` | read from Consul and checked the same way |
| cannot be read (ACL) | warning, error with `-strict` |

Loops between keys (`a` → `b` → `a`) are reported as a warning. `-consul-ref-check=false` turns the check off.

### Directives

Values are read by tools such as [consul_to_json](cmd/consul_to_json). Both tools use the Go package [`pkg/consulvalue`](pkg/consulvalue) to interpret them, so file2consul checks values with exactly the rules the reader applies:

* `#includeConsulKey`, `#vaultPath`, `#vaultSecret` and `#base64` may be the whole value, one line of a multi-line value, or a string inside a JSON/YAML value (`["#includeConsulKey a/b"]`).
* For path directives the first word after the keyword is the path; further words are ignored. `#base64` must decode to UTF-8 text; that text may itself be a directive.
* Besides the directive line, a value may only contain empty lines and `#` comments.

These are **errors** (nothing is written): two directives in one value, a directive mixed with other text, a directive without argument, a misspelled keyword (`#includeconsulkey`), a directive in a YAML comment (`key: #vaultSecret x`) and invalid `#base64`.

How consul_to_json types values (`1.10`, `0755` and `yes` stay text, `42`, `1.5` and `true` do not) is described in [cmd/consul_to_json](cmd/consul_to_json#values).

### Keys that are also a folder

Consul allows `app/db = x` next to `app/db/host = y`, but a reader that builds a tree (consul_to_json, JSON) can only use this when `app/db` becomes a map. The keys below it are then added to that map ("include and extend"):

```
{path}/svc/rabbitmq          = #includeConsulKey {path}/services/rabbitmq
{path}/svc/rabbitmq/exchange = events
```

file2consul checks the state after the run, before anything is written. A key with keys below it is fine when its value is a JSON/YAML mapping or an `#includeConsulKey` of a folder (also through another include). Otherwise:

* a conflict involving a key from the configuration is an **error**;
* a conflict between two keys that are only in Consul is a warning;
* an include target that cannot be read (ACL) is a warning (error with `-strict`);
* keys with an empty value, folder markers (`app/db/`) and keys deleted by `-prune` are ignored.

### Vault references

Values can refer to Vault with `#vaultSecret` or `#vaultPath` (see [Directives](#directives) for where they may appear):

```
app/keycloak=#vaultSecret secrets/bootstrap/keycloak/service_account
app/runner=#vaultPath secrets/namespaces/example-infra/jobs/runner/register
```

file2consul checks that each referenced path exists before anything is written:

* `#vaultSecret` must be an existing secret (for KV v2: its current version is not deleted or destroyed);
* `#vaultPath` may be a secret or a folder with secrets below it.

Vault is only contacted when at least one value contains `#vaultSecret` or `#vaultPath`.

If file2consul cannot log in (no `VAULT_ADDR`, no `VAULT_TOKEN` and no `-vault-role`, or the GitLab JWT login fails), it warns once at the start (`skipping Vault validation: …`) and skips the Vault check; this stays a warning, also with `-strict`. Once logged in, a reference that does not exist is an **error**: the run stops and reports the key and file:line. A reference that cannot be checked (no permission, not a KV engine) is a warning, an error with `-strict`. Every path is checked once per run.

Secret values are never read: KV v2 is checked via the `metadata` endpoint, KV v1 via a `LIST` of the parent folder. consul_to_json uses the same check ([`pkg/vault`](pkg/vault)). The mount and KV version are found with `sys/internal/ui/mounts`, so no `sys/mounts` permission is needed. The token needs `read`/`list` on `<mount>/metadata/*` (KV v2) or `list` on the folders (KV v1).

Connection settings come from the usual Vault variables: `VAULT_ADDR` (required), `VAULT_TOKEN`, `VAULT_NAMESPACE`, `VAULT_CACERT`. Without `VAULT_TOKEN`, file2consul logs in with the GitLab job's ID token via the JWT auth method:

```yaml
consul-plan:
  id_tokens:
    VAULT_ID_TOKEN:
      aud: https://vault.example.com
  variables:
    VAULT_ADDR: https://vault.example.com
  script:
    - file2consul $F2C_ARGS -dryrun -vault-role=file2consul
```

The Vault role (`auth/jwt/role/file2consul`) should bind the project and branch claims and grant only the metadata read policy above. `-vault-check=false` turns the check off.

**Input errors stop the run.** A missing input path, an unreadable file or an `@include` that is a directory or unreadable is reported and nothing is written to Consul.

**Missing `@include` files are skipped.** A `key=@file` line whose file does not exist gives a warning (`skipping key: include file does not exist`, with file:line) and is ignored as a whole, including its `+` continuation lines: the `@file` text is never written. If the key was defined in an earlier input (inheritance), that value stays. Skipped keys are never pruned, so `-prune` does not delete their current value from Consul. With `-strict` a missing include is an error. Lines without `=` are ignored with one warning per file.

**Output.** The diff and the plan summary go to stdout; log messages (`level=INFO ...`) go to stderr. On a terminal and with `-gitlab`, log lines are coloured by level: `ERROR` red, `WARN` yellow, `DEBUG` dimmed (`-nocolor` or `NO_COLOR` turn this off).

Upgrading from older versions: unknown flags are now an error instead of being silently used as variables, so pass custom variables as `-var name=value`. Running without arguments prints the help and does nothing.

> Performance Note:  Remove the -verbose and -printlines flags and the system will run much faster. 
>

* TODO: -runPull optional if present and set to "true" and when the source path is a directory the the system will run a git pull in that directory to fetch most recent copy of the config settings.
* NOTE: Values returned from consul are base64 decoded.  You have to use a Base64 decoder to see what is actually saved in consul.  I was initially confused by this when consul looked like it was returning gibberish.

### YAML input files

Input files ending in `.yaml` / `.yml`, or starting with `---`, are read as YAML; all other files are `key = value` lines as before. Both can be mixed, and inheritance across `-in` works the same.

Within one input directory, files are read in name order and merged. A key defined in two files of the same directory is a warning (the last file wins). For a property file and its YAML version side by side (`app` and `app.yaml`, `app.properties` and `app.yaml`) it is an error: they may complement each other, but not define the same key.

```yaml
---
app:
  db:
    host: "db.{env}.example.com"
    port: "5432"
  version: 1.10
  trusted_ips:
    - 10.67.0.205
    - 10.67.0.206
  bucket: "@bucket_config.json"
  script: |
    line one
    line two
```

gives `app/db/host=db.uat.example.com`, `app/db/port=5432`, `app/version=1.10`, `app/trusted_ips=["10.67.0.205", "10.67.0.206"]`, the content of `bucket_config.json`, and a two-line `app/script`.

**JSON values in YAML.** Anything written inline as JSON becomes a JSON value, in the usual style and with the key order of the file:

```yaml
exclude_ips: ["8.8.8.8", "1.2.3.4"]        # exclude_ips = ["8.8.8.8", "1.2.3.4"]
config: {"retries": 3, "zone": "{env}"}    # config = {"retries": 3, "zone": "uat"}
folder:                                    # an indented block is a folder:
  key: value                               # folder/key = value
raw: '{"kept": "exactly as written"}'      # quoted: the text as is
```

* Indented (block) mappings become key paths (`app:` → `db:` → `host:` is `app/db/host`); an empty block writes nothing. Inline `{…}` mappings are JSON values.
* Scalars are written exactly as in the file: `1.10`, `yes` and `08` stay as text. `null` / `~` / an empty value is an empty string.
* Lists become a JSON array, inline (`[…]`) or as `- item` lines.
* `{placeholders}` and `@includes` work in keys and values, but a value or key **starting** with `{` or `@` must be quoted, as YAML requires: `host: "{env}.example.com"`, `bucket: "@bucket_config.json"`. A missing include file is skipped, as in property files.
* Several documents (`---`) are read in order; later ones override earlier ones.
* Merge keys (`<<: *anchor`) are not supported; plain anchors and aliases are.

**Relative keys (`-relative`).** By default every key in an input file is a full Consul key, so most files repeat `{path}/` on every line. With `-relative`, keys are relative to `-prefix`, and a key starting with `/` is absolute:

```yaml
---
nimble-meadow:                       # customers/acme/iot/config/uat/nimble-meadow/...
  job_enabled: true
  service:
    s3: '#includeConsulKey {PATH}/services/s3'

/customers/acme/shared:              # absolute: customers/acme/shared/...
  maintenance_window: sun 02:00-04:00
```

```sh
file2consul -relative -prune -var path="$P" -env="$ENV" -in="common::$ENV" -uri="$CONSUL_HTTP_ADDR" -prefix="$P/"
```

* It applies to every input file of the run, YAML and property files (`nimble-meadow/job_enabled = true`, `/customers/acme/shared/x = 1`). `-relative` requires `-prefix`.
* A key that already starts with the prefix (a forgotten `{path}/`) is an error, so a half-converted file cannot write below the prefix twice. In YAML, `/` is only allowed at the top level.
* Values do not change: paths in `#includeConsulKey` are always absolute, so `{path}/…` stays there.
* Absolute keys are outside `-prefix`: they are read and compared individually and never pruned, as before.
* `file2consul convert -relative` converts existing files: the leading `{PATH}/` (any case, `-relative-prefix`) is removed, other keys are written with a leading `/`.

**Converting property files.** `file2consul convert <file or directory>...` writes a YAML file next to every property file (`app` → `app.yaml`, `app.properties` → `app.yaml`), with the same keys and values:

```sh
file2consul convert config/common config/uat     # all property files in these directories
file2consul convert -stdout config/uat/app       # print instead of writing
file2consul convert -sorted -grouped -output=uat.yaml config/common config/uat   # everything in one file
```

* `-relative` writes keys for `file2consul -relative` (see above). The result is checked by reading it back relative to the same prefix.
* `-grouped` puts an empty line around every folder block, so the keys of a folder (e.g. `image:` with `name`, `registry`, `tag`) stand together.
* `-sorted` orders every level: keys with a value first, then folders, each alphabetically. Without it the order of the files is kept.
* `-output=<file>` writes one YAML file instead of one per property file. Files are merged in the order given, and a later file overrides keys of an earlier one, like `-in`. `@include` paths are rewritten relative to the output file.

* Key paths become nested mappings; values are quoted only where YAML needs it (`'{path}'`, `'@ca.pem'`, `'#vaultPath …'`). Comment lines are kept above the next key.
* Every result is read back and compared with the original files (keys, values and `@includes`, placeholders not interpolated). A YAML file that would differ is not written.
* YAML files, data files (`.json`, `.pem`, …) and `@include` targets in a directory are left alone. Existing `.yaml` files are only overwritten with `-force`.
* The originals are kept. Remove them once the YAML is checked: as long as both define the same keys, `-in` reports an error.

### A More complex inheritance example

 showing inheritance overrides with values derived from the higher order environments.   This example is one of the more complex where we are actually building an environment configuration for a individual developer but rather than specify everything we specify an order where we process first the base Template then Prod, Then UAT, then DEV and finally joes special properties.  This allows to ensure that we have all the basic settings identical to PROD and then change those as we work down through the other environments.   This helps prevent lower order environments from accidentally being different than prod.   While this does help with consistency we used the {env} in all the key names so even though some of the basic configuration came from prod we can be sure we do not accidentally change prod config values.    We also use {env} and other variables in several of the  data bodies to give vips that have similar but predictably different names differentiation so they do not conflict with prod assets.

```sh
file2consul -ENV=JTEST -COMPANY=ACME -APPNAME=peopleSearch -IN=data/config/simple/template::data/config/simple/prod::data/config/simple/uat::data/config/simple/dev::data/config/simple/joes-dev.prop.txt -uri=http://127.0.0.1:8500

#Command may be shown as wrapped but it is really one longer command.   

```

## Change detection

No local cache file is used. For every server in `-URI`:

1. **One read**: `GET /v1/kv/<prefix>?recurse` fetches all current values with their `ModifyIndex` and `Flags`.
2. **Diff**: each desired key is compared with the live value and printed:
   * `+ key` new key
   * `~ key (config changed)` value changed in the input files
   * `~ key (DRIFT: modified outside file2consul)` someone edited the key directly in consul; it is reported and restored
   * changed lines are diffed word by word: only the differing words are highlighted (red/green background on a terminal, `[-old-]{+new+}` markers when piped)
   * unchanged lines of multi-line values (e.g. `@file` includes) are folded into `N unchanged context lines`; `-context=N` shows N lines around each change
3. **Bulk write**: only changed keys are sent through the transaction API (`PUT /v1/txn`), as many per request as Consul allows: 128 operations and 512 KiB (`txn_max_req_len`) by default. When a server answers 413 with a lower limit (older Consul allows 64 operations), that limit is used and the batch is split again. A value too large for a transaction is written with a single check-and-set `PUT /v1/kv/<key>`. Every write is a check-and-set on the `ModifyIndex` that was read, so a key changed by someone else during the run is not overwritten but reported as a conflict (exit code 1; re-run to apply).
4. **Connection re-use**: one keep-alive HTTP client (HTTP/2 when the server offers it) is shared by all requests, so the TLS handshake happens once per server. The run ends with a log line `msg=done http_requests=N connections=M`.

### GitLab CI

With `-gitlab` the job log starts with a banner listing the prefix and all interpolation variables:

```
#### File2consul prefix: customers/acme/platform/config/uat/  ##
# env     : uat                                                     ##
# company : acme                                                  ##
# path    : customers/acme/platform/config/uat                ##
######################################################################
```

The rest of the job log stays short: the diff and the plan are shown (with several `-uri` servers, one section per server), warnings and errors are shown immediately, `-dryrun` is marked with a yellow notice, and info/debug logs are collected in a collapsed **Details** section at the end. Colours are enabled because GitLab renders them (`-nocolor` or `NO_COLOR` turn them off).

```yaml
.file2consul:
  image: ghcr.io/netdata-be/file2consul:1
  resource_group: file2consul-$ENV
  variables:
    CONSUL_HTTP_TOKEN: $CONSUL_TOKEN   # masked CI/CD variable
    F2C_ARGS: -gitlab -env=$ENV -in=config/common::config/$ENV -uri=https://consul.example.com -prefix=$ENV/

# Merge requests: plan only, as an MR comment and an artifact
consul-plan:
  extends: .file2consul
  rules:
    - if: $CI_PIPELINE_SOURCE == "merge_request_event"
  variables:
    GITLAB_TOKEN: $F2C_MR_TOKEN        # project access token, api scope
  script:
    - file2consul $F2C_ARGS -dryrun -report=plan.md -mr-comment
  artifacts:
    expose_as: file2consul plan
    paths: [plan.md]

# Default branch: apply
consul-apply:
  extends: .file2consul
  rules:
    - if: $CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH
  script:
    - file2consul $F2C_ARGS -prune
```

### Merge-request summary

`-report=plan.md` writes a Markdown summary: the variables, and per Consul server the plan, a table of changed keys (added, config changed, drift, pruned) and the full diff in a collapsed block. `-mr-comment` posts the same summary as a comment on the merge request of the pipeline; later pipelines update that comment instead of adding new ones (one comment per environment, prefix and Consul). It needs a GitLab token with `api` scope in `GITLAB_TOKEN` (or `F2C_GITLAB_TOKEN`), because `CI_JOB_TOKEN` cannot post comments. Outside a merge-request pipeline `-mr-comment` does nothing; a failure to post is a warning, not an error.

The summary contains the values that change, like the job log: keep that in mind for secrets.

### consul_to_json impact

A change to one key can end up in many places of the document [consul_to_json](cmd/consul_to_json) builds, because of `#includeConsulKey`. With `-impact` (default with `-gitlab`, `-report` or `-mr-comment`) file2consul builds that document for `-prefix` before and after the run, with the same code as consul_to_json, and lists the values that change, grouped by the key that causes them:

```
consul_to_json output of customers/acme/iot/config/uat: 31 value(s) change
  ~ services/rabbitmq/hostname  -> 30 value(s)
      gateway-a/service/rabbitmq/hostname: "mq-old.example.internal" -> "mq-new.example.internal"
      gateway-b/service/rabbitmq/hostname: "mq-old.example.internal" -> "mq-new.example.internal"
      ... 28 more
  ~ gateway-c/job_enabled  -> 1 value(s)
      gateway-c/job_enabled: true -> false
```

The merge-request summary gets the same as a table. Vault references are not resolved for this (the Vault check runs separately), and keys outside `-prefix` that are included are read from Consul.

### Audit records

Consul does not record who changed a key. With `-gitlab` (or an explicit `-audit-prefix`) file2consul keeps its own audit trail in Consul, below `file2consul/audit/`:

| Key | Content |
|---|---|
| `runs/<time>_job<id>_<n>` | One record per run and Consul server that changed something |
| `keys/<consul key>` | The last 20 changes of that key, newest first (`-audit-history`) |

A run record:

```json
{
  "time": "2026-11-27T15:40:51Z",
  "user": "jdoe",
  "tool": "file2consul 1.0.2",
  "consul": "http://consul.service.consul:8500",
  "prefix": "customers/acme/platform/config/uat/",
  "env": "uat",
  "project": "acme/config", "commit": "97847be0c1d2…", "ref": "main",
  "pipeline_id": "1234", "pipeline": "https://gitlab…/pipelines/1234",
  "job_id": "98765", "job": "https://gitlab…/jobs/98765",
  "runner": "17 uat-runner",
  "summary": {"config changed": 1, "drift restored": 1},
  "changes": [
    {"key": "customers/…/uat/customer", "action": "config changed", "result": "written", "modify_index": 61012488},
    {"key": "infra-base-path-uat", "action": "drift restored", "result": "written", "modify_index": 130126017}
  ]
}
```

Each entry in a key's history holds the same identification (time, user, commit, pipeline, job, runner) plus the action, the `modify_index` written, a link to the run record and the **value** after the change (for `pruned`: the deleted value). If a history would exceed Consul's 512 KiB value limit, the values of the oldest entries are dropped first (`value_dropped`).

**In the output**, every key that changes is listed in an **Audit trail** section (collapsed with `-gitlab`) with its 5 most recent changes and their values. One-line values are shown inline; longer values are in their own collapsed section:

```
Audit trail (2 changed key(s))
  customers/acme/platform/config/uat/customer:
    2026-11-27T18:15:07Z config changed by jdoe, pipeline 123, commit abcdef33, job 9803, runner 17 uat-runner
    2026-11-27T18:15:05Z config changed by jdoe, pipeline 122, commit abcdef22, job 9802, runner 17 uat-runner
    2026-11-27T18:15:04Z added by jdoe, pipeline 121, commit abcdef11, job 9801, runner 17 uat-runner
  infra-base-path-uat: changed outside file2consul after the last entry (ModifyIndex 52, was 43)
    2026-11-27T18:15:04Z added by jdoe, pipeline 121, commit abcdef11, job 9801, runner 17 uat-runner
```

* `user` is `GITLAB_USER_LOGIN`: whoever started the pipeline (for a merge, the person who merged; for a schedule, its owner). Outside GitLab it is `$USER`.
* Key histories contain values, which may be secrets: give the audit prefix ACL rules at least as strict as the configuration itself. Run records contain no values.
* For drift, the trail shows which pipeline wrote the value and that it was changed afterwards, not who made the manual edit.
* The record and index are written right after the changes. If that fails, the run exits 1.
* Audit keys are never compared or pruned, also when they are under `-prefix`. The Consul token needs write access to the audit prefix.
* `-audit-keep=90d` deletes older run records; key histories are capped by `-audit-history` instead.
* A history is updated by reading and rewriting it. Two pipelines writing the same keys at the same time can lose an entry, so run one job per environment at a time (GitLab `resource_group`).

### Locking

With `-gitlab` (or an explicit `-lock-prefix`) every run locks its `-prefix` in Consul before it reads the current state, so the plan is never based on values another run is changing:

* a **dry run** takes a shared **read lock**: several dry runs can run at the same time, but not while a write is in progress;
* a run that **writes** takes an exclusive **write lock**: it waits until no other write and no dry run holds the prefix; waiting writers go before new dry runs.

A run that has to wait logs who holds the lock, e.g. `waiting for Consul lock … held=write by="jdoe pipeline 1234 https://…/jobs/98765"`, and gives up after `-lock-timeout` (exit 1, nothing read or written). Locks use Consul sessions with a 30 s TTL that is renewed while the run lasts; if a job dies, Consul removes its lock after the TTL.

The lock keys live under `file2consul/locks/<prefix>/` (`write` and `read/<session>`); they are never compared or pruned. The Consul token needs `session` write access and key write access to the lock prefix.

### Pruning

Without `-prune`, keys in Consul that are not in the config are left alone; their number is logged (`keys in Consul not in the config`). With `-prune -prefix=PROD/` they are deleted:

```
[ PRUNE ] PROD/old-setting  (not in config, not written by file2consul)
    - line one
    - line two
Plan: 0 to add, 0 changed in config, 0 drifted (...), 7 unchanged, 1 to delete
[ PRUNE: 1 key(s) would be deleted (dry run) ]
  - PROD/old-setting
```

Each pruned key is shown with a red `PRUNE` label and its current content (up to 50 lines), followed by a summary list. Safety rules:

* `-prefix` is required and must be a folder ending in `/`. Consul prefixes are plain string prefixes, so `PROD` would also match `PRODUCTION/...`.
* Only keys under `-prefix` are deleted. Config keys outside the prefix are still synchronised but never pruned, and other keys outside the prefix are never touched.
* Folder entries (keys ending in `/`) are never deleted.
* Deletes are check-and-set on the `ModifyIndex` that was read, so a key changed during the run is not deleted.

Run with `-dryrun` first to review what will be deleted. To apply all other changes while only *reviewing* the deletes, use `-prune-dry-run`: the keys are listed (`[ PRUNE ] … - not deleted (-prune-dry-run)`) but stay in Consul, and are not recorded in the audit trail.

Drift detection works because file2consul stores a fingerprint (FNV-64a hash of the value) in the consul `Flags` field of each key it writes. A write made outside file2consul (UI, `consul kv put`, API) resets or mismatches that fingerprint. Do not use `Flags` for other purposes on keys managed by file2consul.

**First run.** Keys written by older versions or by hand have no fingerprint yet, so file2consul cannot tell whether a difference comes from the files or from a manual edit. Such keys are shown as `(changed, not tracked yet)` instead of `DRIFT`. The first run without `-dryrun` writes the fingerprints (also on unchanged keys); from then on a change in the files is shown as `config changed` and a manual edit as `DRIFT`. Either way the value from the files is written.

### consul_to_json

Turns a Consul tree into a JSON/YAML document (e.g. Terraform tfvars) and resolves the directives above. `consul_to_json tf-explain` shows per Terraform/OpenTofu module where every variable and attribute comes from (Consul key, env var, tfvars file or default), which Consul values are unused and which fail type conversion. See [cmd/consul_to_json](cmd/consul_to_json).

### consul2file

Exports the keys below a prefix to a local `key=value` file, sorted by key, in one request:

```sh
consul2file -out=data/consul-save-key.txt -uri=http://127.0.0.1:8500 -prefix=PROD/
```

`-b64` / `-urlencode` encode the values, `-keysonly` writes only the key names. Run `consul2file -h` for all flags.

## Basic Interpolation
Basic interpolation allows interpolation of defied environment variables into existing values.  This can allow a single config 
string to be used across multiple environments without requiring separate files.

     {ENV}/DBServer=orcl.master.{ENV}
     
     Assuming the a variable ENV has been defined as UAT01
     the key becomes UAT01.DBServer while the value became 
     orcl.master.UAT01.  Interpolation can occur on either 
     the key and or the data values or both.
     
     Interpolation variables can be defined on the command line using the -varaible notation  There are a few predefined named parameters the program uses for it's own operation such as -uri which indicates the set of URI it should use to talk to consul.   Even these pre-defined variables are available for use in interpolation. 

## Using Ancestor Overrides

Ancestor overrides allow for changes that are specific to an environment that can not be easily handled with interpolation changes.

Sample Usage

TODO:  Add more detail here

## Concatenating multiple Lines

```
{env}/register/vip/members = S1811717127.{env}.{company}.com
  + S1811717128.{env}.{company}.com
  + S1811717129.{env}.{company}.com
  + S1811717130.{env}.{company}.com
```

Starting a line with + indicates you want to add the value on that line into the last key.  This makes it easier to break long values into smaller lines while editing and still save them in a single consul Value for that key.    The values are delimited with \t to make it easier 

## Including External Files

```ini
{ENV}/payments/vip/members=@../payments.vip.members.ini
  
  # When the first character of a value starts 
  # with @ the system will attempt to find a file
  # a file of that name relative to the file where
  # it was mentioned.   It will include that file
  # as the value for that key.   Interpolation is done
  # on both the file name and the file contents if it
  # is found.   If the file is not found then then
  # unmodified string will be kept as it's value. 
  # and a warning message will be printed.  This was
  # designed to make it easier to include larger lists 
  # of values like members in a VIP rather than using
  # the + concatenation semantic above.
```

## Supplying the ACL Token

Will accept token via environment variable `CONSUL_HTTP_TOKEN`

## Build & Setup

This software has been tested to build on Windows10,  Ubuntu,  MacOS. It should run fine on any computer where GO is available.  GO is only needed at build time, You can distribute the executable file without GO present.   

#### Prebuilt Binaries Download

* Docker image: `ghcr.io/netdata-be/file2consul` (see [Docker](#docker))

  We moved the binaries out of the main repository because they were consuming a lot of space due to frequent updates.   We will now place builds when strategic features are completed in the pre-built binaries folder.   You can also build your own as described below.

#### Build Your Own

* Install Go 1.21 or newer from https://go.dev/dl/ . The project requires Go 1.27; with the default `GOTOOLCHAIN=auto` an older `go` command downloads the right toolchain (pinned in [go.mod](go.mod)) automatically.

* Download the repository  using GIT  from command line

```sh
git clone https://github.com/netdata-be/file2consul.git
```

* To Download using your browser, open the following URI  https://github.com/netdata-be/file2consul/archive/master.zip   Once downloaded save in your desired directory and unzip.    You will need to be able to open a shell at that directory

* Build all executables into the current directory with `go build -o . ./cmd/...` (or run [makeGO.sh](makeGO.sh) on Linux/macOS, [makeGO.bat](makeGO.bat) on Windows). This produces `file2consul`, `consul2file` and `consul_to_json` (`.exe` on Windows).
* Or install directly: `go install github.com/netdata-be/file2consul/cmd/file2consul@latest`
* `file2consul -version` prints the version the binary was built from.
* Run the tests with `go test ./...`. The Consul integration test runs only when `F2C_TEST_CONSUL` points at a Consul server, e.g. `F2C_TEST_CONSUL=http://127.0.0.1:8500 go test ./...` against `consul agent -dev`.
* The file2Consule [executable](http://www.linfo.org/executable.html) can be copied to any location in the [search PATH](http://www.linfo.org/path_env_var.html).  It will always look for files relative to the [current working directory](http://www.informit.com/articles/article.aspx?p=2468330&seqNum=15) unless the paths specified on the command line are [absolute paths](https://www.linux.com/blog/absolute-path-vs-relative-path-linuxunix).   We generally leave our in the same directory where we downloaded the repository to make it easy access our sample input files.

#### Docker

CI publishes a multi-arch image (linux/amd64, linux/arm64) to the GitHub Container Registry on every push to `master` (`latest`, `master`, `sha-…`) and for `v*` tags (`1.2.3`, `1.2`, `1`). It contains `file2consul`, `consul2file` and `consul_to_json` (plus a `get_vault_token` symlink) in `/bin`. The binaries are static, so other images can copy them: `COPY --from=ghcr.io/netdata-be/file2consul:1.4.0 /bin/consul_to_json /bin/`.

```sh
docker run --rm -v "$PWD/data:/data" -w / -e CONSUL_HTTP_TOKEN \
  ghcr.io/netdata-be/file2consul file2consul -ENV=PROD -IN=data/config/simple/template -uri=http://consul:8500 -dryrun
```

Build locally from the repository root: `docker build -f docker/Dockerfile -t file2consul .` Use `--build-arg REGISTRY=<mirror>` to pull the base images from a Docker Hub mirror.

## Main Files



* [cmd/file2consul](cmd/file2consul) main program, [cmd/consul2file](cmd/consul2file) export Consul to a file, [cmd/consul_to_json](cmd/consul_to_json) Consul tree to JSON/tfvars
* [pkg/consulvalue](pkg/consulvalue) value grammar shared by file2consul and its readers (types, directives)
* [pkg/vault](pkg/vault) Vault client: reference check (KV v1/v2, metadata only), JWT login, Consul tokens
* [pkg/tfexplain](pkg/tfexplain) analysis of Terraform/OpenTofu variables against tfvars (used by `consul_to_json tf-explain`)
* [internal/render](internal/render) the consul_to_json document builder, shared with file2consul `-impact`
* [internal/httpx](internal/httpx) HTTP client with TLS settings from the environment and retries
* [internal/config](internal/config) property file loading, interpolation and output files
* [internal/consul](internal/consul) Consul client (recursive read, batched check-and-set writes)
* [internal/diff](internal/diff) diff output with word highlighting
* [internal/cli](internal/cli) flag normalisation and logging
* [makeGO.sh linux](makeGO.sh)  [makeGO.bat Windows](makeGO.bat)  Builds the main executables
* [License](LICENSE.md)
* TODO: Fill This in

## Participating

[Contact me on linkedin](https://linkedin.com/in/joe-ellsworth-68222/) to obtain enhancements or updates.

Please donate or send us a link to your project when you are using file2consul. We love to publish success stories.

You can contribute features by making a fork and submitting a pull request.

You can request new features or a Bug Fix by filing a new Issue on Bitbucket.

I give first priority to features and bug fixes from people willing to pay my hourly rate for the work. 

## Reference

* [git2consul](https://github.com/breser/git2consul) a similar utility but it does not support interpolation or slot based inheritance.

* ##### Consul

  * [Consul download Page](https://www.consul.io/downloads.html)
  * [Consul http API guide](https://www.consul.io/api/index.html),
  * [Consul   kv api](https://www.consul.io/api/kv.html)
  * [Consul ACL security guide](https://www.consul.io/docs/guides/acl.html) 
  * [consul kv by example](https://github.com/JoergM/consul-examples/tree/master/http_api)
  * [Getting started with consul KV](https://learn.hashicorp.com/consul/getting-started/kv.html)  example with command line instead of http
  * [Blog first look of kv interface in consul](http://alesnosek.com/blog/2017/07/15/first-look-at-the-key-value-store-in-consul/)
  * [Tutorials point consul introduction](https://www.tutorialspoint.com/consul/consul_quick_guide.htm)
  * [Consul cheat sheet](https://lzone.de/cheat-sheet/Consul)
  * [consul python api](http://www.voidcn.com/article/p-hjdesarg-up.html)
