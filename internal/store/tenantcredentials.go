package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// A tenant's credentials (spec 0049): an OAuth 2.0 client_credentials login with private_key_jwt
// that a tenant's administrator writes. A row holds no secret: it names the tenant's client key
// that signs its assertion. An upstream names a row as tenant:<name> (TenantCredentialRef). Every
// write runs under the tenant's upstream lock (TenantUpstreamLock), as do the reads that guard one:
// a key's retire, a credential's removal, an upstream's add or change that names a credential.

// MaxCredentials is the most credentials a tenant holds (limits.ceilings.credentials).
var MaxCredentials = 20

// TenantCredentialPrefix starts the name an upstream gives a tenant's credential; a configured
// credential's name never holds a colon.
const TenantCredentialPrefix = "tenant:"

// TenantCredentialRef is how an upstream names a tenant's credential.
func TenantCredentialRef(name string) string { return TenantCredentialPrefix + name }

// TenantCredential is one credential of a tenant.
type TenantCredential struct {
	ID, TenantID, Name   string
	TokenURL, ClientID   string
	Scope, Audience      string // "": none
	Prefix               string // the https prefix its token is sent under; never changed
	KeyID                string // the tenant's client key that signs the assertion
	Version              int64
	CreatedAt, ChangedAt time.Time
	CreatedBy, ChangedBy string
}

const tenantCredentialCols = `c.id, c.tenant_id, c.name, c.token_url, c.client_id, c.scope, c.audience, c.prefix, c.key_id, c.version,
c.created_at, c.created_by, c.changed_at, c.changed_by`

func scanTenantCredential(r interface{ Scan(...any) error }) (TenantCredential, error) {
	var c TenantCredential
	var scope, aud sql.NullString
	err := r.Scan(&c.ID, &c.TenantID, &c.Name, &c.TokenURL, &c.ClientID, &scope, &aud, &c.Prefix, &c.KeyID, &c.Version,
		scanTime{&c.CreatedAt}, &c.CreatedBy, scanTime{&c.ChangedAt}, &c.ChangedBy)
	c.Scope, c.Audience = scope.String, aud.String
	return c, err
}

