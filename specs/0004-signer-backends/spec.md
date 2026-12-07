# Spec 0004: Signer backends: key sources for vaults and KMSs

- **Status**: implemented (phases 1-4: registry, contract, `file`, `vault`, `azurekv`, `awskms`, `gcpkms`)
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 3): the feed, the relay of documents, issuers' statements and attestation keys are removed: the purpose `attestation-signing` goes: a cloud key tagged or labelled with it opens for no role; `channel-signing` and `client-assertion` remain.
- **Date**: 2026-10-07
- **Author**: vgsml, Claude

## Summary

A channel key's private half lives in a vault or KMS. kista signs through it and never holds the
key. This spec makes the key store pluggable:

- **Named key sources in config.** A signer reference names a source and a key inside it:
  `<source>:<key>`. A reference never carries a host. The administrator configures where each
  source points, and a reference only picks one.
- **Backends behind spec 0002's `Signer` interface:**
  - `file` (exists; development);
  - `vault`: HashiCorp Vault and OpenBao Transit;
  - `azurekv`: Azure Key Vault and Managed HSM;
  - `awskms`: AWS KMS;
  - `gcpkms`: Google Cloud KMS.

  PKCS#11 hardware HSMs come later through the same interface. Kubernetes Secrets are file keys,
  not a backend.
- **The same contract on every backend.**
  - The key is RSA-2048 with `e = 65537`, can only sign, and is neither exportable nor imported.
  - Its version is pinned, and it carries a purpose marker where the backend supports one.
  - It is proven by a probe signature when added, and every signature it makes is checked:
    against the public key and against the key identity the backend reports back.
  - Credentials come only from the platform. Errors carry codes, never bodies.

Delivery is phased, one PR per step:
1. the source registry, the contract, `file`, `vault` (Vault and OpenBao), and `kista admin key
   check`;
2. `azurekv`;
3. `awskms`;
4. `gcpkms`.

Each phase has its own three review passes. The spec becomes `implemented` after phase 4.

The design follows tresor-server's key and material backends (its specs 007, 008 and 012). kista
reuses the design only: tresor-server is under BUSL-1.1, and none of its code is copied.

## Problem

Spec 0003 stores keys by reference, but only `file:` resolves. Production keys must live where each
deployment keeps its keys:
- Azure Key Vault on the Azure Marketplace;
- AWS KMS or Google Cloud KMS on those clouds;
- Vault or OpenBao on Kubernetes, in sovereign clouds and on air-gapped sites.

kista must never depend on one of them.

## Design

### Key sources and references

```yaml
signers:                          # the whole block is file-only (no KISTA_* overrides)
  allow_file: false
  file_dir: /etc/kista/keys
  sources:
    - name: bao                   # [a-z][a-z0-9-]{0,15}; reserved: file, vault, azurekv, awskms,
      kind: vault                 #   gcpkms, pkcs11, http, https, arn, projects
      vault:
        address: https://bao.internal:8200
        namespace: ""             # Vault Enterprise / OpenBao namespaces
        mount: transit
        ca_file: /etc/kista/bao-ca.pem
        auth: { kind: kubernetes, role: kista, token_file: /var/run/secrets/kista/vault-token }
        software_keys: true       # required acknowledgment: Transit keys are software keys
      allow: ["ext-"]             # key-name prefixes; "*" = any; empty = none
      max_concurrency: 4
    - name: prod
      kind: azurekv
      azurekv: { vault: kista-prod, cloud: public }    # or managed_hsm: kista-hsm; cloud: public|china|usgov
      identity: { kind: workload, client_id: "…", tenant_id: "…" }
      allow: ["ext-"]
    - name: aws
      kind: awskms
      awskms: { region: eu-central-1, account: "123456789012", role_arn: "", allow_multi_region: false }
      identity: { kind: pod_identity }                 # pod_identity | irsa | imds | ecs
      allow: ["1234abcd-12ab-34cd-56ef-1234567890ab"]  # key ids; "*" = any (with the purpose tag)
    - name: gcp
      kind: gcpkms
      gcpkms: { key_ring: projects/p/locations/europe-west4/keyRings/kista }
      allow: ["ext-"]
```

**Config validation (static; kista starts even when a source is unreachable):**
- each source has exactly one kind block, matching `kind`;
- names are unique, lowercase and not reserved;
- `allow` is not empty;
- `vault` sources set `software_keys: true` outside dev, which is logged at every start.

**References.** The source name runs up to the first `:`. The rest goes to that kind's parser:

| Kind | Reference | Key name rule | Version rule | Resolves to |
| --- | --- | --- | --- | --- |
| `file` (built in) | `file:<name>` | one path element | the file | `<file_dir>/<name>` (spec 0003) |
| `vault` | `<src>:<key>:v<N>` | `[A-Za-z0-9_-]{1,128}` | `N ≥ 1`, no leading zeros (`v0` would mean "latest") | `POST /v1/<mount>/sign/<key>/sha2-256`, `key_version = N` |
| `azurekv` | `<src>:<name>/<version>` | `[0-9A-Za-z-]{1,127}`, matched lowercased | `[0-9a-f]{32}` (empty would mean "latest") | `https://<vault>.vault.<cloud suffix>/keys/<name>/<version>`, or `https://<hsm>.managedhsm.<cloud suffix>/…` |
| `awskms` | `<src>:<key-id>` | a UUID, or `mrk-<32 hex>` only with `allow_multi_region` | the key id (asymmetric key material never rotates) | `arn:<partition from region>:kms:<region>:<account>:key/<key-id>` |
| `gcpkms` | `<src>:<key>/<version>` | `[A-Za-z0-9_-]{1,63}` | `N ≥ 1` | `<key_ring>/cryptoKeys/<key>/cryptoKeyVersions/<N>` |

