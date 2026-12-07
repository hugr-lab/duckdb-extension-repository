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

// Publishers (spec 0008): identities that only publish and promote, authenticated by their keys (spec 0023).

// AddPublisher adds a publisher to a tenant: its administrators'.
func (s *AuthAdmin) AddPublisher(ctx context.Context, a authz.Actor, tenant, name string) (store.Publisher, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return store.Publisher{}, err
	}
	p := store.Publisher{TenantID: t.ID, Name: name, CreatedBy: a.String()}
	err = s.Store.InTenantTxForUpdate(ctx, t.ID, []string{"kista/tenant-auth/" + t.ID}, func(tx *store.Tx) error {
		if err := tx.InsertPublisher(ctx, &p); err != nil {
			return err
		}
		return tx.Event(ctx, t.ID, a.String(), "publisher.add", "publisher:"+p.Name, map[string]any{"name": p.Name, "id": p.ID})
	})
	return p, err
}

// ListPublishers lists a tenant's publishers.
func (s *AuthAdmin) ListPublishers(ctx context.Context, a authz.Actor, tenant string) ([]store.Publisher, error) {
	return s.publishers(ctx, s.tenant, a, tenant)
}

// ReadPublishers is ListPublishers for the tenant's readers too (spec 0040).
func (s *AuthAdmin) ReadPublishers(ctx context.Context, a authz.Actor, tenant string) ([]store.Publisher, error) {
	return s.publishers(ctx, s.readTenant, a, tenant)
}

func (s *AuthAdmin) publishers(ctx context.Context, check tenantCheck, a authz.Actor, tenant string) ([]store.Publisher, error) {
	t, err := check(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	ta, err := s.Store.GetTenantAuth(ctx, t.ID)
	return ta.Publishers, err
}

// RemovePublisher removes a publisher, its keys and its grants, and purges the entries it published
// that are still held (spec 0033 phase A2); those placed early are kept, revoked. It returns what
// the purge did.
func (s *AuthAdmin) RemovePublisher(ctx context.Context, a authz.Actor, tenant, name string) (HeldPurge, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return HeldPurge{}, err
	}
	var hp HeldPurge
	err = s.Store.InTenantTxForUpdate(ctx, t.ID, purgeLocks(t.ID), func(tx *store.Tx) error {
		p, err := tx.GetPublisher(ctx, t.ID, name)
		if err != nil {
			return err
		}
		if hp, err = purgeHeld(ctx, tx, a, t.ID, p, "", "publisher.remove"); err != nil {
			return err
		}
		// spec 0053: the channels that follow it stop following it, each told (as an upstream's removal)
		followers, err := tx.Followers(ctx, store.PublisherSource(p.ID))
		if err != nil {
			return err
		}
		if err := tx.DeletePublisher(ctx, t.ID, name); err != nil {
			return err
		}
		if err := tx.Event(ctx, t.ID, a.String(), "publisher.remove", "publisher:"+name, hp.event(map[string]any{"name": name, "id": p.ID})); err != nil {
			return err
		}
		for _, ch := range followers {
			if err := tx.Event(ctx, t.ID, a.String(), "follow.clear", "channel:"+ch.Name,
				map[string]any{"source": store.SourcePublisherPrefix + name, "reason": "the source was removed"}); err != nil {
				return err
			}
		}
		return nil
	})
	return hp, err
}

// purgeLocks are the locks of a removal that purges held entries (spec 0033 phase A2): the tenant's
// upstream lock, which every release into its signed channels takes (store.PurgeHeld), then its auth
// lock. Upstream first, the order of every transaction that takes both (a withdrawal:
// release.Service.Withdraw), so two of them never wait for each other.
func purgeLocks(tenantID string) []string {
	return []string{store.TenantUpstreamLock(tenantID), store.PublisherAuthLock(tenantID)}
}

