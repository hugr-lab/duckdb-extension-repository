# Spec 0020: Cloud recipes: AWS and GCP in Terraform, Azure in Bicep

- **Status**: accepted; phases 0-3 implemented; phase 4 designed (2026-10-17), 4a implemented, 4b implemented with its live run to come
- **Changed by** [0052](../0052-remove-reserved-names/spec.md) (2026-12-07): reserved names and tenant shadows are removed: the recipes and the Marketplace form register a version without a list.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 2): the distributor layer, licence managers, the expected holder, the licence-key mark, the public-serving warnings and usage forwarding are removed: the recipes lose `server_license_admins` and `server_distribution_admins` (Azure: `serverLicenseAdmins`, `serverDistributionAdmins`), and the Marketplace form its licence managers' app role.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-07, phase 3): the feed, the relay of documents, issuers' statements and attestation keys are removed: the Azure template's and the Marketplace form's `attestationKey` (and the bootstrap's `attestation_key`) go, and the AWS recipe's task role and live script allow `channel-signing` and `client-assertion` only; the GCP development stack (`deploy/gcp/up.sh`) makes the channel key only.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-08, phase 5a-2): one storage domain and the channels limit: the bootstrap's `tenant.domain` and the limits `bytes`, `upstreams` and `publishers` go (unknown keys), and the section's digest moves for every section (it held the default domain): `kista admin bootstrap` exits `1` until `-accept`, the Azure template's `<prefix>-bootstrap` job (`bootstrap -dry-run`) too, until it is run once with `-accept` (its arguments set as a JSON array with `az resource update … --set properties.template.containers[0].args=[…]`, then `az containerapp job start`; `az containerapp job update --args` takes the dash-leading arguments for its own options).
- **Changed by** [0051](../0051-single-tenant/spec.md) (2026-12-10, PR 2): on a single-tenant server a bootstrap section naming a tenant's parts is the server's tenant's (`tenant.name` may be left out; another name is refused at load), and a section without them is the server's (versions, recorded without a tenant, events with the subject `server`); its plan refuses a tenant or a channel to make named as one of the six reserved words (`livez`, `v2`, `auth`, `oauth`, `login`, `assets`), a channel named as a tenant (single-tenant) and a tenant named as a channel of the short-prefix holder; a fresh store gets the tenant from `migrate` or `serve` when the section is not its; Bicep sets `serve.default_tenant` to its bootstrap's tenant; the Terraform recipes gain `multi_tenant` (rendered only when true); the Marketplace form refuses the reserved names and a channel named as the tenant.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-10, phase 5c-5): the bootstrap's channels take `hold`, `follows`, `rules` and a passthrough channel's `upstream`, and its upstreams name no channel; the sections the Bicep template and the Marketplace form write are unchanged and loaded by kista's loader in `TestTemplateBootstraps`.
- **Changed by** [0053](../0053-one-catalogue/spec.md) (2026-12-11, phase 5c-6): the bootstrap takes the server's credential rows (`credentials`, which need `upstreams.client_key`) and the tenant's `publisher_keys` (`lifetime` a Go duration from the apply); the sections the Bicep template and the Marketplace form write name neither and are unchanged.
- **Date**: 2026-10-14
- **Author**: vgsml, Claude

## Summary

kista runs on Kubernetes through its chart (spec 0013). This spec adds one **recipe** per cloud. A
recipe deploys kista on that cloud's managed services, using the cloud's own identity and no live
static secret. Each recipe is run live once before its phase is marked done.

| Cloud | Recipe | Where it runs | Store | Keys | Bodies |
| --- | --- | --- | --- | --- | --- |
| AWS | Terraform, `deploy/aws-ecs` | ECS on Fargate behind an Application Load Balancer | RDS PostgreSQL, IAM authentication | AWS KMS | S3 |
| GCP | Terraform, `deploy/gcp-gke` | GKE Autopilot with the chart | Cloud SQL PostgreSQL, IAM authentication | Cloud KMS (HSM) | GCS |
| Azure | Bicep, `deploy/azure-container-apps` | Container Apps | PostgreSQL Flexible Server, Entra | Key Vault Premium | Blob Storage |

The structure follows tresor-server's recipes (its specs 012, 020 and 021):
- one root module per cloud, with a README and `examples/trial.tfvars`;
- CI that checks each recipe without a cloud;
- live scripts that build a stack, check it and delete it.

kista reuses tresor-server's design, not its code (tresor-server is BUSL).

This spec replaces spec 0013's phase 2 outline: the Container Apps Bicep becomes phase 3 here, and
the bootstrap from configuration and the Marketplace package become phase 4.

Delivery, each phase a pull request with its own reviews:

- **0. Server changes** the recipes need, with unit tests:
  - the configuration from an environment variable;
  - a CA for the store given inline;
  - top-level `aws` and `gcp` identities;
  - the `aws` and `gcp` database logins.
- **1. AWS**:
  - the ECS recipe;
  - two live runs: EKS through the chart with IRSA, and the recipe itself;
  - the docs page.
- **2. GCP**:
  - the GKE recipe, with chart changes for GKE;
  - its live run;
  - the docs page.

  Prerequisite: kista's first release (`v0.1.0`), so that the chart is published.
- **3. Azure**:
  - the Container Apps recipe;
  - its admin jobs;
  - its live run;
  - the docs page.
- **4. Bootstrap and the Marketplace**:
  - the bootstrap from configuration;
  - the Azure Marketplace managed application.

## Problem

- **Nothing has been proven against a real cloud.** The `awskms`, `gcpkms` and `azurekv` key
  sources and the S3, GCS and Azure Blob stores (specs 0004 and 0005) were tested against
  emulators.
  - GCP alone ran live (`deploy/gcp/up.sh` and `live.sh`), and then as the operator rather than
    as a workload.
  - Nothing ran on AWS.
  - moto cannot even produce a KMS signature that verifies: it hashes the digest again.
- **The database needs a password on AWS and GCP.** An operator keeps it in a Secret. Spec 0003
  and the platform's rule say the opposite: where the platform has an identity, there is no
  static secret. Today only Azure has an alternative (`store.login.kind: entra`).
- **Container platforms cannot give kista its configuration.** kista reads its configuration from a
  file (`-config`). The keys that matter are file-only, so `KISTA_*` variables cannot set them:
  `signers`, `blob`, `serve.listeners`, `auth`, `egress`. Fargate cannot mount a file from a
  secret or a config map, and Container Apps mounts only secrets. The database CA has the same
  problem: it reaches pgx only as `sslrootcert`, a path.
- **Wiring by hand has traps** that the chart's validation cannot see from inside a cluster:
  - a KMS key with the right spec, purpose tag and permissions;
  - a private bucket;
  - a database that grants a workload identity what kista's migrations need;
  - a load balancer that forwards plain http, which DuckDB's bootstrap needs (spec 0006);
  - probes on the health port;
  - `trusted_proxies` set to the load balancer's addresses.
- **The platforms set limits.**
  - **Cloud Run** caps the container's HTTP/1 requests at 32 MiB. It also caps responses that are
    not streamed: kista's bodies are served with a `Content-Length`, so they count. Only h2c
    lifts both caps. Cloud Run redirects http to https, and DuckDB's built-in client follows no
    redirects. Its filesystem lives in memory.
  - **Container Apps** cuts a request after 240 seconds, uploads and downloads alike. A replica
    gets 1 to 8 GiB of ephemeral storage, depending on its CPU. Plain http is redirected unless
    `allowInsecure` is set.
  - **GKE Autopilot** gives a general-purpose pod at most 10 GiB of ephemeral storage.
  - **Fargate** mounts no file from a secret, and its bind volumes may come up owned by root.

## Design

### Phase 0: server changes

- **Configuration from the environment.**
  - `-config env:<NAME>` reads the YAML from the variable `NAME`, at most 1 MiB, for `serve` and
    `admin` (all its subcommands). The variable may not be named after a setting. It is decoded exactly as a file is: known fields only, then the `KISTA_*`
    overrides.
  - The configuration is not a secret: secrets stay in their own files and identities (spec
    0013), so a variable is a fit carrier.
  - A container's environment is visible to whoever can describe the task or the app, so the docs
    warn against putting secrets in it. The config check already refuses a password in
    `store.dsn`.
