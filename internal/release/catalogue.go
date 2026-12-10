package release

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033: the catalogue, read by a tenant's administrators (spec 0053 phase 5b-5: every source's).

// CatalogueEntry is a name from a source in the catalogue: its versions (newest first), and the
// channels of the reading tenant whose rule for the name takes the source, with the rule's mode.
type CatalogueEntry struct {
	Source, Name string
	Versions     []string
	Rules        map[string]string // channel → mode
	Withdrawn    []string          // the versions with a taken-back build (spec 0053 phase 5b-1), newest first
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

// Catalogue lists the catalogue of a package type (spec 0034; spec 0053 phase 5b-5: every source's):
// every (source, name), or those of the sources and the name given (as callers name them), by source
// and name: a tenant's administrators', its channels' rules beside each entry. A source is matched by
// its stored form (upstream-id:<id> names a live upstream too, the coordinator's review), resolved as
// the catalogue's reads resolve (readSource: a deleted tenant's by a server administrator, or while the
// sources list names it); one no form resolves names nothing (spec 0053 phase 5c-1: every label an
// answer gives resolves).
func (s *Service) Catalogue(ctx context.Context, a authz.Actor, tenant, packageType string, sources []string, name string) ([]CatalogueEntry, error) {
	t, err := s.mayAdminTenant(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	// an empty value names no source (?source= with nothing: every entry)
	sources = slices.DeleteFunc(slices.Clone(sources), func(l string) bool { return l == "" })
	var read, names []string // the sources the reads are narrowed to (none: every one)
	for _, l := range sources {
		switch r, err := s.readSource(ctx, a, l); {
		case err == nil:
			read = append(read, r)
		case !errors.Is(err, store.ErrNoSource):
			return nil, err
		}
	}
	if len(sources) > 0 && len(read) == 0 {
		return []CatalogueEntry{}, nil // the sources named are none
	}
	if name != "" {
		names = []string{name}
	}
	vers, err := s.Store.SourceVersions(ctx, packageType, read, names)
	if err != nil {
		return nil, err
	}
	named := make([]string, 0, len(vers))
	for k := range vers {
		named = append(named, k[0])
	}
	labels, err := s.Store.SourceLabelsOf(ctx, named...)
	if err != nil {
		return nil, err
	}
	rules, err := s.Store.TenantRules(ctx, t.ID, packageType)
	if err != nil {
		return nil, err
	}
	withdrawn, err := s.Store.WithdrawnVersions(ctx, packageType, read, names)
	if err != nil {
		return nil, err
	}
	metas, err := s.Store.EntryMetas(ctx, packageType, read, names) // spec 0036
	if err != nil {
		return nil, err
	}
	newestFirst := func(x, y string) int { return CompareVersions(y, x) }
	byKey := map[[2]string]*CatalogueEntry{}
	var out []*CatalogueEntry
	for k, vs := range vers {
		label := store.Label(labels, k[0])
		if len(read) > 0 && !slices.Contains(read, k[0]) || name != "" && k[1] != name {
			continue
		}
		wv := withdrawn[k]
		for _, l := range [][]string{vs, wv} {
			slices.SortFunc(l, newestFirst)
		}
		e := &CatalogueEntry{Source: label, Name: k[1], Versions: vs, Rules: map[string]string{}, Withdrawn: wv, Meta: metas[k]}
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

// CatalogueSources lists the sources a tenant reads (spec 0053 phase 5b-5, P24; the owner's,
// 2026-12-10): those with a build in the catalogue, removed ones included, the tenant's own source,
// marked own, and every live upstream (spec 0053 phase 5b-6: the server's), each with what a follow
// and a passthrough channel depend on.
// The catalogue's readers' (a tenant's administrators).
func (s *Service) CatalogueSources(ctx context.Context, a authz.Actor, tenant string) ([]store.CatalogueSource, error) {
	t, err := s.mayAdminTenant(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	return s.Store.CatalogueSources(ctx, t.ID)
}

// CatalogueVersions are an entry's versions (newest first) with their builds and where each is
// released in the tenant; an entry with no build (of the type) is not found. The tenant's
// administrators', of any source (spec 0053 phase 5b-5); a deleted tenant's as readSource resolves it
// (phase 5c-1: a server administrator's always, so its builds are purged from the server's view of
// any tenant).
func (s *Service) CatalogueVersions(ctx context.Context, a authz.Actor, tenant, packageType, source, name string) ([]CatalogueVersion, error) {
	t, err := s.mayAdminTenant(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	src, err := s.readSource(ctx, a, source)
	if errors.Is(err, store.ErrNoSource) {
		// a removed upstream's entries are reached by its id (upstream-id:<id>), not its name
		return nil, fmt.Errorf("%w: no source %q", store.ErrNotFound, source)
	}
	if err != nil {
		return nil, err
	}
	builds, err := s.Store.SourceBuilds(ctx, packageType, src, name)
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
