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
	id           varchar(36) PRIMARY KEY,
	name         varchar(32) NOT NULL,
	token_url    varchar(1024) NOT NULL,
	client_id    varchar(255) NOT NULL,
	scope        varchar(1024) NULL,
	audience     varchar(255) NULL,
	prefix       varchar(1024) NOT NULL,
	allow_public boolean NOT NULL,
	version      bigint NOT NULL,
	created_at   timestamptz NOT NULL,
	created_by   varchar(400) NOT NULL,
	changed_at   timestamptz NOT NULL,
	changed_by   varchar(400) NOT NULL,
	CONSTRAINT uq_credentials_name UNIQUE (name)
)
