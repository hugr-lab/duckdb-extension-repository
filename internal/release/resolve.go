package release

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/reserved"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Snapshot is a channel's releases (every state and visibility), the C API maxima of its DuckDB
// versions and its keys, read once per (channel, channels.version, release_version) and shared by
// every caller: the DuckDB routes and the index (spec 0007) resolve on it with the same functions,
// so they cannot disagree, and the work does not depend on who asks.
type Snapshot struct {
	Channel  store.Channel
	Releases []store.Candidate       // ordered by created_at, id
	CAPIs    map[string][]store.CAPI // the channel's DuckDB versions
	Keys     []store.Key             // signed channels; a key change bumps channels.version
	// ServingKey is the serving key's fingerprint ("" without one); a move bumps release_version.
	ServingKey string
	// Blocked are the tenant's blocked body hashes (spec 0008); a block or unblock bumps
	// release_version on every signed channel of the tenant.
	Blocked map[string]bool
	// Provided holds the names the tenant's upstreams provide (spec 0009); allowlist changes bump
	// release_version on every channel of the tenant. A name a "*" mirror discovered counts once it
	// has a release (spec 0039), which renews no other channel: until one renews, its pull-through
	// "*" may still fetch the name, a wasted fetch the insert's recheck refuses.
	Provided map[string]bool
	// Shadowed holds, for a passthrough channel, the core names the tenant replaced (spec 0009): the
	// channel does not serve them. Shadow changes bump the tenant's passthrough channels.
	Shadowed map[string]bool
	// PullThrough is a signed channel's pull-through upstreams (spec 0009 phase 2) and Listed every
	// name an upstream of the channel lists; upstream changes bump the tenant's channels.
	PullThrough []store.PullThrough
	Listed      map[string]bool
	// Kids are the licence key ids recorded for each of the channel's builds by its own source, by
	// build id (spec 0021; spec 0035); recording or dropping keys bumps release_version on the
	// channels holding the build.
	Kids map[string][]string
	// Selected is the channel's source of each name (spec 0031); Releases holds the selected
	// sources' releases only. A selection's change bumps release_version.
	Selected map[string]string
	// Revoked are the channel's revoked releases of every source (spec 0039: of a withdrawn build, or
	// yanked), and Withdrawn the selected sources' releases of withdrawn builds: lists of their own,
	// which only the routes showing them read (-/revocations, the index's withdrawn rows), so nothing
	// serving or counting reads a withdrawn release. UpstreamBlocks are the upstreams' blocks of the
	// bodies of the channel's releases, read when there is anything revoked.
	Revoked        []store.Candidate
	Withdrawn      []store.Candidate
	UpstreamBlocks map[[2]string]store.UpstreamBlock

	groups    map[group][]*store.Candidate // by (name, platform), in Releases order
	platforms map[string][]string          // by name, sorted
	revOnce   sync.Once                    // the -/revocations rows, computed once (RevokedIndex)
	rev       *RevokedIndex
	namesOnce sync.Once // the -/names names, computed once (NamesIndex)
	names     *NamesIndex
}

type group struct{ name, platform string }

// NewSnapshot indexes a channel's releases: a signed channel's, or a passthrough channel's
// (spec 0009: DuckDB's builds, served with their original signature).
func NewSnapshot(c store.Channel, rels []store.Candidate, capis map[string][]store.CAPI, keys []store.Key) *Snapshot {
	s := &Snapshot{Channel: c, Releases: rels, CAPIs: capis, Keys: keys, groups: map[group][]*store.Candidate{},
		platforms: map[string][]string{}}
	for _, k := range keys {
		if k.ID == c.ServingKeyID {
			s.ServingKey = k.Fingerprint
		}
	}
	for i := range rels {
		g := group{rels[i].Name, rels[i].Platform}
		if s.groups[g] == nil {
			s.platforms[g.name] = append(s.platforms[g.name], g.platform)
		}
		s.groups[g] = append(s.groups[g], &rels[i])
	}
	for _, ps := range s.platforms {
		slices.Sort(ps)
	}
	return s
}

// Versions returns the channel's DuckDB versions in version order.
func (s *Snapshot) Versions() []string {
	vs := make([]string, 0, len(s.CAPIs))
	for v := range s.CAPIs {
		vs = append(vs, v)
	}
	slices.SortFunc(vs, CompareVersions)
	return vs
}

