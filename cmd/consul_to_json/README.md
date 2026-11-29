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
| `--defaults=FILE` | Deep-merge the Consul data into this YAML file (read with YAML 1.1 rules, lists are appended) |
| `--set KEY=VALUE` / `--set-if-present KEY=VALUE` | Replace the value of Consul key KEY by the literal string VALUE wherever it ends up (also through includes). `--set` exits 3 when KEY is not used. |
| `--consul-token-from-vault PATH` | Read a Consul token from Vault (e.g. `consul/creds/tfstates`) before reading Consul. If that token is denied (403), the previous token is used. |
| `--env-file FILE` | Write `export VAULT_ADDR=…` (from `vault.schema/address/port` in the output) and `export CONSUL_HTTP_TOKEN=…` (if read from Vault) |
| `consul_to_json consul-token [--path P] [--env-file F]` | Only get the Consul token from Vault |
| `get_vault_token` / `consul_to_json vault-login [-r ROLE] [-t JWT]` | Exchange a GitLab JWT (`VAULT_ID_TOKEN`, `CI_JOB_JWT_V2`, `CI_JOB_JWT`) for a Vault token |

Run `consul_to_json -h` for all flags and environment variables (`CONSUL_HTTP_ADDR`, `CONSUL_HTTP_TOKEN`,
`CONSUL_HTTP_SSL_VERIFY`, `CONSUL_CACERT`, `VAULT_ADDR`, `VAULT_TOKEN`, `VAULT_SKIP_VERIFY`, `VAULT_CACERT`,
`VAULT_NAMESPACE`, `CI_ENVIRONMENT_NAME`, `DEBUG`).

## Behaviour

* Consul is read with one recursive request for the base path. All `#includeConsulKey` targets are then fetched in one
  Consul transaction per nesting level and served from memory.
* Network errors, HTTP 429 and 5xx are retried 3 times with exponential backoff (5 s timeout per attempt).
* TLS is verified by default.
* Output and env files are written atomically with mode `0600`, because they contain tokens. With `-d` the output printed
  to stdout has the Vault token redacted.

**Exit codes:** `0` success, `1` invalid values or references (output is still written), `2` errors (Consul, input,
key/folder conflict, include loop), `3` unused `--set`.

