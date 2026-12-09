package release

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033: catalogue entries of a tenant's sources arriving without a channel, their room, and
// their purge.

// typedEvent adds an event's package_type when it is not the default (spec 0034: events that name a
// package without a channel carry it then; an extension's events read as before).
func typedEvent(f map[string]any, packageType string) map[string]any {
	if packageType != "" && packageType != pkgtype.Default {
		f["package_type"] = packageType
	}
	return f
}

// DefaultKeepLanded is catalogue.keep_landed's default: how many versions of a name from a source
// the catalogue keeps landed (placed nowhere); older ones are collected after the grace (spec 0016).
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

// room refuses a new build of a source whose catalogue backlog (builds placed nowhere) holds as
// many bytes as it may (catalogue.max_bytes); a body the source has already is no new entry, and an
// administrator's add is not bounded. The use is read outside any lock: concurrent intakes may pass
// it together (bounded by the upload slots).
func (s *Service) room(ctx context.Context, tenantID string, b store.Build, size int64, admin bool) error {
	if admin || s.MaxBytes <= 0 {
		return nil
	}
	if _, ok, err := s.Store.BuildOf(ctx, tenantID, b.PackageType, b.Source, b.Name, b.BodyHash); err != nil || ok {
		return usageErr(err)
	}
	return s.sourceRoom(ctx, tenantID, b.Source, size)
}

// sourceRoom refuses one more entry of size bytes in a source's catalogue backlog (spec 0033) past
// catalogue.max_bytes.
func (s *Service) sourceRoom(ctx context.Context, tenantID, source string, size int64) error {
	bytes, err := s.Store.SourceUsage(ctx, tenantID, source)
	if err != nil {
		return usageErr(err)
	}
	if s.MaxBytes > 0 && bytes+size > s.MaxBytes {
		return fmt.Errorf("%w (catalogue.max_bytes): the tenant's administrators place or purge its builds "+
			"placed nowhere, or a server administrator raises catalogue.max_bytes; its withdrawn builds count too and are never purged",
			store.ErrCatalogueFull)
	}
	return nil
}

// usageErr is a room check's error: a refusal as it is, a use that could not be read as ErrUsage.
func usageErr(err error) error {
	if err == nil || errors.Is(err, store.ErrCatalogueFull) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUsage, err)
}

// NewBodyRoom refuses a new body for a source before its download (spec 0038: an upstream's cell),
// when the source's catalogue backlog is full (spec 0033). It cannot tell a body the source has
// already, which room passes after the download: a caller asks it only for a cell that would bring
// a new body.
func (s *Service) NewBodyRoom(ctx context.Context, tenantID, source string) error {
	if s.MaxBytes <= 0 {
		return nil
	}
	return s.sourceRoom(ctx, tenantID, source, 1)
}

// AddToCatalogue puts a built extension into the catalogue only, the tenant its source, placed in
// no channel (spec 0033): a publication (the caller needs publish on the name tenant-wide) or,
// without o.Publish, an administrator's add. The build's DuckDB version must be registered on the
// server. It returns the build and whether the source had it already.
func (s *Service) AddToCatalogue(ctx context.Context, a authz.Actor, tenant string, r io.Reader, o AddOptions) (store.Build, bool, error) {
	typ := o.PackageType
	if typ == "" {
		typ = pkgtype.Default
	}
	if !pkgtype.Known(typ) {
		return store.Build{}, false, fmt.Errorf("%w: package type %q", store.ErrInvalid, typ)
	}
	res := authz.Resource{Tenant: tenant}
	verb := authz.VerbAdmin
	if o.Publish != nil {
		verb = authz.VerbPublish
		res = authz.Resource{Tenant: tenant, Package: o.Name, PackageType: typ}
	}
	if err := s.Authz.Allow(ctx, a, verb, res); err != nil {
		return store.Build{}, false, err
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
		if err := s.room(ctx, it.tenant, b, size, admin); err != nil {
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
// tenant is one actor, publisher:<tenant>).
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
	return tx.Event(ctx, it.tenant, a.String(), "catalogue.arrival", "ext:"+bb.Name, f)
}

// PurgeEntry deletes a build of one of the tenant's sources that no release holds (spec 0033): its
// slot is free again, and the collector removes its body. A tenant administrator's. A withdrawn entry is never purged.
func (s *Service) PurgeEntry(ctx context.Context, a authz.Actor, tenant, id string) (store.Build, error) {
	t, err := s.mayAdminTenant(ctx, a, tenant)
	if err != nil {
		return store.Build{}, err
	}
	var b store.Build
	// the tenant's upstream lock, which every release into its signed channels takes: no placement
	// releases the entry between the check and the deletion
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.TenantUpstreamLock(t.ID)}, func(tx *store.Tx) error {
		var err error
		if b, err = tx.DeleteEntry(ctx, t.ID, id); err != nil {
			return err
		}
		return tx.Event(ctx, t.ID, a.String(), "catalogue.purge", "ext:"+b.Name, typedEvent(map[string]any{"build": b.ID, "name": b.Name,
			"version": b.PackageVersion, "platform": b.Platform, "slot": b.Slot(), "body_hash": b.BodyHash}, b.PackageType))
	})
	return b, err
}

// TrimLanded lets the collector take landed builds the catalogue keeps no more: of the tenant's own
// source, those older than the catalogue.keep_landed newest landed versions of their (source, name,
// platform, slot); of a mirror, those its cell no longer holds (the cell moved on to another body, or
// the upstream is gone). It returns how many.
func (s *Service) TrimLanded(ctx context.Context) (int, error) {
	keep := s.keepLanded()
	crowded, err := s.Store.CrowdedLanded(ctx, keep)
	if err != nil {
		return 0, err
	}
	by := map[[5]string][]store.LandedBuild{}
	for _, b := range crowded {
		k := [5]string{b.PackageType, b.Source, b.Name, b.Platform, b.Slot}
		by[k] = append(by[k], b)
	}
	var drop []string
	for _, group := range by {
		var versions []string
		for _, b := range group {
			if !slices.Contains(versions, b.Version) {
				versions = append(versions, b.Version)
			}
		}
		slices.SortFunc(versions, func(x, y string) int { return CompareVersions(y, x) })
		kept := versions[:min(keep, len(versions))]
		for _, b := range group {
			if !slices.Contains(kept, b.Version) {
				drop = append(drop, b.ID)
			}
		}
	}
	stale, err := s.Store.StaleMirrorLanded(ctx)
	if err != nil {
		return 0, err
	}
	for _, b := range stale {
		drop = append(drop, b.ID)
	}
	return len(drop), s.Store.Unland(ctx, drop)
}