- **Where requests go.** Hosts, accounts, regions, key rings, mounts and namespaces come only from
  config. URLs and ARNs are built from parsed parts, never from reference text.
- **What a source may use.** `allow` holds plain string prefixes, matched after the key name passes
  its rule, so `ext-` admits `ext-a` but no name with a separator. AWS key ids carry no meaning, so
  AWS allows listed ids, or `*` together with the purpose tag. Aliases are refused because they can
  be retargeted.
- **A renamed or removed source** leaves its references unresolvable. They fail closed and never
  fall back to another source. `OpenSigner` (spec 0003) also catches a source re-pointed at another
  key: the public key and fingerprint must match the stored row.
- `ID()` returns the reference (`<source>:<key>`) for every backend, never a path or a URL.
- The `file:` references stored under spec 0003 keep working through the built-in `file` source.

### Common contract

A source-independent wrapper (`keysource.Open`) checks every backend:

- **At open.**
  - The public key comes from the backend and is RSA, 2048 bits, `e = 65537`.
  - The backend's metadata shows the key:
    - enabled and inside its validity window;
    - usable for signing only;
    - not exportable, not imported or external;
    - at the pinned version;
    - carrying the purpose marker `kista-purpose = channel-signing`, where the backend has tags or
      labels (Azure tag, AWS tag, GCP label on the CryptoKey).

  Anything that cannot be confirmed fails closed.
- **Re-checked later.** Some properties can change after open: Vault `exportable` can be switched
  on, Azure `key_ops` can be updated, an AWS key can be disabled.
  - Before a sign, the metadata is re-read if the last check is older than `recheck` (default and
    maximum 10 minutes). Only one re-check runs at a time.
  - Spec 0003's `OpenSigner` opens a key afresh, with every check, whenever a cached signer is
    revalidated. A key that no longer passes stops signing. The deployment's policy grants kista no
  right to change keys, and the documentation lists the audit alerts to set (CloudTrail, Azure
  Activity Log, Vault audit).
- **On every `Sign`:**
  - the 32-byte body hash goes out as a precomputed SHA-256 digest;
  - the result must be 256 bytes and verify against the public key from open;
  - **the backend's answer must name the pinned key**:
    - Azure: `kid`, the host and name matched case-insensitively, the version exactly;
    - AWS: `KeyId` equals the built ARN;
    - GCP: `name` equals the version resource, and the CRC32C fields check;
    - Vault: `key_version` equals N, and the `vault:v<N>:` prefix agrees.
- **Calls.**
  - Every call has a timeout (`timeout`, default 10 s, 1-60 s) and at most 3 attempts in total,
    counting the SDK's own retries, a re-login after a `403` and the GCP CRC retry. Throttling uses
    bounded backoff.
  - Each source has a concurrency limit (`max_concurrency`, default 4), for opens and signs.
  - Signing happens once per (body hash, key), when a release is made (spec 0006), and the
    signature is stored. No request path triggers KMS calls.
- **Errors** are mapped at the package boundary to the backend's code and request id: HTTP status
  plus Azure error code, the AWS error code, the gRPC or REST status, the Vault status. They never
  include response bodies, principals, tokens or key material, and raw SDK errors are never
  wrapped. Authentication failures become one fixed message per backend. A test scans error
  strings and logs for planted values.
- **Readiness** (deferred: `health_key` is accepted and not yet read; `/readyz` checks the store).
  - Each source registers a health check. It reads an optional `health_key`'s metadata, or reports
    the last open or sign outcome. It never signs, runs at most once per 60 s, and is single-flight.
  - `/readyz` (spec 0006) reports a boolean. Source names, hosts and codes go to admin endpoints and
    metrics.
  - A source that is down makes signing and `key add` fail. Serving and `.well-known` keep working,
    because they use stored public keys.
- **Metrics labels** for later telemetry: `source`, `kind`, `op`, `code`, and latency.
- **Known answer.** Every backend's contract test compares a signature with
  `rsa.SignPKCS1v15(key, crypto.SHA256, digest)` over the same digest. This is what DuckDB checks.

### Protection tiers

| Kind | Default outside dev | Notes |
| --- | --- | --- |
| `azurekv` | `RSA-HSM` only (`require_hsm: true`) | needs a Premium vault or a Managed HSM |
| `gcpkms` | protection level `HSM` or `HSM_SINGLE_TENANT` (`require_hsm: true`) | `SOFTWARE`, `EXTERNAL` and `EXTERNAL_VPC` are refused unless allowed |
| `awskms` | `Origin = AWS_KMS` | all AWS_KMS keys are HSM-backed; `EXTERNAL` (imported) and external key stores are refused |
| `vault` | software keys, with the explicit `software_keys: true` | Transit keys live in Vault's barrier |
| `file` | dev or `allow_file` | spec 0003 |