// Group returns the releases of a name on a platform, in created_at order.
func (s *Snapshot) Group(name, platform string) []*store.Candidate {
	return s.groups[group{name, platform}]
}

// Platforms returns the platforms a name has releases on, sorted.
func (s *Snapshot) Platforms(name string) []string { return s.platforms[name] }

// Visible decides whether a caller sees a release.
type Visible func(*store.Candidate) bool

// PublicOnly is the view of a caller without install on the release's extension.
func PublicOnly(c *store.Candidate) bool { return c.Visibility == store.Public }

// Everything is the view of a caller with install.
func Everything(*store.Candidate) bool { return true }

// Serves reports whether a release's build serves a DuckDB version of the channel: the exact version
// for cpp and c_struct_unstable; for c_struct, a version whose C API maximum for the build's major
// accepts it.
func Serves(c *store.Candidate, version string, capis map[string][]store.CAPI) bool {
	maxima, ok := capis[version]
	if !ok {
		return false // the channel does not serve that DuckDB version
	}
	if c.ABI != store.ABICStruct {
		return c.DuckDBVersion == version
	}
	if c.CAPI == nil {
		return false
	}
	for _, m := range maxima {
		if m.Accepts(*c.CAPI) {
			return true
		}
	}
	return false
}

// serving reports whether the channel serves name at all: a signed channel with a serving key, or
// a passthrough channel (no keys) for a name the tenant has not replaced.
func (s *Snapshot) serving(name string) bool {
	if s.Channel.Kind == store.ChannelPassthrough {
		return !s.Shadowed[name]
	}
	return s.Channel.ServingKeyID != ""
}

// Live reports whether the channel serves a release of name that the view sees: active or
// deprecated, its body not blocked, under one of the channel's DuckDB versions (spec 0012: a
// licence and a usage report need one, so neither answers where every binary path would not).
func (s *Snapshot) Live(name string, vis Visible) bool { return s.LiveVersion(name, "", vis) }

// LiveVersion is Live for the releases of one extension version ("" for any).
func (s *Snapshot) LiveVersion(name, extVersion string, vis Visible) bool {
	return s.live(name, extVersion, "", vis)
}

// LiveKey is Live for the releases whose build declares the licence key kid (spec 0021: a licence
// is served in a channel only where a live build declares its key).
func (s *Snapshot) LiveKey(name, kid string, vis Visible) bool {
	return kid != "" && s.live(name, "", kid, vis)
}

func (s *Snapshot) live(name, extVersion, kid string, vis Visible) bool {
	if !s.serving(name) {
		return false
	}
	for _, p := range s.platforms[name] {
		for _, c := range s.groups[group{name, p}] {
			if (c.State != store.ReleaseActive && c.State != store.ReleaseDeprecated) || s.Blocked[c.BodyHash] || !vis(c) ||
				extVersion != "" && c.PackageVersion != extVersion || kid != "" && !slices.Contains(s.Kids[c.BuildID], kid) {
				continue
			}
			for v := range s.CAPIs {
				if Serves(c, v, s.CAPIs) {
					return true
				}
			}
		}
	}
	return false
}

// Flat is what the flat path serves for (DuckDB version, platform, name) in a view: among the active
// releases with a seq that serve the version, the highest seq. A signed channel without a serving
// key serves nothing.
func (s *Snapshot) Flat(version, platform, name string, vis Visible) *store.Candidate {
	if !s.serving(name) {
		return nil
	}
	var best *store.Candidate
	for _, c := range s.groups[group{name, platform}] {
		if c.State != store.ReleaseActive || c.Seq == 0 || !vis(c) || !Serves(c, version, s.CAPIs) {
			continue
		}
		if best == nil || c.Seq > best.Seq {
			best = c
		}
	}
	return best
}

