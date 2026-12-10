package release

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033: the catalogue, read by a tenant's administrators (spec 0053 phase 5b-5: every source's;
// phase 5c-3: and by its channels' administrators, their channels' rules and placements only).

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

// catalogueReader is a caller reading the catalogue in a tenant (spec 0053 phase 5c-3, P34): the
// tenant, and the channels whose rules and placements it reads beside the entries (nil: every
// channel, a tenant administrator's).
type catalogueReader struct {
	t        store.Tenant
	channels map[string]bool
}

// reads reports whether the reader reads a channel's rules and placements.
func (r catalogueReader) reads(channel string) bool { return r.channels == nil || r.channels[channel] }

// holder gives what an actor holds in a tenant, read once (authz.Grants, the API's authorizer; the
// CLI's authz.ServerAdmin admits the OS as a tenant administrator and nobody else, so it needs none).
type holder interface {
	Held(ctx context.Context, a authz.Actor, tenant string) (auth.Held, error)
}

// mayReadCatalogue admits the catalogue's readers in a tenant (spec 0053 phase 5c-3, P34): a tenant
// administrator (a server administrator, the OS) reads every channel's rules and placements; a
// principal holding admin on whole channels, of any package type (a tenant-wide grant of one type
// covers that type's channels), reads theirs, each channel tested against what the principal holds,
// read once (authz.Covers, as the channel's own routes test it). Anyone else, an extension's or an
// extension group's administrator, an auditor, a promote or install holder, is authz.ErrDenied (404).
// With first, it stops at the first channel admitted: enough to admit a read that names no channel
// (the sources list, an entry's metadata and icon), its reader's channels left out.
func (s *Service) mayReadCatalogue(ctx context.Context, a authz.Actor, tenant string, first bool) (catalogueReader, error) {
	err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant})
	if err == nil {
		t, err := s.Store.GetTenant(ctx, tenant)
		return catalogueReader{t: t}, err
	}
	if !errors.Is(err, authz.ErrDenied) {
		return catalogueReader{}, err
	}
	h, ok := s.Authz.(holder)
	if !ok {
		return catalogueReader{}, err
	}
	held, herr := h.Held(ctx, a, tenant)
	if herr != nil {
		return catalogueReader{}, herr
	}
	// a channel is covered by a grant carrying admin only (a group's grant covers no channel)
	if !slices.ContainsFunc(held.Grants, func(g store.Grant) bool { return slices.Contains(g.Verbs, store.VerbAdmin) }) {
		return catalogueReader{}, err
	}
	chs, err := s.Store.ListChannels(ctx, tenant)
	if err != nil {
		return catalogueReader{}, err
	}
	admin := map[string]bool{}
	for _, c := range store.KnownChannels(chs) {
		if authz.Covers(held, store.VerbAdmin, authz.Resource{Tenant: tenant, Channel: c.Name, PackageType: c.PackageType}) {
			admin[c.Name] = true
			if first {
				break
			}
		}
	}
	if len(admin) == 0 {
		return catalogueReader{}, authz.ErrDenied
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	return catalogueReader{t: t, channels: admin}, err
}