### Backends

**`vault`: HashiCorp Vault and OpenBao Transit.** A thin HTTP client (`internal/vaultapi`), with no
SDK.

*Key checks.* `GET /v1/<mount>/keys/<key>` must show:
- `type = rsa-2048`, `supports_signing`;
- `exportable = false`, `allow_plaintext_backup = false`;
- `imported_key = false`, reported explicitly: a server that does not report it cannot confirm
  non-imported material. OpenBao's `soft_deleted` must be false;
- `min_encryption_version ≤ N ≤ latest_version`, with N listed under `keys` (so
  `N ≥ min_decryption_version`). Signing is gated by `min_encryption_version`.

The public key is `keys["N"].public_key`.

*Signing only, by policy.* RSA Transit keys always report encryption support, so metadata cannot
prove "signing only". At open and at every re-check, kista calls `POST /v1/sys/capabilities-self`:
- the key itself (`<mount>/keys/<key>`) must answer exactly `["read"]`;
- every other path must answer exactly `["deny"]`:
  - `encrypt`, `decrypt`, `rewrap`, `datakey/plaintext`, `datakey/wrapped`;
  - `backup`, `restore`;
  - `keys/<key>/config`, `/rotate`, `/trim`;
  - `export/{encryption-key,signing-key,hmac-key}/<key>`, with `/<N>` and `/latest`.

A path missing from the answer, or an unexpected value, fails closed.

It needs only `read` on `<mount>/keys/<key>`, `update` on `<mount>/sign/<key>/sha2-256`, and
`update` on `sys/capabilities-self`, which Vault's `default` policy also grants.

*Signing.* `POST /v1/<mount>/sign/<key>/sha2-256` with:
- `input`: the base64 digest;
- `prehashed = true`;
- `signature_algorithm = pkcs1v15`;
- `key_version = N`.

Vault and OpenBao then run `rsa.SignPKCS1v15(…, crypto.SHA256, digest)`. The `/sha2-256` path
algorithm must never be `none`, which would drop the DigestInfo.

*Auth.* There is no AppRole and no static token in config, and `VAULT_*` / `BAO_*` environment
variables are ignored.
- `kubernetes`: a projected service-account token with a dedicated audience bound on the Vault role.
  Never the default token, whose audience is the Kubernetes API.
- `jwt`: a projected token file.
- `token_file`: Vault Agent.

Token files must be mode `0600` and are re-read on expiry. A token is renewed lazily, on the first
request after 2/3 of its lease, and the old one keeps working until it expires if re-login fails. A
`403` triggers one re-login. There is no background goroutine to stop.

*Transport.* HTTPS with TLS 1.2 or later, `ca_file` for a private CA, and no option to skip
verification. Plain HTTP only on loopback with `profile: dev` (a Vault Agent sidecar). Redirects are
never followed. At most 3 attempts.

**`azurekv`: Azure Key Vault and Managed HSM** (azkeys; Azure dependencies are already in go.mod).

*Key checks.*
- `RSA-HSM` (or `RSA` when `require_hsm: false`), 2048 bits;
- `attributes.enabled`, `nbf`/`exp`;
- `key_ops` is `sign` (and optionally `verify`) only;
- `attributes.exportable = false`, no `release_policy`;
- the purpose tag.

*Signing.* `Sign` with `RS256` over the digest. The service applies PKCS#1 v1.5 with SHA-256
DigestInfo.

*Clouds.*

| `cloud` | Vault suffix | Managed HSM suffix | Authority |
| --- | --- | --- | --- |
| `public` | `.vault.azure.net` | `.managedhsm.azure.net` | public |
| `china` | `.vault.azure.cn` | `.managedhsm.azure.cn` (to confirm) | China |
| `usgov` | `.vault.usgovcloudapi.net` | `.managedhsm.usgovcloudapi.net` (to confirm) | US Gov |

The authority host comes from `cloud`. The SDK ignores `AZURE_AUTHORITY_HOST` when the cloud is set,
which kista always does; AKS workload identity sets the variable, so it is not refused.
Challenge-resource verification stays on.

*Identity.* Per source:
- `managed`, with an optional client id;
- `workload`, which needs the federated token file and tenant id;
- `default`, dev only.

- **Refused outside dev:**
  - `AZURE_CLIENT_SECRET` and the certificate and username/password variables;
  - `AZURE_POD_IDENTITY_AUTHORITY_HOST` and `AZURE_REGIONAL_AUTHORITY_NAME`, which move token
    requests;
  - `AZURE_SDK_GO_LOGGING`, which would log request URLs and headers.
- **Allowed:** the platform's managed-identity endpoint variables. Container Apps, App Service, Arc
  and Service Fabric set them: `IDENTITY_ENDPOINT`, `IDENTITY_HEADER`, `MSI_ENDPOINT`,
  `IMDS_ENDPOINT` and `IDENTITY_SERVER_THUMBPRINT`.