func collectTenantCredentials(rows *sql.Rows, err error) ([]TenantCredential, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TenantCredential
	for rows.Next() {
		c, err := scanTenantCredential(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// InsertTenantCredential inserts a credential: ErrExists for a name taken, ErrInvalid at the
// tenant's ceiling. The caller holds the tenant's upstream lock.
func (t *Tx) InsertTenantCredential(ctx context.Context, c *TenantCredential, actor string) error {
	var n int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM tenant_credentials WHERE tenant_id = ?", c.TenantID).Scan(&n); err != nil {
		return err
	}
	if n >= MaxCredentials {
		return fmt.Errorf("%w: a tenant holds at most %d credentials", ErrInvalid, MaxCredentials)
	}
	now := t.Now()
	c.ID, c.Version, c.CreatedAt, c.CreatedBy, c.ChangedAt, c.ChangedBy = NewID(), 1, now, actor, now, actor
	_, err := t.exec(ctx, `INSERT INTO tenant_credentials (id, tenant_id, name, token_url, client_id, scope, audience, prefix, key_id, version,
created_at, created_by, changed_at, changed_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.TenantID, c.Name, c.TokenURL, c.ClientID, nullable(c.Scope), nullable(c.Audience), c.Prefix, c.KeyID, c.Version,
		t.s.d.timeArg(now), actor, t.s.d.timeArg(now), actor)
	return t.s.mapErr(err, "credential "+c.Name)
}

// UpdateTenantCredential writes a credential's members that may change (compare-and-set on
// expected, its version): the name and the prefix never do.
func (t *Tx) UpdateTenantCredential(ctx context.Context, c *TenantCredential, expected int64, actor string) error {
	now := t.Now()
	return t.cas(ctx, `UPDATE tenant_credentials SET token_url = ?, client_id = ?, scope = ?, audience = ?, key_id = ?, changed_at = ?,
changed_by = ?, version = version + 1 WHERE id = ? AND version = ?`,
		[]any{c.TokenURL, c.ClientID, nullable(c.Scope), nullable(c.Audience), c.KeyID, t.s.d.timeArg(now), actor, c.ID, expected},
		func() { c.Version, c.ChangedAt, c.ChangedBy = expected+1, now, actor })
}

// DeleteTenantCredential removes a credential (compare-and-set on its version).
func (t *Tx) DeleteTenantCredential(ctx context.Context, c TenantCredential) error {
	return t.cas(ctx, "DELETE FROM tenant_credentials WHERE id = ? AND version = ?", []any{c.ID, c.Version}, func() {})
}

// GetTenantCredential reads a tenant's credential by name in a transaction.
func (t *Tx) GetTenantCredential(ctx context.Context, tenantID, name string) (TenantCredential, error) {
	c, err := scanTenantCredential(t.queryRow(ctx, "SELECT "+tenantCredentialCols+" FROM tenant_credentials c WHERE c.tenant_id = ? AND c.name = ?",
		tenantID, name))
	return c, notFound(err, "credential "+name)
}

const tenantCredentialByTenantName = "SELECT " + tenantCredentialCols +
	" FROM tenant_credentials c JOIN tenants t ON t.id = c.tenant_id WHERE t.name = ? AND c.name = ?"

// TenantCredentialOf reads the credential name of the tenant named tenant in a transaction: what an
// upstream's tenant:<name> resolves to.
func (t *Tx) TenantCredentialOf(ctx context.Context, tenant, name string) (TenantCredential, error) {
	c, err := scanTenantCredential(t.queryRow(ctx, tenantCredentialByTenantName, tenant, name))
	return c, notFound(err, "credential "+name)
}

// TenantCredentialOf reads the credential name of the tenant named tenant.
func (s *Store) TenantCredentialOf(ctx context.Context, tenant, name string) (TenantCredential, error) {
	c, err := scanTenantCredential(s.db.QueryRowContext(ctx, s.d.rebind(tenantCredentialByTenantName), tenant, name))
	return c, notFound(err, "credential "+name)
}

// TenantCredentials reads a tenant's credentials in a transaction, by name.
func (t *Tx) TenantCredentials(ctx context.Context, tenantID string) ([]TenantCredential, error) {
	return collectTenantCredentials(t.query(ctx, "SELECT "+tenantCredentialCols+" FROM tenant_credentials c WHERE c.tenant_id = ? ORDER BY c.name", tenantID))
}

// TenantCredentials reads a tenant's credentials, by name.
func (s *Store) TenantCredentials(ctx context.Context, tenantID string) ([]TenantCredential, error) {
	return collectTenantCredentials(s.query(ctx, "SELECT "+tenantCredentialCols+" FROM tenant_credentials c WHERE c.tenant_id = ? ORDER BY c.name", tenantID))
}

// UpstreamsNaming lists the names of a tenant's upstreams whose credential is ref, by name: the "in
// use" read of a credential's removal, made in its transaction.
func (t *Tx) UpstreamsNaming(ctx context.Context, tenantID, ref string) ([]string, error) {
	return collectStrings(t.query(ctx, "SELECT name FROM upstreams WHERE tenant_id = ? AND credential = ? ORDER BY name", tenantID, ref))
}

// CredentialUses maps each credential of a tenant that an upstream names to those upstreams' names.
func (s *Store) CredentialUses(ctx context.Context, tenantID string) (map[string][]string, error) {
	rows, err := s.query(ctx, "SELECT credential, name FROM upstreams WHERE tenant_id = ? AND credential LIKE 'tenant:%' ORDER BY name", tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var ref, name string
		if err := rows.Scan(&ref, &name); err != nil {
			return nil, err
		}
		out[ref[len(TenantCredentialPrefix):]] = append(out[ref[len(TenantCredentialPrefix):]], name)
	}
	return out, rows.Err()
}

func collectStrings(rows *sql.Rows, err error) ([]string, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// TenantCredentialUse is a tenant's credential as the server's operator sees it in use: one row per
// upstream that names it.
type TenantCredentialUse struct {
	Tenant, Credential, Prefix, TokenURL string
	Upstream                             string
	// ForwardsUsage: the upstream sends this tenant's usage to its source with the credential's token
	// (spec 0012). Relays: it is one whose licences are relayed (a repository, online), when the
	// server relays licences at all.
	ForwardsUsage, Relays bool
}

// TenantCredentialUses lists the credentials of live tenants that an upstream names, by tenant,
// credential and upstream.
func (s *Store) TenantCredentialUses(ctx context.Context) ([]TenantCredentialUse, error) {
	type key struct{ tenantID, name string }
	creds := map[key]TenantCredentialUse{}
	err := s.eachRow(ctx, `SELECT c.tenant_id, t.name, c.name, c.prefix, c.token_url FROM tenant_credentials c JOIN tenants t ON t.id = c.tenant_id
WHERE t.deleting_at IS NULL`, nil, func(sc func(...any) error) error {
		var id string
		var u TenantCredentialUse
		if err := sc(&id, &u.Tenant, &u.Credential, &u.Prefix, &u.TokenURL); err != nil {
			return err
		}
		creds[key{id, u.Credential}] = u
		return nil
	})
	if err != nil {
		return nil, err
	}
	var out []TenantCredentialUse
	err = s.eachRow(ctx, `SELECT u.tenant_id, u.credential, u.name, u.usage, u.kind, u.mode FROM upstreams u JOIN tenants t ON t.id = u.tenant_id
WHERE u.credential LIKE 'tenant:%' AND t.deleting_at IS NULL ORDER BY t.name, u.credential, u.name`, nil, func(sc func(...any) error) error {
		var tenantID, ref, name, usage, kind, mode string
		if err := sc(&tenantID, &ref, &name, &usage, &kind, &mode); err != nil {
			return err
		}
		c, ok := creds[key{tenantID, ref[len(TenantCredentialPrefix):]}]
		if !ok {
			return nil // removed between the two reads
		}
		online := kind == UpstreamRepo && mode != ModeBundle
		c.Upstream, c.ForwardsUsage, c.Relays = name, online && usage == UsageForward, online
		out = append(out, c)
		return nil
	})
	return out, err
}

// CredentialsNaming maps each client key of a tenant to the names of the credentials that name it,
// by name: the "in use" read of a key's retire, made in its transaction.
func (t *Tx) CredentialsNaming(ctx context.Context, tenantID string) (map[string][]string, error) {
	return credentialsNaming(t.query(ctx, "SELECT key_id, name FROM tenant_credentials WHERE tenant_id = ? ORDER BY name", tenantID))
}

// CredentialsNaming maps each client key of a tenant to the names of the credentials that name it.
func (s *Store) CredentialsNaming(ctx context.Context, tenantID string) (map[string][]string, error) {
	return credentialsNaming(s.query(ctx, "SELECT key_id, name FROM tenant_credentials WHERE tenant_id = ? ORDER BY name", tenantID))
}

func credentialsNaming(rows *sql.Rows, err error) (map[string][]string, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var key, name string
		if err := rows.Scan(&key, &name); err != nil {
			return nil, err
		}
		out[key] = append(out[key], name)
	}
	return out, rows.Err()
}