- **An inline CA for PostgreSQL.**
  - `store.ca_pem` holds PEM certificates. It is public data, and its `sslrootcert` equivalent
    means no file is needed.
  - It sets the pool's root CAs with `verify-full` and cannot be combined with `sslrootcert` in the
    DSN.
  - `pgCheckTLS` treats it as a CA source.
- **Top-level identities** for what is not a key source or a blob domain:
  - `aws: {region, identity}`: `identity` takes the `aws.Credentials` kinds that sources
    already use: `pod_identity`, `irsa` with `role_arn`, `imds`, `ecs`, and `static` in profile
    `dev` only.
  - `gcp: {principal, credentials_file}`: the same fields and rules as a source's `GCPCreds`.
  - The chart's identity checks (`kista.validate`, the principal walk) cover them:
    - `gcp.principal` must equal `gcp.serviceAccount`;
    - `aws.identity.role_arn` must equal `aws.irsa.roleArn`.
- **The `aws` database login:** RDS IAM authentication.
  - A token login gets the connection's host, port and user from the store (`TokenLogin.PasswordFor`,
    called from pgx's `BeforeConnect`); `entra` and `password` keep `Password(ctx)`.
  - The token comes from aws-sdk-go-v2's `feature/rds/auth.BuildAuthToken`. It is signed locally
    for `rds-db:connect` with the top-level `aws` identity, and lives for 15 minutes.
  - A token is made per new connection. A connection outlives its token, and the pool's existing
    30-minute connection lifetime applies.
  - A DSN with fallback hosts is refused, since a token is bound to one host.
- **The `gcp` database login:** Cloud SQL IAM authentication.
  - The password is an access token of the top-level `gcp` principal, with the scope
    `https://www.googleapis.com/auth/sqlservice.login` only. A full `cloud-platform` token is
    never sent to a database server.
  - `gcp.TokenSource` therefore takes the scope as a parameter, where it is hard-coded today.
  - The DSN's user must be the principal without `.gserviceaccount.com`, which is Cloud SQL's name
    for an IAM service-account user. The config check enforces it.
- **Rules for both logins.** Both need PostgreSQL with `verify-full`; the CA comes from
  `store.ca_pem`, `sslrootcert`, or the system roots (which hold neither RDS's nor Cloud SQL's). The config check refuses:
  - a password setting beside them, and beside `entra` too, which today accepts one silently;
  - `aws` without `aws.region` and `aws.identity`;
  - `gcp` without `gcp.principal`.
- **Cloud SQL's trailing dot.** Certificates issued under `GOOGLE_MANAGED_CAS_CA` name the
  instance as `….sql.goog.` (`….sql-psa.goog.` on private services access, the instance's
  `dnsNames` entry, which phase 2's live run found); tresor-server's live run hit this.
  - Go's host name check compares a SAN that is not a valid pattern exactly, and pgx checks the
    DSN's host as written. A DSN host written with the trailing dot therefore verifies with no code
    change (phase 0's test proves it); the docs say to write it so.

### Common to the recipes

- **Layout.** Each Terraform recipe is a root module:
  - `main.tf`, `variables.tf`, `outputs.tf`, `versions.tf`, `README.md`, `examples/trial.tfvars`;
  - a committed `.terraform.lock.hcl`, as Terraform advises for root modules;
  - a `.gitignore` for `.terraform/` and the state.

  It is a recipe that a user copies and edits, so its provider blocks are inside it. OpenTofu
  works too.

  Version constraints:

  | Requirement | Version |
  | --- | --- |
  | Terraform | 1.5 or later |
  | `hashicorp/aws` | `>= 5.70, < 7` |
  | `hashicorp/google` | `>= 6.10, < 8` |
  | `hashicorp/helm` | `>= 3.0, < 4` |
  | `hashicorp/kubernetes` | `>= 2.35, < 3` |
- **Shared inputs.**

  | Input | |
  | --- | --- |
  | `prefix` | validated; names every resource |
  | `region` | |
  | the network | an existing one, or one the recipe makes |
  | `image` | |
  | `domain` | the public URL's host |
  | `server_issuers` | YAML in a string, the configuration's `auth.server_issuers` |
  | `server_admins` | YAML in a string, the configuration's `auth.server_admins` (principals) |
  | `server_license_admins` | YAML in a string, `auth.server_license_admins` (spec 0029); empty by default, then left out |
  | `max_body`, `max_ingests` | |
  | `desired_count` | |
  | the database's size | |
  | `deletion_protection` | default `true` |
  | `key_deletion_days` | 30 by default; live runs set 7 |

  `image` takes a version tag or a digest; the recipe passes the digest when one is given.
- **One configuration.** The configuration is a single `locals` document. The service and every
  command task receive it as `KISTA_CONFIG`, read through `-config env:KISTA_CONFIG`.
  - It declares the health listener `{addr: ":8081", scheme: health}`.
  - It declares the serving listener `:8443` as `https` with `behind_proxy`.
  - It sets `spool_dir` under `/var/lib/kista/tmp`.

  The cloud's identity fills `aws`, `gcp` or `azure` and each source's and domain's identity, with
  the `account` fields kista checks (spec 0004: the AWS account, the expected bucket owner).
- **No live secret.**
  - The workload's identity signs (KMS), stores (the bucket) and logs into the database (IAM or
    Entra).
  - Where a cloud insists on a database master password, it is used once by an initialisation
    task (below). On AWS, RDS manages it in Secrets Manager and it never enters Terraform's state.
    On GCP it reaches the state, and the initialisation task then changes it to a value nobody
    records.
- **The network.**
  - The database and the bucket are private. The service has no public address of its own, and the
    load balancer is the only public endpoint.
  - The load balancer listens on port 80 and port 443 and forwards both to the serving listener,
    without redirecting. DuckDB's bootstrap and passthrough autoload need plain http (spec 0006),
    and kista's downgrade rule applies to the forwarded scheme.
  - `trusted_proxies` names the load balancer's addresses, which differ per cloud (below). Anything
    else that reaches those addresses is kept out by the network's own rules: security groups, the
    chart's NetworkPolicy, or a VNet environment.
- **Probes.** Health checks go to `:8081/readyz` on every platform.
- **Spool sizing.** The spool needs (2 × `max_ingests` + 1) × `max_body` (spec 0013). Each recipe
  validates its inputs against its platform's ephemeral disk, leaving room for the image:
  - Fargate: `ephemeral_storage` of 21 to 200 GiB;
  - GKE Autopilot: 10 GiB per pod, so the recipe defaults to `max_body` 768 MiB and `max_ingests` 3
    (5.25 GiB);
  - Container Apps: by CPU, so 1 vCPU (4 GiB) defaults to `max_body` 512 MiB and `max_ingests` 2
    (2.5 GiB).
- **Idle timeouts.** kista closes idle keep-alive connections after 120 seconds. A load balancer's
  idle timeout must be shorter, or it reuses connections that kista has already closed and answers
  `502`. The ALB keeps its default of 60 seconds. GCP's backend timeout is a different setting:
  a response deadline (below).
- **First administration**, before phase 4's bootstrap:
  - `auth.server_admins` from the configuration names the operator's principal;
  - the management API and the console then create the tenant, channel, key, issuer and grants;
  - the admin commands run as the platform's one-off tasks: `aws ecs run-task` with overrides,
    `kubectl exec`, or Container Apps jobs.
- **CI**, with no cloud and no credentials, in `ci.yml` beside the `chart` job, with binaries pinned
  by SHA-256 as Helm's are:
  - `terraform`: Terraform 1.16.6, then `fmt -check -recursive`, `init -backend=false
    -lockfile=readonly`, `validate`, and `terraform test` with mock providers: the plan's shape and
    the refusals (variable validations and preconditions);
  - `bicep`: `az bicep build`, warnings treated as errors.

  Mock providers need Terraform 1.7, but users still need only 1.5: the tests are CI's.
- **Live runs.** `deploy/<cloud>/recipe-live.sh up | check | down | leftovers` drives a live run.
  The existing `deploy/gcp/live.sh` keeps its job and its interface: the gcpkms and gcs live tests,
  used by `gcp-live.yml` and `development.md`.
  - **Tagging.** Every resource the run makes carries the tag or label `purpose=kista-live`.
  - **`check`** runs what the kind test checks, through the cloud's load balancer:
    - signing and `.well-known`;
    - `blob check` and `blob verify`;
    - the database login;
    - DuckDB's `TestRemote`: the http bootstrap, a private install with a token, a refusal without
      one;
    - a rolling restart with `/readyz` polled throughout;
    - the client address in the audit is the caller's, not the load balancer's.
  - **`down`** deletes everything the run made.
  - **`leftovers`** lists anything that remains, by tag and by name prefix, because tagging APIs
    do not list every resource type (IAM on AWS, for one). It must print nothing after `down`,
    except what a cloud keeps for a fixed period, which it lists apart with the date it goes:
    - KMS keys pending deletion (7 days at least);
    - a GCP project pending deletion (30 days);
    - a soft-deleted Key Vault, when purge protection was on.
  - **Approval.** The owner approves each run before it starts, and a run is created and deleted on
    the same day.

### Phase 1: AWS

**The recipe** (`deploy/aws-ecs`) makes:

- **The task role** `<prefix>-task`, with no key. It may:
  - call `kms:DescribeKey`, `kms:ListResourceTags`, `kms:GetPublicKey` and `kms:Sign` on keys in its
    account and region tagged `kista-purpose` (`channel-signing` or `attestation-signing`) **and**
    `kista-deployment=<prefix>`. A key added later with both tags is usable without a policy change;
    the second tag keeps one deployment (staging) from signing with another's (production) keys;
  - call `s3:GetObject`, `s3:PutObject`, `s3:DeleteObject` and `s3:AbortMultipartUpload` on the
    bucket's objects, and `s3:ListBucket` and `s3:ListBucketMultipartUploads` on the bucket;
  - call `rds-db:connect` on `arn:aws:rds-db:<region>:<account>:dbuser:<DbiResourceId>/kista`.

  Anyone allowed `kms:TagResource` can make a key usable by kista: in production an SCP or a
  permissions boundary denies tagging `kista-purpose` and `kista-deployment` (the docs say so).
- **The execution roles.** The service's pulls the image and writes logs. `db-init` has an
  execution role of its own, and only that role may read the master password's secret. Who may
  pass it (`iam:PassRole`) to a task of their own can read that password: the docs say so.
- **KMS.** One channel key: `RSA_2048`, `SIGN_VERIFY`, tagged as above, with `key_deletion_days`.
  Further keys: `aws kms create-key` with both tags, as the docs show. `deletion_protection` does
  not cover the key; the docs warn that a destroy schedules its deletion.
- **S3.** Public access blocked, `BucketOwnerEnforced`, SSE-S3, a policy denying requests without
  TLS, no versioning (bodies are content-addressed; versioning for recovery is the docs' production
  advice), and an `AbortIncompleteMultipartUpload` rule after 7 days, the backstop spec 0005
  promises.
- **RDS.**
  - PostgreSQL 17 with IAM authentication, in private subnets, not publicly accessible, encrypted,
    with backups; a final snapshot with a random suffix when protected.
  - `ca_cert_identifier` is pinned, so the region's CA bundle matches it.
  - The master password is managed by RDS in Secrets Manager.
- **The CA.** The region's RDS bundle (4.6 KB; the global one would overflow the 64 KiB task
  definition) is fetched over https from AWS's trust store at plan time, or given as `rds_ca_pem`.
  It goes into the configuration as `store.ca_pem`: no file in the task.