- **Workload identity** needs `client_id` and `tenant_id` in config, so the identity never comes
  from `AZURE_CLIENT_ID` / `AZURE_TENANT_ID`.
- **The Entra database login** (spec 0003) uses `azure.identity` with `azure.cloud`.
- **Errors** keep the HTTP status, an Azure error code only if it is a plain PascalCase word, and
  `x-ms-request-id` only if it is a GUID. Both come from the server, so anything else becomes `?`.
- **Imported (BYOK) keys** cannot be detected: Key Vault does not report imported material. The
  mitigations are:
  - the custom role grants no `keys/import/action`;
  - the purpose tag is set by whoever creates the key;
  - an Activity Log alert on key create and import.

*Least privilege.*
- **Vault:** the RBAC permission model, and a custom role whose **dataActions** are
  `Microsoft.KeyVault/vaults/keys/read` and `…/keys/sign/action`, assigned per key. The tag is read
  with the key.
- **Managed HSM:** local RBAC, a custom role with `Microsoft.KeyVault/managedHsm/keys/read/action`
  and `…/keys/sign/action`, scoped to `/keys/<name>`.
- Purge protection is a deployment requirement.

**`awskms`: AWS KMS** (aws-sdk-go-v2 `kms`, `config`, `credentials/stscreds`).

*Key checks.* `DescribeKey`:
- `KeySpec = RSA_2048`, `KeyUsage = SIGN_VERIFY`, `KeyState = Enabled`;
- `Origin = AWS_KMS`;
- `MultiRegion` only with `allow_multi_region`;
- `AWSAccountId` and region equal the config.

`ListResourceTags` must show the purpose tag. `GetPublicKey` gives the DER SPKI, and its `KeyUsage`
and `SigningAlgorithms` are checked.

*Signing.* `Sign` with `MessageType = DIGEST` and `SigningAlgorithm = RSASSA_PKCS1_V1_5_SHA_256`.
The response `KeyId` must equal the ARN.

*Credentials.* Built from `identity.kind`, not the default chain:

| `identity.kind` | Provider |
| --- | --- |
| `pod_identity` | the container-credentials endpoint; only the link-local EKS Pod Identity address is accepted |
| `irsa` | web identity token file plus role |
| `imds` | IMDSv2 only |
| `ecs` | the task role |

Optionally, `role_arn` adds STS AssumeRole for cross-account keys. Static keys, the steering
variables, `endpoint_url` and the partition are as the phase 3 details below say.

*Least privilege.* `kms:Sign`, `kms:GetPublicKey`, `kms:DescribeKey` and `kms:ListResourceTags` on
the key.

*Phase 3 details* (2026-10-12, settled before the code, and reviewed). They replace the paragraph
above where the two differ.
- **Config.**
  - `awskms: { region, account, role_arn, allow_multi_region, fips, endpoint_url }`.
  - `region` matches `^[a-z]{2,4}(-[a-z]+)+-\d{1,2}$`. `account` is 12 digits.
  - `role_arn` (optional) is an IAM role ARN in the region's partition, for an `AssumeRole` after
    the identity.
  - `fips: true` uses the FIPS endpoints of KMS, and of STS in the `us-` regions, the only ones
    where STS has them. It is refused in a partition without FIPS endpoints, and with
    `endpoint_url`.
  - `endpoint_url` only with `profile: dev`, a loopback host and `identity.kind: static`: the moto
    emulator, which never receives a platform's token.
  - `identity.kind` is `pod_identity`, `irsa`, `imds`, `ecs`, or `static` (dev only).
    - `irsa` needs `identity.role_arn`, the role the ServiceAccount is bound to. `AWS_ROLE_ARN`
      must equal it, so whoever edits the ServiceAccount's annotation cannot change kista's
      identity, as Azure's workload identity takes its ids from config.
    - `static` reads `identity.access_key_file` and `identity.secret_key_file`, mode `0600` or
      narrower, re-read at every retrieval.
  - `allow` lists key ids (and `mrk-` ids, with `allow_multi_region`), or `*`, which the purpose
    tag then guards.
- **The partition** comes from the region's prefix: `cn-` gives `aws-cn`, `us-gov-` gives
  `aws-us-gov`, `us-iso-` gives `aws-iso`, `us-isob-` gives `aws-iso-b`, `eu-isoe-` gives
  `aws-iso-e`, `us-isof-` gives `aws-iso-f`, `eusc-` gives `aws-eusc`, anything else `aws`.
  - A test compares the table with the pinned SDK's `partitions.json`, so a new partition fails
    the build, not a deployment.
  - `DescribeKey`'s `Arn` must equal the ARN built from it, so a wrong guess fails closed.
