package release

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// PromoteOptions name what to promote (spec 0008): one release of the source channel, or every
// active release of an extension version there.
type PromoteOptions struct {
	From       string // the source channel
	Release    string // a release id, or
	Version    string // an extension version
	Private    bool   // narrow the visibility (a promotion never widens it)
	NotCurrent bool
	// Provenance is a JSON object of the promoter's facts (a publisher's credential), merged into
	// each release's provenance.
	Provenance string
	// Statement and Signature are a publisher's signed request (spec 0023), recorded on each release.
	Statement, Signature string
}

// Promote releases Builds of name that are in channel o.From in channel, with channel's signature,
// all or none. The caller needs promote on (channel, name) and publish on (o.From, name); a source
// it may not publish from answers as missing. It returns the releases and whether all existed.
func (s *Service) Promote(ctx context.Context, a authz.Actor, tenant, channel, name string, o PromoteOptions) ([]store.Release, bool, error) {
	// under the intake deadline (spec 0016); a source Build the collector removed since it was read
	// (its release purged) reads the source again, once
	ctx, cancel := context.WithTimeout(ctx, blob.IntakeDeadline)
	defer cancel()
	rs, existed, err := s.promote(ctx, a, tenant, channel, name, o)
	if errors.Is(err, store.ErrBuildGone) {
		rs, existed, err = s.promote(ctx, a, tenant, channel, name, o)
	}
	return rs, existed, err
}

