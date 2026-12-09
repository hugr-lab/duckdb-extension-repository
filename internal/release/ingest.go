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
// already (Existed), the key that verified, the body's hash, and the version its file names (a
// refused file's too, once its footer was read: a cell refused as taken back checks it again when
// its record is written).
type Ingested struct {
	Build   store.Build
	Existed bool
	Key     string
	Hash    string
	Version string
}

// Ingest takes a spooled upstream file into the catalogue as the upstream's build (spec
// 0053 phase 4b: an upstream fills the catalogue; channels take its builds by their rules and
// follows, PlaceArrivals): the signature with the upstream's keys, the footer against the cell, the
// version filter, spec 0008's file checks, the tenant's block and the upstream's, the source's
// take-backs (store.ErrWithdrawn), then the source's slot (another body of the version is a
// conflict: a version is immutable within its source) and room, and the build lands, kept in the
// catalogue, with its arrival event (catalogue.arrival, with the upstream's facts). The same body
// again is the build as it is (Existed), kept again. The caller has authorized the run.
func (s *Service) Ingest(ctx context.Context, a authz.Actor, t store.Tenant, sp *blob.Spool, in Ingest) (Ingested, error) {
	f := sp.File()
	key, ok := extfile.Verify(f.Hash, f.Signature, in.Keys)
	if !ok {
		return Ingested{}, ErrSignature
	}
	res := Ingested{Key: key, Hash: f.Hash.String()}
	b, err := BuildFrom(f, in.Name, a.String())
	if err != nil {
		return res, err
	}
	res.Version = b.PackageVersion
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
	it := item{b: b, tenant: t.ID, visibility: in.Visibility, origin: store.OriginUpstream, originSignature: f.Signature, source: store.UpstreamSource(in.UpstreamID)}
	it.b.Source = it.source
	// spec 0053 phase 5b-1: no build of a version taken back from the source arrives again, refused
	// before its slot, its room (an eviction) or its body is stored, a dry run's too, as
	// AddToCatalogue refuses it (FindOrInsertBuild checks again, under the lock a take-back takes)
	if taken, err := s.Store.TakenBack(ctx, it.b); err != nil {
		return res, err
	} else if taken {
		return res, fmt.Errorf("%w: %s %s %s was taken back from this source", store.ErrWithdrawn, b.Name, b.PackageVersion, b.Platform)
	}
	if in.Provenance != nil {
		it.provenance = in.Provenance(key)
	}
	if in.KeySource != "" && f.LicenseKeys.Err == nil && len(f.LicenseKeys.Keys) > 0 {
		it.keys, it.keyKind, it.keySources = licenseKeys(f), store.KeySourceUpstream, []string{in.KeySource}
	}
	existed, err := s.intake(ctx, sp, &it, f.BodySize, false, in.DryRun, func(tx *store.Tx, bb store.Build) error {
		return upstreamArrival(ctx, tx, a, t.ID, in, key, bb)
	})
	if err != nil {
		return res, err
	}
	res.Existed = existed
	if !in.DryRun {
		res.Build = it.b
	}
	return res, nil
}

// upstreamArrival writes catalogue.arrival for an upstream's build that landed in the catalogue
// (spec 0053 phase 4b), with the upstream's facts: its name, the file's url, the key that verified
// (upstream_key: an event's key is a publisher key's id, spec 0053 phase 5a-3), what made the fetch,
// and a bundle import's manifest id.
func upstreamArrival(ctx context.Context, tx *store.Tx, a authz.Actor, tenantID string, in Ingest, key string, bb store.Build) error {
	f := map[string]any{"build": bb.ID, "name": bb.Name, "version": bb.PackageVersion, "platform": bb.Platform,
		"slot": bb.Slot(), "body_hash": bb.BodyHash, "source": store.SourceUpstreamPrefix + in.Upstream, "visibility": bb.Visibility,
		"upstream": in.Upstream, "url": in.URL, "upstream_key": key}
	if in.Bundle != "" {
		f["bundle"] = in.Bundle
	}
	if in.Trigger != "" {
		f["trigger"] = in.Trigger
	}
	typedEvent(f, bb.PackageType)
	return tx.Event(ctx, tenantID, a.String(), "catalogue.arrival", "ext:"+bb.Name, f)
}
