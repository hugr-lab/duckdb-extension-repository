package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033: catalogue entries of a tenant's sources arriving without a channel, their room, and
// their purge (spec 0053 phase 5b-1: a tombstone; the trim, upstream sources only).

// typedEvent adds an event's package_type when it is not the default (spec 0034: events that name a
// package without a channel carry it then; an extension's events read as before).
func typedEvent(f map[string]any, packageType string) map[string]any {
	if packageType != "" && packageType != pkgtype.Default {
		f["package_type"] = packageType
	}
	return f
}

// DefaultKeepLanded is catalogue.keep_landed's default: how many versions of a name, platform and
// slot from an upstream the trim keeps landed, the newest in the upstream's order, whatever its cells
// and the channels' delays keep (spec 0053 phase 5b-1); older ones are collected after the grace
// (spec 0016). A tenant source's builds stay landed until purged.
const DefaultKeepLanded = 3

// keepLanded is catalogue.keep_landed in force.
func (s *Service) keepLanded() int {
	if s.KeepLanded > 0 {
		return s.KeepLanded
	}
	return DefaultKeepLanded
}

// slotErr is a catalogue slot's refusal as its intake answers it: a mirror's cell conflicts, anything
// else is refused as a slot (409).
func slotErr(origin string, err error) error {
	if !errors.Is(err, store.ErrCatalogueSlot) {
		return err
	}
	if origin == store.OriginUpstream {
		return fmt.Errorf("%w: %v", ErrConflict, err)
	}
	return fmt.Errorf("%w: %v", ErrSlot, err)
}

// room refuses a new build of a source whose catalogue backlog (its stored bodies no release holds:
// SourceUsage) holds as many bytes as it may (catalogue.max_bytes), once the builds it may evict are
// gone (sourceRoom; dry: counted, nothing deleted); a body the source has already is no new entry,
// and an administrator's add is not bounded. The use is read outside any lock: concurrent intakes
// may pass it together (bounded by the upload slots).
func (s *Service) room(ctx context.Context, tenantID string, b store.Build, size int64, admin, dry bool) error {
	if admin || s.MaxBytes <= 0 {
		return nil
	}
	if _, ok, err := s.Store.BuildOf(ctx, tenantID, b.PackageType, b.Source, b.Name, b.BodyHash); err != nil || ok {
		return usageErr(err)
	}
	return s.sourceRoom(ctx, tenantID, b.Source, size, dry)
}

// sourceRoom refuses one more entry of size bytes in a source's catalogue backlog (spec 0033) past
// catalogue.max_bytes. At the bound an upstream's least recently used builds the trim let go
// (unlanded, not taken back, that no release holds, not yet collected) are deleted first, as the
// collector would, and the backlog read again (spec 0053 phase 5b-1); a dry run deletes nothing and
// counts their bodies as freed. A tenant's own source evicts nothing: its builds stay until purged.
func (s *Service) sourceRoom(ctx context.Context, tenantID, source string, size int64, dry bool) error {
	bytes, err := s.Store.SourceUsage(ctx, tenantID, source)
	if err != nil {
		return usageErr(err)
	}
	if s.MaxBytes <= 0 || bytes+size <= s.MaxBytes {
		return nil
	}
	upstream := strings.HasPrefix(source, store.SourceUpstreamPrefix)
	switch {
	case upstream && dry:
		freeable, err := s.Store.EvictableBytes(ctx, source)
		if err != nil {
			return usageErr(err)
		}
		bytes -= freeable
	case upstream:
		if freed, err := s.evict(ctx, source, bytes+size-s.MaxBytes); err != nil {
			return usageErr(err)
		} else if freed > 0 {
			if bytes, err = s.Store.SourceUsage(ctx, tenantID, source); err != nil {
				return usageErr(err)
			}
		}
	}
	if bytes+size <= s.MaxBytes {
		return nil
	}
	if !upstream {
		return fmt.Errorf("%w (catalogue.max_bytes): the source's builds no release holds fill it; the tenant's administrators purge "+
			"builds no release holds (DELETE …/catalogue/builds/{id}), or a server administrator raises catalogue.max_bytes",
			store.ErrCatalogueFull)
	}
	return fmt.Errorf("%w (catalogue.max_bytes): the upstream's landed builds no release holds fill it (those its cells hold, a "+
		"channel's delay keeps, or of its catalogue.keep_landed newest versions); a server administrator lowers catalogue.keep_landed "+
		"or raises catalogue.max_bytes, or its administrators remove entries or platforms it no longer needs; purging a build a cell "+
		"holds makes no room (the next run fetches it again)", store.ErrCatalogueFull)
}