// Versioned is what the versioned path serves for (DuckDB version, platform, name, extension version)
// in a view, among releases in the given states (active and deprecated for the DuckDB routes): for
// c_struct, the highest C API major the DuckDB version accepts. A signed channel without a serving
// key serves nothing.
func (s *Snapshot) Versioned(version, platform, name, extVersion string, vis Visible, states ...string) *store.Candidate {
	if !s.serving(name) {
		return nil
	}
	if len(states) == 0 {
		states = []string{store.ReleaseActive, store.ReleaseDeprecated}
	}
	var best *store.Candidate
	for _, c := range s.groups[group{name, platform}] {
		if c.PackageVersion != extVersion || !slices.Contains(states, c.State) || !vis(c) || !Serves(c, version, s.CAPIs) {
			continue
		}
		if best == nil || better(c, best) {
			best = c
		}
	}
	return best
}

func better(a, b *store.Candidate) bool {
	am, bm := major(a), major(b)
	if am != bm {
		return am > bm
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.After(b.CreatedAt)
	}
	return a.ID > b.ID
}

func major(c *store.Candidate) int {
	if c.CAPI == nil {
		return -1
	}
	return c.CAPI.Major
}

// CompareVersions orders version strings with their digit runs compared as numbers ("v1.9.0" before
// "v1.10.0"), then bytewise (store.CompareVersions: the store orders a source's versions too).
func CompareVersions(a, b string) int { return store.CompareVersions(a, b) }

// Snapshots caches the newest snapshot of each channel, building it once however many requests ask
// at the same time.
type Snapshots struct {
	Store *store.Store

	mu    sync.Mutex
	cache map[string]*entry // channel id
}

type entry struct {
	version, releaseVersion int64
	done                    chan struct{}
	snap                    *Snapshot
	err                     error
}

// covers reports whether the entry was built for counters at least the caller's: a snapshot read
// after a newer change is as good as one for the caller's row.
func (e *entry) covers(c store.Channel) bool {
	return e.version >= c.Version && e.releaseVersion >= c.ReleaseVersion
}

const maxSnapshots = 4096