- **`db-init`.** A one-time task with `postgres:17-alpine` (pinned by digest): the master password
  through ECS `secrets`, `psql` with `verify-full` against the same CA. It runs, in one
  transaction:

  ```sql
  CREATE ROLE kista LOGIN;            -- unless it exists
  GRANT rds_iam TO kista;
  GRANT kista TO <master>;
  ALTER DATABASE kista OWNER TO kista;
  ALTER SCHEMA public OWNER TO kista; -- migrations create tables (PostgreSQL 15+)
  REVOKE kista FROM <master>;
  ```

  The master is a member of `kista` only for the ownership change: a role holding `kista` inherits
  `rds_iam`, and RDS then refuses its password (found in the live run). `terraform_data` runs it
  through `aws ecs run-task` where Terraform runs (bash and the AWS CLI), waits for it, checks its
  exit code, and tries again while IAM propagates or no task starts, printing the stop reason. It
  depends explicitly on its security group rules, its role and the network.
- **ECS.**
  - A cluster, and the service on Fargate in private subnets with no public IP; all capabilities
    dropped.
  - `ephemeral_storage` sized for the spool, checked by a precondition.
  - The spool in the image's `/var/lib/kista/tmp` (owned by kista's uid) on the task's disk. The
    root filesystem stays writable: the live run found that a Fargate bind mount at that path is
    root-owned, and kista (uid 65532) cannot write it.
  - `wait_for_steady_state`, the deployment circuit breaker, and a health-check grace period.
- **The load balancer.**
  - An ALB with the TLS policy `ELBSecurityPolicy-TLS13-1-2-2021-06` and an ACM certificate,
    DNS-validated in `route53_zone_id`, or a given `certificate_arn`; invalid header fields dropped.
  - Port 443 and port 80 forward to one target group on `:8443` (`HTTP1`), health checks on 8081 at
    `/readyz`, idle timeout 60 seconds. On port 80, `/api/*` and `/console*` are redirected to https,
    so a token sent to `http://` by mistake is not forwarded in the clear.
  - The task security group admits the ALB's on 8443 and 8081, and nothing else. Egress: 443
    anywhere and 5432 to the database.
  - `trusted_proxies` is the CIDRs of the ALB's subnets: ALB nodes change addresses within them. The
    trust rests on the security group: widening it makes `X-Forwarded-For` spoofable from those
    subnets (the docs say so).
- **The configuration** is one document in `KISTA_CONFIG`, read with `-config env:KISTA_CONFIG`; it
  sets `spool_dir` under `/var/lib/kista/tmp`.
- **Commands.** A task definition `<prefix>-command` with the same configuration, run with
  `aws ecs run-task --overrides` (`admin -config env:KISTA_CONFIG <command>`).
- **The network.**
  - A VPC over two AZs with one NAT gateway, unless `vpc_id` names one (with two private and two
    public subnets, checked). One NAT gateway suits a trial; production uses one per AZ.
  - `vpc_endpoints`: interface endpoints for KMS, Secrets Manager and Logs (admitting the tasks and
    db-init), and the S3 gateway endpoint on the recipe's private route table, or on
    `private_route_table_ids` in a given VPC.
  - NAT is needed in any case: kista pulls from ghcr.io and reaches its issuers and upstreams.
- **The image** is a version or a digest; `:edge` and `:latest` are refused unless pinned by digest.

**Live runs** (`deploy/aws/recipe-live.sh up | check | ecs-up | ecs-check | down | leftovers`,
eu-central-1, an IAM user made for the runs and deleted afterwards):

1. **EKS through the chart** (`up`, `check`): eksctl makes a cluster with OIDC and two nodes, and
   the AWS Load Balancer Controller with IRSA; the script makes the KMS key, bucket and RDS instance
   in eksctl's VPC, all tagged; kista's service account uses IRSA; `check` administers through
   `kubectl exec`.