// evictBatch is how many builds an eviction reads at once.
const evictBatch = 100

// evictions counts the builds this process evicted for room (spec 0053 phase 5b-1: the metric
// kista.catalogue.evicted).
var evictions atomic.Int64

// Evictions are the builds this process evicted for room since it started (the metric
// kista.catalogue.evicted).
func Evictions() int64 { return evictions.Load() }

// evict deletes an upstream source's least recently used builds the trim let go, that no release
// holds, until need bytes of their bodies are gone (spec 0053 phase 5b-1: the backlog's eviction at
// a refusal for room); it returns how many bytes it freed, logs what it evicted and counts it. A
// build a release took meanwhile stays.
func (s *Service) evict(ctx context.Context, source string, need int64) (int64, error) {
	var freed int64
	n := 0
	defer func() {
		if n > 0 {
			evictions.Add(int64(n))
			s.log().Info("catalogue: evicted builds for room (catalogue.max_bytes)", "source", source, "builds", n, "bytes", freed)
		}
	}()
	for freed < need {
		es, err := s.Store.EvictableBuilds(ctx, source, evictBatch)
		if err != nil || len(es) == 0 {
			return freed, err
		}
		gone := 0
		for _, e := range es {
			ok, err := s.Store.EvictBuild(ctx, e.ID)
			if err != nil {
				return freed, err
			}
			if ok {
				freed, gone, n = freed+e.Len, gone+1, n+1
			}
			if freed >= need {
				return freed, nil
			}
		}
		if gone == 0 {
			return freed, nil // each one taken meanwhile: no more to evict now
		}
	}
	return freed, nil
}

// usageErr is a room check's error: a refusal as it is, a use that could not be read as ErrUsage.
func usageErr(err error) error {
	if err == nil || errors.Is(err, store.ErrCatalogueFull) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUsage, err)
}

// NewBodyRoom refuses a new body for a source before its download (spec 0038: an upstream's cell),
// when the source's catalogue backlog is full (spec 0033) even once what it may evict is gone. It
// evicts nothing (counted only, as a dry run's room): the download may bring a body the source has,
// or one refused (a take-back, a block, a conflict), and the intake's room evicts for a new body it
// takes (post-PR review of 5b-1). It cannot tell a body the source has already, which room passes
// after the download: a caller asks it only for a cell that would bring a new body.
func (s *Service) NewBodyRoom(ctx context.Context, tenantID, source string) error {
	if s.MaxBytes <= 0 {
		return nil
	}
	return s.sourceRoom(ctx, tenantID, source, 1, true)
}