- **Credentials** (`internal/cloud/aws`) come from the platform's own variables, which EKS, ECS
  and EC2 set. They are not steering variables: kista reads them, and a value outside the Accepted
  column is an error at startup.

  | `identity.kind` | Read | Accepted |
  | --- | --- | --- |
  | `pod_identity` | `AWS_CONTAINER_CREDENTIALS_FULL_URI` and `AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE` | the URI is `http://169.254.170.23/v1/credentials` or `http://[fd00:ec2::23]/v1/credentials`; the token file is re-read for every retrieval |
  | `ecs` (EC2, Fargate, ECS Anywhere) | `AWS_CONTAINER_CREDENTIALS_RELATIVE_URI` | it starts with `/`, has no `//`, `@`, `\`, `?`, `#`, `%` or `..`, and the URL built on `http://169.254.170.2` has exactly that host, no user and no port |
  | `irsa` | `AWS_ROLE_ARN` and `AWS_WEB_IDENTITY_TOKEN_FILE` | the role equals `identity.role_arn`; STS `AssumeRoleWithWebIdentity` in the region |
  | `imds` | nothing | IMDSv2 at `http://169.254.169.254`, with the client enabled and no fallback to v1, all set explicitly (the IMDS client otherwise reads `AWS_EC2_METADATA_*`). IPv6-only instances are not supported yet |

  - The platform's token files live in Kubernetes projected volumes: a symlink into a timestamped
    directory, with the mode the volume sets. They are read following the link, as a regular file
    of at most 64 KiB, at every retrieval. An empty token is refused. Only `static` key files must
    be private regular files that are not links.
  - `role_arn` then adds STS `AssumeRole`, with session name `kista`.
  - Credentials are cached by the SDK's cache. It refreshes them five minutes (jittered) before
    they expire.
  - With `imds`, `AWS_EC2_METADATA_DISABLED=true` is refused outside dev.
  - STS and KMS are reached in the configured region, through a client that:
    - ignores proxies from the environment;
    - requires TLS 1.2;
    - follows no redirect.
  - `LoadDefaultConfig` is never called, and no shared file is read.
  - Outside dev, kista still refuses to start when a steering variable is set. kista would not use
    it, but an operator who set one expects it to apply:
    - `AWS_ACCESS_KEY_ID`, `AWS_ACCESS_KEY`, `AWS_SECRET_ACCESS_KEY`, `AWS_SECRET_KEY`,
      `AWS_SESSION_TOKEN`, `AWS_CONTAINER_AUTHORIZATION_TOKEN`;
    - `AWS_PROFILE`, `AWS_CONFIG_FILE`, `AWS_SHARED_CREDENTIALS_FILE`, `AWS_CA_BUNDLE`;
    - `AWS_EC2_METADATA_SERVICE_ENDPOINT` and `AWS_EC2_METADATA_SERVICE_ENDPOINT_MODE`;
    - `AWS_USE_FIPS_ENDPOINT` and `AWS_USE_DUALSTACK_ENDPOINT` (`fips` is in config);
    - `AWS_ENDPOINT_URL` and every `AWS_ENDPOINT_URL_*`.

    `AWS_REGION`, `AWS_DEFAULT_REGION`, `AWS_STS_REGIONAL_ENDPOINTS` and `AWS_ROLE_SESSION_NAME`,
    which platforms set, are ignored.
- **The account.**
  - `ListResourceTags` does not work across accounts. A key in another account is therefore
    reached only through `role_arn` into that account; otherwise its tag cannot be read, and it is
    refused.
- **Calls.** At most 3 attempts, through the SDK's retryer. An error keeps the AWS error code (a
  plain word) and the request id (a UUID), and nothing else. Any other failure (no answer, no
  credentials) is one fixed message.
- **The emulator.** moto 5.1.22 signs `RSA_2048` keys, but ignores `MessageType = DIGEST`: it
  hashes the digest again, so its signatures fail the known answer. CI runs moto for the metadata,
  the tags, `GetPublicKey` and the sign call. There, the contract must refuse moto's signature as
  one that does not verify. The known answer runs against a fake of the KMS operations, and against
  real AWS in the `live` tests.

**`gcpkms`: Google Cloud KMS over REST** (`golang.org/x/oauth2/google` for credentials; no gRPC SDK).

*Key checks.*
- `GET …/cryptoKeyVersions/N`: `algorithm = RSA_SIGN_PKCS1_2048_SHA256`, `state = ENABLED`, the
  protection level per the tier, an empty `import_job`, `trusted_wrapping_enabled = false`.
- `GET …/cryptoKeys/<key>`: the purpose label.
- `getPublicKey`: `pem`, checked against `pem_crc32c`.

*Signing.* `POST …:asymmetricSign` with `digest.sha256` and `digestCrc32c`. Checked in the response:
- `verifiedDigestCrc32c`;
- `signatureCrc32c` against the signature;
- `name` equals the version;
- `protectionLevel`.

*Credentials.* Application Default Credentials from the metadata server (GKE workload identity), or
an `external_account` file (federation from AKS or EKS). kista refuses:
- `service_account` key files, unless allowed in dev;
- `authorized_user` (gcloud logins);
- executable credential sources;
- token or impersonation URLs outside `googleapis.com`;
- `GCE_METADATA_HOST`, `GCE_METADATA_IP`, `GCE_METADATA_ROOT`, and a foreign
  `GOOGLE_CLOUD_UNIVERSE_DOMAIN`.

The endpoint is pinned to `cloudkms.googleapis.com`.

