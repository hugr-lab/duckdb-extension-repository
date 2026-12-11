---
title: Configuration
---

# Configuration

kista reads one YAML document (a file, or a variable with `-config env:NAME`) and then applies `KISTA_*` environment overrides. This page lists every
setting: its type, its default and its limits. The pages linked from each section explain how to use
it.

## The file

Both commands take the file with `-config` (or `-config env:NAME`, below); neither looks for a file on its own.

```bash
kista serve -config /etc/kista/kista.yaml
kista admin -config /etc/kista/kista.yaml tenant list
```

- `kista admin` runs as the service's OS user, with the service's file, so both see the same store,
  storage and key sources.
- An empty file keeps the defaults. Note that `store.kind` has no default, so a usable file sets at
  least the store.
- Unknown keys are refused (the YAML decoder runs with known fields only), so a typo fails the start
  instead of being ignored.
- YAML decoding errors and `KISTA_` variable errors never echo values, so a misplaced secret does not
  end up in a log. (Validation errors may quote a non-secret value, such as a CIDR or an origin.)
- The file is read at start. A change takes effect when the process restarts.
- On a platform that mounts no file from configuration (ECS on Fargate, Azure Container Apps),
  `-config env:NAME` reads the same YAML from the environment variable `NAME` instead, at most
  1 MiB. It is decoded exactly as a file, and the `KISTA_` overrides apply after it. The variable
  may start with `KISTA_` (`KISTA_CONFIG`). The configuration holds no secret (they stay in their
  own files and identities), but whoever can describe the task or the app can read it: keep it
  that way.
- With `env:`, whoever can set that variable decides every setting, file-only ones included: the
  file-only boundary becomes "who can edit the task's or the app's environment", the same people
  who could replace a mounted file. A platform that lets less trusted operators set `KISTA_*`
  overrides should not hold the configuration in a `KISTA_` variable. The variable may not be
  named after a setting.

```bash
kista serve -config env:KISTA_CONFIG
```

Value types used in the tables below:

| Type | Written as |
| --- | --- |
| duration | Go duration: `30s`, `10m`, `6h`, `168h` (no `d` unit; 7 days is `168h`) |
| size | bytes as a number, or with a `KiB`, `MiB` or `GiB` suffix: `16KiB`, `100MiB`, `4GiB` |
| path | absolute paths wherever a file or directory is named, unless stated |
| CIDR | `10.0.0.0/8`, `192.168.1.10/32`, `fd00::/8`; host names are never accepted |

For a numeric limit with a default, `0` (or the key left out) means that default. Two exceptions:
the `rotation` minimums and `tenants.min_suspended` take `0` literally (allowed only with
`profile: dev`), and `gc.interval: 0` means no scheduled collection.

## Environment overrides

Every setting that is not file-only can be overridden by a variable named after its path:

- the prefix `KISTA_`;
- each key in upper case;
- `__` (two underscores) between levels.

| Setting | Variable |
| --- | --- |
| `store.kind` | `KISTA_STORE__KIND` |
| `store.dsn` | `KISTA_STORE__DSN` |
| `store.login.kind` | `KISTA_STORE__LOGIN__KIND` |
| `store.login.password_env` | `KISTA_STORE__LOGIN__PASSWORD_ENV` |
| `store.login.password_file` | `KISTA_STORE__LOGIN__PASSWORD_FILE` |
| `store.max_open_conns` | `KISTA_STORE__MAX_OPEN_CONNS` |
| `store.migrate` | `KISTA_STORE__MIGRATE` |
| `store.sqlite.path` | `KISTA_STORE__SQLITE__PATH` |
| `azure.cloud` | `KISTA_AZURE__CLOUD` |
| `azure.identity.client_id` | `KISTA_AZURE__IDENTITY__CLIENT_ID` |
| `azure.identity.tenant_id` | `KISTA_AZURE__IDENTITY__TENANT_ID` |
| `rotation.min_trusted` | `KISTA_ROTATION__MIN_TRUSTED` |
| `rotation.min_demoted` | `KISTA_ROTATION__MIN_DEMOTED` |
| `serve.public_url` | `KISTA_SERVE__PUBLIC_URL` |

That is the complete list. Everything else is **file-only**: `profile`, `azure.identity.kind`, `rotation.min_floor`, `store.ca_pem`, and
the whole of `aws`, `gcp`, `signers`, `blob`, `egress`, `auth`, `publish`, `publishers`, `upstreams`, `events`, `statistics`,
`telemetry`, `gc`, `ui`, `attachments`, `tenants`, and every `serve` setting but `public_url`. Each of these
switches a guard on or off, or decides what kista may reach, so it cannot be changed by whoever
controls the process environment.

The rules of the loader:

- The environment wins over the file.
- A `KISTA_` variable that names a file-only setting is an error (`... can only be set in the config
  file`), not a silent no-op.
- A `KISTA_` variable that names no setting is an error (`KISTA_STORE__DNS is not a kista setting`).
  The exceptions are the variable that `store.login.password_env` names (you may call it
  `KISTA_DB_PASSWORD`, and it is read as the password, not as a setting) and the one
  `-config env:` names, which holds the configuration.
- Variables starting with `KISTA_TEST_`, `KISTA_E2E_` and `KISTA_LIVE_` are test switches and are
  ignored by the loader.
- Durations, integers and booleans are parsed as in the file; a bad value is reported by variable
  name, never by value.

```bash
KISTA_STORE__DSN='postgres://kista@db.internal:5432/kista?sslmode=verify-full' \
KISTA_STORE__LOGIN__PASSWORD_ENV=KISTA_DB_PASSWORD \
KISTA_DB_PASSWORD='...' \
kista serve -config /etc/kista/kista.yaml
```

## Profile

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `profile` | `prod` or `dev` | `prod` | File-only. `dev` relaxes guards for a developer's machine. |

`profile: dev` logs a warning at every start of `kista serve` and `kista admin`. What it changes:

| Area | `prod` | `dev` |
| --- | --- | --- |
| Store | any reachable PostgreSQL or SQL Server, or SQLite | SQLite, or PostgreSQL / SQL Server on loopback hosts only (every host of a multi-host DSN and the failover partner count) |
| Rotation minimums | at least `rotation.min_floor` (`24h` by default) each | any value, `0` included |
| `tenants.min_suspended` | at least `tenants.min_suspended_floor` (`24h` by default) | any value, `0` included |
| File signers (`file:` references) | need `signers.allow_file: true` and `signers.file_dir` | need `signers.file_dir` only |
| Vault / OpenBao | `https` address; `software_keys: true` required | `http` on loopback allowed; `software_keys` not required |
| Azure Key Vault | `require_hsm` stays on | `require_hsm: false` allowed |
| Azure identity | `managed`, or `workload` with `client_id` and `tenant_id` | `default` (the developer credential chain) allowed; `workload` without ids allowed |
| AWS identity (KMS sources, S3 domains, the `aws` database login) | a platform identity; steering `AWS_*` variables refused | steering variables not checked; for `awskms`, `identity.kind: static` (key files) and `endpoint_url` on loopback (the moto emulator) allowed |
| `serve.public_url` | `https` | `http` on loopback allowed |
| Egress | no plain http | `egress.allow_loopback_http: true` allowed, which also lets server issuers, OTLP sinks and credential token URLs use http on loopback |
| S3 endpoint | `https` | `http` on loopback allowed |
| Azure Blob | identity required | the Azurite emulator (`endpoint` + `account_key_file`) allowed |
| Default blob root and spool | `/var/lib/kista/blobs`, `/var/lib/kista/spool` | with SQLite at an absolute path: `blobs/` and `spool/` beside the database file |

The dev profile never runs against a production database: the loopback check is made on the
driver's own parsing of the DSN, not on its text.

## store