// HeldPurge is what revoking a key with purge_held did to the entries published with it (spec 0053:
// every one no release holds, whatever its hold), or removing a publisher to its entries that were
// held (spec 0033 phase A2): those purged, and those kept (released, or released once), now revoked.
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

// purgeHeld purges a publisher's entries never released: of one of its keys when keyID is set, every
// one (spec 0053: a stolen key's builds go, whatever their hold), else those held now; each with a
// catalogue.purge event naming why. It marks those it keeps (released) revoked: their bodies are the
// tenant's to block. The caller holds the tenant's upstream lock (store.PurgeHeld).
func purgeHeld(ctx context.Context, tx *store.Tx, a authz.Actor, tenantID string, p store.Publisher, keyID, reason string) (HeldPurge, error) {
	bs, kept, err := tx.PurgeHeld(ctx, tenantID, store.PublisherSource(p.ID), keyID)
	if err != nil {
		return HeldPurge{}, err
	}
	for _, b := range bs {
		f := map[string]any{"build": b.ID, "name": b.Name, "version": b.PackageVersion, "platform": b.Platform, "slot": b.Slot(),
			"body_hash": b.BodyHash, "reason": reason}
		if keyID != "" {
			f["key"] = keyID
		}
		if b.PackageType != pkgtype.Default { // spec 0034: an extension's events read as before
			f["package_type"] = b.PackageType
		}
		if err := tx.Event(ctx, tenantID, a.String(), "catalogue.purge", "ext:"+b.Name, f); err != nil {
			return HeldPurge{}, err
		}
	}
	return HeldPurge{Purged: bs, Kept: kept}, nil
}

// SetPublisherHold sets a publisher's hold (spec 0033 phase A2), a tenant administrator's: an entry
// it publishes is held until its arrival plus the hold, and it publishes into the catalogue only (the
// channel route refuses it). Raising it applies to the entries held now; lowering it, to those
// arriving from then on.
func (s *AuthAdmin) SetPublisherHold(ctx context.Context, a authz.Actor, tenant, name string, d time.Duration) (store.Publisher, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return store.Publisher{}, err
	}
	var p store.Publisher
	err = s.Store.InTenantTxForUpdate(ctx, t.ID, []string{"kista/tenant-auth/" + t.ID}, func(tx *store.Tx) error {
		before, err := tx.SetPublisherHold(ctx, t.ID, name, d)
		if err != nil {
			return err
		}
		p = before
		p.Hold = d
		held := 0
		if d > before.Hold {
			if held, err = tx.RaiseHeld(ctx, t.ID, store.PublisherSource(p.ID), d); err != nil {
				return err
			}
		}
		return tx.Event(ctx, t.ID, a.String(), "catalogue.hold", "publisher:"+p.Name,
			map[string]any{"source": "publisher:" + p.Name, "hold": d.String(), "before": before.Hold.String(), "held": held})
	})
	return p, err
}

// AddPublisherKey registers a public SSH key on a publisher (spec 0023): an OpenSSH line, Ed25519
// or ECDSA P-256, unique in the tenant; expires is optional (zero: none), within store.MaxKeyLifetime.
func (s *AuthAdmin) AddPublisherKey(ctx context.Context, a authz.Actor, tenant, publisher, line string, expires time.Time) (store.PublisherKey, error) {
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
	err = s.Store.InTenantTxForUpdate(ctx, t.ID, []string{"kista/tenant-auth/" + t.ID}, func(tx *store.Tx) error {
		p, err := tx.GetPublisher(ctx, t.ID, publisher)
		if err != nil {
			return err
		}
		k.PublisherID = p.ID
		if err := tx.InsertPublisherKey(ctx, &k); err != nil {
			return err
		}
		f := map[string]any{"publisher": p.Name, "key": k.ID, "fingerprint": k.Fingerprint, "type": k.Type, "title": k.Title}
		if !expires.IsZero() {
			f["expires_at"] = expires
		}
		return tx.Event(ctx, t.ID, a.String(), "publisher.key.add", "publisher:"+p.Name+"/key:"+k.ID, f)
	})
	if err != nil {
		return store.PublisherKey{}, err
	}
	return k, nil
}

