# kista

A trusted repository for [DuckDB](https://duckdb.org) extensions. *Kista* is Old Norse / Swedish for
"chest".

- **Mirror** the official core and community extensions: DuckDB's signature is verified at intake,
  and every binary is **re-signed with your channel's key** (core extensions can also be served
  byte-identical, so DuckDB can still autoload them). A signature from your repository then means
  "checked and allowed by us", not only "built by DuckDB".
- **Publish** your own extension builds under the same key.
- **Public and private extensions**: a public extension is served to anyone, a private one only
  with a bearer token.

DuckDB 2.0 uses it as a trusted extension repository with no plugin:

```sql
SET allow_extension_repositories = 'allowed';  -- DuckDB adds a repository by its prefix only when allowed
CREATE EXTENSION REPOSITORY corp WITH PREFIX 'https://extensions.example.com/acme/prod';  -- keys from .well-known
INSTALL httpfs FROM corp;
LOAD httpfs FROM corp;
```

Status: early development. In place: the extension file format and signing (spec 0002); the store
on PostgreSQL, SQL Server and SQLite, tenants, channels and key rotation, with `kista admin`
(spec 0003); signing keys in HashiCorp Vault / OpenBao and Azure Key Vault / Managed HSM behind named
key sources (spec 0004; AWS KMS and Google Cloud KMS follow); extension bodies stored once, in
one storage domain: a local directory, an S3-compatible bucket or Azure Blob Storage, and served with
every byte verified (spec 0005; Google Cloud Storage follows); releases in signed channels and
`kista serve`, with key rotation that re-signs, Bearer tokens from each tenant's own issuers, and
grants for private extensions (spec 0006). See `specs/`. Enterest is the hosted service built on kista.

Documentation: https://hugr-lab.github.io/duckdb-extension-repository/ (the source is in `website/`).

Contributing: see [CONTRIBUTING.md](CONTRIBUTING.md) - issues first for larger changes, and every commit signed
off (DCO).

Licensed under the Apache License, Version 2.0.
