package release

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"slices"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// ErrSignature is an upstream file whose signature verifies with none of the upstream's keys.
var ErrSignature = errors.New("release: the signature does not verify with the upstream's keys")

// Ingest is one cell of an upstream's matrix (spec 0009): what was fetched and what it must be.
type Ingest struct {
	Name, DuckDBVersion, Platform string
	Upstream, URL                 string   // for the event (spec 0010)
	UpstreamID                    string   // the build's source (spec 0031)
	Versions                      []string // accepted extension versions; none: any
	Keys                          []*rsa.PublicKey
	Visibility                    string
	DryRun                        bool   // check only: nothing is committed
	Bundle                        string // the bundle's manifest id, for the event (spec 0014)
	Trigger                       string // what made the fetch, for the event (spec 0032): run, sync or ask
	// KeySource is the upstream's id when it is a trusted source of licence keys (a repository
	// upstream, spec 0021): the build's keys are recorded for it.
	KeySource string
	// Provenance makes the build's provenance from the fingerprint of the key that verified.
	Provenance func(key string) string
}

// Ingested is an intake's result: the build in the catalogue, whether the source had its body
// already (Existed), and the key that verified.
type Ingested struct {
	Build   store.Build
	Existed bool
	Key     string
	Hash    string
}

// Ingest takes a spooled upstream file into the tenant's catalogue as the upstream's build (spec
// 0053 phase 4b: an upstream fills the catalogue; channels take its builds by their rules and
// follows, PlaceArrivals): the signature with the upstream's keys, the footer against the cell, the
// version filter, spec 0008's file checks, the tenant's block and the upstream's, then the source's
// slot (another body of the version is a conflict: a version is immutable within its source) and
// room, and the build lands, kept in the catalogue, with its arrival event (catalogue.arrival, with
// the upstream's facts). The same body again is the build as it is (Existed), kept again. The
// caller has authorized the run.
func (s *Service) Ingest(ctx context.Context, a authz.Actor, t store.Tenant, sp *blob.Spool, in Ingest) (Ingested, error) {
	f := sp.File()
	key, ok := extfile.Verify(f.Hash, f.Signature, in.Keys)
	if !ok {
		return Ingested{}, ErrSignature
	}
	res := Ingested{Key: key, Hash: f.Hash.String()}
	b, err := BuildFrom(f, t.ID, in.Name, a.String())
	if err != nil {
		return res, err
	}
	b.Origin, b.OriginSignature = store.OriginUpstream, f.Signature
	if b.Platform != in.Platform {
		return res, fmt.Errorf("%w: the footer's platform is %q, the path's %q", store.ErrInvalid, b.Platform, in.Platform)
	}
	if b.ABI != store.ABICStruct && b.DuckDBVersion != in.DuckDBVersion {
		return res, fmt.Errorf("%w: the footer's DuckDB version is %q, the path's %q", store.ErrInvalid, b.DuckDBVersion, in.DuckDBVersion)
	}
	if len(in.Versions) > 0 && !slices.Contains(in.Versions, b.PackageVersion) {
		return res, fmt.Errorf("%w: version %s is not on the allowlist", store.ErrInvalid, b.PackageVersion)
	}
	if err := CheckFile(f, in.Name); err != nil {
		return res, err
	}
	b.Checked = true
	if blocked, err := s.Store.Blocked(ctx, t.ID, b.BodyHash); err != nil || blocked {
		if err == nil {
			err = ErrBlocked
		}
		return res, err
	}
	// spec 0039: a body this upstream blocked is never taken from it again (placements check again)
	if blocked, err := s.Store.UpstreamBlocked(ctx, in.UpstreamID, b.BodyHash); err != nil || blocked {
		if err == nil {
			err = fmt.Errorf("%w: the upstream revoked it", ErrBlocked)
		}
		return res, err
	}
	it := item{b: b, visibility: in.Visibility, origin: store.OriginUpstream, originSignature: f.Signature, source: store.UpstreamSource(in.UpstreamID)}
	it.b.Source = it.source
	if in.Provenance != nil {
		it.provenance = in.Provenance(key)
	}
	if in.KeySource != "" && f.LicenseKeys.Err == nil && len(f.LicenseKeys.Keys) > 0 {
		it.keys, it.keyKind, it.keySources = licenseKeys(f), store.KeySourceUpstream, []string{in.KeySource}
	}
	_, existed, err := s.Store.BuildOf(ctx, t.ID, it.b.PackageType, it.source, b.Name, b.BodyHash)
	if err != nil {
		return res, err
	}
	if !existed {
		if err := s.Store.SlotTaken(ctx, it.b); err != nil { // spec 0033: before the body is stored
			return res, slotErr(store.OriginUpstream, err)
		}
		if err := s.room(ctx, it.b, f.BodySize, false); err != nil { // spec 0033: the source's catalogue
			return res, err
		}
	} else if err := s.Store.BytesRoom(ctx, t.ID, b.BodyHash, f.BodySize); err != nil {
		// spec 0038: a build the source has, that the tenant no longer counts (unlanded, waiting for
		// the collector), is new bytes again
		return res, usageErr(err)
	}
	if in.DryRun {
		res.Existed = existed
		return res, nil
	}
	created := false
	if err := s.land(ctx, sp, &it, func(tx *store.Tx, bb store.Build, inserted bool) error {
		if created = inserted; !inserted {
			return nil
		}
		return upstreamArrival(ctx, tx, a, in, key, bb)
	}); err != nil {
		return res, slotErr(store.OriginUpstream, err)
	}
	res.Build, res.Existed = it.b, !created
	return res, nil
}

// upstreamArrival writes catalogue.arrival for an upstream's build that landed in the catalogue
// (spec 0053 phase 4b), with the upstream's facts: its name, the file's url, the key that verified,
// what made the fetch, and a bundle import's manifest id.
func upstreamArrival(ctx context.Context, tx *store.Tx, a authz.Actor, in Ingest, key string, bb store.Build) error {
	f := map[string]any{"build": bb.ID, "name": bb.Name, "version": bb.PackageVersion, "platform": bb.Platform,
		"slot": bb.Slot(), "body_hash": bb.BodyHash, "source": store.SourceUpstreamPrefix + in.Upstream, "visibility": bb.Visibility,
		"upstream": in.Upstream, "url": in.URL, "key": key}
	if in.Bundle != "" {
		f["bundle"] = in.Bundle
	}
	if in.Trigger != "" {
		f["trigger"] = in.Trigger
	}
	if !bb.AvailableAt.IsZero() { // a source's hold (until spec 0053 phase 4d)
		f["available_at"] = bb.AvailableAt
	}
	typedEvent(f, bb.PackageType)
	return tx.Event(ctx, bb.TenantID, a.String(), "catalogue.arrival", "ext:"+bb.Name, f)
}
