package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The server's credential rows (spec 0049, simplified by spec 0053 phase 5b-4): an OAuth 2.0
// client_credentials login with private_key_jwt that a server administrator writes. A row holds no
// secret: its assertion is signed by the server's one client key (upstreams.client_key). A row's
// name is unique, and one name space with the configuration file's credentials: an upstream names
// either by its bare name. Every write runs under CredentialLock, as do the reads that guard one: a
// row's removal and an upstream's add or credential change that names a row.

// MaxCredentials is the most credential rows the server holds (limits.ceilings.credentials).
var MaxCredentials = 100

// CredentialLock is the lock of the credential rows: their writes, and an upstream's add or
// credential change that names a row, so no row is removed between the check and the write.
func CredentialLock() string { return "kista/credentials" }

// Credential is one credential row.
type Credential struct {
	ID, Name             string
	TokenURL, ClientID   string
	Scope, Audience      string // "": none
	Prefix               string // the https prefix its token is sent under; never changed
	AllowPublic          bool   // what it brings may be made public
	Version              int64
	CreatedAt, ChangedAt time.Time
	CreatedBy, ChangedBy string
}

const credentialCols = `id, name, token_url, client_id, scope, audience, prefix, allow_public, version, created_at, created_by,
changed_at, changed_by`

func scanCredential(r interface{ Scan(...any) error }) (Credential, error) {
	var c Credential
	var scope, aud sql.NullString
	err := r.Scan(&c.ID, &c.Name, &c.TokenURL, &c.ClientID, &scope, &aud, &c.Prefix, &c.AllowPublic, &c.Version,
		scanTime{&c.CreatedAt}, &c.CreatedBy, scanTime{&c.ChangedAt}, &c.ChangedBy)
	c.Scope, c.Audience = scope.String, aud.String
	return c, err
}

