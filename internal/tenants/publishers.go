package tenants

import (
	"context"
	"fmt"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// A tenant's publisher keys (spec 0023; spec 0053 phase 5a-3: the tenant's keys, no publisher's): a
// request one of them signs publishes as the tenant, into its own source; a key holds no grant.

// takeBackLocks are the locks of a removal that takes back what the key published (spec 0053 phase
// 5b-1): the tenant's own source's, as its take-back takes them (release.Service.TakeBack): the
// tenant's upstream lock, then its auth lock.
func takeBackLocks(tenantID string) []string {
	return []string{store.TenantUpstreamLock(tenantID), store.PublisherAuthLock(tenantID)}
}

// keysTenant authorises a change to a tenant's publisher keys: its administrators', or, with
// publishers.tenant_keys off, a server administrator's only (spec 0053 phase 5b-1: the tenant's
// principals are told so, authz.ErrServerOnly).
func (s *AuthAdmin) keysTenant(ctx context.Context, a authz.Actor, tenant string) (store.Tenant, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err == nil && s.TenantKeysOff && a.Kind == authz.ActorPrincipal {
		err = fmt.Errorf("%w: publishers.tenant_keys is off: a server administrator adds and removes the tenant's publisher keys",
			authz.ErrServerOnly)
	}
	return t, err
}

// AddPublisherKey registers a public SSH key on a tenant (spec 0023): an OpenSSH line, Ed25519 or
// ECDSA P-256, unique in the tenant, at most limits.ceilings.publisher_keys of them; expires is
// optional (zero: none), within store.MaxKeyLifetime. The event targets the tenant. With
// publishers.tenant_keys off it is a server administrator's (spec 0053 phase 5b-1).
func (s *AuthAdmin) AddPublisherKey(ctx context.Context, a authz.Actor, tenant, line string, expires time.Time) (store.PublisherKey, error) {
	t, err := s.keysTenant(ctx, a, tenant)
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

// RemovePublisherKey removes a key: it stops working at once. With since (take_back_since; zero:
// none; one in the future is refused), every version of the tenant's own source that has a build
// published with the key at or after since is taken back wholly, with the reason "its publisher key
// was removed" (spec 0053 phase 5b-1: a stolen key; the key's fingerprint is in
// publisher.key.remove), in the removal's transaction; a routine rotation, without it, keeps them. It
// answers the versions it took back. With publishers.tenant_keys off it is a server administrator's
// (spec 0053 phase 5b-1).
func (s *AuthAdmin) RemovePublisherKey(ctx context.Context, a authz.Actor, tenant, id string, since time.Time) ([]release.TakeBack, error) {
	t, err := s.keysTenant(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	if since.After(s.Store.Now()) {
		return nil, fmt.Errorf("%w: take_back_since is in the future: nothing was published since then", store.ErrInvalid)
	}
	locks := []string{store.PublisherAuthLock(t.ID)}
	if !since.IsZero() {
		locks = takeBackLocks(t.ID)
	}
	var taken []release.TakeBack
	err = s.Store.InTenantTxForUpdate(ctx, t.ID, locks, func(tx *store.Tx) error {
		taken = nil // the transaction may run again
		k, err := tx.DeletePublisherKey(ctx, t.ID, id)
		if err != nil {
			return err
		}
		f := map[string]any{"key": id, "fingerprint": k.Fingerprint, "type": k.Type, "title": k.Title}
		if !since.IsZero() {
			if taken, err = release.TakeBackKey(ctx, tx, a, t, id, since); err != nil {
				return err
			}
			f["take_back_since"], f["taken_back"] = since.UTC(), len(taken)
		}
		return tx.Event(ctx, t.ID, a.String(), "publisher.key.remove", "tenant:"+t.Name, f)
	})
	if err != nil {
		return nil, err
	}
	var rows []store.TakenBack
	for _, tb := range taken {
		rows = append(rows, tb.Rows...)
	}
	// the other tenants holding the builds are told now, or by the placement pass's sweep
	_ = release.FanOut(ctx, s.Store, rows)
	return taken, nil
}
