package store

import (
	"context"
	"database/sql"
	"time"
)

// A tenant's client keys (spec 0049): RSA keys in the server's key sources that sign the
// private_key_jwt assertion of the tenant's credentials. A key is live or retired; a retired key
// signs nothing and stays listed. Changes run under the tenant's upstream lock (TenantUpstreamLock).

// ClientKey is one client key of a tenant.
type ClientKey struct {
	ID, TenantID, Fingerprint, SignerRef string
	PublicKey                            []byte // SPKI DER
	CreatedAt                            time.Time
	CreatedBy                            string
	RetiredAt                            time.Time // zero while the key is live
	RetiredBy                            string
	Version                              int64
}

// Retired reports whether the key was retired.
func (k ClientKey) Retired() bool { return !k.RetiredAt.IsZero() }

const clientKeyCols = "id, tenant_id, fingerprint, signer_ref, public_key, created_at, created_by, retired_at, retired_by, version"

func collectClientKeys(rows *sql.Rows, err error) ([]ClientKey, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ClientKey
	for rows.Next() {
		var k ClientKey
		var by sql.NullString
		if err := rows.Scan(&k.ID, &k.TenantID, &k.Fingerprint, &k.SignerRef, &k.PublicKey, scanTime{&k.CreatedAt}, &k.CreatedBy,
			scanTime{&k.RetiredAt}, &by, &k.Version); err != nil {
			return nil, err
		}
		k.RetiredBy = by.String
		out = append(out, k)
	}
	return out, rows.Err()
}

// InsertClientKey inserts a tenant's client key and registers its fingerprint server-wide (a key is
// never a channel key, an attestation key and a client key at once, nor two tenants').
func (t *Tx) InsertClientKey(ctx context.Context, k *ClientKey, actor string) error {
	k.ID, k.CreatedAt, k.CreatedBy, k.RetiredAt, k.RetiredBy, k.Version = NewID(), t.Now(), actor, time.Time{}, "", 1
	if _, err := t.exec(ctx, "INSERT INTO key_fingerprints (fingerprint, key_id) VALUES (?, ?)", k.Fingerprint, k.ID); err != nil {
		return t.s.mapErr(err, "key fingerprint")
	}
	_, err := t.exec(ctx, `INSERT INTO client_keys (id, tenant_id, fingerprint, signer_ref, public_key, created_at, created_by, version)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		k.ID, k.TenantID, k.Fingerprint, k.SignerRef, k.PublicKey, t.s.d.timeArg(k.CreatedAt), k.CreatedBy, k.Version)
	return t.s.mapErr(err, "client key")
}

// ClientKeys reads a tenant's client keys in a transaction, oldest first.
func (t *Tx) ClientKeys(ctx context.Context, tenantID string) ([]ClientKey, error) {
	return collectClientKeys(t.query(ctx, "SELECT "+clientKeyCols+" FROM client_keys WHERE tenant_id = ? ORDER BY created_at, id", tenantID))
}

// ClientKeys reads a tenant's client keys, oldest first.
func (s *Store) ClientKeys(ctx context.Context, tenantID string) ([]ClientKey, error) {
	return collectClientKeys(s.db.QueryContext(ctx, s.d.rebind("SELECT "+clientKeyCols+
		" FROM client_keys WHERE tenant_id = ? ORDER BY created_at, id"), tenantID))
}

// RetireClientKey retires a live client key (compare-and-set on its version): ErrConflict when it
// changed or is retired already.
func (t *Tx) RetireClientKey(ctx context.Context, k *ClientKey, actor string) error {
	now := t.Now()
	return t.cas(ctx, "UPDATE client_keys SET retired_at = ?, retired_by = ?, version = version + 1 WHERE id = ? AND version = ? AND retired_at IS NULL",
		[]any{t.s.d.timeArg(now), actor, k.ID, k.Version},
		func() { k.RetiredAt, k.RetiredBy = now, actor; k.Version++ })
}
