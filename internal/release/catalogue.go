package release

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033: a tenant's catalogue as its administrators read it.

// CatalogueEntry is a name from a source in a tenant's catalogue: its versions (newest first), and
// the channels whose rule for the name takes the source, with the rule's mode.
type CatalogueEntry struct {
	Source, Name string
	Versions     []string
	Rules        map[string]string // channel → mode
	Held         []string          // the versions with a held build (spec 0033 phase A2), newest first
	Revoked      []string          // the versions with a revoked build (spec 0033 phase A2), newest first
	Withdrawn    []string          // the versions with a withdrawn build (spec 0033 phase B), newest first
	// HeldUntil is each held version's end of hold: the latest of its builds held now (spec 0041)
	HeldUntil map[string]time.Time
	// Meta is the entry's metadata (spec 0036): its summary and icon; zero for none
	Meta store.EntryMeta
}

// CatalogueBuild is a build of an entry: what it is, how it came, and where it is released.
type CatalogueBuild struct {
	store.Build
	Placed []store.Placed
}

// CatalogueVersion is a version of an entry with its builds.
type CatalogueVersion struct {
	Version string
	Builds  []CatalogueBuild
}

func (s *Service) mayAdminTenant(ctx context.Context, a authz.Actor, tenant string) (store.Tenant, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return store.Tenant{}, err
	}
	return s.Store.GetTenant(ctx, tenant)
}

// Catalogue lists a tenant's catalogue of a package type (spec 0034): every (source, name), or those
// of one source or name (as answers name them), by source and name: its administrators'.
func (s *Service) Catalogue(ctx context.Context, a authz.Actor, tenant, packageType, source, name string) ([]CatalogueEntry, error) {
	t, err := s.mayAdminTenant(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	vers, err := s.Store.SourceVersions(ctx, t.ID, packageType)
	if err != nil {
		return nil, err
	}
	labels, err := s.Store.SourceLabels(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	rules, err := s.Store.TenantRules(ctx, t.ID, packageType)
	if err != nil {
		return nil, err
	}
	held, err := s.Store.HeldVersions(ctx, t.ID, packageType)
	if err != nil {
		return nil, err
	}
	revoked, err := s.Store.RevokedVersions(ctx, t.ID, packageType)
	if err != nil {
		return nil, err
	}
	withdrawn, err := s.Store.WithdrawnVersions(ctx, t.ID, packageType)
	if err != nil {
		return nil, err
	}
	metas, err := s.Store.EntryMetas(ctx, t.ID, packageType) // spec 0036
	if err != nil {
		return nil, err
	}
	newestFirst := func(x, y string) int { return CompareVersions(y, x) }
	byKey := map[[2]string]*CatalogueEntry{}
	var out []*CatalogueEntry
	for k, vs := range vers {
		label := store.Label(labels, k[0])
		if source != "" && label != source || name != "" && k[1] != name {
			continue
		}
		hv, rv, wv := slices.Collect(maps.Keys(held[k])), revoked[k], withdrawn[k]
		for _, l := range [][]string{vs, hv, rv, wv} {
			slices.SortFunc(l, newestFirst)
		}
		e := &CatalogueEntry{Source: label, Name: k[1], Versions: vs, Rules: map[string]string{}, Held: hv, HeldUntil: held[k], Revoked: rv, Withdrawn: wv,
			Meta: metas[k]}
		byKey[k] = e
		out = append(out, e)
	}
	for _, r := range rules {
		if e := byKey[[2]string{r.Source, r.Name}]; e != nil {
			e.Rules[r.Channel] = r.Mode
		}
	}
	slices.SortFunc(out, func(x, y *CatalogueEntry) int {
		if c := strings.Compare(x.Source, y.Source); c != 0 {
			return c
		}
		return strings.Compare(x.Name, y.Name)
	})
	res := make([]CatalogueEntry, len(out))
	for i, e := range out {
		res[i] = *e
	}
	return res, nil
}

// CatalogueVersions are an entry's versions (newest first) with their builds and where each is
// released; an entry the tenant has no build of (of the type) is not found. Its administrators'.
func (s *Service) CatalogueVersions(ctx context.Context, a authz.Actor, tenant, packageType, source, name string) ([]CatalogueVersion, error) {
	t, err := s.mayAdminTenant(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	src, err := s.Store.ResolveSource(ctx, t.ID, source)
	if errors.Is(err, store.ErrNoSource) {
		// a removed source's entries are not reached by name
		return nil, fmt.Errorf("%w: no source %q in the tenant", store.ErrNotFound, source)
	}
	if err != nil {
		return nil, err
	}
	builds, err := s.Store.SourceBuilds(ctx, t.ID, packageType, src, name)
	if err != nil {
		return nil, err
	}
	if len(builds) == 0 {
		return nil, fmt.Errorf("%w: no build of %s from %s", store.ErrNotFound, name, source)
	}
	placed, err := s.Store.BuildPlacements(ctx, t.ID, packageType, src, name)
	if err != nil {
		return nil, err
	}
	byVer := map[string]*CatalogueVersion{}
	var out []*CatalogueVersion
	for _, b := range builds {
		v := byVer[b.PackageVersion]
		if v == nil {
			v = &CatalogueVersion{Version: b.PackageVersion}
			byVer[b.PackageVersion] = v
			out = append(out, v)
		}
		v.Builds = append(v.Builds, CatalogueBuild{Build: b, Placed: placed[b.ID]})
	}
	slices.SortFunc(out, func(x, y *CatalogueVersion) int { return CompareVersions(y.Version, x.Version) })
	res := make([]CatalogueVersion, len(out))
	for i, v := range out {
		slices.SortFunc(v.Builds, func(x, y CatalogueBuild) int {
			if c := strings.Compare(x.Platform, y.Platform); c != 0 {
				return c
			}
			return strings.Compare(x.Slot(), y.Slot())
		})
		res[i] = *v
	}
	return res, nil
}