// InsertCredential inserts a row: ErrExists for a name taken, ErrInvalid at the server's ceiling.
// The caller holds CredentialLock.
func (t *Tx) InsertCredential(ctx context.Context, c *Credential, actor string) error {
	var n int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM credentials").Scan(&n); err != nil {
		return err
	}
	if n >= MaxCredentials {
		return fmt.Errorf("%w: the server holds at most %d credential rows (limits.ceilings.credentials)", ErrInvalid, MaxCredentials)
	}
	now := t.Now()
	c.ID, c.Version, c.CreatedAt, c.CreatedBy, c.ChangedAt, c.ChangedBy = NewID(), 1, now, actor, now, actor
	_, err := t.exec(ctx, `INSERT INTO credentials (id, name, token_url, client_id, scope, audience, prefix, allow_public, version,
created_at, created_by, changed_at, changed_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Name, c.TokenURL, c.ClientID, nullable(c.Scope), nullable(c.Audience), c.Prefix, c.AllowPublic, c.Version,
		t.s.d.timeArg(now), actor, t.s.d.timeArg(now), actor)
	return t.s.mapErr(err, "credential "+c.Name)
}

// UpdateCredential writes a row's members that may change (compare-and-set on expected, its
// version): the name and the prefix never do.
func (t *Tx) UpdateCredential(ctx context.Context, c *Credential, expected int64, actor string) error {
	now := t.Now()
	return t.cas(ctx, `UPDATE credentials SET token_url = ?, client_id = ?, scope = ?, audience = ?, allow_public = ?, changed_at = ?,
changed_by = ?, version = version + 1 WHERE id = ? AND version = ?`,
		[]any{c.TokenURL, c.ClientID, nullable(c.Scope), nullable(c.Audience), c.AllowPublic, t.s.d.timeArg(now), actor, c.ID, expected},
		func() { c.Version, c.ChangedAt, c.ChangedBy = expected+1, now, actor })
}

// DeleteCredential removes a row (compare-and-set on its version).
func (t *Tx) DeleteCredential(ctx context.Context, c Credential) error {
	return t.cas(ctx, "DELETE FROM credentials WHERE id = ? AND version = ?", []any{c.ID, c.Version}, func() {})
}

// GetCredential reads a row by name in a transaction.
func (t *Tx) GetCredential(ctx context.Context, name string) (Credential, error) {
	c, err := scanCredential(t.queryRow(ctx, "SELECT "+credentialCols+" FROM credentials WHERE name = ?", name))
	return c, notFound(err, "credential "+name)
}

// GetCredential reads a row by name.
func (s *Store) GetCredential(ctx context.Context, name string) (Credential, error) {
	c, err := scanCredential(s.db.QueryRowContext(ctx, s.d.rebind("SELECT "+credentialCols+" FROM credentials WHERE name = ?"), name))
	return c, notFound(err, "credential "+name)
}

// Credentials reads every row, by name (at most limits.ceilings.credentials).
func (s *Store) Credentials(ctx context.Context) ([]Credential, error) {
	var out []Credential
	err := s.eachRow(ctx, "SELECT "+credentialCols+" FROM credentials ORDER BY name", nil, func(sc func(...any) error) error {
		c, err := scanCredential(scanFunc(sc))
		if err != nil {
			return err
		}
		out = append(out, c)
		return nil
	})
	return out, err
}

// CredentialUse is an upstream that names a credential: until spec 0053's phase 5b-6 an upstream is a
// tenant's.
type CredentialUse struct {
	TenantID, Tenant, Upstream string
}

// credentialUses is the read of the upstreams that name a credential: of live tenants only (a tenant
// in deletion runs nothing and its upstreams go with it), by tenant and name.
const credentialUses = `SELECT u.credential, t.id, t.name, u.name FROM upstreams u JOIN tenants t ON t.id = u.tenant_id
WHERE t.deleting_at IS NULL AND u.credential `

func collectUses(sc func(...any) error, out map[string][]CredentialUse) error {
	var name string
	var use CredentialUse
	if err := sc(&name, &use.TenantID, &use.Tenant, &use.Upstream); err != nil {
		return err
	}
	out[name] = append(out[name], use)
	return nil
}

// UpstreamsNaming lists the upstreams that name a credential, by tenant and name: the "in use" read
// of a row's removal, made in its transaction.
func (t *Tx) UpstreamsNaming(ctx context.Context, name string) ([]CredentialUse, error) {
	out := map[string][]CredentialUse{}
	err := t.each(ctx, credentialUses+"= ? ORDER BY t.name, u.name", []any{name}, func(r *sql.Rows) error {
		return collectUses(r.Scan, out)
	})
	return out[name], err
}

// CredentialUses maps each credential row's name that an upstream names to those upstreams, by
// tenant and name.
func (s *Store) CredentialUses(ctx context.Context) (map[string][]CredentialUse, error) {
	out := map[string][]CredentialUse{}
	err := s.eachRow(ctx, credentialUses+"IN (SELECT name FROM credentials) ORDER BY t.name, u.name", nil,
		func(sc func(...any) error) error { return collectUses(sc, out) })
	return out, err
}

// ClientKeyMark is the key id key_fingerprints records for a client key: the server's
// (upstreams.client_key; spec 0053 phase 5b-4), now or before, and a tenant's client key of spec 0049
// (migration 0073 marks them so).
const ClientKeyMark = "client-key"

// ErrKeyTaken is a fingerprint registered to another key: a channel key's or an attestation key's,
// current or former.
var ErrKeyTaken = errors.New("store: the key is registered as another key")

// UpstreamsNamingNone lists the upstreams of live tenants whose credential names no credential row,
// as "<tenant>/<upstream> (<credential>)", by tenant and name: the caller leaves out the file's
// entries. A start warns about the rest (spec 0053 phase 5b-4).
func (s *Store) UpstreamsNamingNone(ctx context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	err := s.eachRow(ctx, credentialUses+`<> '' AND u.credential NOT IN (SELECT name FROM credentials) ORDER BY t.name, u.name`, nil,
		func(sc func(...any) error) error {
			var name, id, tenant, upstream string
			if err := sc(&name, &id, &tenant, &upstream); err != nil {
				return err
			}
			out[name] = append(out[name], tenant+"/"+upstream)
			return nil
		})
	return out, err
}

// ClaimClientKey registers a fingerprint as the server's client key, when no key holds it; one a
// client key held already (ClientKeyMark) is the same key, so it passes. Any other is ErrKeyTaken: a
// channel key or an attestation key, current or former, never becomes the client key, and once
// claimed the fingerprint never becomes a channel key (InsertKey meets it).
func (s *Store) ClaimClientKey(ctx context.Context, fingerprint string) error {
	err := s.claimClientKey(ctx, fingerprint)
	if errors.Is(err, ErrExists) { // another replica's claim came first: read it
		err = s.claimClientKey(ctx, fingerprint)
	}
	return err
}

func (s *Store) claimClientKey(ctx context.Context, fingerprint string) error {
	return s.InTx(ctx, "", func(tx *Tx) error {
		var owner string
		err := tx.queryRow(ctx, "SELECT key_id FROM key_fingerprints WHERE fingerprint = ?", fingerprint).Scan(&owner)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.exec(ctx, "INSERT INTO key_fingerprints (fingerprint, key_id) VALUES (?, ?)", fingerprint, ClientKeyMark); err != nil {
				return s.mapErr(err, "key fingerprint")
			}
			return nil
		case err != nil:
			return err
		case owner != ClientKeyMark:
			return fmt.Errorf("%w: %s", ErrKeyTaken, fingerprint)
		}
		return nil
	})
}