The metadata database. See [State](state.md) for the engines, DSNs, logins and replicas.

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `store.kind` | `postgres`, `sqlserver`, `sqlite` | none (required) | The engine. |
| `store.dsn` | string | none | PostgreSQL or SQL Server connection string. Required for those two. Must not contain a password. |
| `store.login.kind` | `password`, `entra`, `aws`, `gcp`, `vault` | `password` | How the password or token is obtained. `entra` and `vault` need `postgres` or `sqlserver`; `aws` (RDS IAM) and `gcp` (Cloud SQL IAM) need `postgres` and a DSN with one host. |
| `store.login.password_env` | variable name | none | The variable holding the password, re-read on every new connection. Only with `password`. |
| `store.login.password_file` | path | none | A file holding the password (trailing newlines are trimmed), re-read on every new connection. Not together with `password_env`; only with `password`. A secret file: see [Files kista reads](security.md#files-kista-reads). |
| `store.login.vault` | block | none | The password from HashiCorp Vault or OpenBao; only with `vault`, and file-only. Its settings are below. |
| `store.ca_pem` | PEM certificates | none | The PostgreSQL server's CA, inline, instead of a file named by the DSN's `sslrootcert` (not both). The only CA the server's certificate is checked against; `verify-full` still applies. |
| `store.max_open_conns` | integer | `10` | The connection pool size (PostgreSQL and SQL Server). |
| `store.migrate` | `auto`, `check` | `auto` | `auto` applies pending migrations at start; `check` only verifies the schema. |
| `store.sqlite.path` | path | none | The SQLite file. Required for `sqlite`. May not contain `?`, `#` or `%`. |

`store.login.vault` (kind `vault`; see [State](state.md#the-password-from-vault-or-openbao)). The
connection settings are a `vault` key source's, checked by the same rules; the login has a Vault
client of its own.

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `address` | URL | required | `https://host[:port]`, no path. `http` only on loopback with `profile: dev`. |
| `namespace` | string | none | A Vault Enterprise or OpenBao namespace: letters, digits, `_`, `-` and `/`. |
| `ca_file` | absolute path | none | The CA bundle to trust for the address. Public material. |
| `auth.kind` | `kubernetes`, `jwt`, `token_file` | required | As for a key source: no static token in the config, no AppRole. |
| `auth.mount` | string | `kubernetes` or `jwt` | The auth mount path, relative. |
| `auth.role` | string | none | Required for `kubernetes` and `jwt`: a role for the database login only. |
| `auth.token_file` | absolute path | required | The projected service-account token, the JWT, or Vault Agent's token. |
| `kv.mount`, `kv.path`, `kv.field` | strings | required for `kv` | A KV v2 secret: `GET /v1/<mount>/data/<path>`, the string field `field`. Relative paths, no `..`. |
| `kv.version` | integer | `0` | A pinned KV version; `0` reads the latest. |
| `static_role.mount`, `static_role.name` | strings | required for `static_role` | A database secrets engine static role: `GET /v1/<mount>/static-creds/<name>`. |
| `cache` | duration | `1m` | `kv` only: how long the password is kept, `0s` to `10m`. A static role's password is kept until its TTL less 30 seconds. |

Exactly one of `kv` and `static_role`. `dynamic_role` (dynamic credentials) is refused: it is not in
this version.

## azure

The service's own Azure identity. It is used by the `entra` database login and by upstream
credentials with `client_auth: azure`. Key sources, S3 domains and Azure Blob domains have their
own `identity` blocks.

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `azure.cloud` | `public`, `china`, `usgov` | `public` | The Azure cloud of the Entra database login. |
| `azure.identity.kind` | `managed`, `workload`, `default` | none | File-only. `default` (the developer credential chain) only with `profile: dev`. |
| `azure.identity.client_id` | string | none | The user-assigned identity's or the app's client id. Required for `workload` outside dev. |
| `azure.identity.tenant_id` | string | none | The Entra tenant. Required for `workload` outside dev. |

## aws and gcp

The service's own AWS and Google Cloud identities, for what is not a key source or a blob domain:
today the `aws` and `gcp` database logins ([State](state.md#logins)). Both sections are file-only.

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `aws.region` | string | none | A region such as `eu-central-1`. Required with `aws.identity`. |
| `aws.identity` | block | none | As a key source's `identity`: `pod_identity`, `irsa` (with `role_arn`), `imds`, `ecs`; `static` only with `profile: dev`. |
| `gcp.principal` | string | none | The service account kista acts as (`<name>@<project>.iam.gserviceaccount.com`); required outside dev. |
| `gcp.credentials_file` | path | none | An `external_account` file (a `service_account` key only with `profile: dev`); absent, the metadata server. As a `gcpkms` source's. |
| `gcp.endpoint_url` | URL | none | The tests' fake: only with `profile: dev`, on loopback, without `credentials_file`. |

## rotation

Key-lifecycle minimums. See [Key rotation](administration/key-rotation.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `rotation.min_trusted` | duration | `168h` | How long a key is published as trusted before it may be activated. |
| `rotation.min_demoted` | duration | `168h` | How long a demoted key stays published before it may be retired. |
| `rotation.min_floor` | duration | `24h` | File-only. The least either minimum may be outside `profile: dev`. At least `1s`; never `0`. |

Outside `profile: dev`, neither may be below `rotation.min_floor`. Neither may be negative. Lower
the floor only on purpose, for a test or staging server: below `24h`, `kista serve` and
`kista admin` warn at every start, and `server.start` records the changed `rotation` section.

## signers

Where signing keys may come from. The whole block is file-only. See
[Signing keys](signing-keys.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `signers.allow_file` | boolean | `false` | Allow `file:` signer references outside `profile: dev`. |
| `signers.file_dir` | absolute path | none | The only directory `file:` references resolve in. Without it, `file:` references are refused in every profile. |
| `signers.sources` | list | none | Named vault, KMS or Kubernetes Secret sources. |

Each entry of `signers.sources`:

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `name` | string | required | `[a-z][a-z0-9-]{0,15}`, unique. Reserved: `file`, `vault`, `azurekv`, `awskms`, `gcpkms`, `kubesecret`, `pkcs11`, `http`, `https`, `arn`, `projects`. A signer reference is `<name>:<key>`. |
| `kind` | `vault`, `azurekv`, `awskms`, `gcpkms`, `kubesecret` | required | |
| `allow` | list of key-name prefixes | required | Which keys of the source may be used; `"*"` for any. For `azurekv`, prefixes are written in lower case. For `awskms`, whole key ids (`mrk-` ids only with `allow_multi_region`) or `"*"`. For `gcpkms`, CryptoKey id prefixes. |
| `max_concurrency` | integer | `4` | Signing calls in flight to this source. |
| `recheck` | duration | `10m` | How often key properties are re-read; `0..10m`. |
| `timeout` | duration | `10s` | Per call; `1s..60s`. |
| `health_key` | string | none | Accepted by the loader; not used by this version. |
| `identity` | block | none | Required for `azurekv` and `awskms`; refused for `vault`, `gcpkms` and `kubesecret`. Its fields are below. |
| `vault` | block | | Exactly one block matching `kind`. |
| `azurekv` | block | | |
| `awskms` | block | | |
| `gcpkms` | block | | |
| `kubesecret` | block | | |

`identity` block of a source:

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `kind` | `managed`, `workload`, `default` (Azure); `pod_identity`, `irsa`, `imds`, `ecs`, `static` (AWS) | required | `default` and `static` only with `profile: dev`. |
| `client_id` | string | none | Azure only, as in `azure.identity`. Required for `workload` outside dev. |
| `tenant_id` | string | none | Azure only. Required for `workload` outside dev. |
| `role_arn` | IAM role ARN | none | AWS `irsa` only, and required there: the role the ServiceAccount is bound to, in the region's partition. `AWS_ROLE_ARN` must equal it. |
| `access_key_file` | absolute path | none | AWS `static` only, and required there. A secret file ([Files kista reads](security.md#files-kista-reads)). |
| `secret_key_file` | absolute path | none | AWS `static` only, and required there. A secret file ([Files kista reads](security.md#files-kista-reads)). |

`vault` block (HashiCorp Vault or OpenBao Transit):

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `address` | URL | required | `https://host[:port]`, no path. `http` only on loopback with `profile: dev`. |
| `namespace` | string | none | Letters, digits, `_`, `-` and `/`. |
| `mount` | string | required | The Transit mount, a relative path. |
| `ca_file` | path | none | The CA bundle to trust for the address. Owned by root or kista's user. |
| `auth.kind` | `kubernetes`, `jwt`, `token_file` | required | No static tokens in the config, no AppRole. |
| `auth.mount` | string | `kubernetes` or `jwt` | The auth mount path. |
| `auth.role` | string | none | Required for `kubernetes` and `jwt`. |
| `auth.token_file` | absolute path | required | The projected service-account token, the JWT, or Vault Agent's token. A Vault token (`kind: token_file`) is a secret file; a projected token or JWT is a token file: owned by root or kista's user, any read bits; nobody but the owner may write it ([Files kista reads](security.md#files-kista-reads)). |
| `software_keys` | boolean | `false` | Must be `true` outside dev: an acknowledgement that Transit keys are software keys. |

`azurekv` block (Azure Key Vault or Managed HSM):

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `vault` | string | none | The vault name (`https://<vault>.vault.<cloud suffix>`). |
| `managed_hsm` | string | none | Or a Managed HSM name. Exactly one of `vault` and `managed_hsm`. 3-24 letters, digits and dashes. |
| `cloud` | `public`, `china`, `usgov` | `public` | |
| `require_hsm` | boolean | `true` | Only RSA-HSM keys. `false` only with `profile: dev`. |

`awskms` block (AWS KMS):

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `region` | string | required | A region such as `eu-central-1`. The partition follows from it. |
| `account` | string | required | The 12-digit account that holds the keys. Quote it in YAML. |
| `role_arn` | IAM role ARN | none | A role to assume after the identity, in the region's partition. The only way to reach a key in another account. |
| `allow_multi_region` | boolean | `false` | Accept multi-Region keys (`mrk-` ids). |
| `fips` | boolean | `false` | Use the FIPS endpoints of KMS, and of STS in the `us-` regions. Only in the `aws` and `aws-us-gov` partitions; not with `endpoint_url`. |
| `endpoint_url` | URL | none | The moto emulator only: `profile: dev`, `http` or `https` on a loopback host, with `identity.kind: static`. Replaces the KMS and STS endpoints. |

`gcpkms` block (Google Cloud KMS):

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `key_ring` | string | required | `projects/<project id>/locations/<location>/keyRings/<ring>`; the project by its id, not its number. |
| `principal` | service account email | none | The service account kista acts as, `<name>@<project>.iam.gserviceaccount.com`. Required outside dev. |
| `require_hsm` | boolean | `true` | Only `HSM` and `HSM_SINGLE_TENANT` keys. `false` (also `SOFTWARE`) only with `profile: dev`. |
| `credentials_file` | absolute path | none | Absent: the metadata server. Otherwise an `external_account` file; a `service_account` key file only with `profile: dev`. Public material: owned by root or kista's user ([Files kista reads](security.md#files-kista-reads)). A `service_account` key holds a private key, yet is checked as public: a gap accepted in dev only. |
| `endpoint_url` | URL | none | The tests' fake only: `profile: dev`, `http` or `https` on a loopback host, without `credentials_file`. Requests carry a fixed test token. |

`kubesecret` block (a Kubernetes Secret volume; the weakest source, see
[Kubernetes Secrets](signing-keys.md#kubernetes-secrets)):

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `dir` | absolute path | required | The Secret volume's `mountPath`, clean. Must not overlap `signers.file_dir` or another `kubesecret` source's `dir`, nor hold another secret file the configuration names. Checked at every open: a read-only tmpfs mount (Linux only), the kubelet's layout, root-owned files with kista's group and mode `0440` or narrower. |
| `etcd_encryption_at_rest` | boolean | `false` | Must be `true` outside dev: your statement that the cluster encrypts Secrets at rest. kista cannot check it, and logs it at every start. |

## blob

Where extension bodies are stored. The whole block is file-only. See [Storage](storage.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `blob.domains` | list | one `fs` domain named `default` at `/var/lib/kista/blobs` | The one storage domain, named `default`, for every tenant (spec 0053): a list of one. |
| `blob.spool_dir` | absolute path | `/var/lib/kista/spool` | Local scratch for uploads and downloads; one per replica. |
| `blob.max_body` | size | `1GiB` | The largest body accepted; at most `4GiB`. |
| `blob.max_ingests` | integer | `4` | Bodies taken in at once; `1..256`. |

Each domain:

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `name` | string | required | `default`. |
| `kind` | `fs`, `s3`, `azureblob`, `gcs` | required | Exactly one block matching `kind`. |
| `timeout` | duration | `30s` | Remote stores only: connect, headers and idle reads/writes; `1s..5m`. |
| `fs.root` | absolute path | required | A clean absolute directory (a local disk or a mounted volume). |
| `s3.endpoint` | URL | required | `https://host[:port]`; `http` only on loopback with dev. |
| `s3.bucket` | string | required | A valid bucket name. |
| `s3.prefix` | string | empty | Empty, or lower-case segments each ending with `/`. |
| `s3.region` | string | required | Cloudflare R2: `auto`. |
| `s3.lookup` | `path`, `dns` | required | Addressing style. A bucket with dots over https needs `path`. |
| `s3.sse` | `none`, `s3`, `kms` | required | Server-side encryption. |
| `s3.kms_key_id` | string | none | Required with `sse: kms`, refused otherwise. |
| `s3.access_key_file` | absolute path | required without `identity` | Refused with `identity`. A secret file ([Files kista reads](security.md#files-kista-reads)). |
| `s3.secret_key_file` | absolute path | required without `identity` | Refused with `identity`. A secret file. |
| `s3.ca_file` | absolute path | system roots | Trust only this CA bundle. Refused with `identity`. Owned by root or kista's user. |
| `s3.identity` | block | none | An AWS platform identity instead of the key files: `kind` `pod_identity`, `irsa` (with `role_arn`), `imds` or `ecs`; not `static`. The endpoint must then be AWS S3 in `s3.region`: `https://s3.<region>.amazonaws.com` or its dualstack, FIPS or `.amazonaws.com.cn` form, no port. |
| `s3.role_arn` | IAM role ARN | none | With `identity` only: a role to assume after it, in the region's partition. |
| `s3.account` | string | none | With `identity` only, and required there: the bucket owner's 12-digit account, sent as `x-amz-expected-bucket-owner`. |
| `azureblob.account` | string | required | 3-24 lower-case letters and digits. |
| `azureblob.container` | string | required | 3-63 lower-case letters, digits and single dashes. |
| `azureblob.prefix` | string | empty | As for S3. |
| `azureblob.cloud` | `public`, `china`, `usgov` | `public` | |
| `azureblob.identity` | block | required | `managed` or `workload` (`default` in dev). |
| `azureblob.endpoint` | URL | none | Azurite only, dev only: `http://<loopback host:port>/<account>`. |
| `azureblob.account_key_file` | absolute path | none | Azurite only, dev only, with `endpoint` and without `identity`. A secret file. |
| `gcs.bucket` | string | required | 3-63 lower-case letters, digits, `-` and `_`; no dots, no `goog`. |
| `gcs.prefix` | string | empty | As for S3. |
| `gcs.principal` | service account email | none | As in `gcpkms`. Required outside dev. |
| `gcs.credentials_file` | absolute path | none | As in `gcpkms`. Absent: the metadata server. |
| `gcs.endpoint_url` | URL | none | fake-gcs-server only: dev only, on loopback, without `credentials_file`. |

## serve

`kista serve`: listeners, proxies and limits. Every setting but `public_url` is file-only. See
[Security](security.md) for TLS and proxies, and [Using kista from DuckDB](duckdb.md) for the http
bootstrap.

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `serve.public_url` | URL | none | `https://host[:port]`, no path, no trailing slash (`http` only on loopback with dev). The base of tenants' canonical token audiences and the default server audience. |
| `serve.listeners` | list | none | At least one is required by `kista serve`. |
| `serve.trusted_proxies` | list of CIDRs | none | Peers whose `X-Forwarded-For` gives the client address. Required with a `behind_proxy` listener. |
| `serve.resign` | boolean | `false` | Run the re-signer on this replica (signs releases with a channel's active key). |
| `serve.max_downloads` | integer | `256` | Concurrent body downloads per replica; more get `503` with `Retry-After`. |
| `serve.max_downloads_per_client` | integer | `8` | Concurrent body downloads per client address. |
| `serve.min_rate` | size | `16KiB` | Least average rate (per second) of a download, and of a publication upload or a bundle chunk through the API. |
| `serve.write_idle_timeout` | duration | `30s` | The window `min_rate` is measured over; at least `1s`. |
| `serve.drain_timeout` | duration | `5s` | `/readyz` fails this long before shutdown starts. |
| `serve.shutdown_timeout` | duration | `30s` | Then downloads still running are aborted. It also bounds the wait for the background runners after it; the event writer and the download counter then get 11 seconds of their own ([kista serve](administration/commands.md#kista-serve)). |
| `serve.api_rate` | number | `20` | Requests per second per client on `/api/`. Set together with `api_burst`. |
| `serve.api_burst` | integer | `40` | Burst for `api_rate`. |
| `serve.multi_tenant` | boolean | `false` | A server of several tenants, addressed `<public_url>/<tenant>/<channel>` alone ([below](#the-servers-flavour)). |
| `serve.default_tenant` | name | `main` | A single-tenant server's one tenant. Refused with `multi_tenant: true`. |

Each listener:

| Setting | Type | Meaning |
| --- | --- | --- |
| `addr` | `host:port` | Unique. `":443"` listens on every address. |
| `scheme` | `https`, `http`, `dual`, `health` | `https` has exactly one of `tls` and `behind_proxy`. `http` has neither and serves public releases only. `dual` needs `tls`: one port serving TLS or plain http by the first byte. `health` has neither: probes only (below). |
| `tls.cert_file`, `tls.key_file` | absolute paths | Reloaded when the files change (checked at most once a minute); a failed reload is logged as a warning and the current certificate stays. The certificate is public material, the key a secret file ([Files kista reads](security.md#files-kista-reads)). |
| `behind_proxy` | boolean | TLS is terminated in front; `X-Forwarded-Proto` can only downgrade a request to http. |

A `health` listener is a probe port, for the kubelet's liveness and readiness probes and a load
balancer's health check. Never expose it in a Service or to clients: a load balancer that checks
it must reach the pod port directly (see the chart notes in
[spec 0013](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0013-deployment/spec.md)).

- It is plain http. It answers only `GET` and `HEAD` on `/healthz` and `/readyz`, with no query
  string (not even an empty `?`), the same answers as on the other listeners. Paths are matched
  as on the other listeners, without unescaping. Everything else gets `404` with no body,
  `OPTIONS *` included; a `GET` with a body gets `400`, as on the other listeners.
- It writes no access log, no event and no metric.
- Its timeouts are short: 5 seconds to read a request or write an answer, 30 seconds idle, and
  `MaxHeaderBytes` 1 KiB (Go's server reads up to 4 KiB more).
- It takes neither `tls` nor `behind_proxy`. There is at most one, and a configuration with only a
  `health` listener is refused.
- `/healthz` and `/readyz` keep answering on every other listener.

```yaml title="kista.yaml"
serve:
  trusted_proxies: [10.0.0.0/8]
  listeners:
    - { addr: ":8443", scheme: https, behind_proxy: true }
    - { addr: ":8081", scheme: health }
```

### The server's flavour

A server that is told nothing is **single-tenant**: it has one tenant, `main`
(`serve.default_tenant` names another), and serves that tenant's channels at two addresses
([spec 0051](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0051-single-tenant/spec.md)):

```text
https://<host>/<channel>             the short form: the tenant's channels
https://<host>/<tenant>/<channel>    the long form, on every server
```

A **multi-tenant** server says so, and has the long form only:

```yaml title="kista.yaml"
serve:
  multi_tenant: true
```

| `multi_tenant` | `default_tenant` | The server |
| --- | --- | --- |
| absent or `false` | absent | single-tenant; its tenant is `main` |
| absent or `false` | a name | single-tenant; its tenant is that name |
| `true` | absent | multi-tenant |
| `true` | a name | refused |

Both are file-only. On a single-tenant server:

- **A first segment that is a tenant's name is the long form**; any other first segment is a
  channel of the tenant. A tenant's name is any tenant row's, a deleted tenant's included: such a
  path of a deleted tenant answers `404`. Both forms are one request to kista: the same answer, the
  same bytes and `ETag`, the same access rules. The tenant stays in every other place: the API's
  `/api/v1/tenants/<tenant>/…`, a token's canonical audience (`<public_url>/<tenant>`), the
  console's paths and the events.
- **A fresh store gets the tenant.** When the store holds no tenant row at all and the
  [bootstrap](#bootstrap) section is not the tenant's, `kista admin migrate` and the start of
  `kista serve` make it, as `tenant create` would, with the event `tenant.create` by
  `system:bootstrap`. When that fails, `serve` does not start (the orchestrator starts it again).
  A deleted tenant's row counts: a store holding deleting or deleted tenants and no row of the
  tenant is not fresh, and `serve` does not start, naming `kista admin tenant create <tenant>`,
  unless the bootstrap section is the tenant's (the bootstrap makes it).
- **One tenant.** `tenant create` (and `POST /api/v1/tenants`) refuses any other name, and `tenant
  delete` refuses the tenant while it is the default (`409`). This lives in each process's
  configuration: a `kista admin` run with a multi-tenant file can make another tenant, and the next
  start of `serve` is refused.
- **No channel is made with a tenant's name** (a deleted tenant's included): `/main/…` would be the
  long form. On any server, no tenant is made with the name of a channel of the tenant that holds
  the host's short prefixes (below).
- **`kista serve` refuses to start**, naming the tenants and the settings, when another tenant is
  active or suspended (set `multi_tenant: true`, or `default_tenant` to the one tenant there is);
  when the tenant is being deleted or was deleted; or when another tenant holds the host's short
  prefixes. Another tenant that is being deleted, or was deleted, does not block: delete the
  others, and the server starts once their deletion has started. `kista admin` always runs, unless
  its file is refused at load: it is the tool that fixes a store.
- **The short prefixes are one tenant's for good.** A single-tenant server marks its tenant's row
  where it makes the tenant, or at its first start; a later single-tenant start under another
  tenant is refused, as a deleted tenant's name is never reused. `tenant show` and the tenant's API
  answer show the mark (`short_prefix_at`).

`GET /api/v1/console` names a single-tenant server's tenant as `default_tenant`. Switching flavours
later, and what it costs, is in
[Tenants and channels](administration/tenants-and-channels.md#one-tenant-or-several).

## egress

The outbound client for requests kista makes for its upstreams and tenants: issuers' JWKS,
upstreams and OTLP sinks. The whole block is file-only. See [Upstreams](upstreams.md) and
[Security](security.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `egress.allow` | list | none | Private networks that may be reached. Public addresses need no entry. |
| `egress.allow[].cidr` | CIDR | required | Never a host name. |
| `egress.allow[].ports` | list of ports | `[443]` | |
| `egress.allow_loopback_http` | boolean | `false` | Plain http to loopback; `profile: dev` only. |
| `egress.proxy` | URL | none | An explicit `http://host:port` proxy. `HTTP_PROXY` and friends are never read. |
| `egress.ca_file` | absolute path | system roots | Trust only this CA bundle (a private IdP). Owned by root or kista's user. |
| `egress.timeout` | duration | `10s` | Per request; `1s..60s`. |
| `egress.hosts_enforce` | boolean | `false` | Turns the host list on (spec 0044): the tenants' client then fetches only from `egress.hosts`. |
| `egress.hosts` | list | none | With `hosts_enforce: true`, the only hosts the tenants' client reaches. `[]` refuses every host. |

The deployment's own `public_url` host is always refused.

**The host list** (spec 0044) narrows what kista fetches for its upstreams and tenants: upstreams (add, runs,
lazy and pull-through fetches, a bundle export's `.well-known` reads, the licence relay), tenants'
issuers (discovery and JWKS). It is checked on the URL's host name
before any DNS resolution, connection or proxy request; a listed host then meets the address rules
above on every address, as without the list. Server issuers, credential token endpoints and OTLP sinks
are not narrowed: their URLs are already in this file.

```yaml
egress:
  hosts_enforce: true
  hosts:
    - extensions.duckdb.org           # duckdb-core upstreams
    - community-extensions.duckdb.org # duckdb-community upstreams
    - login.microsoftonline.com       # Entra issuers (discovery and JWKS)
    - "*.okta.com"                    # any subdomain, at any depth; not okta.com itself
    - 203.0.113.10                    # an IP literal, matched exactly
  allow:
    - { cidr: 10.20.0.0/16, ports: [443, 8443] } # private networks, and ports other than 443
```

- An entry is a host name, matched exactly after normalisation (IDNA-mapped, lowercase, a trailing
  dot dropped); a wildcard `*.<domain>`, which matches any name under the domain at any depth but
  never the domain itself (the domain has at least two labels and a last label that is not all
  digits: `*`, `*.com` and `*.0.10` are refused); or an IP address, without brackets, compared as an
  address (`::ffff:203.0.113.10` matches `203.0.113.10`). A URL host that is an address matches
  address entries only.
- No ports (they stay with `egress.allow`), no CIDRs, no schemes or paths. A host that fails the
  IDNA mapping is refused.
- The switch is explicit: `hosts_enforce: true` with `hosts` missing or `null`, and `hosts` without
  `hosts_enforce: true` (even `[]`), are configuration errors. Without the switch nothing changes.
- With the list on, the bootstrap's issuer (its URL and an explicit `jwks_uri`) and upstreams (a
  prefix, or `extensions.duckdb.org` and `community-extensions.duckdb.org` for `duckdb-core` and
  `duckdb-community`) must name listed hosts, or the configuration is refused naming the entry. A
  discovered `jwks_uri` on a host off the list makes the bootstrap's issuer item `refused` when it
  runs, without retries.
- Changes apply at restart. At start kista logs `egress: host list on` (with its entries) or
  `egress: host list off`, and, once serving, one warning per stored host that is off the list,
  with how many records and tenants name it (bundle-mode upstreams are skipped; a
  discovered `jwks_uri` shows only when it is fetched).
- When the operator's own token service is the tenants' issuer, list its host. Server issuers and
  endpoints kista never fetches for a tenant need no entry. kista adds no host to the list
  implicitly; the only host it refuses on its own is `serve.public_url`'s.

## auth

Server identity: the issuers whose tokens can make someone a server administrator or a licence
manager. The whole block is file-only and is read at start, so no API caller can widen a server
role. See [Access](access.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `auth.server_issuers` | list | none | OpenID issuers at the server level. |
| `auth.server_audiences` | list | `[serve.public_url]` | Audiences a server token must carry. Required (or `public_url`) with server issuers. Values under `public_url/` are refused: those are tenants' audiences. |
| `auth.server_egress_allow` | list | none | Like `egress.allow` (`cidr`, `ports`), reached only by the server issuers' fetcher. |
| `auth.server_admins` | list | none | Principals of server issuers who are server administrators. |
| `auth.admin_token_max_age` | duration | `1h` | How recently a management token must have been issued; at least `1m`, at most [`limits.ceilings.admin_token_max_age`](#limitsceilings) (`24h` by default), and below `limits.ceilings.issuer_token_lifetime`. Above `24h`, every start warns. |

Each server issuer:

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `name` | string | required | `[a-z][a-z0-9-]{0,15}`, unique. |
| `url` | URL | required | The issuer URL, https (http on loopback only with dev and `egress.allow_loopback_http`). Unique, and not a CI token issuer's URL (GitHub Actions', GitHub Enterprise's). |
| `jwks_uri` | URL | discovered | |
| `algorithms` | list | all supported | Of `RS256`, `RS384`, `RS512`, `PS256`, `PS384`, `PS512`, `ES256`, `ES384`, `EdDSA`. |
| `required_claims` | map | required | Claims every token must carry, at most 16. Mandatory for a server issuer. |
| `roles_claim`, `groups_claim`, `client_claim` | claim path | none | Keys joined by dots (`realm_access.roles`), or a JSON array of keys when a key has dots. |
| `max_token_lifetime` | duration | `24h` | From `1m` up to [`limits.ceilings.issuer_token_lifetime`](#limitsceilings) (`168h` by default). |

A server administrator is written `kind:issuer|value`, where `kind` is `subject`, `role`, `group`
or `client`, and `issuer` is a server issuer's name: `role:ops|kista-admin`. `issuer:<name>` is
refused, since every account of the issuer would be an administrator. A
`role:`, `group:` or `client:` principal needs its issuer's `roles_claim`, `groups_claim` or
`client_claim`; without it the principal could never match and is refused.

## publish

Publication limits. The whole block is file-only. See
[Publishing](publishing.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `publish.max_per_principal` | integer | `2` | Uploads at once per principal (each publisher key is one; an attachment takes one too); `1..64`, not above `max_per_tenant` (each at its default when left out: `max_per_principal: 16` alone is refused, as is `max_per_tenant: 1` alone). |
| `publish.max_per_tenant` | integer | `8` | Uploads at once per tenant; `1..256`. |

## publishers

Who manages a tenant's publisher keys (spec 0053 phase 5b-1). The whole block is file-only. See
[Publisher keys](publishing.md#publisher-keys).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `publishers.tenant_keys` | boolean | `true` | Whether a tenant's administrators add and remove its publisher keys and upload its builds by hand. Off (a hosted server whose pipeline signs every build), a server administrator adds and removes them (`403`, type `forbidden`, for the tenant's principals), the keys still publish, and no tenant principal uploads by hand; its administrators still write its entries' metadata, attach its documents and take back its versions. The tenant's answer (`GET /api/v1/tenants/{t}`) carries it as `tenant_keys`, and the console hides **+ Key**, **Remove…** and **Add a build…** from the tenant's principals while it is off, and does not list a tenant's **Publisher keys** section while it is off and the tenant holds no key (in a server administrator's view too; the page stays at its address). |

## upstreams

Upstream runs, what a replica fetches at once and keeps waiting for pull-through and lazy mirrors,
and the credentials of private upstreams. The whole block is file-only and read at start. See
[Upstreams](upstreams.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `upstreams.concurrency` | integer | `4` | Upstream runs at once per replica, and cells fetched at once by them; `1..32`. |
| `upstreams.fetch_timeout` | duration | `10m` | One file's download; `1m..2h`. |
| `upstreams.min_rate` | size | `64KiB` | A download's least rate, and a bundle import's input's; at least `1KiB`. |
| `upstreams.interval` | duration | `6h` | Between a mirror's scheduled runs; `15m..168h`. |
| `upstreams.negative_ttl` | duration | `1h` | A pull-through miss, or a lazy mirror's ask, whose fetch was refused, found nothing, or met a full [catalogue](#catalogue) is not fetched again within it (a failed fetch: within a minute); `1m..24h`. |
| `upstreams.negative_max` | integer | `10000` | Cells a replica remembers as not to fetch again (`negative_ttl`); past it, the expired ones are forgotten first, then others, down to nine tenths (never all unless it holds one: at `1`, each new cell takes the one's place); `1..10000000`. |
| `upstreams.max_per_host` | integer | `2` | Cells fetched at once per upstream host on a replica, by runs and pull-through; `1..32`. |
| `upstreams.pull_queue` | integer | `256` | [Pull-through](upstreams.md#pull-through) misses and [lazy mirrors'](upstreams.md#lazy-mirrors) first requests waiting for a fetch on a replica; a full queue drops a miss (a later request offers it again; a lazy ask stays for the next run). Allocated at start, about 120 bytes a slot; `1..65536`. |
| `upstreams.pull_tenant_share` | integer | `32` | Of those, the most one asking tenant (the tenant of the channel asked) may have waiting, whatever upstream it asks; a share above the queue is the queue; `1..65536`. |
| `upstreams.pull_caller_share` | integer | `8` | The most one caller may have waiting, so one downstream kista's run does not starve the tenant's other callers; a share above the queue is the queue; `1..65536`. |
| `upstreams.pull_max_per_tenant` | integer | `4` | Fetches at once per asking tenant on a replica, never every worker: at most `upstreams.concurrency` − 1, at least 1; `1..32`. |
| `upstreams.pull_tenant_per_minute` | integer | `60` | Fetches an asking tenant may start in a minute on a replica; `1..100000`. |
| `upstreams.pull_max_per_host` | integer | `1` | A lazy mirror's first requests fetched at once per upstream host and asking tenant on a replica, a gate apart from runs'; `1..32`. |
| `upstreams.credentials` | list | none | The file's credentials, below: the platform's identity, files mounted into the pod, a client secret. A server administrator writes [credential rows](upstreams.md#credential-rows) over the API, with `kista admin credential add`, on the console's Credentials page or in the [bootstrap](#bootstrap) section's `credentials`, in one name space with these: kista refuses to start while a name is both an entry here and a row. No entry is named `client-key`. |
| `upstreams.client_key` | signer reference | none | The server's [client key](signing-keys.md#the-client-key): the key that signs every credential row's `private_key_jwt` assertion, made for the purpose `client-assertion`, never a channel key. Opened, checked, probed and registered as the client key at start: kista refuses to start on a reference not allowed, a key its source does not have, the wrong purpose, a failed check, or a fingerprint registered to another key; a key source that fails (unreachable, a timeout, access denied) is a warning, the key opened at its first use once the source is back, with no restart. Without it no credential row is written, and a bootstrap section with `credentials` is refused. Not the same reference as a bootstrap channel's `key`. Read at start. |
| `upstreams.token_max_size` | size | `16KiB` | A credential row's token endpoint: an `access_token` longer than this is no token; `64B..1MiB`. |
| `upstreams.token_max_life` | duration | `1h` | A credential row's token is cached no longer than this, whatever the endpoint's `expires_in` says; `1m..24h`. |
| `upstreams.bundle_keys` | list | none | Bundle keys a site accepts ([Bundle mode](upstreams.md#bundle-mode)), at most 10: each `{fingerprint: "sha256:<hex>"}`. A bundle is imported into the server's bundle-mode upstreams only when its key is pinned here. Read at start. |
| `upstreams.bundle_sources` | list | none | Which authenticated bundle sources' releases may be public ([Importing a bundle](upstreams.md#importing-a-bundle)), at most 100: each `{prefixes: [<https URL>…], allow_public: true}`. A prefix covers a source at or below its path, on the same host and port. Without an entry, a release from an authenticated cell stays private. Read at start (by the CLI, when it runs). |

Each of the server's credentials:

| Setting | Type | Meaning |
| --- | --- | --- |
| `name` | string | `[a-z][a-z0-9-]{0,31}`, unique: the name an upstream's `credential` names. |
| `prefixes` | list of URLs | https upstream prefixes it is sent to. Required. |
| `allow_public` | boolean | Releases it brings may be made public. Default `false`. |
| `kind` | `token_file`, `client_credentials` | |
| `token_file` | absolute path | `token_file`: the bearer token, read from the file. A token file: owned by root or kista's user, any read bits; nobody but the owner may write it ([Files kista reads](security.md#files-kista-reads)). |
| `token_url` | URL | `client_credentials`: the token endpoint, https. |
| `client_id` | string | `client_credentials`: required. |
| `scope`, `audience` | string | Optional token request parameters. |
| `client_auth` | `azure`, `file`, `key_file`, `secret` | How the client authenticates. `azure` uses `azure.identity`. |
| `assertion_file` | absolute path | `file`: a client assertion read from the file. A token file, as `token_file`. |
| `key_file` | absolute path | `key_file`: ZITADEL's JSON key or a PEM key. A secret file ([Files kista reads](security.md#files-kista-reads)). |
| `key_id` | string | `key_file` with a PEM key. |
| `assertion_audience` | string | `key_file`: the JWT's `aud`; default `token_url`. |
| `client_secret_file`, `client_secret_env` | path / variable | `secret`: exactly one. The file is a secret file. |
| `allow` | list | The token endpoint's private addresses (`cidr`, `ports`), beside `egress.allow`. `client_credentials` only. |

## events

The event buffer and its sinks. The whole block is file-only. See
[Observability](observability.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `events.retention` | duration | `720h` (30 days) | At least `48h` (a day's installers are counted from its events after it ends); at most [`limits.ceilings.events_retention`](#limitsceilings) (`8760h`, 365 days, by default), and when sinks are configured at most `limits.ceilings.events_retention_with_sinks` (`2160h`, 90 days, by default). |
| `events.client_addresses` | `full`, `truncated`, `none` | `truncated` | How client addresses are kept in events. |
| `events.max_rows_per_tenant` | integer | `1000000` | At least `1`, at most [`limits.ceilings.events_rows_per_tenant`](#limitsceilings) (`100000000` by default). |
| `events.settle` | duration | `30s` | At least `1s`. Where an `order=asc` events read stops, behind now, and so where each `kista admin events list -follow` poll reads up to: the writer commits events in batches, so one can commit after a later one is readable ([Following the events](observability.md#following-the-events)). |
| `events.resource` | map | none | Attributes every OTLP export carries (`deployment.environment.name`, ...). |
| `events.sinks` | list | none | At most 16. |

Each sink:

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `name` | string | required | `[a-z][a-z0-9-]{0,31}`, unique. |
| `kind` | `otlp`, `jsonl` | required | |
| `tenants` | list | none | Tenant names, or `"*"`. |
| `server` | boolean | `false` | The server's own events too. |
| `unmasked` | boolean | `false` | Send actors on tenants' events as they are (by default any but a principal's, a publisher key's, kista's own and `anonymous` shows as `server`: a server administrator's, the CLI's). |
| `url` | URL | | `otlp`: an OTLP/HTTP logs endpoint, https. |
| `allow` | list | none | `otlp`: private addresses of the endpoint (`cidr`, `ports`). |
| `headers_file` | absolute path | none | `otlp`: `Name: value` lines. A secret file ([Files kista reads](security.md#files-kista-reads)). |
| `timeout` | duration | `10s` | `otlp`: `1s..60s`. |
| `path` | absolute path or `-` | | `jsonl`: the file, or `-` for stdout. Unique per sink. |
| `max_size` | size | `100MiB` | `jsonl`: a file's size before it rotates. |
| `keep` | integer | `5` | `jsonl`: rotated files kept, `0..100` (`0` means 5). |

## statistics

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `statistics.retention` | duration | `26280h` (3 years) | How long download counts and installers, and usage counts and users, are kept; at least `720h` (the API answers the last 30 days' downloads), at most [`limits.ceilings.statistics_retention`](#limitsceilings) (`87600h`, 10 years, by default). |
| `statistics.usage_accept` | bool | `true` | `false` answers licensed extensions' usage reports, and keeps nothing ([Licensing](licensing.md#usage-reports)). |

File-only. See [Observability](observability.md).

## telemetry

What OpenTelemetry metrics may name. Where they go is set by the standard `OTEL_*` environment
variables. File-only. See [Observability](observability.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `telemetry.metrics.tenants` | list | none | Tenant names, or `"*"`, whose ids, channels and extensions may appear in metrics. |
| `telemetry.metrics.labels` | list | none | Optional labels of `kista.downloads`: `version`, `platform`, `duckdb_version`. |
| `telemetry.metrics.max_series` | integer | `10000` | Series per instrument before the overflow series counts; `100..1000000`. |

## gc

Storage garbage collection. File-only. See [Storage](storage.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `gc.interval` | duration | `0` | Between scheduled passes; `0` means none (only `kista admin blob gc`), otherwise `1h..168h`. |
| `gc.grace` | duration | `24h` | How long what became unreferenced is kept; `4h..720h`. |

While `gc.interval` is `0`, `kista admin blob gc -apply` and `kista admin release purge` need
`-force`, and the retention pass purges nothing, because kista cannot tell that every replica runs a
binary that knows about collection.

## retention

The channels' version retention pass (spec 0042). The rules are each tenant's and channel's own
(see [Retention](administration/tenants-and-channels.md#retention)): kista has no retention by
default, so this only schedules the pass. File-only.

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `retention.interval` | duration | `24h` | How long after its last look a channel's pass runs again; `0` means no scheduled pass (only `kista admin retention run`), otherwise at least `1m`. |

A grace is at most [`limits.ceilings.retention_grace`](#limitsceilings) (`2160h` by default). While
`gc.interval` is `0`, the pass retires but purges nothing.

## catalogue

What one source (an upstream, or a tenant itself) holds in the catalogue (spec 0033), and how the
placement pass places it.
File-only. See [The catalogue](upstreams.md#the-catalogue-and-a-channels-rules).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `catalogue.keep_landed` | integer | `3` | Upstream sources only (spec 0053 phase 5b-1): how many versions of a name an upstream keeps in the catalogue beyond what its cells hold and the channels' delays wait for, the newest of each platform and slot; the placement pass's hourly sweep leaves older ones no release holds to the [collector](storage.md#garbage-collection). A removed upstream keeps none; an entry or a platform removed from one keeps only what a channel that would place it still waits for (its delay). Lowering it is one-way: the next sweep unlands the older versions, and raising it again does not bring them back. A tenant's own builds stay until purged. `1..1000`. |
| `catalogue.max_bytes` | size | `100GiB` | A source's backlog: the stored bodies of its builds that no release holds, landed or not, with its entries' icons (a released build, and a purged build's tombstone, count nothing); `1GiB..1PiB`. An arrival beyond it first evicts the upstream's trimmed builds (neither landed, released nor taken back), least recently used first, then is refused (`429` `catalogue-full` for a publication, without `Retry-After`; a mirror's cell `failed`). A tenant's own source makes room by purging builds no release holds; an upstream by a lower `keep_landed`, fewer entries or platforms, or a higher `max_bytes` ([a run at a full catalogue](upstreams.md#a-run-at-a-full-catalogue)). A dry run evicts nothing. An administrator's add is not bounded. |
| `catalogue.placement_workers` | integer | `4` | How many channels the [placement pass](upstreams.md#the-catalogue-and-a-channels-rules) looks at at once on a replica, each under its own lease: an upstream's new version reaches the channels of every tenant that follows it, so more workers shorten the time until it is in all of them. Each takes a connection or two from [`store.max_open_conns`](#store)' pool; on SQLite the writes queue one at a time whatever the number. `0` is the default; `1..256`. |

It bounds a source's backlog only: nothing bounds the bytes a tenant's releases hold.

## metadata

The bounds of a catalogue entry's [metadata](catalogue.md#give-an-entry-an-icon-and-a-summary)
(spec 0050): its summary, its licence text, its links and its icon. They hold for every writer, and
the API answers them with an entry's metadata (`limits`), so the console and other clients hold
none. File-only.

```yaml
metadata:
  summary_max: 160        # code points
  license_max: 100        # code points
  url_max: 400            # bytes, each of docs, homepage and repository
  icon_max_size: 256KiB
  icon_min_side: 64       # pixels
  icon_max_side: 512
```

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `metadata.summary_max` | integer | `160` | A summary's length in code points, after Unicode NFC; `1..1000`. |
| `metadata.license_max` | integer | `100` | The licence text's length in code points, after Unicode NFC; `1..1000`. |
| `metadata.url_max` | integer | `400` | The length in bytes of each link (`docs`, `homepage`, `repository`); `16..2000`. |
| `metadata.icon_max_size` | size | `256KiB` | The largest icon; 1 KiB..4 MiB. The metadata route's body follows it: the icon in base64 and 64 KiB (about 405 KiB by default). |
| `metadata.icon_min_side` | integer | `64` | An icon's least side in pixels; `16..1024`, at most `icon_max_side`. |
| `metadata.icon_max_side` | integer | `512` | An icon's largest side in pixels; `16..1024`. A full decode holds about 4 MiB at 512 pixels and 16 MiB at 1024, four at once on a replica. |

The upper ends of the ranges are what the `entry_meta` columns and an icon's decode are sized for:
a larger value needs a migration, not a setting. The block is the process's: every replica and every
`kista admin` run against one store should share it, or two of them check against, and answer,
different bounds.

Lowering a bound refuses new writes over it and changes nothing stored. Since a write carries the
whole metadata, an entry holding a member over the new bound refuses every edit, of another member
too, naming the member over the bound, until that member is shortened or cleared in the same write.

## info

What a signed channel's [index](index-files.md) serves (spec 0050). File-only.

```yaml
info:
  root_age: 24h       # a signed root is signed again once older
  root_cache: 64MiB   # the signed roots a replica keeps
  index_cache: 256MiB # the parts and infos a replica keeps
```

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `info.root_age` | duration | `24h` | How old a replica lets its signed copy of a root get before it signs it again, so that `issued_at` shows a live source; `1m..720h`. Signing again moves no `ETag`. |
| `info.root_cache` | size | `64MiB` | The memory a replica gives the signed roots of tokens' views, one per set of names a token holds `install` on (the public view's root is kept with the channel's parts, in `info.index_cache`); the least recently used go first, and are signed again when asked for; 4 MiB..4 GiB. |
| `info.index_cache` | size | `256MiB` | The memory a replica gives the parts and infos it computed, by channel, with what they were computed from and the snapshot they are of (counted approximately); the least recently used channels' go first, and are computed again, from the database, when asked for; 16 MiB..64 GiB. The index of the channel last asked for is kept whatever its size. |

The sizes of the files themselves (4 MiB a root, a part and an info, 512 bytes a path) are the
format's, the same for every reader and writer, and no setting: the lower end of `info.root_cache`
is that 4 MiB.

## limits

A tenant's default limit (spec 0038): how many channels a tenant without a value of its own holds.
File-only. A server administrator sets a tenant's own value over the API or the CLI
(see [Limits](administration/tenants-and-channels.md#limits)); it replaces this one.

```yaml
limits:
  channels: unlimited  # a number up to its ceiling (1000 by default), 0 (none) or unlimited (the ceiling)
```

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `limits.channels` | number, `0` or `unlimited` | `unlimited` (the ceiling) | Its channels. |

:::warning `0` means none here
Unlike kista's other settings, where `0` means "the default", a limit of `0` allows **no** growth
of that kind at all. Leave the key out, or write `unlimited`, for no limit but the ceiling.
:::

- A count above its ceiling, or a value that is none of these, refuses to start.
- A tenant's publisher keys have a ceiling only: a tenant holds at most
  `limits.ceilings.publisher_keys` publisher keys. Upstreams are the server's: it holds at most
  `limits.ceilings.upstreams`, adds made one at a time so concurrent ones never pass it.
- **A backstop, not a plan.** A change here changes every tenant without values of its own, across
  every replica as it restarts, and writes no event. A hosted service puts explicit values on each
  tenant instead (`POST /api/v1/tenants` takes them).

### limits.ceilings

The server's ceilings: the most any tenant may hold of each kind, whatever its limits, and the
most the server's own retention and token-age settings may be. No limit is fixed in code; each key
left out keeps its default.
A tenant's limits and the defaults above stay at or below these; the bootstrap tenant's `limits`
take no `ceilings`. File-only.

```yaml
limits:
  ceilings:
    channels: 1000             # per tenant
    upstreams: 100             # the server's
    publisher_keys: 100        # per tenant, expired ones not counted (with them: twice it)
    signing_keys: 16           # a channel's non-retired keys
    issuers: 16
    grants: 1000
    package_groups: 100
    group_members: 1000        # per group
    tenant_group_members: 10000
    blocks: 10000
    attachments: 100000        # the documents a source writes of its own
    attachment_heads: 20       # per source's entry, body, kind and writer
    upstream_entries: 1000     # per upstream
    entry_versions: 100        # per entry
    upstream_keys: 10          # per upstream
    upstream_cells: 20000      # one upstream's matrix
    discovered_names: 1000     # a mirror's "*"
    credentials: 100           # the server's credential rows
    max_hold: 2160h            # the longest channel hold (90 days)
    retention_grace: 2160h     # the longest grace a tenant's or a channel's retention sets (90 days)
    publisher_key_lifetime: 8784h # the furthest a publisher key's expiry (366 days)
    issuer_token_lifetime: 168h   # the most an issuer's max_token_lifetime (7 days)
    events_retention: 8760h       # the longest events.retention (365 days)
    events_retention_with_sinks: 2160h # the longest events.retention once a sink is configured (90 days)
    statistics_retention: 87600h  # the longest statistics.retention (10 years)
    admin_token_max_age: 24h      # the longest auth.admin_token_max_age
    events_rows_per_tenant: 100000000 # the most events.max_rows_per_tenant
```

A count is at least 1, a duration at least `1s` (`issuer_token_lifetime` above `1m`, since `auth.admin_token_max_age` is at least `1m` and below it); a ceiling
is never `0`, unlike a limit: leave a key out for its default. The ceilings are the process's: every
replica and every `kista admin` run against one store must share `limits.ceilings`, or a replica
checks against other ceilings. Bounds on one request, one document or one remote
answer (page and body sizes, the 16 event sinks) stay in
code: they are part of a format, not a tenant's room; an entry's summary, licence text, links and
icon are bounded by the [`metadata`](#metadata) settings. A ceiling lowered below a tenant's stored
limit caps it: growth past the ceiling is refused `429 tenant-limit`, and sending the stored value again
unchanged is not refused. An issuer record's `max_token_lifetime` above a lowered
`issuer_token_lifetime` is capped the same way when tokens are verified, and so is a tenant's or a
channel's retention grace above a lowered `retention_grace` where the rule is in force. The last five bound the
server's own settings, their defaults included: `events_retention` and `statistics_retention` bound
`events.retention` and `statistics.retention`, `events_retention_with_sinks` bounds
`events.retention` while `events.sinks` is not empty, `admin_token_max_age` bounds
`auth.admin_token_max_age`, and `events_rows_per_tenant` bounds `events.max_rows_per_tenant`. A
ceiling lowered below a default needs the setting at or below it. What a setting needs to work stays
in code, and its ceiling may not go below it: `events.retention` (and both its ceilings) at least
`48h`, `statistics.retention` at least `720h`, `auth.admin_token_max_age` at least `1m`.
`auth.admin_token_max_age` must also stay below `issuer_token_lifetime`, so a management token is
always fresher than the longest token.

## ui

The administration console. File-only. See [Console](console.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `ui.enabled` | boolean | `true` | Serve the console and its routes. |
| `ui.environment` | string | none | A badge in the console's header; at most 32 characters. |
| `ui.allowed_origins` | list of origins | none | Shells on other origins that may host the console. |
| `ui.frame_ancestors` | list of origins | none | Who may frame the standalone console. |
| `ui.connect_src` | list of origins | none | Extra `connect-src` origins. |
| `ui.server_clients` | list | none | The console's public (PKCE) client at each server issuer. |

An origin is `https://host[:port]` with no path and no `*` (`http` only on loopback).

Each server client:

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `issuer` | string | required | A server issuer's name; one client per issuer. |
| `client_id` | string | required | |
| `scopes` | list | `openid`, `profile`, `offline_access` | |
| `audience_parameter` | string | none | The name of the authorization request parameter that asks for an audience, for IdPs that need one. |

## attachments

Documents about bodies. File-only. See [Attachments](attachments.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `attachments.max_size` | integer (bytes) | `4194304` (4 MiB) | The largest document; 64 KiB to 16 MiB. A plain number of bytes: suffixes are not accepted here. |
| `attachments.max_reads` | integer | `8` | Documents held in memory at once; `0..256`. |

## licenses

Licensing (spec 0012, spec 0021). File-only. Licences verify against the keys the extensions' builds
declare, never a key configured here. See [Licensing](licensing.md).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `licenses.enabled` | boolean | `true` | Off: the routes extensions read (`<prefix>/-/licenses`) answer as a missing path; imports and relay requests answer `409`, and no relay runs. |
| `licenses.refuse_keys` | list of key ids | none | Key ids (`sha256:<64 lowercase hex>`, as `kista ext inspect` prints) that count nowhere: on import, relay or serving. For a leaked key while builds that declare it are live. |
| `licenses.refresh` | duration | `6h` | Between an upstream's licence relay runs; `1h..24h`. |

## bundles

Bundles uploaded over the API (spec 0014 phase 2). File-only. See
[Uploading a bundle](upstreams.md#uploading-a-bundle).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `bundles.max_size` | size | `20GiB` | An upload's largest size, and the most `kista admin bundle import` reads of a bundle; 1 MiB to 1024 GiB. |
| `bundles.chunk_size` | size | `16MiB` | The largest chunk; 1 to 64 MiB. A client may ask for smaller chunks. |
| `bundles.upload_ttl` | duration | `24h` | An upload sending no chunk this long expires, and a failed one kept for retry; `1h..168h`. |
| `bundles.upload_max_age` | duration | `168h` | An upload not completed this long after its creation expires; at least `upload_ttl`, at most `720h`. |
| `bundles.max_uploads` | integer | `2` | The server's uploads not yet imported (failed ones included); `1..20`. |
| `bundles.max_bytes` | size | `100GiB` | The declared sizes of the server's uploads not yet imported; at least `max_size`. |

## tenants

The tenant lifecycle. File-only. See
[Deleting a tenant](administration/tenants-and-channels.md#deleting-a-tenant).

| Setting | Type | Default | Meaning |
| --- | --- | --- | --- |
| `tenants.min_suspended` | duration | `168h` | How long a tenant stays suspended before it may be deleted. |
| `tenants.min_suspended_floor` | duration | `24h` | The least `tenants.min_suspended` may be outside `profile: dev`. At least `1s`; never `0`. |

Outside `profile: dev`, `min_suspended` may not be below `min_suspended_floor`; in dev it may be `0`
(the floor is not applied there, but `0` or a negative floor is still refused). It may not be
negative. Lower the floor only on purpose, for a test or staging server that deletes tenants within
seconds (`min_suspended_floor: 1s`, `min_suspended: 1s`); below `24h`, every start warns, and
`tenant.delete` records the minimum applied. `deletable_at` follows `min_suspended`. The
process that takes the delete applies its own value (`kista admin tenant delete`, or the replica
that answers `DELETE /api/v1/tenants/{t}`), so `kista admin` and `kista serve` should share the
configuration.

## bootstrap

What a first start creates, so an install made from a template (the Azure recipe, the Marketplace
application) starts with its tenant. File-only. It is applied **once**: afterwards the API and the
console own what it made, and it never undoes an administrator's change.

**Whose section it is** ([spec 0051](https://github.com/hugr-lab/duckdb-extension-repository/blob/main/specs/0051-single-tenant/spec.md)):

- On a single-tenant server ([the server's flavour](#the-servers-flavour)) a section that names
  `channels`, an `issuer`, `grants`, `publisher_keys` or the tenant's fields is the server's
  tenant's. `tenant.name` may be left out; given, it must be that tenant, or the configuration is
  refused. The section is the same, and has the same digest, either way.
- A section without them (`versions`, `upstreams` and `credentials` alone) is the server's, on
  either flavour: applied, recorded without a tenant, and told at the server (the subject `server`),
  accepted and re-armed there. It has no tenant to adopt: `-adopt` changes nothing for it, and after
  `-rearm` its next apply makes what is absent without it.
- On a multi-tenant server a section that names a tenant's parts needs `tenant.name`.

```yaml
bootstrap:
  versions:                              # server-wide, as version add
    - version: v1.4.1
      kind: release
      c_apis: [v1.2.0]
  tenant:                                # the server's tenant on a single-tenant server: its name may be left out
    name: main
    display_name: Main
    audiences: [api://kista-main]        # as tenant audience add
    limits: { channels: 20 }             # optional, its own limit (spec 0038)
  channels:
    - name: prod
      kind: signed                       # signed (needs key) or passthrough
      versions: [v1.4.1]                 # added to the channel, never removed
      key: azure:kista-channel/<version> # a signer reference: the channel's first, active key
      hold: 24h                          # optional, as the API's hold (a Go duration; not the CLI's 2d): the channel's delay, 0 for none
      follows:                           # optional, as channel follow: tenant:<name> or upstream:<name>
        - { source: "tenant:main" }      # mode auto (the default) or manual
        - { source: "upstream:vendor", mode: manual }
      rules:                             # optional, as channel source: a name's source in the channel
        - { name: httpfs, source: "upstream:core", mode: auto }   # mode manual (the default) or auto
    - name: core
      kind: passthrough
      upstream: core                     # its one follow: the section's upstream or one the server has
  issuer:                                # optional, as issuer add
    name: entra
    url: https://login.microsoftonline.com/<tid>/v2.0
    required_claims: { tid: <tid> }
    roles_claim: roles
    client_claim: azp
    max_lifetime: 12h                    # also jwks_uri, algorithms, groups_claim
    console: { client_id: <id>, audience: api://kista-main }   # optional, as issuer console; also scopes, audience_parameter
  grants:                                # principals of that issuer, as grant add
    - { principal: "role:entra|kista-admin", verbs: [admin] }  # optional channel, extension, package_type
  publisher_keys:                        # optional, the tenant's, as tenant publisher-key add, whatever publishers.tenant_keys says
    - { public_key: "ssh-ed25519 AAAA… acl-ci", lifetime: 8760h }  # a Go duration from the apply; none: never expires
  credentials:                           # optional, the server's credential rows (not file entries), as credential add: needs upstreams.client_key
    - name: vendor
      prefix: https://repo.example.com/vendor/   # the one prefix its token is sent under (no prefixes, no kind)
      token_url: https://login.example.com/oauth2/token
      client_id: kista-mirror            # also scope, audience, allow_public
  upstreams:                             # optional, as upstream add (spec 0024): the server's, named by no channel
    - name: core
      kind: duckdb-core                  # duckdb-core, duckdb-community or repository
      platforms: [linux_amd64, linux_arm64]
      extensions: [ { name: httpfs } ]   # also versions, eager (spec 0032)
      visibility: public                 # default: private, whatever takes it; a passthrough channel's upstream is public
    - name: vendor
      kind: repository
      prefix: https://repo.example.com/vendor/prod
      keys: ["sha256:<fingerprint>"]     # pinned: one of them signs the source
      credential: vendor                 # optional: a file entry (upstreams.credentials), the section's row or one the server has
      mode: mirror                       # or pull-through, which a channel with a hold never asks
      fetch: eager                       # a mirror's: eager (default) or lazy (spec 0032), which a channel with a hold never asks either
      platforms: [linux_amd64]
      extensions: [ { name: acl } ]
      duckdb_versions: [v1.4.1]          # optional: its own matrix, each registered (the section's or the server's; a dev one for a repository upstream only); default the server's
```

- **Where it runs.** `kista serve` applies it as `system:bootstrap`, after migrations and before its
  listeners bind, so a replica serves only once the bootstrap is done. Replicas that start together
  apply it once: one holds the lease `kista/bootstrap`, and the others wait for its record, up to
  four minutes. `kista admin bootstrap` applies it as the OS user.
- **Check before any write.** Every object is compared with what exists. It is created when absent,
  left alone when the same, and refused when different; one refusal refuses the whole bootstrap.
  Nothing is written, and `serve` exits and lists the differences. Different means, for example:
  - another channel kind;
  - a channel whose keys do not include the section's key active;
  - a key that another channel or tenant holds (compared by fingerprint);
  - a channel key that is the server's client key (`upstreams.client_key`);
  - an issuer with any field different;
  - another console client;
  - another C API for a major a version already has;
  - a suspended or deleted tenant;
  - an upstream of the name the server holds whose spec differs (`its <field> differs: an upstream
    of the name exists on the server`);
  - a credential row of the name whose members differ (`its <member> differs: a credential row of
    the name exists on the server`);
  - a publisher key the tenant removed as stolen (with `take_back_since`) and did not add again
    since, while the removal's event is kept (`events.retention` only: `events.max_rows_per_tenant`
    never removes it);
  - a follow of another mode, a rule of another source or mode, another hold, and a passthrough
    channel that follows another upstream (what a channel takes, below);
  - a tenant or a channel to make whose name a later route at the server's root may take
    (`livez`, `v2`, `auth`, `oauth`, `login`, `assets`), and on a single-tenant server a channel to
    make that is named as a tenant (the section's own, or a deleted one's). A channel that exists
    is not checked again.

  A version's C APIs the server does not have yet are added (`add`).

  The check opens and probes the signers and fetches a new
  issuer's discovery document and JWKS. For an upstream, it makes the checks `upstream add` makes:
  - a source's `.well-known` is read, and one of the pinned keys must be in it;
  - the limits.

  A section's upstreams are the server's, made before the channels: they name no channel, and a
  channel names those it takes. One the server holds by the name is reused only when its spec is the
  section's: its kind, prefix, mode, fetch mode, visibility, credential and own DuckDB versions, and
  exactly the section's keys, platforms and allowlist (each name with the same versions and
  `eager`); a key, platform or name more or less is a difference, refused. Every upstream the
  section would make counts against `limits.ceilings.upstreams` with the server's when the section
  is planned (`the server would hold N upstreams`), one whose DuckDB versions the section itself
  registers too. A `credential` naming a file entry or one of the section's `credentials` is checked
  when the configuration loads (its prefixes and `allow_public`); another name, a row the server
  has, when the plan reads it.
- **Credential rows.** The section's `credentials` are the server's [credential
  rows](upstreams.md#credential-rows) (`credential <name>`), in the row's shape (one `prefix`, no
  `kind`), not file entries of `upstreams.credentials` (`prefixes`, `kind`). They are made through
  `credential add` as the bootstrap's actor (`system:bootstrap` in `serve`, the OS user in `kista
  admin bootstrap`) before the upstreams, so an upstream of the section may name one: its plan
  checks it without the row, which does not exist yet, and its add checks it again once the row is
  made; an upstream naming a row the server has is checked with that row. A row is checked as
  `credential add` checks it (its members, a name no file entry has, the client key,
  `egress.hosts`); one the server has with the section's members is `same`, one with other members
  is refused; a name an upstream names already is refused too, as the API refuses it (a row adopts
  no upstream); every row the section would make counts against `limits.ceilings.credentials` with
  the server's. A row holds no secret: its assertion is signed by the server's [client
  key](signing-keys.md#the-client-key), `upstreams.client_key`, and the section is refused at load
  without one. **A row is made once**: the section is applied once, so a credential changed in it
  later changes no row: `serve` logs that the section changed (`changed=credentials`) and starts,
  and the row stays as it was made. Change it with `kista admin credential set` or the API (`PUT
  /api/v1/credentials/{name}`; a prefix does not change: remove the row and add another), then take
  the section with `kista admin bootstrap -accept`.
- **Publisher keys.** The section's `publisher_keys` are the tenant's [publisher
  keys](publishing.md#publisher-keys) (`publisher-key <fingerprint>`), added after the grants as the
  bootstrap's actor (`system:bootstrap` in `serve`, the OS user in `kista admin bootstrap`) through
  `tenant publisher-key add`, whatever `publishers.tenant_keys` says: the bootstrap is the server's
  act. `lifetime` is a duration counted from the apply (`8760h`, a year; at least a minute), as
  every duration here and as `limits.ceilings.publisher_key_lifetime` bounds it; the CLI's `-expires
  365d` and the API's `expires_at` are theirs; without it the key never expires. A key the tenant
  holds is `same`, an expired one too (`expired <time>: not renewed; rotate it (a new key in the
  section)`): it never blocks an apply. Every key the section would add counts against
  `limits.ceilings.publisher_keys` with the tenant's, and its lifetime against
  `limits.ceilings.publisher_key_lifetime`, both in force when it is planned. **`-rearm` then
  `-adopt` adds again a key an administrator removed** (`removed <time> by <actor>; added again, …`,
  the newest removal), as it restores a revoked grant, but never one removed as stolen, with
  `take_back_since`, unless an administrator added it again since: the plan refuses it (`removed as
  stolen at <time>: take it out of the section`) as long as the tenant's `publisher.key.remove`
  event is kept (`events.retention` only: `events.max_rows_per_tenant` never removes it); take it
  out of the section.
- **What a channel takes.** Each is an item of the plan, checked as the command of the same purpose
  checks it and made through it:
  - a passthrough channel's `upstream` (`passthrough <channel> upstream:<name>`), its one follow: the
    section's upstream or one the server has, an eager or bundle-mode public `duckdb-core` upstream;
    made with the channel (as `channel create -kind passthrough -upstream`), or by `channel follow`
    in a channel that exists without a follow; refused when the channel follows another upstream;
  - a signed channel's `hold` (`hold <channel>`), as `channel hold`, up to the ceiling in force
    (`limits.ceilings.max_hold`, refused past it); a new channel's `0` plans nothing;
  - its `rules` (`rule <channel> <name>`), as `channel source <name> -set <source>`, `manual` unless
    `mode` says `auto`;
  - its `follows` (`follow <channel> <source>`), as `channel follow`, `auto` unless `mode` says
    `manual`.

  A source is `tenant:<name>` (the section's own tenant, or another, live) or `upstream:<name>` (the
  section's, or one the server has); the section's tenant and upstreams count as made, and a deleted
  tenant "was removed". A source whose names are of another package type than a channel that exists
  is refused, as the API refuses it. One that exists the same is `same`. One that is absent is made:
  a new channel's, or one removed or cleared since; a rule naming a removed source counts as none
  too, and the section's rule takes it over. A rule a follow wrote (mode `follow`) is taken over when
  it names the section's source, its mode alone changing; naming another source it differs (`its
  source differs (it is <source>, a follow's rule, …)`), since taking it over would stop serving the
  name. One that exists otherwise is refused (`its mode differs`, `its source differs`, `its hold
  differs`): the bootstrap never changes what an administrator set, except a hold an administrator
  cleared to none, which the store does not tell from none ever set (`-rearm` then `-adopt` sets the
  section's hold again). After the grants every hold is set first, so a rule's or a follow's first
  automatic placement waits for its channel's delay; then the rules, so the placement pass never lets
  a follow take a name a section's rule gives another source; then the follows.
- **The client key** is the server's setting `upstreams.client_key`, no tenant's: the section has
  no member for it, and a channel's `key` that is the same reference is refused (listed twice).
- **Existing tenants.** The bootstrap never creates anything in a tenant it did not make. Only
  `kista admin bootstrap -adopt` does. Server-wide DuckDB versions and C APIs are not a tenant's;
  a tenant's section makes its credential rows and upstreams, the server's, with the rest (in a
  tenant that exists, with `-adopt`). A server's section has no tenant: `-adopt` changes nothing for
  it.
  A tenant whose objects are all the same is just recorded.
- **Failures that pass.** A failure that may pass is tried again for up to four minutes, after which
  `serve` exits without binding:
  - a signer or an issuer that cannot be reached yet (on a first Azure install, a role assignment
    can take minutes to propagate);
  - an upstream's `.well-known` that cannot be reached: no connection, a timeout, a 5xx or 429.
    Any other answer (a 404 included) is a refusal, and so is a host name that does not resolve:
    egress answers it as it answers an address it refuses, so no tenant learns which internal names
    exist. DNS must work when kista starts;
  - the network;
  - a busy database.

  A host off `egress.hosts` is never one of these: its item is `refused` at once.

  The record is `pending` from before its first write. The next start goes on with the tenant it
  made, and creates only what is still absent.
- **Once.** The record (table `bootstrap`) keeps the applied section and its digest. The digest is
  taken with defaults filled in (a follow's mode, a rule's, an upstream's visibility), a hold and a
  publisher key's `lifetime` written as Go writes the duration (`24h0m0s`, `8760h0m0s`), and Azure
  and Cloud KMS key versions left out, so writing a default out, a duration otherwise (`1440m`), or a
  redeployment that renders a new key version, is no change. When the section changes later, nothing
  it made is changed:
  - `serve` logs one warning, naming the changed fields, and starts;
  - `kista admin bootstrap` exits `1`, naming the changed fields, until `-accept`.

  `-rearm` forgets the record. The tenant then exists, so the next apply needs `-adopt`, and it
  makes again whatever is absent, a grant revoked, a publisher key or a credential row removed since
  included.
- **A grant's `package_type`** (spec 0034) is optional: left out, a grant on an extension is of
  `duckdb_extension` and one without an extension of every type (`*`), as before. It is never filled
  in by the defaults and is left out of a grant's identity when it is that default, so a section
  applied before keeps its digest.
- **Validation at load**, against the settings of the configuration being loaded: a lowered
  ceiling, a narrowed `egress.hosts` or a removed `upstreams.client_key` can refuse a later start of
  a section applied long ago; edit the section to recover (then `kista admin bootstrap -accept` takes
  the edited one).
  What is checked:
  - a tenant's name where the section is a tenant's (above);
  - names, kinds, verbs, versions, C APIs and signer references are checked;
  - nothing is listed twice: a version, an audience, a channel or its version, a grant, a signer
    reference, an upstream, or a name within an upstream (two upstreams one channel follows may list
    one name, and two of them may take `*`: each is its own source, the follow set first taking the
    name);
  - an audience may be neither under `serve.public_url` nor a server audience;
  - the issuer passes the checks of `issuer add` (https, `max_lifetime` within 1m to 7d);
  - with `egress.hosts_enforce`, the issuer's URL and explicit `jwks_uri`, and each upstream's
    prefix or built-in host, are on `egress.hosts`;
  - grants name principals of the bootstrap's issuer only, and never `issuer:` (every account),
    `admin` to a client, or an extension group (the bootstrap makes none);
  - a grant's channel must be one of the section's channels;
  - the console's audience must be one of the tenant's;
  - an upstream passes `upstream add`'s checks of its fields:
    - name, kind, mode (mirror or pull-through), visibility, platforms, a prefix that is https on a
      port egress reaches, and pinned fingerprints;
    - the allowlist: at least one name for a mirror, canonical names (no alias), and `"*"` only on a pull-through upstream or a
      `repository` mirror whose source answers as a kista;
    - it names no channel (`channel` is an unknown key): the server's upstream fills the catalogue
      in no channel, and the channels that take it name it; any channel, of any tenant, may follow
      it later. Its visibility is `private` unless the section says `public`;
    - `fetch` is a mirror's, `eager` (the default) or `lazy`, and `eager` entries are a mirror's;
    - a credential naming one of `upstreams.credentials` or of the section's `credentials` covers
      the prefix and allows public releases when the upstream makes them; any other name is taken
      for a row the server has and checked so when the plan reads the upstream (a row written over
      the API or with `kista admin credential add` before the first start);
    - the ceilings (`limits.ceilings`): by default 100 upstreams on the server, 1,000 names, 100
      versions per name, 10 keys, and 20,000 cells per upstream counted from the
      DuckDB versions the section names (spec 0053 phase 4b: a matrix is the server's DuckDB
      versions; the apply counts every one registered);
  - a credential row passes `credential add`'s checks of its members (`name`, `token_url`,
    `client_id`, `scope`, `audience`, `prefix`: `token_url` https, or http to loopback in the dev
    profile with `egress.allow_loopback_http`; `prefix` https), is not named `client-key` nor as an entry of
    `upstreams.credentials` (one name space), and needs `upstreams.client_key`; with
    `egress.hosts_enforce`, its token endpoint's and prefix's hosts are on `egress.hosts`; at most
    `limits.ceilings.credentials` rows (100 by default);
  - a publisher key is an `ssh-ed25519` or `ecdsa-sha2-nistp256` line as `ssh-keygen` writes it, its
    fingerprint once; `lifetime` a duration from a minute (`365d` and a time are refused) up to
    `limits.ceilings.publisher_key_lifetime` (366 days by default); at most
    `limits.ceilings.publisher_keys` keys (100 by default);
  - what a channel takes, as the commands that set it check their arguments:
    - `upstream` is a passthrough channel's only. Naming one of the section's upstreams, that one is
      a `duckdb-core` mirror, not lazy, and public: a private one (the default) is refused, `a
      passthrough channel's upstream is public: add "visibility: public" to upstream <name>`. Another
      name is the server's, checked when the plan reads it;
    - `hold`, `follows` and `rules` are a signed channel's only; a hold is a duration as every other
      here is and as the API takes it (`24h`, `90m`, `0` for none; the CLI's `2d` is not one), whole
      seconds up to `limits.ceilings.max_hold` (90 days by default);
    - a source is `tenant:<name>` or `upstream:<name>`; `upstream-id:<id>`, a removed upstream,
      brings nothing and is refused; a mode is `auto` or `manual`; a rule's name is a canonical
      extension name;
    - a source is followed once in a channel, and a name has one rule there;
  - a console client at a server issuer's URL is refused, since a tenant's console does not sign in
    there (spec 0015). Such a tenant has no console client: its administrators use the API, or a
    server administrator uses the console.

**Upstreams.** A new mirror is due at once, so its first run starts when the upstream workers do,
on whichever replica takes it. A credential's token is first fetched by that run, and a failure
there shows in the run's status and events (spec 0009), not in the bootstrap. The bootstrap reads
each source's `.well-known` at startup, so a source must be reachable then: one at a private
address needs its CIDR in `egress.allow`, and a cluster that denies egress by default needs a policy
of its own that lets kista's pods reach the sources on 443, and DNS (the chart's NetworkPolicy
covers ingress only). A source that cannot be reached is tried again for four minutes; then `serve`
exits.
An upstream added to the section after the bootstrap was applied gets only the warning above: make
it with `kista admin upstream add` or the API, and a follow, a rule or a hold with `kista admin
channel follow`, `channel source` or `channel hold`. `-rearm` then `-adopt` would make them too, but
it also restores grants revoked since, and follows, rules and holds removed since, so run `-dry-run
-adopt` first.

It holds no secret: keys are signer references, issuers are public URLs, a credential row's
assertion is signed by the client key, and a publisher key is its public half. It does not record who
changed the configuration; the platform's control-plane log does (the Activity Log, the Kubernetes
audit log).

## A complete example

A production replica on PostgreSQL with a password from a file, keys in OpenBao, bodies in S3, TLS
terminated by a proxy, one server issuer and a JSON-lines event sink.

```yaml title="/etc/kista/kista.yaml"
profile: prod

store:
  kind: postgres
  # no password in the DSN; off loopback sslmode=verify-full is required
  dsn: postgres://kista@db.internal:5432/kista?sslmode=verify-full
  login: { kind: password, password_file: /run/secrets/kista-db-password }
  max_open_conns: 10
  migrate: auto                    # check, when a separate job runs kista admin migrate

rotation:
  min_trusted: 168h                # at least min_floor outside dev
  min_demoted: 168h
  min_floor: 24h                   # file-only: the least either minimum may be outside dev

tenants:
  min_suspended: 168h              # before a suspended tenant may be deleted; at least the floor outside dev
  min_suspended_floor: 24h         # the least min_suspended may be outside dev

signers:
  allow_file: false
  sources:
    - name: bao
      kind: vault
      allow: ["kista-"]            # key-name prefixes this source may use
      vault:
        address: https://bao.internal:8200
        mount: transit
        ca_file: /etc/kista/bao-ca.pem
        auth: { kind: kubernetes, role: kista, token_file: /var/run/secrets/kista/vault-token }
        software_keys: true        # required outside dev

blob:
  domains:
    - name: default                # the one domain
      kind: s3
      s3:
        endpoint: https://s3.eu-central-1.amazonaws.com
        bucket: acme-kista
        prefix: bodies/
        region: eu-central-1
        lookup: dns
        sse: s3
        access_key_file: /run/secrets/s3-access-key
        secret_key_file: /run/secrets/s3-secret-key
  spool_dir: /var/lib/kista/spool  # local to this replica
  max_body: 1GiB

serve:
  public_url: https://extensions.example.com
  listeners:
    - { addr: ":8443", scheme: https, behind_proxy: true }
  trusted_proxies: ["10.0.0.0/8"]
  resign: true                     # run the re-signer on this replica

egress:
  allow:
    - { cidr: "10.20.0.0/16", ports: [443] }   # a private IdP

auth:
  server_issuers:
    - name: ops
      url: https://idp.example.com/realms/ops
      required_claims: { azp: kista }
      roles_claim: realm_access.roles
  server_admins: ["role:ops|kista-admin"]

ui:
  environment: production
  server_clients:
    - { issuer: ops, client_id: kista-console }

events:
  retention: 720h
  sinks:
    - { name: audit, kind: jsonl, path: /var/log/kista/events.jsonl, tenants: ["*"], server: true }

gc:
  interval: 24h
```

## Validation

`kista serve` and `kista admin` validate the whole configuration before doing anything and report
every problem at once, joined by `;` (problems with `KISTA_` variables are reported first, on their
own):

```text
kista serve: config: store.dsn must not contain a password; use store.login; serve.trusted_proxies is required with a behind_proxy listener: without it every client looks like the proxy
```

`kista admin -config <file> check` is a quick way to validate a changed file before a restart: it
loads and validates the file and checks the schema without changing anything. (Other `kista admin`
commands open the store with `store.migrate`, so with `auto` a newer binary applies its migrations
first.) The rules worth knowing beyond the tables above:

- paths named in the file are absolute;
- every URL that kista calls is https, with http only on loopback under `profile: dev`;
- name fields follow the patterns shown, so they can appear in URLs and lease names unescaped;
- a list of blocks with a `kind` takes exactly the one block of that kind.
