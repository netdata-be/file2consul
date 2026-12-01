# consul_to_json

Reads a Consul KV tree (typically one written by `file2consul`) and turns it into a JSON (or YAML) document, e.g. a
Terraform `*.auto.tfvars.json`. It resolves the directives that file2consul checks before writing:
`#includeConsulKey`, `#vaultPath`, `#vaultSecret` and `#base64`.

Both tools use the same Go package, [`pkg/consulvalue`](../../pkg/consulvalue), to interpret values. What file2consul
accepts in a merge request is exactly what consul_to_json produces.

The binary is in the file2consul Docker image (`/bin/consul_to_json`, plus a `get_vault_token` symlink). To use it in
another image:

```dockerfile
FROM ghcr.io/netdata-be/file2consul:1.4.0 AS file2consul
FROM hashicorp/terraform:1.9
COPY --from=file2consul /bin/consul_to_json /bin/consul_to_json
```

## Example

```sh
consul kv put subdir/amount 5
consul kv put subdir/version 1.10
consul kv put subdir/enable true
consul kv put subdir/vips '["1.2.3.4", "5.6.7.8"]'
consul kv put subdir/subdir1/user tom

CI_ENVIRONMENT_NAME=uat VAULT_TOKEN=... consul_to_json -b subdir
```

```json
{
    "_consul_path": {"amount": "subdir/amount", "enable": "subdir/enable", "version": "subdir/version", "vips": "subdir/vips"},
    "amount": 5,
    "enable": true,
    "env": "uat",
    "subdir1": {"_consul_path": {"user": "subdir/subdir1/user"}, "user": "tom"},
    "vault": {"token": "..."},
    "version": "1.10",
    "vips": ["1.2.3.4", "5.6.7.8"]
}
```

* Consul folders become nested objects; the base path is removed.
* Every level has a `_consul_path` map with the full Consul key of each value (after `#includeConsulKey`).
* `vault.token` (from `VAULT_TOKEN`) and `env` (from `CI_ENVIRONMENT_NAME`) are added unless
  `--remove-vault-token` is given. They overwrite keys with the same name from Consul.

## Values

Rules of [`pkg/consulvalue`](../../pkg/consulvalue):

| Consul value | Output |
|---|---|
| `true`, `false` | boolean |
| `42`, `-3`, `1.5`, `0.25` | number |
| `1.10`, `1.0`, `0755`, `08`, `12:30`, `0x1F`, `1e3`, `1_000` | string, exactly as written (a number would change the text) |
| `yes`, `no`, `on`, `off`, `True`, `null`, `~`, `"quoted"` | string, exactly as written |
| `["a", "b"]`, `{"a": 1}`, several lines of `key: value` / `- item` | list / object; the values inside follow the same rules, quoted values are strings, `null` is null |
| empty | key left out (with a warning) |

A key that is also a folder (`a/b` = `x` and `a/b/c` = `y`) only works when `a/b` becomes an object: a JSON/YAML
mapping or an `#includeConsulKey` of a folder. The keys below are then added to it ("include and extend"). Otherwise
the run fails. file2consul reports this before writing.

## Directives

A directive is the whole value, one line of a multi-line value, or a string inside a JSON/YAML value:

| Directive | Result |
|---|---|
| `#includeConsulKey <key or folder>` | The value (or tree) of that Consul path, resolved recursively. Loops are detected. |
| `#vaultPath <path>` | `{"mount_point": …, "secret": …, "path": …}` when the path is a secret or a folder with secrets |
| `#vaultSecret <path>` | Same, but the path must be a secret |
| `#base64 <data>` | The decoded text (must be UTF-8). The decoded text may itself be a directive. |

* The first word after the keyword is the path. Leading and trailing `/` are removed, further words are ignored.
* Besides the directive line, a value may only contain empty lines and `#` comments. Two directives, a directive mixed
  with other text, a directive without argument, a misspelled keyword (`#includeconsulkey`) and a directive in a YAML
  comment (`key: #vaultSecret x`) are errors.
* Vault: the mount is looked up via `sys/internal/ui/mounts`, so KV v1, KV v2 and mounts with several segments
  (`kv/team/`) work. KV v2 is checked via `metadata`, KV v1 via a `LIST` of the parent. Secret values are never read.
  A reference that does not exist or cannot be checked is an error. Results are cached per path.

Errors are reported for every key. The value becomes `[Err. …]` and the run exits 1 after writing the output.

## Commands