// ListPublisherKeys lists a publisher's keys.
func (s *AuthAdmin) ListPublisherKeys(ctx context.Context, a authz.Actor, tenant, publisher string) ([]store.PublisherKey, error) {
	return s.publisherKeys(ctx, s.tenant, a, tenant, publisher)
}

// ReadPublisherKeys is ListPublisherKeys for the tenant's readers too (spec 0040).
func (s *AuthAdmin) ReadPublisherKeys(ctx context.Context, a authz.Actor, tenant, publisher string) ([]store.PublisherKey, error) {
	return s.publisherKeys(ctx, s.readTenant, a, tenant, publisher)
}

func (s *AuthAdmin) publisherKeys(ctx context.Context, check tenantCheck, a authz.Actor, tenant, publisher string) ([]store.PublisherKey, error) {
	t, err := check(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	p, err := s.publisherOf(ctx, t, publisher)
	if err != nil {
		return nil, err
	}
	return s.Store.PublisherKeys(ctx, p.TenantID, p.ID)
}

// TenantPublisherKeys lists every key of a tenant's publishers, by publisher id.
func (s *AuthAdmin) TenantPublisherKeys(ctx context.Context, a authz.Actor, tenant string) (map[string][]store.PublisherKey, error) {
	return s.tenantPublisherKeys(ctx, s.tenant, a, tenant)
}

// ReadTenantPublisherKeys is TenantPublisherKeys for the tenant's readers too (spec 0040).
func (s *AuthAdmin) ReadTenantPublisherKeys(ctx context.Context, a authz.Actor, tenant string) (map[string][]store.PublisherKey, error) {
	return s.tenantPublisherKeys(ctx, s.readTenant, a, tenant)
}

func (s *AuthAdmin) tenantPublisherKeys(ctx context.Context, check tenantCheck, a authz.Actor, tenant string) (map[string][]store.PublisherKey, error) {
	t, err := check(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	ks, err := s.Store.PublisherKeys(ctx, t.ID, "")
	if err != nil {
		return nil, err
	}
	out := map[string][]store.PublisherKey{}
	for _, k := range ks {
		out[k.PublisherID] = append(out[k.PublisherID], k)
	}
	return out, nil
}

// RemovePublisherKey removes a key: it stops working at once. With purge, the entries published
// with it that are still held are purged, and those placed early kept, revoked (spec 0033 phase A2:
// purge_held; a revoked key's builds reach no channel by themselves); a routine rotation, without
// it, keeps them. It returns what the purge did.
func (s *AuthAdmin) RemovePublisherKey(ctx context.Context, a authz.Actor, tenant, publisher, id string, purge bool) (HeldPurge, error) {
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
		p, err := tx.GetPublisher(ctx, t.ID, publisher)
		if err != nil {
			return err
		}
		k, err := tx.DeletePublisherKey(ctx, p.ID, id)
		if err != nil {
			return err
		}
		f := map[string]any{"publisher": p.Name, "key": id, "fingerprint": k.Fingerprint, "type": k.Type, "title": k.Title, "purge_held": purge}
		if purge {
			if hp, err = purgeHeld(ctx, tx, a, t.ID, p, id, "publisher.key.remove"); err != nil {
				return err
			}
			f = hp.event(f)
		}
		return tx.Event(ctx, t.ID, a.String(), "publisher.key.remove", "publisher:"+p.Name+"/key:"+id, f)
	})
	return hp, err
}

// publisherOf reads a publisher of a tenant its caller checked.
func (s *AuthAdmin) publisherOf(ctx context.Context, t store.Tenant, name string) (store.Publisher, error) {
	var p store.Publisher
	err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		p, err = tx.GetPublisher(ctx, t.ID, name)
		return err
	})
	return p, err
}
