package release

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

var bodyHashRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidBodyHash checks a body hash as kista writes one: 64 lowercase hex digits.
func ValidBodyHash(hash string) error {
	if !bodyHashRe.MatchString(hash) {
		return fmt.Errorf("%w: a body hash is 64 lowercase hex digits", store.ErrInvalid)
	}
	return nil
}

// Block bans a body hash in a tenant (spec 0008): the block is committed first, then every signed
// channel of the tenant is swept under its lock and the body's releases are yanked. Every release
// insert checks the block under the same lock, so none slips past. Blocking a banned hash sweeps
// again (a sweep that failed half-way is finished) and reports that it existed.
func (s *Service) Block(ctx context.Context, a authz.Actor, tenant, hash, reason string) (store.Block, bool, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return store.Block{}, false, err
	}
	if err := ValidBodyHash(hash); err != nil {
		return store.Block{}, false, err
	}
	if reason == "" {
		return store.Block{}, false, fmt.Errorf("%w: a block needs a reason", store.ErrInvalid)
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return store.Block{}, false, err
	}
	b := store.Block{TenantID: t.ID, BodyHash: hash, Reason: reason, CreatedBy: a.String()}
	existed := false
	err = s.Store.InTenantTx(ctx, t.ID, nil, func(tx *store.Tx) error {
		if err := tx.InsertBlock(ctx, &b); err != nil {
			return err
		}
		// spec 0039: the administrator's block takes over what upstreams yanked of the body, so no
		// later lift of theirs restores it
		if err := tx.DeleteUpstreamYanksWithBody(ctx, t.ID, hash); err != nil {
			return err
		}
		return tx.Event(ctx, t.ID, a.String(), "block.add", "block:"+hash, map[string]any{"body_hash": hash, "reason": reason})
	})
	if errors.Is(err, store.ErrExists) {
		existed = true
		if b, err = s.GetBlock(ctx, a, tenant, hash); err != nil {
			return store.Block{}, false, err
		}
		if err := s.Store.InTenantTx(ctx, t.ID, nil, func(tx *store.Tx) error {
			return tx.DeleteUpstreamYanksWithBody(ctx, t.ID, hash)
		}); err != nil {
			return b, existed, err
		}
	} else if err != nil {
		return store.Block{}, false, err
	}
	chs, err := s.Store.ListChannels(ctx, tenant)
	if err != nil {
		return b, existed, err
	}
	for _, ch := range chs { // signed and passthrough channels (spec 0009)
		err := s.Store.InTenantTx(ctx, ch.TenantID, []string{lockKey(ch.ID)}, func(tx *store.Tx) error {
			rels, err := tx.LiveReleasesWithBody(ctx, ch.ID, hash)
			if err != nil {
				return err
			}
			for i := range rels {
				if err := tx.SetReleaseState(ctx, &rels[i], store.ReleaseYanked, a.String()); err != nil {
					return err
				}
			}
			return tx.BumpReleaseVersion(ctx, ch.ID)
		})
		if err != nil {
			return b, existed, fmt.Errorf("release: the block is recorded; yanking in channel %s failed (block it again to finish): %w", ch.Name, err)
		}
	}
	return b, existed, nil
}

// Unblock lifts a ban: the body may be released again; yanked releases stay yanked.
func (s *Service) Unblock(ctx context.Context, a authz.Actor, tenant, hash string) error {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return err
	}
	if err := s.Store.InTenantTx(ctx, t.ID, nil, func(tx *store.Tx) error {
		if err := tx.DeleteBlock(ctx, t.ID, hash); err != nil {
			return err
		}
		return tx.Event(ctx, t.ID, a.String(), "block.remove", "block:"+hash, map[string]any{"body_hash": hash})
	}); err != nil {
		return err
	}
	// the index marks yanked rows of blocked bodies: every channel's snapshot is renewed
	chs, err := s.Store.ListChannels(ctx, tenant)
	if err != nil {
		return err
	}
	for _, ch := range chs {
		if err := s.Store.InTenantTx(ctx, ch.TenantID, []string{lockKey(ch.ID)}, func(tx *store.Tx) error { return tx.BumpReleaseVersion(ctx, ch.ID) }); err != nil {
			return err
		}
	}
	return nil
}

// ListBlocks lists a tenant's blocks.
func (s *Service) ListBlocks(ctx context.Context, a authz.Actor, tenant string) ([]store.Block, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return nil, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return nil, err
	}
	return s.Store.ListBlocks(ctx, t.ID)
}

// BlockBuilds says what blocked bodies are (spec 0041): the builds of the tenant's sources of each
// (of one, hash; every one, ""), any state, by body hash, their sources as answers name them, by
// source, name, version (newest first), platform and slot. A body nothing in the tenant holds has
// none.
func (s *Service) BlockBuilds(ctx context.Context, a authz.Actor, tenant, hash string) (map[string][]store.BlockedBuild, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return nil, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return nil, err
	}
	out, err := s.Store.BlockedBuilds(ctx, t.ID, hash)
	if err != nil || len(out) == 0 {
		return out, err
	}
	labels, err := s.Store.SourceLabels(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	for _, bs := range out {
		for i := range bs {
			bs[i].Source = store.Label(labels, bs[i].Source)
		}
		slices.SortFunc(bs, func(x, y store.BlockedBuild) int {
			return cmp.Or(strings.Compare(x.Source, y.Source), strings.Compare(x.Name, y.Name), CompareVersions(y.Version, x.Version),
				strings.Compare(x.Platform, y.Platform), strings.Compare(x.Slot, y.Slot))
		})
	}
	return out, nil
}

// GetBlock reads one block.
func (s *Service) GetBlock(ctx context.Context, a authz.Actor, tenant, hash string) (store.Block, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return store.Block{}, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return store.Block{}, err
	}
	return s.Store.GetBlock(ctx, t.ID, hash)
}