// AddToCatalogue puts a built extension into the catalogue only, the tenant its source, placed in
// no channel (spec 0033): a publication (o.Publish) or, without it, an administrator's add. Either
// is a tenant administrator's (admin on the tenant, never on the name: spec 0053 phase 5b-1) or a
// publisher key's (publish, a key's alone); with publishers.tenant_keys off a tenant's principal
// uploads nothing by hand (authz.ErrServerOnly). The build's DuckDB version must be registered on
// the server. It returns the build and whether the source had it already.
func (s *Service) AddToCatalogue(ctx context.Context, a authz.Actor, tenant string, r io.Reader, o AddOptions) (store.Build, bool, error) {
	typ := o.PackageType
	if typ == "" {
		typ = pkgtype.Default
	}
	if !pkgtype.Known(typ) {
		return store.Build{}, false, fmt.Errorf("%w: package type %q", store.ErrInvalid, typ)
	}
	verb := authz.VerbAdmin
	if a.Kind == authz.ActorPublisher {
		verb = authz.VerbPublish
	}
	if err := s.Authz.Allow(ctx, a, verb, authz.Resource{Tenant: tenant}); err != nil {
		return store.Build{}, false, err
	}
	if s.TenantKeysOff && a.Kind == authz.ActorPrincipal {
		return store.Build{}, false, fmt.Errorf("%w: publishers.tenant_keys is off: the tenant's builds are published with its publisher keys, "+
			"which a server administrator adds", authz.ErrServerOnly)
	}
	if typ != pkgtype.DuckDBExtension { // the intake reads DuckDB extensions (spec 0008); another type's is its spec's
		return store.Build{}, false, fmt.Errorf("%w: this server takes DuckDB extensions only, not %s", ErrPackageType, typ)
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return store.Build{}, false, err
	}
	spool := s.Blob.Spool
	if o.NoWait {
		spool = s.Blob.SpoolNoWait
	}
	sp, err := spool(ctx, store.DefaultDomain, r)
	if err != nil {
		return store.Build{}, false, err
	}
	defer sp.Close()
	f := sp.File()
	b, err := BuildFrom(f, o.Name, a.String())
	if err != nil {
		return store.Build{}, false, err
	}
	it := item{b: b, tenant: t.ID, visibility: o.visibility(), origin: store.OriginAdmin, source: store.TenantSource(t.ID)}
	it.b.Source = it.source
	if p := o.Publish; p != nil {
		if p.Version != b.PackageVersion || p.Platform != b.Platform {
			return store.Build{}, false, fmt.Errorf("%w: the file's footer says version %q, platform %q; the request says %q, %q",
				store.ErrInvalid, b.PackageVersion, b.Platform, p.Version, p.Platform)
		}
		it.origin, it.provenance = store.OriginPublication, p.Provenance
		it.b.Origin, it.b.PublisherKeyID, it.keyFingerprint = store.OriginPublication, p.KeyID, p.KeyFingerprint
	}
	if err := tenantKeys(f, t.ID, &it); err != nil {
		return store.Build{}, false, err
	}
	if err := CheckFile(f, o.Name); err != nil { // every build is checked: an unchecked one nothing could place
		return store.Build{}, false, err
	}
	it.b.Checked = true
	if b.ABI != store.ABICStruct {
		if known, err := s.Store.DuckDBVersionKnown(ctx, b.DuckDBVersion); err != nil {
			return store.Build{}, false, err
		} else if !known {
			return store.Build{}, false, fmt.Errorf("%w: DuckDB %s is not registered on the server", store.ErrInvalid, b.DuckDBVersion)
		}
	}
	if blocked, err := s.Store.Blocked(ctx, t.ID, b.BodyHash); err != nil || blocked {
		if err == nil {
			err = ErrBlocked
		}
		return store.Build{}, false, err
	}
	// spec 0053 phase 5b-1: no build of a version taken back from the source arrives again, refused
	// before its body is stored (FindOrInsertBuild checks again, under the lock a take-back takes)
	if taken, err := s.Store.TakenBack(ctx, it.b); err != nil {
		return store.Build{}, false, err
	} else if taken {
		return store.Build{}, false, fmt.Errorf("%w: %s %s %s was taken back from this source", store.ErrWithdrawn, b.Name, b.PackageVersion, b.Platform)
	}
	label, err := s.Store.SourceLabel(ctx, it.source)
	if err != nil {
		return store.Build{}, false, err
	}
	existed, err := s.intake(ctx, sp, &it, f.BodySize, o.Publish == nil, false, func(tx *store.Tx, bb store.Build) error {
		return arrivalEvent(ctx, tx, a, label, it, bb)
	})
	return it.b, existed, err
}

// intake lands a checked build of a source in the catalogue, placed nowhere (spec 0033; spec 0053
// phase 4b: a tenant's publication and an upstream's cell alike). A body the source has already is
// kept again, never refused for room; a new one must fit the source's slot (another body of the
// version is ErrCatalogueSlot, refused before the body is stored) and its room (admin: an
// administrator's add, not bounded by the catalogue's room). dry stops before anything is stored.
// event writes a new build's arrival in its transaction. It reports whether the source had the
// body.
func (s *Service) intake(ctx context.Context, sp *blob.Spool, it *item, size int64, admin, dry bool,
	event func(tx *store.Tx, bb store.Build) error) (bool, error) {
	b := it.b
	_, existed, err := s.Store.BuildOf(ctx, it.tenant, b.PackageType, it.source, b.Name, b.BodyHash)
	if err != nil {
		return false, err
	}
	if !existed {
		if err := s.Store.SlotTaken(ctx, it.tenant, b); err != nil {
			return false, slotErr(it.origin, err)
		}
		if err := s.room(ctx, it.tenant, b, size, admin, dry); err != nil {
			return false, err
		}
	}
	if dry {
		return existed, nil
	}
	created := false
	if err := s.land(ctx, sp, it, func(tx *store.Tx, bb store.Build, inserted bool) error {
		if created = inserted; !inserted {
			return nil
		}
		return event(tx, bb)
	}); err != nil {
		return false, slotErr(it.origin, err)
	}
	return !created, nil
}

