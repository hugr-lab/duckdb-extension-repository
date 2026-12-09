package store

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"time"
)

// IssuerURLs lists every tenant's issuer records as (tenant id, name, URL, explicit jwks_uri or ""):
// kista serve warns about records at GitHub Actions' URL, which are never used (spec 0008, 0023), and
// about hosts off egress.hosts (spec 0044).
func (s *Store) IssuerURLs(ctx context.Context) ([][4]string, error) {
	return textRows[[4]string](ctx, s, "SELECT tenant_id, name, url, jwks_uri FROM issuers ORDER BY tenant_id, name")
}

// UpstreamPrefixes lists every tenant's upstreams as (tenant id, name, kind, mode, prefix or ""):
// kista serve warns about hosts off egress.hosts (spec 0044).
func (s *Store) UpstreamPrefixes(ctx context.Context) ([][5]string, error) {
	return textRows[[5]string](ctx, s, "SELECT tenant_id, name, kind, mode, prefix FROM upstreams ORDER BY tenant_id, name")
}

// textRows reads a query's rows of text columns, as many as R holds (NULL as "").
func textRows[R [4]string | [5]string](ctx context.Context, s *Store, query string) ([]R, error) {
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []R
	for rows.Next() {
		var r R
		ns := make([]sql.NullString, len(r))
		dst := make([]any, len(r))
		for i := range ns {
			dst[i] = &ns[i]
		}
		if err := rows.Scan(dst...); err != nil {
			return nil, err
		}
		for i := range ns {
			r[i] = ns[i].String
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PublisherKey is one of a tenant's public SSH keys (spec 0023; spec 0053 phase 5a-3: the tenant's,
// no publisher's): a request it signs publishes as the tenant. Only the public key is stored.
type PublisherKey struct {
	ID, TenantID string
	Type         string // ssh-ed25519 or ecdsa-sha2-nistp256
	PublicKey    string // the OpenSSH line without a comment
	Fingerprint  string // SHA256:<unpadded base64>
	Title        string
	ExpiresAt    time.Time // zero: none
	CreatedAt    time.Time
	CreatedBy    string
	LastUsedAt   time.Time // zero: never used
}

// MaxPublisherKeys is the most unexpired publisher keys one tenant may hold (a key per repository
// or pipeline, rotated: an expired key does not count); every key it holds, expired ones included,
// is at most twice it (nothing removes an expired key but an administrator).
var MaxPublisherKeys = 100

var fingerprint = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

// InsertPublisherKey adds a key to a tenant: a fingerprint is unique in the tenant. Callers hold the
// tenant's auth lock, so the cap holds.
func (t *Tx) InsertPublisherKey(ctx context.Context, k *PublisherKey) error {
	if !fingerprint.MatchString(k.Fingerprint) || k.PublicKey == "" || len(k.PublicKey) > 400 || len(k.Title) > 100 {
		return fmt.Errorf("%w: a key", ErrInvalid)
	}
	var n, all int
	if err := t.queryRow(ctx, "SELECT COUNT(CASE WHEN expires_at IS NULL OR expires_at > ? THEN 1 END), COUNT(*) FROM publisher_keys WHERE tenant_id = ?",
		t.s.d.timeArg(t.Now()), k.TenantID).Scan(&n, &all); err != nil {
		return err
	}
	if n >= MaxPublisherKeys {
		return fmt.Errorf("%w: a tenant holds at most %d unexpired publisher keys (limits.ceilings.publisher_keys)",
			ErrInvalid, MaxPublisherKeys)
	}
	if all >= 2*MaxPublisherKeys {
		return fmt.Errorf("%w: a tenant holds at most %d publisher keys, expired ones included (twice limits.ceilings.publisher_keys): "+
			"remove its expired keys first", ErrInvalid, 2*MaxPublisherKeys)
	}
	k.ID, k.CreatedAt = NewID(), t.Now()
	var exp any
	if !k.ExpiresAt.IsZero() {
		exp = t.s.d.timeArg(k.ExpiresAt)
	}
	_, err := t.exec(ctx, `INSERT INTO publisher_keys (id, tenant_id, type, public_key, fingerprint, title, expires_at,
created_at, created_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, k.ID, k.TenantID, k.Type, k.PublicKey, k.Fingerprint,
		k.Title, exp, t.s.d.timeArg(k.CreatedAt), k.CreatedBy)
	return t.s.mapErr(err, "key "+k.Fingerprint+" in this tenant")
}

// DeletePublisherKey removes a tenant's key and returns it. Keys are looked up on every request,
// never cached, so no cache is bumped.
func (t *Tx) DeletePublisherKey(ctx context.Context, tenantID, id string) (PublisherKey, error) {
	k, err := scanPublisherKey(t.queryRow(ctx, "SELECT "+publisherKeyCols+" FROM publisher_keys WHERE id = ? AND tenant_id = ?", id, tenantID))
	if err := notFound(err, "key "+id); err != nil {
		return k, err
	}
	_, err = t.exec(ctx, "DELETE FROM publisher_keys WHERE id = ? AND tenant_id = ?", id, tenantID)
	return k, err
}

const publisherKeyCols = "id, tenant_id, type, public_key, fingerprint, title, expires_at, created_at, created_by, last_used_at"

func scanPublisherKey(r interface{ Scan(...any) error }) (PublisherKey, error) {
	var k PublisherKey
	err := r.Scan(&k.ID, &k.TenantID, &k.Type, &k.PublicKey, &k.Fingerprint, &k.Title,
		scanTime{&k.ExpiresAt}, scanTime{&k.CreatedAt}, &k.CreatedBy, scanTime{&k.LastUsedAt})
	return k, err
}

// PublisherKeys lists a tenant's keys, oldest first.
func (s *Store) PublisherKeys(ctx context.Context, tenantID string) ([]PublisherKey, error) {
	rows, err := s.db.QueryContext(ctx, s.d.rebind("SELECT "+publisherKeyCols+" FROM publisher_keys WHERE tenant_id = ? ORDER BY created_at, id"), tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PublisherKey
	for rows.Next() {
		k, err := scanPublisherKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// PublisherKeyByFingerprint finds a tenant's key by its fingerprint (ErrNotFound for none).
func (s *Store) PublisherKeyByFingerprint(ctx context.Context, tenantID, fp string) (PublisherKey, error) {
	k, err := scanPublisherKey(s.db.QueryRowContext(ctx, s.d.rebind("SELECT "+publisherKeyCols+
		" FROM publisher_keys WHERE tenant_id = ? AND fingerprint = ?"), tenantID, fp))
	return k, notFound(err, "key")
}

// TouchPublisherKey records a key's use (callers do it at most once an hour).
func (s *Store) TouchPublisherKey(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, s.d.rebind("UPDATE publisher_keys SET last_used_at = ? WHERE id = ?"), s.d.timeArg(s.Now()), id)
	return err
}