*Least privilege.* A custom role with:
- `cloudkms.cryptoKeyVersions.useToSign`;
- `cloudkms.cryptoKeyVersions.viewPublicKey`;
- `cloudkms.cryptoKeyVersions.get`;
- `cloudkms.cryptoKeys.get`.

`roles/cloudkms.signer` alone is not enough.

*Phase 4 details* (2026-10-14, settled before the code). They replace the paragraphs above where
the two differ.
- **Config.**
  - `gcpkms: { key_ring, principal, require_hsm, credentials_file, endpoint_url }`, with
    `principal` described below.
  - `key_ring` is `projects/<project>/locations/<location>/keyRings/<ring>`. The project, location
    and ring ids follow GCP's id rules.
  - `require_hsm` defaults to true in every profile: protection level `HSM`, or `HSM_SINGLE_TENANT` where
    the API reports it. `false`, dev only, also takes `SOFTWARE`. `EXTERNAL` and `EXTERNAL_VPC` are
    always refused.
  - `credentials_file` is absent for the metadata server: GKE Workload Identity, or a GCE service
    account. Otherwise it names an `external_account` file (workload identity federation, for
    kista outside GCP), or, in dev only, a `service_account` key file.
  - `endpoint_url` is allowed only with `profile: dev`, on a loopback host, and without
    `credentials_file`: the tests' fake.
- **References** are `<source>:<key>/<version>`: a key id (`[A-Za-z0-9_-]{1,63}`) and a version
  number (`[1-9][0-9]{0,9}`). The allow list matches key-id prefixes, as for Vault.
- **Key checks.**
  - `GET <version>`:
    - `name` is the version's own resource name;
    - `state = ENABLED`;
    - `algorithm = RSA_SIGN_PKCS1_2048_SHA256`;
    - the protection level as above;
    - no `importJob` (imported material is refused);
    - no `externalProtectionLevelOptions`.
  - `GET <key>`: `purpose = ASYMMETRIC_SIGN`, and the label `kista-purpose` with the role (labels
    take only lowercase, so `channel-signing` and `attestation-signing` fit).
  - `GET <version>/publicKey`:
    - `name` is the version;
    - `pemCrc32c` matches the PEM (CRC32C);
    - the PEM is an RSA public key.
- **Signing.** `POST <version>:asymmetricSign` with `digest.sha256` and `digestCrc32c`. The answer
  must have:
  - `verifiedDigestCrc32c: true`;
  - `signatureCrc32c` matching the signature;
  - `name` equal to the version;
  - the protection level as above.

  A CRC mismatch is retried once, as Google advises, and then refused.
- **The principal.** `gcpkms.principal` is the service account email kista acts as, and is
  required outside dev. It binds kista's identity to config, as `irsa`'s role does on AWS.
  - With the metadata server, kista reads `instance/service-accounts/default/email` before every
    token it fetches. It refuses to sign or store unless the email equals `principal`. On GKE
    without Workload Identity, or in a `hostNetwork` pod, the metadata server would otherwise hand
    out the node's account.
  - On GKE the Kubernetes ServiceAccount is bound to a Google service account (the
    `iam.gke.io/gcp-service-account` annotation). Workload Identity's direct principal access,
    without a Google service account, answers `<project>.svc.id.goog`, which is not a principal:
    it is not supported.
  - With an `external_account` file, the file must impersonate exactly that account.
