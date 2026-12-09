-- +min_reader 73
-- spec 0053 phase 5b-4: credentials at the server. A credential row (spec 0049's, simplified) is the
-- server's: an OAuth 2.0 client_credentials login with private_key_jwt that a server administrator
-- writes, no secret in it, its assertion signed by the server's one client key, a setting
-- (upstreams.client_key), so client_keys goes, with its rows (signer references: the setting names
-- the key now). Their fingerprints stay in key_fingerprints, marked a client key's ('client-key', the
-- server's client key's mark): such a key may become the server's client key, never a channel key. A
-- row's name is unique and shares one name space with the configuration file's credentials;
-- allow_public is the row's own.
-- The precheck (Go: liftClean) refuses a store holding a tenant's credential (names cannot be merged
-- across tenants: "start from a fresh store"), as it refuses an upstream or a build. An older replica
-- reads tenant_credentials and client_keys, so it no longer runs here.
DROP TABLE tenant_credentials
-- +statement
UPDATE key_fingerprints SET key_id = 'client-key' WHERE fingerprint IN (SELECT fingerprint FROM client_keys)
-- +statement
DROP TABLE client_keys
-- +statement
CREATE TABLE credentials (
	id           nvarchar(36) COLLATE Latin1_General_100_BIN2 PRIMARY KEY,
	name         nvarchar(32) COLLATE Latin1_General_100_BIN2 NOT NULL,
	token_url    nvarchar(1024) COLLATE Latin1_General_100_BIN2 NOT NULL,
	client_id    nvarchar(255) COLLATE Latin1_General_100_BIN2 NOT NULL,
	scope        nvarchar(1024) COLLATE Latin1_General_100_BIN2 NULL,
	audience     nvarchar(255) COLLATE Latin1_General_100_BIN2 NULL,
	prefix       nvarchar(1024) COLLATE Latin1_General_100_BIN2 NOT NULL,
	allow_public bit NOT NULL,
	version      bigint NOT NULL,
	created_at   datetime2(6) NOT NULL,
	created_by   nvarchar(400) COLLATE Latin1_General_100_BIN2 NOT NULL,
	changed_at   datetime2(6) NOT NULL,
	changed_by   nvarchar(400) COLLATE Latin1_General_100_BIN2 NOT NULL,
	CONSTRAINT uq_credentials_name UNIQUE (name)
)