// Get returns a channel's snapshot for the counters the caller read with the channel row.
func (s *Snapshots) Get(ctx context.Context, c store.Channel) (*Snapshot, error) {
	s.mu.Lock()
	if s.cache == nil {
		s.cache = map[string]*entry{}
	}
	e := s.cache[c.ID]
	if e == nil || !e.covers(c) {
		e = &entry{version: c.Version, releaseVersion: c.ReleaseVersion, done: make(chan struct{})}
		if len(s.cache) >= maxSnapshots {
			for id := range s.cache { // drop one: the cache is a speed-up, not a record
				delete(s.cache, id)
				break
			}
		}
		s.cache[c.ID] = e
		s.mu.Unlock()
		// one caller's cancellation must not fail the others waiting on the same build
		e.snap, e.err = s.build(context.WithoutCancel(ctx), c)
		close(e.done)
		if e.err != nil {
			s.mu.Lock()
			if s.cache[c.ID] == e {
				delete(s.cache, c.ID)
			}
			s.mu.Unlock()
		}
		return e.snap, e.err
	}
	s.mu.Unlock()
	select {
	case <-e.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if e.err != nil {
		return nil, e.err
	}
	return e.snap, nil
}

// BuildTimeout bounds the reads that build what every request of a channel then shares: a
// snapshot, and what is computed from one (the channel's index, a root's signature). The work is
// detached from the caller that started it, so it needs an end of its own.
const BuildTimeout = time.Minute

func (s *Snapshots) build(ctx context.Context, c store.Channel) (*Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, BuildTimeout)
	defer cancel()
	rels, err := s.Store.ChannelReleases(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	sel, err := s.Store.ChannelSources(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	selected := make(map[string]string, len(sel))
	for n, x := range sel {
		selected[n] = x.Source
	}
	rels = SelectedOnly(rels, selected)
	capis, err := s.Store.ChannelCAPIs(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	var keys []store.Key
	if c.Kind == store.ChannelSigned {
		if keys, err = s.Store.ListKeys(ctx, c.ID); err != nil {
			return nil, err
		}
	}
	snap := NewSnapshot(c, rels, capis, keys)
	snap.Selected = selected
	if snap.Blocked, err = s.Store.BlockedHashes(ctx, c.TenantID); err != nil {
		return nil, err
	}
	if snap.Revoked, err = s.Store.RevokedReleases(ctx, c.ID); err != nil {
		return nil, err
	}
	var withdrawn []store.Candidate
	for _, r := range snap.Revoked {
		if r.Withdrawn {
			withdrawn = append(withdrawn, r)
		}
	}
	snap.Withdrawn = SelectedOnly(withdrawn, selected)
	if len(snap.Revoked) > 0 {
		if snap.UpstreamBlocks, err = s.Store.ChannelUpstreamBlocks(ctx, c.TenantID, c.ID); err != nil {
			return nil, err
		}
	}
	// spec 0034: the names of the channel's type, so that one type's reservations never reserve or
	// block a name of another
	if snap.Provided, err = s.Store.ProvidedNames(ctx, c.TenantID, c.PackageType); err != nil {
		return nil, err
	}
	if c.Kind == store.ChannelSigned {
		if snap.PullThrough, snap.Listed, err = s.Store.ChannelPullThrough(ctx, c.ID); err != nil {
			return nil, err
		}
		if snap.Kids, err = s.Store.BuildKids(ctx, c.ID); err != nil {
			return nil, err
		}
	}
	if c.Kind == store.ChannelPassthrough && c.PackageType == pkgtype.DuckDBExtension { // shadows are DuckDB's (spec 0034)
		shadows, err := s.Store.ListShadows(ctx, c.TenantID)
		if err != nil {
			return nil, err
		}
		snap.Shadowed = map[string]bool{}
		for _, x := range shadows {
			snap.Shadowed[x.Name] = true
		}
	}
	return snap, nil
}

// Shadows is what a release in a channel of packageType shadows (spec 0008, 0009): a reserved name's
// owner, or "upstream" for a replacement of a name the tenant's upstreams provide; nothing for an
// upstream's build (mirrored or promoted), nor in a channel of another type than DuckDB extensions
// (spec 0034: shadows are DuckDB's).
func Shadows(packageType string, c store.Candidate, provided map[string]bool) string {
	if !c.Replacement() || packageType != pkgtype.DuckDBExtension {
		return ""
	}
	if k := reserved.Kind(packageType, c.Name); k != "" {
		return k
	}
	if provided[c.Name] && c.Replacement() {
		return "upstream"
	}
	return ""
}

// SelectedOnly keeps the releases of each name's selected source (spec 0031): a name without one
// is served by nothing.
func SelectedOnly(rels []store.Candidate, selected map[string]string) []store.Candidate {
	out := rels[:0:0]
	for _, r := range rels {
		if src, ok := selected[r.Name]; ok && src == r.Source {
			out = append(out, r)
		}
	}
	return out
}

// PullThroughFor returns the pull-through upstream or lazy mirror a miss of the cell may be offered
// to (spec 0009 phase 2, 0032), or nil: a DuckDB version the channel serves, a platform the upstream
// fetches, and a name it lists, or for "*" any name no other upstream of the channel lists that is
// not reserved.
func (s *Snapshot) PullThroughFor(version, platform, name string) *store.PullThrough {
	if _, ok := s.CAPIs[version]; !ok {
		return nil
	}
	for i, p := range s.PullThrough {
		if !p.Platforms[platform] {
			continue
		}
		if src, ok := s.Selected[name]; ok && src != store.UpstreamSource(p.UpstreamID) {
			continue // spec 0031: another source holds the name in the channel
		}
		if p.Names[name] || p.Any && !s.Listed[name] && !s.Provided[name] && AnyTakes(s.Channel.PackageType, p.Kind, name) {
			return &s.PullThrough[i]
		}
	}
	return nil
}

// Miss is a cell a pull-through upstream or a lazy mirror may fetch (spec 0009 phase 2, 0032).
type Miss struct {
	TenantID, UpstreamID, DuckDBVersion, Platform, Name string
	Principal                                           string // the caller (spec 0032: its share of the queue)
	Lazy                                                bool   // a lazy mirror's cell: an ask
}

// AnyTakes reports whether an upstream's "*" entry of kind may take a name of packageType (its home
// channel's): never an alias, and no reserved name, except that "*" on DuckDB's community repository
// takes community names, which its own fetches reserve (spec 0030).
func AnyTakes(packageType, kind, name string) bool {
	if reserved.Canonical(packageType, name) != "" {
		return false
	}
	switch reserved.Kind(packageType, name) {
	case "":
		return true
	case reserved.Community:
		return kind == store.UpstreamCommunity
	}
	return false
}