func (s *Service) promote(ctx context.Context, a authz.Actor, tenant, channel, name string, o PromoteOptions) ([]store.Release, bool, error) {
	typ, err := s.channelType(ctx, tenant, channel)
	if err != nil {
		return nil, false, err
	}
	kind, err := s.Store.ReservedFor(ctx, tenant, typ, name) // spec 0030: DuckDB's, its upstreams'
	if err != nil {
		return nil, false, err
	}
	res := func(ch string) authz.Resource {
		return authz.Resource{Tenant: tenant, Channel: ch, Package: name, Reserved: kind != ""}
	}
	if err := s.Authz.Allow(ctx, a, authz.VerbPromote, res(channel)); err != nil {
		return nil, false, err
	}
	if o.From == "" {
		return nil, false, fmt.Errorf("%w: from_channel is required", store.ErrInvalid)
	}
	if (o.Release == "") == (o.Version == "") {
		return nil, false, fmt.Errorf("%w: name either a release or a version", store.ErrInvalid)
	}
	if o.From == channel {
		return nil, false, fmt.Errorf("%w: a release is promoted to another channel", store.ErrInvalid)
	}
	if err := s.Authz.Allow(ctx, a, authz.VerbPublish, res(o.From)); err != nil {
		if errors.Is(err, authz.ErrDenied) {
			return nil, false, fmt.Errorf("%w: release", store.ErrNotFound) // as a missing source
		}
		return nil, false, err
	}
	target, err := s.Store.GetServeChannel(ctx, tenant, channel)
	if err != nil {
		return nil, false, err
	}
	source, err := s.Store.GetServeChannel(ctx, tenant, o.From)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, fmt.Errorf("%w: release", store.ErrNotFound)
	}
	if err != nil {
		return nil, false, err
	}
	if source.Channel.Kind != store.ChannelSigned {
		return nil, false, fmt.Errorf("%w: release", store.ErrNotFound) // a source's kind is not told
	}
	if target.Channel.Kind != store.ChannelSigned {
		return nil, false, fmt.Errorf("%w: promotion is into a signed channel", ErrState)
	}
	if source.Channel.PackageType != target.Channel.PackageType { // spec 0034: into a channel of the build's type only
		return nil, false, fmt.Errorf("%w: %s serves %s, %s serves %s", ErrPackageType, o.From, source.Channel.PackageType,
			channel, target.Channel.PackageType)
	}
	if _, err := activeKey(ctx, s.Store, target.Channel.ID); err != nil {
		return nil, false, err
	}
	rels, err := s.Store.ListReleases(ctx, source.Channel.ID, name)
	if err != nil {
		return nil, false, err
	}
	// spec 0031: only what the source channel serves: its source of the name's releases
	sel, err := s.Store.ChannelSources(ctx, source.Channel.ID)
	if err != nil {
		return nil, false, err
	}
	var picked []store.Candidate
	for _, r := range rels {
		if r.Source != sel[name].Source {
			continue
		}
		if r.ID == o.Release || o.Version != "" && r.PackageVersion == o.Version {
			picked = append(picked, r)
		}
	}
	if len(picked) == 0 {
		return nil, false, fmt.Errorf("%w: release", store.ErrNotFound)
	}
	var items []item
	for _, r := range picked {
		if r.State != store.ReleaseActive {
			if o.Version != "" {
				continue // a version's deprecated and yanked releases stay behind
			}
			return nil, false, fmt.Errorf("%w: only an active release is promoted; this one is %s", ErrState, r.State)
		}
		var b store.Build
		if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
			var err error
			b, err = tx.GetBuild(ctx, r.BuildID)
			return err
		}); err != nil {
			if errors.Is(err, store.ErrNotFound) { // purged and collected since it was read
				return nil, false, fmt.Errorf("%w: release", store.ErrNotFound)
			}
			return nil, false, err
		}
		if !b.Checked {
			return nil, false, fmt.Errorf("%w: %s %s %s was added unchecked; publish it to check it", ErrState, r.Name, r.PackageVersion, r.Platform)
		}
		vis := r.Visibility
		if cr := CredentialOf(r.Release); o.Private || cr != "" && (s.MayPublish == nil || !s.MayPublish(tenant, cr)) {
			vis = store.Private // a private upstream's release is public only as its credential allows now
		}
		pm := map[string]any{}
		if o.Provenance != "" {
			_ = json.Unmarshal([]byte(o.Provenance), &pm)
		}
		pm["actor"], pm["from_channel"], pm["from_release"] = a.String(), o.From, r.ID
		if cr := CredentialOf(r.Release); cr != "" {
			pm["credential"] = cr // what a private upstream brought stays as private as its credential says
		}
		prov, err := json.Marshal(pm)
		if err != nil || len(prov) > 4000 {
			prov, _ = json.Marshal(map[string]string{"actor": a.String(), "from_channel": o.From, "from_release": r.ID,
				"credential": CredentialOf(r.Release)})
		}
		// spec 0031: a promotion keeps the source of the release it promotes
		it := item{b: b, visibility: vis, notCurrent: o.NotCurrent, origin: store.OriginPromotion, provenance: string(prov),
			statement: o.Statement, signature: o.Signature, source: r.Source}
		if t := res(channel); !t.Reserved {
			it.recheck = s.reservedCheck(a, authz.VerbPromote, t)
		}
		items = append(items, it)
	}
	if len(items) == 0 {
		return nil, false, fmt.Errorf("%w: version %s has no active release in %s", ErrState, o.Version, o.From)
	}
	return s.insert(ctx, a, target.Channel.ID, items, func(tx *store.Tx, c store.Channel, made []store.Release) error {
		ids := make([]string, len(made))
		for i, r := range made {
			ids[i] = r.ID
		}
		origin := ""
		for _, it := range items {
			if it.b.ID == made[0].BuildID {
				origin = it.b.Origin
			}
		}
		f := map[string]any{"releases": ids, "name": name, "from_channel": o.From, "version": made[0].PackageVersion,
			"shadows": Shadows(c.PackageType, store.Candidate{Release: made[0], BuildOrigin: origin}, nil)}
		if o.Provenance != "" {
			f["provenance"] = o.Provenance
		}
		tx.SetWarningAct("release.promote") // spec 0035 phase 2
		return tx.Event(ctx, c.TenantID, a.String(), "release.promote", "channel:"+c.Name+"/ext:"+name, f)
	})
}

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

// BlockBuilds says what blocked bodies are (spec 0041): the tenant's catalogue builds of each (of one,
// hash; every one, ""), any state, by body hash, their sources as answers name them, by source,
// name, version (newest first), platform and slot. A body nothing in the tenant holds has none.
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