// Catalogue lists the catalogue of a package type (spec 0034; spec 0053 phase 5b-5: every source's):
// every (source, name), or those of the sources and the name given (as callers name them), by source
// and name: the catalogue's readers' (mayReadCatalogue), the rules of the channels the reader reads
// beside each entry. A source is matched by its stored form (upstream-id:<id> names a live upstream
// too, the coordinator's review), resolved as a tenant's routes resolve (store.ResolveListedSource: a
// deleted tenant's while the sources list names it); one no form resolves names nothing (spec 0053
// phase 5c-1: every label an answer gives resolves).
func (s *Service) Catalogue(ctx context.Context, a authz.Actor, tenant, packageType string, sources []string, name string) ([]CatalogueEntry, error) {
	rd, err := s.mayReadCatalogue(ctx, a, tenant, false)
	if err != nil {
		return nil, err
	}
	t := rd.t
	// an empty value names no source (?source= with nothing: every entry)
	sources = slices.DeleteFunc(slices.Clone(sources), func(l string) bool { return l == "" })
	var read, names []string // the sources the reads are narrowed to (none: every one)
	for _, l := range sources {
		switch r, err := s.Store.ResolveListedSource(ctx, l); {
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
		if e := byKey[[2]string{r.Source, r.Name}]; e != nil && rd.reads(r.Channel) {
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
// and a passthrough channel depend on. The catalogue's readers' (mayReadCatalogue: a tenant's
// administrators, and its channels' administrators, spec 0053 phase 5c-3).
func (s *Service) CatalogueSources(ctx context.Context, a authz.Actor, tenant string) ([]store.CatalogueSource, error) {
	rd, err := s.mayReadCatalogue(ctx, a, tenant, true) // it names no channel
	if err != nil {
		return nil, err
	}
	return s.Store.CatalogueSources(ctx, rd.t.ID)
}

// CatalogueVersions are an entry's versions (newest first) with their builds and where each is
// released in the channels the reader reads (mayReadCatalogue); an entry with no build (of the type)
// is not found. The catalogue's readers', of any source (spec 0053 phase 5b-5); a deleted tenant's
// while the sources list names it (phase 5c-1: store.ResolveListedSource, every caller of a tenant's
// route alike).
func (s *Service) CatalogueVersions(ctx context.Context, a authz.Actor, tenant, packageType, source, name string) ([]CatalogueVersion, error) {
	rd, err := s.mayReadCatalogue(ctx, a, tenant, false)
	if err != nil {
		return nil, err
	}
	_, vs, err := s.catalogueVersions(ctx, rd, packageType, source, name)
	return vs, err
}

// EntryPage is an entry as its read answers it (GET …/catalogue/{source}/extensions/{ext}): its
// source by the form that reaches it, its versions as CatalogueVersions answers them, and its
// metadata (spec 0036; zero for none).
type EntryPage struct {
	Label    string
	Versions []CatalogueVersion
	Meta     store.EntryMeta
}

// CatalogueEntryPage reads an entry's page, the caller checked once (spec 0053 phase 5c-3: the
// coordinator's review): CatalogueVersions' answer, the source's label and the entry's metadata.
func (s *Service) CatalogueEntryPage(ctx context.Context, a authz.Actor, tenant, packageType, source, name string) (EntryPage, error) {
	rd, err := s.mayReadCatalogue(ctx, a, tenant, false)
	if err != nil {
		return EntryPage{}, err
	}
	src, vs, err := s.catalogueVersions(ctx, rd, packageType, source, name)
	if err != nil {
		return EntryPage{}, err
	}
	// the source resolved, by the form that reaches it (spec 0053 phase 5c-1, the coordinator's
	// review: upstream-id:<id> of a live upstream answers upstream:<name>)
	label, err := s.Store.SourceLabel(ctx, src)
	if err != nil {
		return EntryPage{}, err
	}
	m, _, err := s.Store.EntryMeta(ctx, packageType, src, name)
	return EntryPage{Label: label, Versions: vs, Meta: m}, err
}

// catalogueVersions reads an entry's versions for a reader admitted (CatalogueVersions), and the
// source resolved.
func (s *Service) catalogueVersions(ctx context.Context, rd catalogueReader, packageType, source, name string) (string, []CatalogueVersion, error) {
	src, err := s.Store.ResolveListedSource(ctx, source)
	if errors.Is(err, store.ErrNoSource) {
		// a removed upstream's entries are reached by its id (upstream-id:<id>), not its name
		return "", nil, fmt.Errorf("%w: no source %q", store.ErrNotFound, source)
	}
	if err != nil {
		return "", nil, err
	}
	builds, err := s.Store.SourceBuilds(ctx, packageType, src, name)
	if err != nil {
		return "", nil, err
	}
	if len(builds) == 0 {
		return "", nil, fmt.Errorf("%w: no build of %s from %s", store.ErrNotFound, name, source)
	}
	placed, err := s.Store.BuildPlacements(ctx, rd.t.ID, packageType, src, name)
	if err != nil {
		return "", nil, err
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
		var where []store.Placed
		for _, p := range placed[b.ID] {
			if rd.reads(p.Channel) {
				where = append(where, p)
			}
		}
		v.Builds = append(v.Builds, CatalogueBuild{Build: b, Placed: where})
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
	return src, res, nil
}
