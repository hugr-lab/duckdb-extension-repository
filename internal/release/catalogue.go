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
// every (source, name), or those of one source or name (as answers name them), by source and name:
// a tenant's administrators', its channels' rules beside each entry.
func (s *Service) Catalogue(ctx context.Context, a authz.Actor, tenant, packageType, source, name string) ([]CatalogueEntry, error) {
	t, err := s.mayAdminTenant(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	var srcs, names []string // the source named, read alone; one no form resolves ("upstream:(removed)") is matched by its label below
	if source != "" {
		switch r, err := s.Store.ResolveSource(ctx, source); {
		case err == nil:
			srcs = []string{r}
		case !errors.Is(err, store.ErrNoSource):
			return nil, err
		}
	}
	if name != "" {
		names = []string{name}
	}
	vers, err := s.Store.SourceVersions(ctx, packageType, srcs, names)
	if err != nil {
		return nil, err
	}
	sources := make([]string, 0, len(vers))
	for k := range vers {
		sources = append(sources, k[0])
	}
	labels, err := s.Store.SourceLabelsOf(ctx, sources...)
	if err != nil {
		return nil, err
	}
	rules, err := s.Store.TenantRules(ctx, t.ID, packageType)
	if err != nil {
		return nil, err
	}
	withdrawn, err := s.Store.WithdrawnVersions(ctx, packageType, srcs, names)
	if err != nil {
		return nil, err
	}
	metas, err := s.Store.EntryMetas(ctx, packageType, srcs, names) // spec 0036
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

// CatalogueSources lists every source, removed ones included (spec 0053 phase 5b-5, P24): the server's
// upstreams and the tenants, each with what a follow and a passthrough channel depend on. The
// catalogue's readers' (a tenant's administrators).
func (s *Service) CatalogueSources(ctx context.Context, a authz.Actor, tenant string) ([]store.CatalogueSource, error) {
	if _, err := s.mayAdminTenant(ctx, a, tenant); err != nil {
		return nil, err
	}
	return s.Store.CatalogueSources(ctx)
}

// CatalogueVersions are an entry's versions (newest first) with their builds and where each is
// released in the tenant; an entry with no build (of the type) is not found. The tenant's
// administrators', of any source (spec 0053 phase 5b-5).
func (s *Service) CatalogueVersions(ctx context.Context, a authz.Actor, tenant, packageType, source, name string) ([]CatalogueVersion, error) {
	t, err := s.mayAdminTenant(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	src, err := s.Store.ResolveSource(ctx, source)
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
