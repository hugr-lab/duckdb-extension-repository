-- +min_reader 57
-- spec 0049: a tenant's client keys: RSA keys in the server's key sources that sign the
-- private_key_jwt assertion of the tenant's credentials. A key is live or retired (retired_at). Its
-- fingerprint is registered in key_fingerprints, so one key is never a channel, an attestation and
-- a client key. An older replica that starts a tenant's deletion would not list the tenant's client
-- keys in the deletion record, the keys its operator is told to retire in their key source, while a
-- current replica's reaper deletes the rows: it no longer starts here. (The reaper itself is not
-- the reason: it runs only on a binary at the database's schema level.)
CREATE TABLE client_keys (
	id          varchar(36) PRIMARY KEY,
	tenant_id   varchar(36) NOT NULL REFERENCES tenants (id) ON DELETE NO ACTION,
	fingerprint varchar(80) NOT NULL UNIQUE REFERENCES key_fingerprints (fingerprint) ON DELETE NO ACTION,
	signer_ref  varchar(2048) NOT NULL,
	public_key  bytea NOT NULL,
	created_at  timestamptz NOT NULL,
	created_by  varchar(400) NOT NULL,
	retired_at  timestamptz NULL,
	retired_by  varchar(400) NULL,
	version     bigint NOT NULL
)
-- +statement
-- a tenant's list, the reaper's deletes, and the tenant's foreign key
CREATE INDEX ix_client_keys_tenant ON client_keys (tenant_id)