// arrivalEvent writes catalogue.arrival for a build that landed in the catalogue, by its source's
// label; a publisher key's publication names the key's id (spec 0053 phase 5a-3: every key of the
// tenant is one actor, publisher:<tenant>). A tenant source's is told at the server too (spec 0053
// phase 5b-1: sourceEvent).
func arrivalEvent(ctx context.Context, tx *store.Tx, a authz.Actor, label string, it item, bb store.Build) error {
	f := map[string]any{"build": bb.ID, "name": bb.Name, "version": bb.PackageVersion, "platform": bb.Platform,
		"slot": bb.Slot(), "body_hash": bb.BodyHash, "source": label, "visibility": bb.Visibility}
	if it.provenance != "" {
		f["provenance"] = it.provenance
	}
	if it.b.PublisherKeyID != "" {
		f["key"], f["fingerprint"] = it.b.PublisherKeyID, it.keyFingerprint
	}
	typedEvent(f, bb.PackageType)
	return sourceEvent(ctx, tx, it.tenant, bb.Source, a.String(), "catalogue.arrival", "ext:"+bb.Name, f)
}

// sourceEvent writes an event about a source's build or entry in the tenant, and, for a tenant's own
// source, at the server too (spec 0053 phase 5b-1, P16: a tenant as a source of the server's
// catalogue; an upstream's stay its tenant's until 5b-6).
func sourceEvent(ctx context.Context, tx *store.Tx, tenantID, source, actor string, kind audit.Kind, subject string, f map[string]any) error {
	if err := tx.Event(ctx, tenantID, actor, kind, subject, f); err != nil {
		return err
	}
	if !strings.HasPrefix(source, store.SourceTenantPrefix) {
		return nil
	}
	return tx.Event(ctx, "", actor, kind, subject, f)
}

// PurgeEntry purges a build of one of the tenant's sources that no release holds (spec 0033; spec
// 0053 phase 5b-1: its own source's, and until 5b-6 its upstreams'), a once-released one and a
// taken-back one included: a tenant administrator's. Its row stays, a tombstone (store.Tx.PurgeBuild):
// its slot stays taken, the same body published again revives it, and the collector removes its body
// once nothing else holds it. catalogue.purge is told in the tenant, and at the server for its own
// source's.
func (s *Service) PurgeEntry(ctx context.Context, a authz.Actor, tenant, id string) (store.Build, error) {
	t, err := s.mayAdminTenant(ctx, a, tenant)
	if err != nil {
		return store.Build{}, err
	}
	b, _, err := s.purgeBuild(ctx, a, t.ID, id, false)
	return b, err
}

// PurgeBuild purges a build of any source that no release holds (spec 0053 phase 5b-1), a deleted
// tenant's included: a server administrator's (DELETE /api/v1/catalogue/builds/{id}). With
// dropReleases, a taken-back build's releases, dead (served nowhere, never made active again), are
// purged first in their channels, their slots kept as a release's purge keeps them (release.purge in
// each channel's tenant); a release in a channel of a tenant being deleted is the reaper's. Told
// (catalogue.purge) at the server, and in the source's tenant while it is writable. It returns the
// build and the releases it dropped.
func (s *Service) PurgeBuild(ctx context.Context, a authz.Actor, id string, dropReleases bool) (store.Build, []store.Candidate, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return store.Build{}, nil, err
	}
	return s.purgeBuild(ctx, a, "", id, dropReleases)
}