2. **The ECS recipe** (`ecs-up`, `ecs-check`), applied whole with `deletion_protection=false` and
   `key_deletion_days=7`, at a name in a Route 53 zone the operator gives, with up's image. Its
   server issuer is the EKS cluster's OIDC issuer, so `ecs-check` administers through the API as a
   service account of that cluster (the ECS run needs `up`'s cluster). It also runs `blob check` as
   a task with the command definition.
3. **`down`, in order:** `terraform destroy` and the task definitions; the chart, waiting until the
   controller has removed its ALB, target groups and security groups; RDS, its subnet group and
   security group; `eksctl delete cluster --wait`; the IAM policies and roles; the KMS key
   scheduled for deletion and its alias; the bucket emptied and deleted; the image repository; the
   certificate.
4. **`leftovers`** checks, by tag and by prefix: the tagging API (KMS keys pending deletion are
   expected), IAM roles, policies and the OIDC provider, EKS, ECS, buckets, CloudFormation, RDS
   instances and snapshots, load balancers, VPCs, Elastic IPs, ECR, certificates, log groups and
   the DNS records.

The account obstacles tresor-server's run met are listed on the docs page as things to check
first: an organisation's SCP that allowed only some services, and Identity Center sourced from
Builder ID, which could not assign accounts.

### Phase 2: GCP

**GKE Autopilot, not Cloud Run.**
- Publishing uploads uncompressed binaries, often over 32 MiB. Downloads carry a `Content-Length`
  and are capped as well.
- Cloud Run redirects http, which DuckDB's bootstrap cannot follow.
- The spool would cost memory.
- Working around all of this needs h2c in kista and an external load balancer.

GKE with the chart avoids it, and spec 0013 tried its parts (`gke.sh`).

**Chart changes**, made in this phase:
- `gke.backendConfig.timeoutSec`, default 600. The backend service's default is 30 seconds for the
  whole response, which cuts slow publishes and downloads.
- `gke.managedCertificate`, a `ManagedCertificate` for the Ingress hosts. Rendering it in the chart
  avoids `kubernetes_manifest`, which needs a live API server at plan time.
- The Ingress annotation for a global static IP, through the existing `ingress.annotations`; the
  certificate's annotation is the chart's, with `gke.managedCertificate`.
- `gke.backendConfig.drainingTimeoutSec`, default 30 (GKE's is 0), and `minReadySeconds`, default
  0: the live run's rolling restarts (below).

**The recipe** (`deploy/gcp-gke`, providers `google`, `helm` and `kubernetes`) makes:

- **The cluster.** GKE Autopilot with Workload Identity, in a VPC of its own or a given one.
- **The identity.** A service account `<prefix>-kista`, bound to kista's Kubernetes service account
  through Workload Identity. It holds:
  - `roles/cloudkms.signerVerifier` and `roles/cloudkms.viewer` on the key ring;
  - `roles/storage.objectUser` on the bucket (spec 0005);
  - `roles/cloudsql.instanceUser` on the project, with a condition naming the instance.

  kista connects to the private IP directly, so no `cloudsql.client` role is needed.
- **Cloud KMS.** A key ring and a channel key: `RSA_SIGN_PKCS1_2048_SHA256`, protection level `HSM`,
  label `kista-purpose=channel-signing`.
- **GCS.** A bucket with uniform access, public access prevented, and no versioning.
- **Cloud SQL.**
  - PostgreSQL 17 on a private IP, through private services access.
  - `server_ca_mode = "GOOGLE_MANAGED_CAS_CA"`, so the certificate names the instance's DNS name,
    and a private DNS zone that serves the name.
  - `ssl_mode = "ENCRYPTED_ONLY"`, IAM authentication, and backups.
  - The CA comes from the instance's `server_ca_cert` and goes into `store.ca_pem`.
  - The IAM user is `<prefix>-kista@<project>.iam`, of type `CLOUD_IAM_SERVICE_ACCOUNT`.
- **`db-init`.** A one-time Kubernetes Job with `postgres:17-alpine` (pinned by digest) and the
  built-in `postgres` user's password, `verify-full` against the instance's CA.
  - That password is generated by Terraform, so it is in the state. The Job uses it once, in one
    transaction:
    - the database is the API's, owned by `cloudsqlsuperuser`, of which `postgres` is a member: it
      grants the IAM user `CONNECT, TEMPORARY, CREATE` on the database and `USAGE, CREATE` on
      schema `public`, which is all kista's migrations need. No ownership change and no role
      membership: PostgreSQL 16 and later let a `CREATEROLE` user grant only roles it administers,
      and the IAM user is Cloud SQL's;
    - then it sets the built-in user's password to a random value that is printed nowhere.

    The state keeps a dead password. Running the Job again needs a new password: the docs give the
    `-replace` for both.
  - The IAM user and the database are `deletion_policy = "ABANDON"`, because the IAM user owns
    objects that Terraform cannot drop.
  - Terraform waits for the Job to complete; it retries the connection for five minutes while the
    private zone and the peering settle.
- **The chart.**
  - Installed with `helm_release` from `oci://ghcr.io/hugr-lab/charts`, at a pinned version.
  - Values:
    - `gcp.serviceAccount`;
    - the Ingress, taken by the annotation `kubernetes.io/ingress.class: gce` (Autopilot has no
      `IngressClass` object, so `className` would leave it unserved), with the managed
      certificate and the static IP;
    - `gke.backendConfig`;
    - the NetworkPolicy's `loadBalancerRanges`;
    - the configuration with `store.login.kind: gcp`;
    - the spool sizes: Autopilot gives a pod at most 10 GiB of ephemeral storage, so the plan
      refuses a spool larger than that;
    - `preStopSeconds: 20`, so a pod leaves the NEG before it stops serving.
  - Before the first release, the live run installs this checkout's chart and `:edge` pinned by
    its digest.
- **The address.**
  - A global static IP and a Google-managed certificate for `domain`. DNS must point at the IP
    before the certificate is issued, which can take tens of minutes; the README says so.
  - The GKE Ingress serves http and https; no redirect is configured.
- **`trusted_proxies`.** Google's front ends (`35.191.0.0/16`, `130.211.0.0/22`) and the static
  IP's `/32`. The external load balancer appends its own address to `X-Forwarded-For`, and kista
  takes the rightmost untrusted hop, so without the `/32` every client would appear as the load
  balancer. `deploy/gcp/gke.sh` has the same gap; it is removed, and this run replaces it.

**Live run** (`deploy/gcp/recipe-live.sh up | check | down | leftovers`, europe-west1, the owner's
gcloud login):
- `up` makes a project of its own (`kista-live-<mmdd>-<n>`, labelled `purpose=kista-live`) on a
  billing account the operator gives, and applies the recipe whole with `deletion_protection=false`,
  `:edge` pinned by its digest and this checkout's chart. Terraform gets a token from
  `gcloud config config-helper --force-auth-refresh`: a fresh hour, where `print-access-token`
  may hand back a cached token about to expire (it cut a live destroy). The host is one the
  operator gives; with a Route 53 zone the script writes and removes its A record. `up` waits for
  the name and the managed certificate.
- The server issuer is the cluster's own OIDC issuer, known before the cluster exists
  (`container.googleapis.com/v1/projects/<p>/locations/<r>/clusters/<name>`). `check`
  administers through the API as the cluster's `kista/ops`, as the ECS run does: tenant, channel,
  the Cloud KMS key, issuer, grants; publishes through the load balancer; runs `blob check` with
  `kubectl exec`; DuckDB's `TestRemote`; the audit's client address; a rolling restart under
  polling.
- `destroy` runs the recipe's `terraform destroy` with the project kept and lists what is left;
  a later `up` applies again in the same project.
- `down` deletes the project, the only clean way out for Cloud KMS key rings (spec 0004), and the
  record; `leftovers` confirms the project is `DELETE_REQUESTED`.

What the live run found, now in the recipe and the chart:
- **The instance's name.** On private services access the instance's `dnsName` is empty; its
  name is in `dnsNames` (`….sql-psa.goog.`, `recordManager: CUSTOMER`), and the certificate names
  it with the trailing dot. The recipe takes that entry; `verify-full` matches.
- **No ownership change.** `db-init`'s grants (above) work; the IAM user's migrations create
  kista's tables.
- **Autopilot rewrites the Job.** It fills in the pod template and annotates the Job, so a plain
  `kubernetes_job_v1` was replaced on every apply and ran again with the dead password. The Job
  ignores changes to its spec and annotations; `-replace=random_password.root
  -replace=kubernetes_job_v1.db_init` runs it again on purpose (tried live).
- **Rolling restarts.** GKE's NEG readiness gate passed before the load balancer had checked a new
  pod ("NEG is not attached to any BackendService with health checking"), and a restart then left
  no healthy backend: one run 1 of 249 polls `502 failed_to_pick_backend`, another 26. The chart
  gained `minReadySeconds` (the recipe sets 60) and `gke.backendConfig.drainingTimeoutSec` (30);
  afterwards two restarts gave 610 and 631 polls, all `200`.
- **The audit** records the caller's address through the external load balancer, with the static
  IP's `/32` in `trusted_proxies`.
- The first Autopilot node in a new project took about 15 minutes to come up.
- **Destroy** removed all 20 resources, leaving only the project's default network and Compute
  account; the chart's uninstall took 5 minutes (the Ingress's load balancer goes first), the
  cluster's deletion 5. A re-apply in the same project works because the key ring's name carries
  a random suffix: Cloud KMS keeps a destroyed key ring and key, and the same name would collide.

The reviews added: an SSL policy of TLS 1.2 and up on the Ingress (GKE's default accepts TLS 1.0;
the chart's `gke.frontendConfig.sslPolicy` renders a `FrontendConfig`), the database depending on
the key (so a protected destroy fails before the key goes), `db-init` running again when the
instance is replaced, whole-number validations for the spool's sizes, and the docs' note that
Workload Identity trusts `kista/kista` in every cluster of the project.

### Phase 3: Azure

**The recipe** (`deploy/azure-container-apps`, `main.bicep` with modules) makes:

- **The kista identity.** A user-assigned managed identity.
- **The network.** A VNet with an infrastructure subnet for the Container Apps environment, a
  delegated subnet for PostgreSQL and one for private endpoints. The live run found that the
  environment's Envoy reaches kista not from that subnet but from the platform's reserved ranges
  (`100.100.0.0/17`, `100.100.128.0/19`, `100.100.160.0/19`, `100.100.192.0/19`), which no subnet
  of the operator's may use: those are `trusted_proxies`, and the audit records the client. The
  environment is therefore the trust boundary, kista's alone: another app in it could claim any
  client address. The docs say so.
- **Key Vault Premium.**
  - `enableRbacAuthorization`, and `purge_protection` as a parameter (on by default; the live run
    turns it off and uses a name unique to the run).
  - One channel key: `RSA-HSM` 2048, `keyOps: ['sign', 'verify']` (azurekv refuses any other
    operation), not exportable, with the tag `kista-purpose=channel-signing`.
  - A custom role with the data actions `Microsoft.KeyVault/vaults/keys/read` and
    `…/keys/sign/action`, assigned to the identity on the vault. Creating a role definition needs
    Owner or User Access Administrator, which phase 4's managed application has to account for.
  - The live run confirms that tags set through ARM are the key tags azurekv reads.
- **PostgreSQL Flexible Server.**
  - Entra authentication only, `require_secure_transport`, and `verify-full` against the server's
    CA in `store.ca_pem`.
  - **The trade-off.** The kista identity is the server's Entra administrator, so it is a member of
    `azure_pg_admin` on its own server. Bicep cannot create a narrower Entra role without a SQL
    step. The server is dedicated to kista, and the docs state the trade-off.
  - The alternative a production deployment may take: an Entra group as the administrator, and a
    one-off `pgaadauth_create_principal` for the kista identity.
- **Azure SQL** is the second module, Entra only, for organisations on SQL Server.
- **Blob Storage.** A Storage account with `allowBlobPublicAccess = false` and shared keys
  disabled, a private container, and `Storage Blob Data Contributor` on the container for the
  identity.
- **Log Analytics.**
- **The environment and the app.**
  - External ingress with `allowInsecure: true`, so http is served without a redirect.
  - Probes on `:8081` (Container Apps allows a probe port other than the ingress port).
  - An `EmptyDir` volume at `/var/lib/kista/tmp`, where the image's `TMPDIR` already points.
  - Spool sizes validated against the CPU chosen.
  - The configuration in `KISTA_CONFIG`.
- **Admin jobs.** One manual Container Apps job per command:
  - `migrate`;
  - `blob check`;
  - `blob verify`;
  - `blob gc -apply`, which kista refuses without `-force` while `gc.interval` is 0: the recipe's
    `gcInterval` (24h by default) sets it.

  Each command is its own job because `az containerapp job start --args` replaces the template,
  environment included; tresor-server found this.
- **The 240-second limit.** Container Apps cuts any request after 240 seconds, upload or download.
  The docs say what that means for large files on slow links, and recommend publishing from a
  runner in the same region.

**Live run** (`deploy/azure/recipe-live.sh up | check | down | leftovers`, northeurope, the owner's
az login):
- The recipe runs in a resource group of its own, with purge protection off and a 7-day soft
  delete.
- **Administration is Entra's**, the owner's choice: two app registrations, one whose tokens carry
  the server's audience and one for tenant acme's, the first also the caller (client credentials,
  a secret that expires in two days). v2.0 tokens carry the resource app's client id in `aud` and
  the caller's in `azp`: `auth.server_audiences` is the server app's id, the server issuer
  `https://login.microsoftonline.com/<tenant>/v2.0` with `required_claims: {azp: …}`, the server
  administrator `subject:entra|<the caller's object id>`, and tenant acme's audience its app's id,
  assigned through the API.
- `check` as on AWS and GCP, through the ingress and the API; the admin command is the
  `blob-check` job; a new revision under polling.
- `down` deletes the group, purges the vault, deletes the custom role (it outlives the group) and
  the app registrations; `leftovers` checks the run's tag, soft-deleted vaults, roles and apps.

What the live run found:
- **Identifier URIs.** A tenant's default policy refuses `api://<name>` without a verified domain:
  the apps use `api://<app id>`, and v2.0 tokens are set through Graph (`az ad app update --set
  api.…` fails on a new app with no `api` object).
- **Regions.** The subscription was refused westeurope outright; PostgreSQL Flexible Server was
  restricted in germanywestcentral and Azure SQL in northeurope, per subscription. The run went to
  northeurope; `databaseLocation` puts Azure SQL in another region (swedencentral), its private
  endpoint in the VNet's.
- **ARM's arithmetic** takes no floats: the sizes are a table by vCPU.
- **A new subnet** was not yet visible to PostgreSQL five seconds after the VNet: the script deploys
  once more on a failure. The failed attempt's rollback removed the private zone's VNet link; the
  next deployment put it back.
- **Trusted proxies**, above.
- **Both stores.** PostgreSQL (Entra login, `verify-full` against the bundled roots) and Azure SQL
  (Entra login, a private endpoint) both passed `check`: 393 and 350 polls through a new revision,
  all `200`. Switching the store on the same container is refused, rightly: kista marks the blob
  domain for its store; the run recreated the container.

The reviews added: the environment named as the trust boundary (another app in it could claim any
client address); `gcInterval` (24h), without which the `blob-gc` job is always refused (its pass
then ran live); a role name unique in the tenant; `vaultCreateMode: recover` for a redeployment
while the old vault is soft-deleted; `serve.shutdown_timeout` 120s with a 300-second grace, so a
rollout does not cut transfers at 35 seconds; a fail-fast `prefix` check; the live script's role
removal before the group, a strict wait for the new revision, tokens kept off command lines, and a
check that a token with a forged `X-Forwarded-Proto` over http is not honoured (`404`, live).

### Phase 4: bootstrap and the Marketplace

This is spec 0013's outline, less the Bicep, which moved to phase 3. The addendum below
(2026-10-17) details it. The owner decided three things for it:

- **The bootstrap applies once.** Afterwards the API and the console own what it made, and the
  bootstrap never undoes an administrator's change.
- **The Marketplace offer is a managed application whose customer keeps full access.** It has no
  deny assignment. The customer rotates keys, runs the jobs, sets the domain and upgrades, as with
  the recipe.
- **The publisher's access** to the managed resource group is **read-only**. It has no write
  authorization and no just-in-time elevation.

The owner first chose a `ReadOnly` lock with just-in-time elevation. The reviews then showed four
problems with that:

- **Signing may break.** The managed application's deny assignment may refuse Key Vault `sign` to
  kista's own identity in the group.
- **The customer cannot operate the install.** It can neither start a job, rotate a key nor bind
  its domain.
- **JIT costs the customer.** It needs Entra ID P2 on the customer's side.
- **JIT gives away the channel key.** A just-in-time Contributor can sign as the customer's channel
  and leave lasting access behind.

Delivery: two pull requests, each with its own reviews.

- **4a.** The bootstrap: server, CLI, tests on every engine, docs.
- **4b.** The Marketplace package: Bicep changes, `createUiDefinition.json`, the build and CI, the
  release asset, a live run through a service-catalog definition, docs.

#### 4a. The bootstrap

(Spec 0024 adds the section's upstreams, as a tenth step after the grants.)

**The problem.** A managed install, or any install driven by a template, starts with an empty
database. Someone then runs `kista admin` by hand: `version add`, `tenant create`,
`tenant audience add`, `channel create`, `channel versions`, `key add -active`, `issuer add`,
`issuer console` and `grant add`. On Container Apps each of those is a one-off job, and the
Marketplace has nobody who would run them.

**The section.** A file-only `bootstrap` block names what a first start creates. Each field is a
parameter of the service call the admin command makes, so the bootstrap gains no rule of its own.

```yaml
bootstrap:
  versions:                              # server-wide (Tenants.AddVersion, AddVersionCAPI)
    - { version: v1.4.1, kind: release, c_apis: [v1.2.0] }
  tenant:                                # Tenants.CreateTenant
    name: acme
    display_name: Acme
    domain: default                      # a configured blob domain
    audiences: [api://kista-acme]        # AuthAdmin.AddAudience: Entra issues no aud for a URL it does not verify
  channels:
    - name: prod
      kind: signed                       # signed | passthrough
      versions: [v1.4.1]                 # Tenants.SetChannelVersions (added, never removed)
      key: azure:kista-channel/<version> # Keys.Add as the channel's active key
  attestation_key: azure:kista-att/<v>   # optional, Keys.AddAttestation, active
  issuer:                                # optional: the tenant's own IdP (AuthAdmin.AddIssuer)
    name: entra
    url: https://login.microsoftonline.com/<tid>/v2.0
    jwks_uri: ""                         # optional, as -jwks-uri
    algorithms: [RS256]                  # optional, as -alg
    required_claims: { tid: <tid> }      # as -require k=v
    roles_claim: roles
    groups_claim: ""
    client_claim: azp
    max_lifetime: 12h
    console:                             # optional (SetConsoleClient)
      client_id: <client id>
      scopes: ""
      audience: api://kista-acme         # one of tenant.audiences
      audience_parameter: ""
  grants:                                # AuthAdmin.AddGrant
    - principal: "role:entra|kista-admin"
      verbs: [admin]
      channel: ""                        # optional scope: channel, extension or extension_group
```

**Validation at load** (`validateBootstrap`), with the same parsers the commands use:

- names, kinds, verbs and durations;
- `tenant.domain` among `blob.domains`;
- signer references, parsed;
- `console.audience` among `tenant.audiences`;
- principals of the bootstrap's issuer only (`kind:<issuer.name>|value`). `issuer:` and
  `publisher:` principals are refused, and `admin` is refused on a client principal, as
  `AddGrant` refuses it. A grant on an extension group is refused: the bootstrap makes none;
- nothing listed twice (versions, audiences, a channel's versions, grants, signer references), an
  audience under `serve.public_url` or a server audience, and an issuer `issuer add` would refuse;
- a channel version listed under `versions`, or known already (checked when the bootstrap runs);
- **a console client refused at a server issuer's URL**. `SetConsoleClient` refuses it (spec 0015),
  and a refusal found only when the bootstrap runs would stop every start. When the tenant's IdP
  is the server administrators' directory, the tenant has no console client of its own, and its
  administrators use the API, or a server administrator uses the console.

**Where it runs.**

- **`kista serve`**, after migrations and the services, and before the listeners bind: a replica
  serves only once the bootstrap is done.
- **`kista admin bootstrap [-dry-run] [-adopt] [-accept] [-rearm]`**, for operators and for a
  recipe's job (the flags are explained below).

**The actor.**

- **`serve`** acts as `system:bootstrap`. The services' authorizer (`authz.ServerAdmin`) admits
  exactly that system actor besides OS actors.
- **The CLI** acts as its OS user, as every admin command does.

The bootstrap row records which actor applied it. The `system` kind is never built from a request:
a token maps to issuer principals, and a test checks that a principal spelled `system:bootstrap`
is refused.

**One apply across replicas.** The bootstrap holds the lease `kista/bootstrap`
(`store.AcquireLease`, renewed while it applies). A transaction lock across the services' own
transactions would deadlock on SQLite, where every transaction is `BEGIN IMMEDIATE`. It would also
hold a connection while Key Vault and Entra are called.

A replica that does not get the lease waits until either the bootstrap row exists or the lease is
free, then looks again. It waits up to four minutes, under the platforms' startup budgets, and then
exits non-zero.

The row is a singleton (a fixed primary key), so a second writer gets `ErrExists`, which means done.

**The steps.**

1. **Done already?** The table `bootstrap` (migration 0023, min_reader unchanged at 22) has these
   columns:
   - `id`, fixed at 1;
   - `state`: `pending` from before the first write, `applied` at the end;
   - `tenant`, the name, not a foreign key;
   - `digest`;
   - `seen_digest`;
   - `section`, the applied section as JSON;
   - `applied_at`;
   - `actor`.

   The digest is the SHA-256 of the parsed section's canonical JSON (`encoding/json` of the
   defaulted struct, so YAML key order does not matter). Signer references carry no key version
   in it, so a key version that changes with a redeploy is not a change.

   When the row is applied, nothing is applied. A pending row (a run that failed after its first
   write) names the tenant that run made: the next run goes on with it, as with a tenant it made. When the section's digest differs from `seen_digest`:
   - `serve` logs one warning, then records the new `seen_digest`: "the bootstrap section changed
     after it was applied; change the tenant through the API";
   - `admin bootstrap` exits `1`, naming the top-level fields that differ from `section`, unless
     `-accept` records the new digest, with the event `bootstrap.accept`.

   The table has no `tenant_id` column, so the reaper (spec 0019) has nothing to do with it. Its
   row outlives a deleted tenant, so the bootstrap does not apply again.
2. **Check, before any write.** The bootstrap opens and probes each signer for its purpose (read
   only), and fetches a new issuer's discovery document and JWKS. It then compares each object the
   section names with what exists:

   | Object | The same | Different (refused) |
   | --- | --- | --- |
   | version | the same kind; a C API of a major it lacks is added | another kind; another C API for a major it has |
   | tenant (`GetTenantAny`) | active, with the same display name and domain | other values, or suspended, deleting or deleted |
   | audience | assigned to this tenant | assigned to another tenant |
   | channel | the same kind | another kind |
   | channel versions | missing ones added, none removed | — |
   | channel key | the channel's active key has the section key's fingerprint | the channel has other keys; the fingerprint is another channel's |
   | attestation key | the tenant's active attestation key has that fingerprint | another active one; the fingerprint is used elsewhere |
   | issuer (by name) | every field the section sets is equal | any field differs; the same URL under another name |
   | console client | the same client ID, audience, scopes and parameter | any of them differs |
   | grant | a grant with that principal, the same verbs and the same scope | — (absent: to create) |

   An absent object is to be created.

   **Adoption.** When the tenant exists, the bootstrap did not make it (no pending row names it),
   and the bootstrap would create anything in it, `serve` refuses. Server-wide versions are not the
   tenant's. The bootstrap never adds a key, an issuer or a grant to a tenant it did not make. When
   everything is present and the same, `serve` records the row and creates nothing. Only
   `admin bootstrap -adopt` creates objects in an existing tenant, and it shows them in its plan
   first.

   A refusal stops the whole bootstrap: nothing is written, and `serve` exits non-zero with the
   differences listed.
3. **Apply.** The plan's creations run through the services in this order:
   1. versions and their C APIs;
   2. the tenant;
   3. its audiences;
   4. its channels;
   5. channel versions;
   6. channel keys;
   7. the attestation key;
   8. the issuer, then its console client;
   9. grants.

   Each records its usual event.

   Before the first write, the row is recorded `pending`. The steps are not one transaction: they
   are the services' own. When one fails for now (a signer
   that cannot be reached, an issuer whose discovery fails, an Azure role assignment that has not
   propagated, which takes minutes on a first install), the bootstrap tries again with backoff for
   up to four minutes. After that `serve` exits non-zero without binding. What was made stays, and
   the row stays pending. The next start's check finds those objects "the same" and goes on, so the
   bootstrap converges. Only these failures are tried again: a signer, an issuer, the network, a
   busy database.
4. **Done.** The row, now `applied`, and the event `bootstrap.apply` are written in one
   transaction. The event has
   subject `tenant:<name>` and these data:
   - the objects created, by kind;
   - the digest;
   - the configuration's source (a file path, or `env:NAME`);
   - kista's version;
   - the host.

**`-dry-run`** prints the plan, one line per object (create, add, the same, or refused), after the
read-only probes, applied or not. It takes no lease, and exits `1` when an object is refused.

**`-rearm`** deletes the row, with the event `bootstrap.rearm`. The tenant then exists, so the next
apply needs `admin bootstrap -adopt`. It re-creates what is absent, so a grant revoked since then
comes back; `-dry-run -adopt` shows it first. Deleting the row by hand does the same, without the
event.

**What it is not.**

- It is not a reconciler: a grant revoked later stays revoked, and a key rotated later stays
  rotated.
- It makes one tenant. More are made through the API, as today.
- It holds no secret: keys are signer references, and issuers are public URLs.
- Server administrators are not part of it: `auth.server_admins` is configuration already.
- It does not say who changed the configuration. That is in the platform's control-plane log (the
  Activity Log for Container Apps, the Kubernetes audit log), which the docs tell operators to
  keep.

#### 4b. The Marketplace package

**Changes to the Bicep** (`deploy/azure-container-apps/main.bicep`):

- **`signerRole`**, `custom` (the default, as today) or `builtin`.
  - The custom role moves to the **key's** scope (tresor-server's recipe makes the same choice),
    and the attestation key gets its own assignment.
  - The package uses `builtin`, which assigns **Key Vault Crypto User** on the key. It does not
    create a role definition, a directory object that would outlive the managed resource group
    and that a managed application's deployment cannot be relied on to create.
  - The built-in role is narrower in scope than a vault-wide role, but it allows more operations
    than the custom one: `update`, `backup`, `encrypt`, `decrypt`, `wrap`, `unwrap`. The keys are
    created with `keyOps: [sign, verify]`, and azurekv refuses a key that allows more. That does not
    bind an identity that holds `update`; the docs say so.