| Command | Purpose |
|---|---|
| `consul_to_json -b PATH -f FILE [-o json\|yaml]` | Generate the document |
| `--consul-path=inline\|file\|off` | Where the `_consul_path` metadata goes. `inline` (default): a `_consul_path` map on every level, as Terraform/consul-template code may use it. `file`: a separate flat JSON file (`{"svc/service/hostname": "<consul key>"}`), by default next to `-f` (`consul.auto.tfvars.json` → `consul.consul_path.json`, which Terraform does not load), or `--consul-path-file`. `off`: no metadata. |
| `--yaml-file=FILE` | Also write the output as YAML for reading, by default next to `-f` (`consul.auto.tfvars.json` → `consul.vars.yaml`, which Terraform does not load); `off` disables it. Keys are sorted, folders separated by empty lines, `vault.token` is redacted, and values that come from another Consul key get a comment: `tag: 1.18.0 # from customers/acme/iot/app/uat/image_tag`, `rabbitmq: # from services/rabbitmq` (keys below `-b` are shortened). |
| `--defaults=FILE` | Deep-merge the Consul data into this YAML file (read with YAML 1.1 rules, lists are appended) |
| `--set KEY=VALUE` / `--set-if-present KEY=VALUE` | Replace the value of Consul key KEY by the literal string VALUE wherever it ends up (also through includes). `--set` exits 3 when KEY is not used. |
| `--consul-token-from-vault PATH` | Read a Consul token from Vault (e.g. `consul/creds/tfstates`) before reading Consul. If that token is denied (403), the previous token is used. Skipped when `CONSUL_HTTP_TOKEN` or `CONSUL_TOKEN` is set: that token is used. |
| `--consul-datacenter DC` | Consul datacenter to read from. It is also used in the Consul UI links in error messages. Default: the datacenter of the Consul agent (`/v1/agent/self`, else the nearest one from `/v1/catalog/datacenters`), looked up only when a link is needed |
| `--consul-ui-url URL` | Base URL of the Consul UI for those links. Default: the Consul URL; a `<name>.service.consul` host gets the datacenter, so `https://consul.service.consul:8501` in `dc1` becomes `https://consul.service.dc1.consul:8501` |
| `--no-color` | No colours in the log. By default the log is coloured in a terminal and in GitLab CI (`GITLAB_CI` set): errors red, warnings yellow, Consul keys cyan, directives magenta, links underlined, `Fix:` green. `NO_COLOR` turns colours off too. |
| `--env-file FILE` | Write `export VAULT_ADDR=…` (from `vault.schema/address/port` in the output) and `export CONSUL_HTTP_TOKEN=…` (if read from Vault) |
| `consul_to_json consul-token [--path P] [--env-file F]` | Only get the Consul token from Vault |
| `get_vault_token` / `consul_to_json vault-login [-r ROLE] [-t JWT]` | Exchange a GitLab JWT (`VAULT_ID_TOKEN`, `CI_JOB_JWT_V2`, `CI_JOB_JWT`) for a Vault token |
| `consul_to_json tf-explain [-d DIR] …` | Explain where every Terraform variable gets its value from (see below) |
| `consul_to_json tf-scaffold [-d DIR] [--all] [--root KEY] [-o FILE]` | Write a file2consul YAML input file for the variables of a Terraform module (see below) |

Run `consul_to_json -h` for all flags and environment variables (`CONSUL_HTTP_ADDR`, `CONSUL_HTTP_TOKEN`,
`CONSUL_HTTP_SSL_VERIFY`, `CONSUL_CACERT`, `VAULT_ADDR`, `VAULT_TOKEN`, `VAULT_SKIP_VERIFY`, `VAULT_CACERT`,
`VAULT_NAMESPACE`, `CI_ENVIRONMENT_NAME`, `DEBUG`, `NO_COLOR`).

## Behaviour

* Consul is read with one recursive request for the base path. All `#includeConsulKey` targets are then fetched in one
  Consul transaction per nesting level and served from memory.
* Network errors, HTTP 429 and 5xx are retried 3 times with exponential backoff (5 s timeout per attempt).
* TLS is verified by default.
* Output and env files are written atomically with mode `0600`, because they contain tokens. With `-d` the output printed
  to stdout has the Vault token redacted.

**Exit codes:** `0` success, `1` invalid values or references (output is still written), `2` errors (Consul, input,
key/folder conflict, include loop), `3` unused `--set`.

## tf-explain

`consul_to_json tf-explain` explains, before you run `terraform plan` / `tofu plan`, where every input variable of a
root module gets its value from, how those values flow into local modules, which values are unused and which ones would
fail type conversion. It needs no `terraform`/`tofu` binary and no `init`.

```sh
consul_to_json tf-explain [-d DIR] [--var-file FILE]... [--consul-path-file FILE] \
    [-o text|json|markdown] [--module NAME] [--only problems]
```

| Flag | Meaning |
|---|---|
| `-d DIR` | Root module directory (default `.`), e.g. one `stage_*` directory |
| `--var-file FILE` | Extra tfvars file, applied after the auto-loaded ones (repeatable) |
| `--consul-path-file FILE` | Flat JSON file `{"a/b/c": "<consul key>"}` (from `--consul-path=file`) instead of inline `_consul_path` maps |
| `-o FORMAT` | `text` (default), `json` (machine readable) or `markdown` (tables for a merge-request comment) |
| `--module NAME` | Only show one module (`gateway-x` or `module.gateway-x`) and the variables feeding it |
| `--only problems` | Only show problems, dropped, missing and unused values |

