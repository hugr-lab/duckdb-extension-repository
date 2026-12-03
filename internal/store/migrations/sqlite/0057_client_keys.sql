-- +min_reader 57
-- spec 0049: a tenant's client keys: RSA keys in the server's key sources that sign the
-- private_key_jwt assertion of the tenant's credentials. A key is live or retired (retired_at). Its
-- fingerprint is registered in key_fingerprints, so one key is never a channel, an attestation and
-- a client key. An older replica that starts a tenant's deletion would not list the tenant's client
-- keys in the deletion record, the keys its operator is told to retire in their key source, while a
-- current replica's reaper deletes the rows: it no longer starts here. (The reaper itself is not
-- the reason: it runs only on a binary at the database's schema level.)
CREATE TABLE client_keys (
	id          TEXT PRIMARY KEY,
	tenant_id   TEXT NOT NULL REFERENCES tenants (id) ON DELETE NO ACTION,
	fingerprint TEXT NOT NULL UNIQUE REFERENCES key_fingerprints (fingerprint) ON DELETE NO ACTION,
	signer_ref  TEXT NOT NULL,
	public_key  BLOB NOT NULL,
	created_at  TEXT NOT NULL,
	created_by  TEXT NOT NULL,
	retired_at  TEXT NULL,
	retired_by  TEXT NULL,
	version     INTEGER NOT NULL
)
-- +statement
-- a tenant's list, the reaper's deletes, and the tenant's foreign key
CREATE INDEX ix_client_keys_tenant ON client_keys (tenant_id)