- **An attestation key**, optional: RSA-HSM, tag `kista-purpose: attestation-signing`, with its
  own role assignment.
- **`bootstrap`**, a plain `object` parameter (a user-defined type would make the template
  `languageVersion` 2.0, which managed applications refuse). It is passed into the configuration
  as the `bootstrap` section. Its key references are filled in from the template's own keys, so
  nobody types a key version.
- **A `bootstrap` job** beside `migrate`, which runs `admin bootstrap -dry-run`; with full access,
  the customer starts it.
- **`serverConsoleClients`**, the server console's client (`ui.server_clients`).
- **API versions** recent enough for Microsoft's checks (under two years), and the public URL output
  named `address` (the checks want a property named `url` built with `uri()`).

**The package**, `deploy/azure-marketplace/`:

- **`build.sh`** does, in order:
  1. `az bicep build` of `main.bicep` into `mainTemplate.json`.
  2. Fails unless the template is at `languageVersion` 1.0.
  3. Pins **`image` to the release's digest** (`ghcr.io/hugr-lab/kista@sha256:…`), as a fixed
     value, never a UI field. It fails on a tag.
  4. Forces `signerRole=builtin`.
  5. Adds the customer-usage-attribution deployment named by the plan's tracking ID exactly as
     Partner Center shows it (`pid-…`), from the repository variable `KISTA_MARKETPLACE_PID`. Partner Center cannot inject it into a template that has nested deployments,
     and the database modules are nested deployments.
  6. Checks that every `createUiDefinition` output maps to a parameter, and that no parameter
     without a default is left unmapped.
  7. Writes `app.zip` reproducibly: fixed timestamps (UTC), modes and order; a byte-identical
     rebuild needs the same bicep.

  It also fixes `image` by `allowedValues`, so a deployment through the API cannot run another.