**Value sources**, in Terraform/OpenTofu precedence order (later wins): `TF_VAR_<name>`, `terraform.tfvars`,
`terraform.tfvars.json`, `*.auto.tfvars(.json)` in lexical order, then every `--var-file`. For every variable the report
shows the winning source and the sources it overrides (e.g. `consul.auto.tfvars.json` overriding
`TF_VAR_consul_base_path`). `consul.auto.tfvars.json`, or any tfvars JSON with `_consul_path` maps, is the Consul source:
its values are labelled with their Consul key.

**Per attribute** of a variable or module argument you get one of: a value with its source (`consul <key>`,
`file <name>`, `env TF_VAR_x`), `default` (an `optional()` or variable default), `null` (optional without default),
`dropped` (present in the value but not in the object type: Terraform silently drops it) or `MISSING`. Module arguments
are traced when they are a plain `var.X` or `var.X.a.b`; other expressions are listed as "not traced". The usage column
tells whether a value is `used` (referenced), `unknown` (passed on as a whole, or through `map`/`any`), `unused` or
`dropped`; in a module section it is local to that module.

**Unused values**: tfvars entries without a matching variable (`undeclared`), attributes dropped by an object type, and
set attributes that nothing references. `_consul_path` is ignored.

Values of `sensitive` variables and `vault.token` are never printed; they show as `(sensitive)`. Problems inside modules
with zero instances (`count = 0`, empty `for_each`) are not reported, because Terraform never evaluates their variables.
`.tofu` files (OpenTofu) replace the `.tf` file with the same name.

Limitations: only plain `var.X[.a.b]` module arguments are traced (not `local.*` or other expressions), list elements are
not tracked, `override.tf` merging, `-var` on the command line and remote module sources are not supported.

Exit codes: `0` no problems, `1` problems (type errors, missing required variables or module arguments),
`2` usage or parse errors. Unused and dropped values are informational.

```sh
# After generating consul.auto.tfvars.json:
consul_to_json tf-explain -d stage_02 --only problems -o markdown > tf-explain.md
```

## tf-scaffold

`consul_to_json tf-scaffold` writes a file2consul YAML input file for the variables of a Terraform or OpenTofu root
module: a starting point for a new environment or service. Keys are relative, for `file2consul -relative`.

```sh
consul_to_json tf-scaffold -d stage_02 -o config/uat/stage_02.yaml        # what has to be set
consul_to_json tf-scaffold -d stage_02 --all -o config/uat/stage_02.yaml  # everything, with defaults
```

```yaml
---
# Generated by consul_to_json tf-scaffold from stage_02: the values that have to be set.
# ~ still has to be filled in; the comment gives the Terraform type.
# Settings regarding the service
my-service:
  job_enabled: false
  # validation: upload_to_s3 must be 0 or 1.
  upload_to_s3: ~ # number

  service:
    cpu: ~ # number
    hostname: ~ # string

    auth:
      allowed_issuers: ~ # string, optional, but read by modules/my-service/templates/nomad-job.tpl

  # or instead of these three lines: vault_path: '#vaultPath <path>' (or '#vaultSecret <path>')
  vault_path:
    mount_point: ~ # string
    path: ~ # string
    secret: ~ # string
```

* **Structure.** A typed variable gets the structure of its type. An untyped variable (`default = { job_enabled = false }`)
  gets the type of the module inputs it is passed to (`settings = var.x`, `service = var.x.service`), also through
  nested local modules; several modules using one variable are merged. Remote modules are not read.
* **Default: what has to be set**, so every `~` in it is required:
  * variables without a default and the attributes their type requires;
  * switches: attributes a module `count`/`for_each` reads, such as `job_enabled`, with their default;
  * optional attributes without a default that a `templatefile()` template interpolates (`${var.service.auth.allowed_issuers}`):
    null makes the template fail. The template is followed through `locals` and `merge(var.global, var.settings)`;
    values the template compares with null (`%{ if var.x != null }`) stay optional.
* **`--all`**: every attribute, filled with its default (`optional()` defaults and variable defaults; a variable default
  wins over the module type). Writing a default into Consul pins it: a later change of the default in Terraform no
  longer applies. Remove what you do not want to set.
* **Validation rules** of the module variables (`validation { condition = … error_message = … }`) are shown as a
  comment above the attributes their condition reads. Rules such as "0 or 1" belong in Terraform, so they hold for
  every source of values; the scaffold shows them.
* **Vault references.** An object `{mount_point, path, secret}` is what consul_to_json makes of `#vaultPath` /
  `#vaultSecret`: write the three values, or replace them by one line `vault_path: '#vaultPath <path>'`.
* **Values to fill in** are `~` with the Terraform type as a comment. A forgotten one stays empty in Consul,
  consul_to_json skips it and Terraform reports the missing attribute.
* `_consul_path` and `vault.token` are left out: consul_to_json adds them. Sensitive values (not objects) are only
  listed in a comment: secrets belong in Vault (`#vaultSecret`).
* `--root='{PATH}'` puts everything below one key, for file2consul without `-relative`. The output is sorted and
  grouped like `file2consul convert -sorted -grouped`.