- **Credentials** (`internal/cloud/gcp`):
  - **Metadata server.** kista asks the server itself, at its fixed address
    (`http://169.254.169.254/computeMetadata/v1/instance/service-accounts/default/…`, with
    `Metadata-Flavor: Google`). The answer must carry `Metadata-Flavor: Google` too, and is read up
    to 64 KiB. IPv6-only GCE is not supported yet.
  - **`external_account` file.** kista parses it strictly: an unknown key is refused. It builds the
    token source from the parsed parts, through `externalaccount.SubjectTokenSupplier`, so the
    library opens no file and makes no request except to STS and IAM Credentials. The file must
    have:
    - `type` exactly `external_account`;
    - an `audience` of a workload identity pool provider,
      `//iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>`;
    - `subject_token_type = urn:ietf:params:oauth:token-type:jwt`;
    - `token_url = https://sts.googleapis.com/v1/token`;
    - `service_account_impersonation_url` exactly
      `https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/<principal>:generateAccessToken`
      (required outside dev), with a token lifetime, if any, of 600 to 3600 s;
    - `universe_domain` absent or `googleapis.com`; `token_info_url` absent or STS's introspect URL.
    - `credential_source` a `file` only, with `format` absent, `text`, or `json` with a field name.
      This is a Kubernetes projected ServiceAccount token whose audience is the provider: AKS, EKS,
      or any cluster with an OIDC issuer. It is read through its symlink at every exchange.
    - `aws1` and `url` sources are refused. On EKS and AKS they answer with the node's identity
      (EC2's instance role, Azure's VM identity), which every pod on the node shares. `executable`
      and `certificate` are refused too.
    - Workforce pools, `client_id`, `client_secret`, `workforce_pool_user_project` and
      `quota_project_id` are refused.
    - The file itself must be a regular file that nobody else may write, owned by root (a
      ConfigMap's projection, whose symlink is followed) or by kista's user.
  - **`authorized_user`**, `external_account_authorized_user`, `impersonated_service_account` and
    `gdch_service_account` files are always refused. A `service_account` key file is allowed in dev
    only, with `token_uri = https://oauth2.googleapis.com/token`.
  - **`endpoint_url`** (dev, loopback) goes with no credentials file. Requests to the fake carry a
    fixed test token, and no credential is loaded, so no real token ever reaches it.
  - **Steering variables.** Outside dev, kista refuses to start when any of these is set:
    - `GOOGLE_APPLICATION_CREDENTIALS`, `GCE_METADATA_HOST`, `GCE_METADATA_IP`,
      `GCE_METADATA_ROOT`;
    - `STORAGE_EMULATOR_HOST`, `GOOGLE_API_USE_CLIENT_CERTIFICATE`, `GOOGLE_API_USE_MTLS_ENDPOINT`;
    - `GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES`, `CLOUDSDK_CONFIG`;
    - a `GOOGLE_CLOUD_UNIVERSE_DOMAIN` other than `googleapis.com`.

    `GOOGLE_CLOUD_PROJECT` is ignored.
  - **Scope.** Tokens are asked for with `https://www.googleapis.com/auth/cloud-platform`: IAM is
    the limit, not scopes. A GCE VM needs that access scope.
  - **Refresh.** Tokens are cached and refreshed 225 s before they expire, since the metadata
    server itself hands out a cached token until about 5 minutes are left.
  - **The client.** The token source keeps a never-cancelled context carrying kista's client.
    That client ignores proxies from the environment, follows no redirect, and requires TLS 1.2
    for https. The link-local metadata address is the only plain-http request, and no Google token
    is ever sent over http.
  - Requests go to `https://cloudkms.googleapis.com/v1/` only. Regional and REP endpoints are not
    supported yet.
- **More key checks.**
  - The CryptoKey has `importOnly` false.
  - `getPublicKey` answers with the version's `algorithm` and `protectionLevel`.
  - Names are compared exactly. `key_ring` names the project by its id, which KMS echoes.
  - int64 fields (`pemCrc32c`, `digestCrc32c`, `signatureCrc32c`) are JSON strings, and the fake
    sends them so.
- **Calls.** At most 3 attempts, on `429` and `5xx`, with bounded backoff. An error keeps the HTTP
  status and Google's `status` word (`PERMISSION_DENIED`), and nothing else.
- **Tests.** There is no Cloud KMS emulator. An `httptest` fake speaks the REST shapes, and the
  contract suite and the known answer run against it. The live tests (`-tags live`, run by
  `deploy/gcp/live.sh`) sign with real HSM keys in a project that `deploy/gcp/up.sh` creates and
  `deploy/gcp/down.sh` deletes, with a token of the principal got by impersonation. In GitHub
  Actions (`gcp-live.yml`) they run through kista's own `external_account` path, with GitHub's
  OIDC token as the file source. The metadata server is covered by fakes only.

**Kubernetes Secrets** hold the private key itself. One is mounted into `signers.file_dir` and used
as a `file` key, under the development-or-opt-in rule.

**PKCS#11** is a later backend behind the same interface.

### Package layout

```text
internal/signer               the Signer interface, CheckSignature, errors, the file signer (a leaf package)
internal/keysource            source config, reference parsing, the registry (implements keys.Opener),
                              the common contract wrapper, health checks
internal/keysource/vault      + internal/vaultapi (thin HTTP client, auth, renewal)
internal/keysource/azurekv
internal/keysource/awskms     (build tag kista_no_aws leaves it out)
internal/keysource/gcpkms     (build tag kista_no_gcp leaves it out)
internal/cloud/{azure,aws,gcp}   hardened credential construction
```

The build tags `kista_no_aws` and `kista_no_gcp` are not implemented yet: every build includes
`awskms`.

`app.Credential` (spec 0003, the Entra database login) moves to `internal/cloud/azure`. The database
login keeps the global `azure.identity`, and key sources have their own `identity`.

### `kista admin key check`

`kista admin key check -signer <ref>` runs open, the contract checks and a probe signature. It
prints the fingerprint and the backend's identity of the key, and stores nothing. It serves
operators preparing keys, and the live tests.

## Security

- **No SSRF and no key squatting.**
  - A reference names a configured source, and every host and account comes from config.
  - `allow` lists and the purpose marker limit which keys a source may use.
  - Only the server administrator sets references (spec 0003). Tenants never bring their own KMS
    in this spec.
  - Tenant key provisioning (spec 0007) uses a separate source and identity with create rights. It
    sets non-exportable keys and the purpose marker, with a per-tenant name prefix.
- **Keys never leave the backend.** kista refuses:
  - exportable, imported and external keys;
  - keys with release policies or trusted wrapping;
  - keys that can encrypt or wrap (Vault: a token that may).

  HSM tiers are the default where the backend has them. Properties are re-checked while in use.
- **Every signature is checked**: against the stored public key, and against the key identity in
  the backend's answer.
- **Credentials come from the platform**, built from explicit config. Steering environment
  variables, static keys, AppRole secrets and gcloud logins are refused outside development.
- **Separation of roles.** A key must be dedicated to kista channel signing:
  - the purpose marker;
  - the signing-only checks, which refuse tresor's KEKs;
  - one fingerprint per server (spec 0003);
  - disjoint prefixes and separate identities for licence keys (spec 0012).

  The documentation states the rule that only kista's identity holds sign rights on these keys.
- **Fail closed.** A source that cannot confirm a property, sign, or name the pinned key produces no
  signature, and nothing is recorded as signed.
- **Cost and denial of service.** KMS calls are bounded per source and happen only when a release is
  made. Health checks never sign.
- **Supply chain.** Per-backend build tags; govulncheck and a licence check in CI. GCP uses REST, so
  no gRPC dependency tree.

## Testing

- **Contract suite** (`internal/keysource/sourcetest`). It is extracted in phase 2, when a second
  backend exists. Phase 1 tests the same cases for `vault` directly, against a TLS fake and against
  real Vault and OpenBao. Every backend runs it, against its fake and, where CI has one, against a
  real server. Capability flags skip what a backend does not have:
  Vault has no expiry, AWS has no versions. Cases:
  - **Signing:**
    - the known-answer signature: a fake's signature equals `rsa.SignPKCS1v15` with the fake's key,
      and a real server's signature is deterministic and verifies as DuckDB verifies;
    - sign, then verify;
    - a response naming another key or version;
    - a signature that does not verify.
  - **Keys refused at open:**
    - a wrong version, or a version that would mean "latest";
    - disabled or expired;
    - a wrong type, size or exponent;
    - can encrypt or wrap;
    - exportable, imported or external;
    - with a release policy or trusted wrapping;
    - without the purpose marker.
  - **Changed later:** a property flipped after open stops signing at the next re-check.
  - **Calls and errors:**
    - a timeout;
    - one transient failure, then success, within 3 attempts;
    - an error body or principal that must not appear;
    - an authentication failure.
- **References:** every kind's grammar, `allow` prefixes (`ext` must not admit `extra`), unknown and
  reserved sources, and hosts, ARNs, aliases or URLs inside references, `..`, `v0`, empty
  versions.
- **Real servers in CI:**
  - **Vault and OpenBao** (`hashicorp/vault:2.1.1`, `openbao/openbao:2.7.1`) run in dev mode as
    `docker run` steps, on loopback over HTTP. `ca_file` is tested against a TLS fake.
    The test setup uses the root token to:
    - enable Transit and create an `rsa-2048` key;
    - write kista's policy, with read and sign only;
    - mint a token file;
    - configure a JWT role against a test key.

    kista then authenticates with `token_file` and `jwt`; `kubernetes` auth runs against a fake
    TokenReview. The tests are gated by `KISTA_TEST_VAULT` and `KISTA_TEST_OPENBAO`, and
    `KISTA_TEST_REQUIRE_VAULT=1` on Linux, like the databases.
  - **AWS:** moto (`motoserver/moto:5.1.22`, Apache-2.0) as a `docker run` step, gated by
    `KISTA_TEST_MOTO`. It double-hashes a digest (above), so it covers everything but the known
    answer, which a fake covers. LocalStack's current image needs an auth token, so it is not used.
  - **Azure and GCP:** `httptest` TLS servers speaking the REST shapes, with the Azure 401 challenge.
    A test transport is injected into the real clients.
  - **Live tests** (build tag `live`) run with `kista admin key check` in a protected environment
    with federated credentials.
- **e2e.** A channel whose active key is a Vault key, then an OpenBao key: DuckDB installs and loads
  an extension it signed. The e2e workflow's paths include `internal/keysource/**`,
  `internal/vaultapi/**` and `internal/cloud/**`.
- **Compatibility.** A key stored under spec 0003 with `file:<name>` still opens.

## Alternatives considered

- **URLs or ARNs as references.** They let a reference choose a host or an account. Named sources
  make the host a config property.
- **A cloud KMS abstraction library** (gocloud.dev). It covers encryption, not asymmetric signing
  with a digest input, version pinning, or these checks.
- **The Vault SDK.** It is heavy, and there are two near-identical modules. The thin client needs
  five endpoints.
- **Google's gRPC client.** It pulls in grpc, protobuf and genproto, tens of modules and megabytes of
  binary. The REST API carries the same integrity fields.
- **Hand-written SigV4 for AWS.** The modular SDK is moderate in size, and its signing is not worth
  reimplementing.
- **Kubernetes Secrets as a backend.** A Secret holds the private key itself.
- **One PR for all backends.** Too large to review well, so the work is phased under this spec.

## Follow-ups

- **Spec 0005**: blob storage for extension bodies, with the same pattern: filesystem, S3-compatible
  (AWS S3, Cloudflare R2, MinIO), Azure Blob, Google Cloud Storage.
- **Spec 0006**: `/readyz` as a boolean; sign once per (body hash, key) and store the signature.
- **Spec 0007**: source health on admin endpoints; tenant key provisioning with a separate source
  and identity.
- **Spec 0012**: licence keys from separate sources.
- **Later**: PKCS#11; tenants bringing their own KMS (an external id per tenant, source config in the
  database, egress allowlists).