- **`createUiDefinition.json`**, in four steps. The customer prepares the Entra app registrations
  beforehand, as the docs page describes; the UI checks their IDs as GUIDs and cannot create them.
  1. **Basics**: region, the deployment's prefix, and the database (PostgreSQL by default, or SQL
     Server).
  2. **Server administrators**:
     - their Entra tenant;
     - the API app's client ID, which is the audience;
     - the app role their tokens carry;
     - the console's client ID.

     They become a server issuer, `server_audiences`, `server_admins` (`role:…`) and the console
     client. App roles are preferred to groups: groups need `groupMembershipClaims`, and past about
     200 groups the token carries none.
  3. **First tenant**:
     - its name and channel name;
     - the DuckDB version to serve, from a list fixed in the package with its C API (v2.0.0, C API
       v1.5.6, to begin with);
     - its Entra tenant, its API app's client ID (its audience) and its administrators' app role.

     These become the bootstrap's tenant, audience, issuer and grant. Its console client is offered
     only when the tenant's directory is not the server administrators' (see above).
  4. **Size**: vCPUs, replicas, the largest extension file (512 MiB with 1 vCPU), and an
     attestation key.

  Each console client's scopes include `<API app id>/.default`: without it, Entra issues the
  console a Microsoft Graph token.

  The UI checks, read only (`ArmApiControl` GET), that the resource providers the template uses
  are registered:
  - `Microsoft.App`;
  - `Microsoft.DBforPostgreSQL` or `Microsoft.Sql`;
  - `Microsoft.KeyVault`;
  - `Microsoft.Storage`;
  - `Microsoft.OperationalInsights`;
  - `Microsoft.Network`;
  - `Microsoft.ManagedIdentity`.

  While one is not, an info box warns and gives the `az provider register` commands; it does not
  block, since a buyer without read on the subscription would be blocked wrongly, and the
  deployment fails clearly anyway. The UI registers nothing itself: registration needs a
  subscription-level permission the buyer may not have.
