package storetest

import (
	"context"
	"crypto/rsa"
	"fmt"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// LicenseKey records pub as a licence key of every build of name in the tenant, brought by the
// source (kind, id), and bumps the tenant's channels: a test's stand-in for a trusted intake of a
// body whose key block declares the key (spec 0021). For the tenant's own source (KeySourceTenant,
// spec 0053 phase 5a-3), source is ignored: the tenant is the source; for an upstream, source is its
// id. It returns the key's kid.
func LicenseKey(ctx context.Context, st *store.Store, tenantID, name, kind, source string, pub *rsa.PublicKey) (string, error) {
	sourceID := source
	if kind == store.KeySourceTenant {
		sourceID = tenantID
	}
	pem, err := extfile.MarshalPublicKeyPEM(pub)
	if err != nil {
		return "", err
	}
	kid := extfile.Fingerprint(pub)
	if kid == "" {
		return "", fmt.Errorf("storetest: not an RSA-2048 key with e = 65537")
	}
	// spec 0033 phase B: a source declares a key through its own builds, and a channel serves its
	// licence where it selects the source; for an upstream, the name's builds of the tenant's own
	// source become the upstream's, with their releases and the rules naming the tenant, as if it
	// brought them
	src, own := kind+":"+sourceID, store.TenantSource(tenantID)
	if src != own {
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{"UPDATE builds SET source = ? WHERE name = ? AND source = ?", []any{src, name, own}},
			{"UPDATE releases SET source = ? WHERE tenant_id = ? AND name = ? AND source = ?", []any{src, tenantID, name, own}},
			{"UPDATE channel_sources SET source = ? WHERE channel_id IN (SELECT id FROM channels WHERE tenant_id = ?) AND name = ? AND source = ?",
				[]any{src, tenantID, name, own}},
		} {
			if err := store.ExecRaw(ctx, st, q.sql, q.args...); err != nil {
				return "", err
			}
		}
	}
	// the builds of the tenant's sources (spec 0053 phase 5a-4: a build names no tenant)
	if err := store.ExecRaw(ctx, st, `INSERT INTO build_license_keys (build_id, kid, pem, source_kind, source_id, recorded_at)
SELECT id, ?, ?, ?, ?, created_at FROM builds WHERE name = ? AND source IN (?, ?)`, kid, pem, kind, sourceID, name, src, own); err != nil {
		return "", err
	}
	return kid, store.ExecRaw(ctx, st, "UPDATE channels SET release_version = release_version + 1 WHERE tenant_id = ?", tenantID)
}
