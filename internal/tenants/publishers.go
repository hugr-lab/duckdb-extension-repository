package tenants

import (
	"context"
	"fmt"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// A tenant's publisher keys (spec 0023; spec 0053 phase 5a-3: the tenant's keys, no publisher's): a
// request one of them signs publishes as the tenant, into its own source; a key holds no grant.

// purgeLocks are the locks of a removal that purges entries (spec 0033 phase A2): the tenant's
// upstream lock, which every release into its signed channels takes (store.PurgeHeld), then its auth
// lock. Upstream first, the order of every transaction that takes both (a take-back of the tenant's
// own source: release.Service.TakeBack), so two of them never wait for each other.
func purgeLocks(tenantID string) []string {
	return []string{store.TenantUpstreamLock(tenantID), store.PublisherAuthLock(tenantID)}
}

// HeldPurge is what revoking a key with purge_held did to the entries published with it (spec 0053:
// every one no release holds): those purged, and those kept (released, or released once), now
// revoked.
type HeldPurge struct {
	Purged []store.Build
	Kept   []store.KeptEntry
}

// event adds the purge to its removal's event: how many entries it purged, and the entries it kept
// with how many of the tenant's channels hold them.
func (hp HeldPurge) event(f map[string]any) map[string]any {
	f["purged"] = len(hp.Purged)
	if len(hp.Kept) > 0 {
		kept := make([]map[string]any, len(hp.Kept))
		for i, k := range hp.Kept {
			kept[i] = map[string]any{"build": k.ID, "name": k.Name, "version": k.PackageVersion, "platform": k.Platform, "slot": k.Slot(),
				"channels": k.Channels}
			if k.PackageType != pkgtype.Default { // spec 0034: an extension's events read as before
				kept[i]["package_type"] = k.PackageType
			}
		}
		f["kept"] = kept
	}
	return f
}

// purgeHeld purges the entries one of the tenant's keys published that no release holds (spec
// 0053), each with a catalogue.purge event naming why. It marks those it keeps (released) revoked:
// their bodies are the tenant's to block. The caller holds the tenant's upstream lock
// (store.PurgeHeld).
func purgeHeld(ctx context.Context, tx *store.Tx, a authz.Actor, tenantID, keyID, reason string) (HeldPurge, error) {
	bs, kept, err := tx.PurgeHeld(ctx, tenantID, keyID)
	if err != nil {
		return HeldPurge{}, err
	}
	for _, b := range bs {
		f := map[string]any{"build": b.ID, "name": b.Name, "version": b.PackageVersion, "platform": b.Platform, "slot": b.Slot(),
			"body_hash": b.BodyHash, "reason": reason, "key": keyID}
		if b.PackageType != pkgtype.Default { // spec 0034: an extension's events read as before
			f["package_type"] = b.PackageType
		}
		if err := tx.Event(ctx, tenantID, a.String(), "catalogue.purge", "ext:"+b.Name, f); err != nil {
			return HeldPurge{}, err
		}
	}
	return HeldPurge{Purged: bs, Kept: kept}, nil
}

// AddPublisherKey registers a public SSH key on a tenant (spec 0023): an OpenSSH line, Ed25519 or
// ECDSA P-256, unique in the tenant, at most limits.ceilings.publisher_keys of them; expires is
// optional (zero: none), within store.MaxKeyLifetime. The event targets the tenant.
func (s *AuthAdmin) AddPublisherKey(ctx context.Context, a authz.Actor, tenant, line string, expires time.Time) (store.PublisherKey, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return store.PublisherKey{}, err
	}
	pk, err := auth.ParsePublicKey(line)
	if err != nil {
		return store.PublisherKey{}, fmt.Errorf("%w: %w", store.ErrInvalid, err)
	}
	if now := s.Store.Now(); !expires.IsZero() && (!expires.After(now) || expires.Sub(now) > store.MaxKeyLifetime) {
		return store.PublisherKey{}, fmt.Errorf("%w: a key expires within %s (limits.ceilings.publisher_key_lifetime), or never", store.ErrInvalid, store.MaxKeyLifetime)
	}
	k := store.PublisherKey{TenantID: t.ID, Type: pk.Type, PublicKey: auth.AuthorizedKey(pk.Wire), Fingerprint: pk.Fingerprint,
		Title: pk.Title, ExpiresAt: expires, CreatedBy: a.String()}
	err = s.Store.InTenantTxForUpdate(ctx, t.ID, []string{store.PublisherAuthLock(t.ID)}, func(tx *store.Tx) error {
		if err := tx.InsertPublisherKey(ctx, &k); err != nil {
			return err
		}
		f := map[string]any{"key": k.ID, "fingerprint": k.Fingerprint, "type": k.Type, "title": k.Title}
		if !expires.IsZero() {
			f["expires_at"] = expires
		}
		return tx.Event(ctx, t.ID, a.String(), "publisher.key.add", "tenant:"+t.Name, f)
	})
	if err != nil {
		return store.PublisherKey{}, err
	}
	return k, nil
}

// ListPublisherKeys lists a tenant's keys, oldest first: its administrators'.
func (s *AuthAdmin) ListPublisherKeys(ctx context.Context, a authz.Actor, tenant string) ([]store.PublisherKey, error) {
	return s.publisherKeys(ctx, s.tenant, a, tenant)
}

// ReadPublisherKeys is ListPublisherKeys for the tenant's readers too (spec 0040: its auditors).
func (s *AuthAdmin) ReadPublisherKeys(ctx context.Context, a authz.Actor, tenant string) ([]store.PublisherKey, error) {
	return s.publisherKeys(ctx, s.readTenant, a, tenant)
}

func (s *AuthAdmin) publisherKeys(ctx context.Context, check tenantCheck, a authz.Actor, tenant string) ([]store.PublisherKey, error) {
	t, err := check(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	return s.Store.PublisherKeys(ctx, t.ID)
}

// RemovePublisherKey removes a key: it stops working at once. With purge (purge_held), every entry
// published with it that no release holds is purged, whatever its hold, and those released are kept,
// revoked, still served until their bodies are blocked (spec 0053: a stolen key); a routine rotation,
// without it, keeps them. It returns what the purge did.
func (s *AuthAdmin) RemovePublisherKey(ctx context.Context, a authz.Actor, tenant, id string, purge bool) (HeldPurge, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return HeldPurge{}, err
	}
	locks := []string{store.PublisherAuthLock(t.ID)}
	if purge {
		locks = purgeLocks(t.ID)
	}
	var hp HeldPurge
	err = s.Store.InTenantTxForUpdate(ctx, t.ID, locks, func(tx *store.Tx) error {
		k, err := tx.DeletePublisherKey(ctx, t.ID, id)
		if err != nil {
			return err
		}
		f := map[string]any{"key": id, "fingerprint": k.Fingerprint, "type": k.Type, "title": k.Title, "purge_held": purge}
		if purge {
			if hp, err = purgeHeld(ctx, tx, a, t.ID, id, "publisher.key.remove"); err != nil {
				return err
			}
			f = hp.event(f)
		}
		return tx.Event(ctx, t.ID, a.String(), "publisher.key.remove", "tenant:"+t.Name, f)
	})
	return hp, err
}