- **The plan's settings**, which the owner enters in Partner Center:
  - customer access: **full access** (no deny assignment);
  - publisher access: read-only. No authorization with write and no JIT. If Partner Center asks for
    an authorization, it is Reader;
  - the docs page states both settings, and what read-only shows the publisher:
    - the app's configuration (`KISTA_CONFIG`, which holds no secret);
    - the resources' metadata;
    - the Log Analytics workspace, which holds the request and audit logs.

    The customer may remove that access by deleting the authorization's role assignment.
- **CI** (the `bicep` job) runs:
  - `build.sh`;
  - `bicep lint` with no result, and `bicep build`;
  - Microsoft's certification checks, arm-ttk's `Test-AzTemplate` under `pwsh`, on the unzipped
    package built with an attribution ID. Any failed check fails the job.

  The template's `apiVersions` are brought up to date to pass them.
- **The release** attaches `kista-azure-app-<version>.zip`, with its SHA-256 and a keyless
  signature, like the other assets. It is built in the release's build job, which holds no token:
  the image's digest is known there, from the OCI index the publish job pushes and checks. The
  signing job runs no repository code. Before uploading it to Partner Center, the owner verifies the
  zip against the signed asset (its SHA-256 is in the release's `SHA256SUMS`).
- **Upgrades.** With full access, the customer upgrades by changing the app's and the jobs' image
  to a new release's digest, as the recipe's docs say, or by deploying a new plan version.
  Deployments are incremental.
- **Deletion.** Deleting the application deletes the managed resource group. The vault stays
  soft-deleted for its retention (with purge protection, it cannot be purged). The Container Apps
  environment's infrastructure group goes with the environment.

**Live run.** `deploy/azure/managed-app-live.sh up | check | down | leftovers`:

1. It builds the package for the image it runs and makes a **service-catalog** definition from it. The definition has lock `None` and a Reader authorization for a principal
   other than the runner.
2. It deploys an application from the definition, with parameters equivalent to the UI's answers
   (the form's own expressions run only in the portal, so a changed form is tried in its sandbox).
3. It checks:
   - the bootstrap made the tenant: its channel serves the channel key, the `bootstrap.apply`
     event by `system:bootstrap`, the attestation key added;
   - a server and a tenant administrator act by their Entra app roles;
   - the managed resource group has no deny assignment;
   - the runner can start the `bootstrap` job.
4. It deletes everything and checks for leftovers. The run sets `purgeProtection` off, so the vault
   is purged.

Service catalog is the Marketplace's path without Partner Center. The run needs the owner's yes
before `up`, as every live run does. **Publishing the offer** in Partner Center is the owner's
step, after the live run.

### Docs

- **New pages** under Deployment, in `website/sidebars.ts` and linked from `deployment/index.md`:
  `deployment/aws.md`, `deployment/gcp.md`, `deployment/azure.md`. Each covers:
  - what the recipe makes;
  - deploying it;
  - running a command;
  - the network;
  - the limits;
  - production;
  - destroying it.
- **Updated pages:**
  - `configuration.md`: `-config env:`, `store.ca_pem`, the `aws` and `gcp` sections, and the new
    logins;
  - `security.md`: workload identities, no live secret in Terraform's state, and the tag-condition
    advice;
  - `development.md`: the recipe live runs, their approval, `down` and `leftovers`.
- **Phase 4:**
  - `configuration.md`: the `bootstrap` section;
  - `administration/commands.md`: `admin bootstrap`;
  - `deployment/azure.md`: the `signerRole` and `bootstrap` parameters, the attestation key, and
    a section on the Marketplace application:
    - the Entra app registrations to prepare;
    - what the customer gets: full access;
    - what the publisher's read-only access shows;
    - upgrades and deletion;
  - `observability.md`: `bootstrap.apply` and the actor `system:bootstrap`.
- **Each recipe's README** says what it is and how to apply it, and points at its page.

### Changes to earlier specs

- **0013**:
  - its status line and summary;
  - its phase 2 outline now points here, and phase 2 no longer describes Azure;
  - the Azure key set is one channel key for the recipe, plus attestation keys as needed;
  - `deploy/azure` is now `deploy/azure-container-apps`.
- **0005**: the S3 permissions gain `s3:ListBucketMultipartUploads` and `s3:AbortMultipartUpload`.
- **0003**: the logins `aws` and `gcp`, and `store.ca_pem`.
- **0001**: the follow-up row for 0013.
- **specs/README.md**: the rows for 0013 and 0020.

## Security

- **No live static credential.**
  - KMS, the bucket and the database are reached with the workload's identity.
  - RDS's master password stays in Secrets Manager, readable only by `db-init`'s execution role.
  - GCP's built-in password is changed by `db-init` after its single use.
  - Terraform's state holds no lasting secret: GCP's built-in password is live there (and in the
    `db-init` Secret) only until `db-init` succeeds, and the provider's access token for the
    cluster, about an hour.
- **Narrow tokens.**
  - The database receives a `sqlservice.login` token (GCP) or an RDS token for one host and user
    (AWS), never a general cloud token.
  - Tokens are made per connection and never logged.
- **Least privilege.**
  - KMS: AWS keys by purpose tag, GCP by key ring, Azure by a role on each key (custom, or the
    built-in Key Vault Crypto User in the Marketplace package).
  - Storage: one bucket or container, with only the actions kista calls.
  - Database: one user. The Azure trade-off above is the exception, and it is stated.
  - Spec 0004's checks at open still apply: purpose tag, key spec, HSM, operations.
- **The configuration in the environment** holds no secret. With `env:`, whoever can set that
  variable decides every setting, file-only ones included: the boundary becomes who can edit the
  task's or the app's environment, the people who could replace a mounted file. `store.ca_pem` is
  file-only, since a trust anchor is no override. The `gcp` token is not bound to a host, as a
  password or an Entra token is not: whoever can change `store.dsn` can receive it. The config
  check refuses secrets in the places it can see (`store.dsn`), and the docs say who can read a
  task's or an app's environment.
- **Private by default.** Database and bucket have no public access, and the service is reached
  only through the load balancer.
  - `trusted_proxies` names the load balancer's ranges.
  - The network rules admit only the load balancer: security groups, the NetworkPolicy, the VNet.
  - The live run checks that the audit records the caller's address.
- **The bootstrap** holds no secret. It never undoes an administrator's change: it applies once,
  and refuses objects that exist and differ instead of overwriting them. It never adds a key, an
  issuer or a grant to a tenant it did not make, unless `-adopt` is given. Its events carry the
  configuration's source and `system:bootstrap`, an actor no request can produce. Who changed the
  configuration is in the platform's control-plane log.
- **The managed application.** The customer keeps full access to its resources, so the security
  of its keys and data is in its own hands, as with the recipe. The publisher holds read-only
  access: configuration with no secret, resource metadata and the logs. It has no write access and
  no elevation, so it can neither sign as the customer's channel nor change the image. The image
  is pinned by digest in the package, and the package is a signed release asset. The signer's
  built-in role is on one key only, and its extra operations are stated.
- **The CA inline.** `store.ca_pem` replaces a file, not a check: `verify-full` still applies, and
  pgx's system roots are not added beside it.
- **Live runs.**
  - Each run has an identity of its own (an IAM user or role, a project, a resource group), removed
    afterwards.
  - Its resources are tagged `purpose=kista-live`.
  - Nothing secret is printed.
  - `leftovers` proves the cleanup.

## Testing

- **Phase 0 (Go):**
  - `-config env:`: the size cap, known fields, the overrides after it, a missing variable;
  - `store.ca_pem` with `verify-full`, combined with `sslrootcert` (refused), and an invalid PEM;
  - the `aws` login: `BuildAuthToken` with static test credentials (the token's host, port, user, region and expiry), the
    connection's host, port and user, and a multi-host DSN refused;
  - the `gcp` login: a fake metadata server asked for `sqlservice.login` only, and the DSN user
    rule;
  - config validation of the new sections and kinds, including a password beside `entra` now
    refused;
  - the trailing-dot SAN: with the dot it verifies, without it it does not, through a real TLS handshake with `ca_pem`;
  - a token login against the test PostgreSQL: the store asks it with the connection's host, port and user;
  - the chart's checks on the new identities.
- **Phase 4a (Go, every engine):**
  - validation:
    - the section's fields;
    - a console client at a server issuer's URL;
    - principals of another issuer;
    - `KISTA_BOOTSTRAP_*` refused, since the section is file-only;
  - a first apply on an empty database: each object with its usual event, then the row and
    `bootstrap.apply` (subject, source, digest);
  - the authorizer admits `system:bootstrap` and no other system actor; a principal spelled
    `system:bootstrap` is refused;
  - a second start: nothing applied. With a changed section, `serve` warns once and
    `admin bootstrap` exits `1`; `-accept` records the new digest;
  - the digest stable across YAML key order and key versions;
  - each "different" row of the table refused, with nothing written:
    - another kind;
    - a suspended or deleted tenant;
    - an audience held by another tenant;
    - a channel with another key;
    - a fingerprint used elsewhere;
    - an issuer whose `required_claims` differ;
    - another console client;
  - adoption: `serve` refuses to create in an existing tenant, and records the row when everything
    is the same; `-adopt` creates;
  - a failure midway: `serve` exits non-zero without binding, and the next start converges;
  - two replicas (on SQLite, a `serve` and an `admin bootstrap`): one apply, and a replica that
    times out waiting for the lease;
  - `-dry-run` takes no lease and writes nothing;
  - `-rearm` with its event;
  - `serve` does not bind before the bootstrap ends.
- **CI:**
  - `terraform fmt`, `validate` and `terraform test` with mock providers;
  - `az bicep build`; from 4b, `deploy/azure-marketplace/build.sh` (its `languageVersion`, image
    digest and mapping checks) and `Test-AzMarketplacePackage`.
- **Live**, once per phase: `check`, then `down`, then `leftovers` empty but for timed retentions.

## Alternatives considered

- **Cloud Run for GCP**, as tresor-server uses: rejected for its HTTP/1 caps, its redirect and its
  in-memory disk (Problem). GKE costs a cluster, and Autopilot keeps that cost per pod.
- **EKS with Terraform for AWS.** EKS is covered by the chart and the live run. ECS is what an AWS
  user without Kubernetes reaches for: no request cap, up to 200 GiB of ephemeral disk, and an ALB
  that forwards http.
- **An init container writing the configuration file.** It needs an image with a shell (kista's
  is distroless), pinned and maintained besides kista. `-config env:` is a few lines in kista and
  serves Fargate and Container Apps alike.
- **A database password in the cloud's secret manager.** It is a static secret where the platform
  has an identity. `password_file` and `password_env` remain for those who want it.
- **One reusable Terraform module per cloud.** Users edit recipes, and a module's interface would
  freeze choices that belong to them.

## Follow-ups

- **Cloud Run**, once kista serves h2c and a recipe adds an external load balancer, if users ask.
- **More live coverage**: EKS Pod Identity and instance roles; Azure SQL with Entra.
- **Bundle keys** (spec 0014) in AWS KMS and Cloud KMS.
- **A generic ephemeral volume** in the chart, for spools larger than Autopilot's 10 GiB.
