-- +min_reader 58
-- spec 0049: a tenant's credentials: an OAuth 2.0 client_credentials login with private_key_jwt,
-- no secret in it. A row names the client key that signs its assertion (key_id), and an upstream
-- names the row as tenant:<name>. A client key named by a row is not retired: the retire reads this
-- table under the tenant's upstream lock. A replica at schema level 57 retires a client key without
-- that read, and a credential would be left naming a key that signs nothing: it no longer starts
-- here. (Fetching is not the reason: such a replica does not find tenant:<name> and fails closed.
-- Nor is the reaper, which runs only on a binary at the database's schema level, nor the deletion
-- record: a credential leaves nothing in a key source.)
CREATE TABLE tenant_credentials (
	id         nvarchar(36) COLLATE Latin1_General_100_BIN2 PRIMARY KEY,
	tenant_id  nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL REFERENCES tenants (id) ON DELETE NO ACTION,
	name       nvarchar(32) COLLATE Latin1_General_100_BIN2 NOT NULL,
	token_url  nvarchar(1024) COLLATE Latin1_General_100_BIN2 NOT NULL,
	client_id  nvarchar(255) COLLATE Latin1_General_100_BIN2 NOT NULL,
	scope      nvarchar(1024) COLLATE Latin1_General_100_BIN2 NULL,
	audience   nvarchar(255) COLLATE Latin1_General_100_BIN2 NULL,
	prefix     nvarchar(1024) COLLATE Latin1_General_100_BIN2 NOT NULL,
	key_id     nvarchar(36) COLLATE Latin1_General_100_BIN2 NOT NULL REFERENCES client_keys (id) ON DELETE NO ACTION,
	version    bigint NOT NULL,
	created_at datetime2(6) NOT NULL,
	created_by nvarchar(400) COLLATE Latin1_General_100_BIN2 NOT NULL,
	changed_at datetime2(6) NOT NULL,
	changed_by nvarchar(400) COLLATE Latin1_General_100_BIN2 NOT NULL,
	CONSTRAINT uq_tenant_credentials_name UNIQUE (tenant_id, name)
)
-- +statement
-- the client key's foreign key, and "which credentials name this key"
CREATE INDEX ix_tenant_credentials_key ON tenant_credentials (key_id)