// purgeBuild is a build's purge: on a tenant's route (tenantID set) of its sources, in a transaction
// of the writable tenant; on the server's of any source. It takes the source's locks, as a take-back
// does (the tenant's upstream lock, which every release into its signed channels takes, then the lock
// every intake of the source takes), and, dropping releases, their channels' locks.
func (s *Service) purgeBuild(ctx context.Context, a authz.Actor, tenantID, id string, drop bool) (store.Build, []store.Candidate, error) {
	if drop && s.PurgeOff {
		return store.Build{}, nil, fmt.Errorf("%w: purging is off until the server administrator sets gc.interval "+
			"(every replica then runs a version that keeps purged slots)", ErrState)
	}
	source, channels, err := s.Store.BuildChannels(ctx, id)
	if err != nil {
		return store.Build{}, nil, err
	}
	if source == "" {
		return store.Build{}, nil, fmt.Errorf("%w: build %s", store.ErrNotFound, id)
	}
	owner, err := s.Store.SourceOwner(ctx, source)
	if err != nil {
		return store.Build{}, nil, err
	}
	label, err := s.Store.SourceLabel(ctx, source)
	if err != nil {
		return store.Build{}, nil, err
	}
	sc := takeBackScope{source: source, owner: owner, tenant: tenantID != ""}
	locks := sc.locks()
	if drop {
		for _, ch := range channels {
			locks = append(locks, lockKey(ch)) // in id order (BuildChannels): no deadlock between two purges
		}
	}
	var out store.Build
	var dropped []store.Candidate
	fn := func(tx *store.Tx, writable bool) error {
		dropped = nil
		if drop {
			var err error
			if dropped, err = dropDeadReleases(ctx, tx, a, id, channels); err != nil {
				return err
			}
		}
		b, err := tx.PurgeBuild(ctx, tenantID, id)
		if err != nil {
			return err
		}
		out = b
		f := typedEvent(map[string]any{"build": b.ID, "source": label, "name": b.Name, "version": b.PackageVersion, "platform": b.Platform,
			"slot": b.Slot(), "body_hash": b.BodyHash}, b.PackageType)
		if drop {
			f["releases"] = len(dropped)
		}
		switch {
		case tenantID != "":
			return sourceEvent(ctx, tx, tenantID, b.Source, a.String(), "catalogue.purge", "ext:"+b.Name, f)
		case writable:
			if err := tx.Event(ctx, owner, a.String(), "catalogue.purge", "ext:"+b.Name, f); err != nil {
				return err
			}
		}
		return tx.Event(ctx, "", a.String(), "catalogue.purge", "ext:"+b.Name, f)
	}
	if tenantID != "" {
		if owner != tenantID {
			return store.Build{}, nil, fmt.Errorf("%w: build %s", store.ErrNotFound, id) // another tenant's source's build
		}
		err = s.Store.InTenantTx(ctx, tenantID, locks, func(tx *store.Tx) error { return fn(tx, true) })
	} else {
		err = s.inSourceTxLocks(ctx, sc, locks, fn)
	}
	return out, dropped, err
}

// dropDeadReleases purges, in the purge's transaction, the releases of a taken-back build (spec 0053
// phase 5b-1: dead, served nowhere and never made active again) in the channels whose locks the
// transaction holds, each as a release's purge does (its slot kept, its pins left without a release
// in their line gone, release.purge in the channel's tenant, the channel bumped); one in a channel of
// a tenant being deleted is left to the reaper. A build not taken back is refused (ErrState) while it
// is released; a release made meanwhile in another channel is a conflict.
func dropDeadReleases(ctx context.Context, tx *store.Tx, a authz.Actor, id string, channels []string) ([]store.Candidate, error) {
	rels, err := tx.BuildReleases(ctx, id)
	if err != nil || len(rels) == 0 {
		return nil, err
	}
	b, err := tx.GetBuild(ctx, id)
	if err != nil {
		return nil, err
	}
	if !b.Withdrawn() {
		return nil, fmt.Errorf("%w: only a taken-back build's releases are dropped by its purge; yank and purge them first", ErrState)
	}
	var out []store.Candidate
	chans := map[string]*store.Channel{}
	for _, c := range rels {
		if !slices.Contains(channels, c.ChannelID) {
			return nil, store.ErrConflict // released meanwhile where no lock is held: read it again
		}
		ch, ok := chans[c.ChannelID]
		if !ok {
			got, err := tx.ChannelByID(ctx, c.ChannelID) // its tenant writable until commit
			switch {
			case errors.Is(err, store.ErrDeleting), errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrDeleted):
			case err != nil:
				return nil, err
			default:
				ch = &got
			}
			chans[c.ChannelID] = ch
		}
		if ch == nil {
			continue // the reaper's
		}
		if err := purgeReleaseTx(ctx, tx, a, *ch, c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// TrimLanded lets the collector take the upstreams' landed builds the catalogue keeps no more (spec
// 0053 phase 5b-1: upstream sources only, their bodies can be fetched again; a tenant source's stay
// landed until purged): a landed build no release holds is unlanded when no cell of its upstream
// holds its body, no channel's delay keeps it (that of a channel that would place it by itself:
// PlacingDelays), and it is not of the catalogue.keep_landed newest versions of its (type, name,
// platform, slot) in the upstream's order (orderOf). A taken-back one is unlanded whatever keeps it;
// so is every build of a removed upstream (a tenant's deletion removes its upstreams), and every
// build of a name or platform the upstream no longer has a cell of (an entry or platform removed),
// once no delay keeps it: none of them is among the newest kept, as before 5b-1. A build a release
// holds stays landed (store.Unland). It returns how many it unlanded.
func (s *Service) TrimLanded(ctx context.Context) (int, error) {
	keep := s.keepLanded()
	landed, err := s.Store.UpstreamLanded(ctx)
	if err != nil {
		return 0, err
	}
	bySource := map[string][]store.LandedBuild{}
	var sources []string
	for _, b := range landed {
		if bySource[b.Source] == nil {
			sources = append(sources, b.Source)
		}
		bySource[b.Source] = append(bySource[b.Source], b)
	}
	now := s.Store.Now()
	var drop []string
	for _, src := range sources {
		live, scope, err := s.Store.UpstreamScope(ctx, src)
		if err != nil {
			return 0, err
		}
		if !live { // removed: it places nothing, and nothing of it is kept
			for _, b := range bySource[src] {
				drop = append(drop, b.ID)
			}
			continue
		}
		cells, err := s.Store.CellBodies(ctx, strings.TrimPrefix(src, store.SourceUpstreamPrefix), "")
		if err != nil {
			return 0, err
		}
		delays, err := s.Store.PlacingDelays(ctx, src)
		if err != nil {
			return 0, err
		}
		byName := map[[2]string][]store.LandedBuild{}
		for _, b := range bySource[src] {
			k := [2]string{b.PackageType, b.Name}
			byName[k] = append(byName[k], b)
		}
		for k, bs := range byName {
			held := map[string]bool{} // the bodies the upstream's cells of the name hold
			for _, h := range cells[k[1]] {
				held[h] = true
			}
			builds := make([]store.Build, len(bs))
			for i, b := range bs {
				builds[i] = store.Build{PackageVersion: b.Version, BodyHash: b.BodyHash, CreatedAt: b.CreatedAt}
			}
			order := orderOf(src, builds, cells[k[1]])
			newest := map[[2]string][]string{} // (platform, slot) → the versions kept as the newest
			for _, b := range bs {
				if !b.Withdrawn && scope[[2]string{b.Name, b.Platform}] {
					g := [2]string{b.Platform, b.Slot}
					if !slices.Contains(newest[g], b.Version) {
						newest[g] = append(newest[g], b.Version)
					}
				}
			}
			for g, vs := range newest {
				at := []cell{{g[0], g[1]}}
				slices.SortFunc(vs, func(x, y string) int { return order(at, y, x) })
				newest[g] = vs[:min(keep, len(vs))]
			}
			delay := delays.Of(k[0], k[1])
			for _, b := range bs {
				switch {
				case b.Withdrawn:
				case held[b.BodyHash], delay > 0 && b.CreatedAt.Add(delay).After(now), slices.Contains(newest[[2]string{b.Platform, b.Slot}], b.Version):
					continue
				}
				drop = append(drop, b.ID)
			}
		}
	}
	return s.Store.Unland(ctx, drop)
}
