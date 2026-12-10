package release

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/aliases"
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
	// PullThrough is a signed channel's pull-through upstreams (spec 0009 phase 2) and Listed every
	// name an upstream of the channel lists; upstream changes bump the tenant's channels.
	PullThrough []store.PullThrough
	Listed      map[string]bool
	// Kids are the licence key ids recorded for each of the channel's builds by its own source, by
	// build id (spec 0021; spec 0035); recording or dropping keys bumps release_version on the
	// channels holding the build.
	Kids map[string][]string
	// Selected is the channel's source of each name (spec 0031), the rule's; Serving the source its
	// releases of the name come from: the rule's, or the removed source the rule replaced until the
	// rule's source has a current release of the name (spec 0053 phase 4d, store.Served).
	// Releases holds the serving sources' releases only. A selection's change bumps release_version.
	// Gone are the selected sources that were removed: their rules count as none.
	Selected map[string]string
	Serving  map[string]string
	Gone     map[string]bool
	// Labels are the selected and the replaced sources' labels (store.SourceLabelsOf), read when the
	// snapshot is built: every served release's source among them, what an install event names it by
	// (spec 0053 phase 5c-1, the coordinator's review: no read on the serve path).
	Labels map[string]store.SourceName
	// Revoked are the channel's revoked releases of every source (spec 0039: of a taken-back build,
	// or yanked), and Withdrawn the serving sources' releases of taken-back builds: lists of their
	// own, which only the routes showing them read (-/revocations, the index's withdrawn rows), so
	// nothing serving or counting reads a taken-back release.
	Revoked   []store.Candidate
	Withdrawn []store.Candidate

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

// serving reports whether the channel serves at all: a signed channel with a serving key, or a
// passthrough channel (no keys).
func (s *Snapshot) serving() bool {
	return s.Channel.Kind == store.ChannelPassthrough || s.Channel.ServingKeyID != ""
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
	if !s.serving() {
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
	if !s.serving() {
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
	if !s.serving() {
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

// passthroughFits reports whether a passthrough channel's followed source is an upstream that fits it
// now (store.PassthroughUpstream; spec 0053 phase 5b-6, P25): a removed one does not.
func (s *Snapshots) passthroughFits(ctx context.Context, source string) (bool, error) {
	id, ok := strings.CutPrefix(source, store.SourceUpstreamPrefix)
	if !ok {
		return false, nil
	}
	var fits bool
	err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		u, err := tx.GetUpstreamByID(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		fits = err == nil && store.PassthroughUpstream(u) == nil
		return err
	})
	return fits, err
}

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
	if c.Kind == store.ChannelPassthrough {
		// spec 0053: a passthrough channel is one follow of a duckdb-core upstream, and serves that
		// upstream's names only; without its follow (the upstream removed), nothing: it fails closed;
		// and so while a server administrator's change leaves the upstream unfit (phase 5b-6, P25:
		// private or lazy, store.PassthroughUpstream), recovering by itself once it fits again (the
		// upstream's changes bump the channels that take it)
		fs, err := s.Store.Follows(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		fits := len(fs) == 1
		if fits {
			if fits, err = s.passthroughFits(ctx, fs[0].Source); err != nil {
				return nil, err
			}
		}
		for n, src := range selected {
			if !fits || src != fs[0].Source {
				delete(selected, n)
			}
		}
	}
	// spec 0053 phase 4d (the owner's): a rule naming a removed source counts as none (Gone): a miss
	// of the name goes to the channel's follows, and a follow takes the name. The removed source's
	// releases are not given to it: the rule records the source it replaced, served (one source only)
	// until the rule's source has a current release of the name.
	replaced, err := s.Store.ChannelReplaced(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	sources := make([]string, 0, len(selected)+len(replaced)) // labelled (spec 0053 phase 5b-5: these only), Removed telling the gone
	for _, src := range selected {
		sources = append(sources, src)
	}
	for _, src := range replaced {
		sources = append(sources, src)
	}
	labels, err := s.Store.SourceLabelsOf(ctx, sources...)
	if err != nil {
		return nil, err
	}
	gone := map[string]bool{}
	serving := make(map[string]string, len(selected))
	for n, src := range selected {
		if store.Removed(labels, src) {
			gone[src] = true
		}
		serving[n] = store.Served(src, replaced[n], labels)
	}
	rels = SelectedOnly(rels, serving)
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
	snap.Selected, snap.Serving, snap.Gone, snap.Labels = selected, serving, gone, labels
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
	snap.Withdrawn = SelectedOnly(withdrawn, serving)
	if c.Kind == store.ChannelSigned {
		if snap.PullThrough, snap.Listed, err = s.Store.ChannelPullThrough(ctx, c.ID); err != nil {
			return nil, err
		}
		if snap.Kids, err = s.Store.BuildKids(ctx, c.ID); err != nil {
			return nil, err
		}
	}
	return snap, nil
}

// SelectedOnly keeps the releases of each name's selected source (spec 0031; spec 0053 phase 4d: the
// serving source, Snapshot.Serving): a name without one is served by nothing.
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
// to (spec 0009 phase 2, 0032), or nil. Spec 0053 phase 4b: the upstream the channel takes the name
// from. With a rule of the name, the upstream it names, when it lists the name, or
// takes any by "*". Without one (or with a removed source's: spec 0053 phase 4d, the owner's), the
// first upstream the channel follows that lists the name for the
// cell (its platform, and a DuckDB version of its matrix), eager or not: when that one does not ask
// (an eager mirror, a paused upstream) nothing is offered; and when none lists it, the first followed
// one whose "*" takes it (any name but an alias). The DuckDB version must be one the channel serves.
func (s *Snapshot) PullThroughFor(version, platform, name string) *store.PullThrough {
	if _, ok := s.CAPIs[version]; !ok {
		return nil
	}
	asks := func(i int) *store.PullThrough {
		if p := &s.PullThrough[i]; p.Asks && p.Fetches(version, platform) {
			return p
		}
		return nil
	}
	if src, ruled := s.Selected[name]; ruled && !s.Gone[src] {
		for i, p := range s.PullThrough {
			if store.UpstreamSource(p.UpstreamID) == src && p.Ruled[name] && (p.Names[name] || p.Any && AnyTakes(s.Channel.PackageType, name)) {
				return asks(i)
			}
		}
		return nil // spec 0031: another source holds the name
	}
	for i, p := range s.PullThrough {
		if p.Followed && p.Names[name] && p.Fetches(version, platform) {
			return asks(i) // the first that lists it decides
		}
	}
	if s.Listed[name] || !AnyTakes(s.Channel.PackageType, name) {
		return nil
	}
	for i, p := range s.PullThrough {
		if p.Followed && p.Any && p.Fetches(version, platform) {
			return asks(i)
		}
	}
	return nil
}

// Miss is a cell a pull-through upstream or a lazy mirror may fetch (spec 0009 phase 2, 0032), asked
// in a channel (spec 0053 phase 4b: what it brings is placed there by the channel's rules).
type Miss struct {
	TenantID, UpstreamID, DuckDBVersion, Platform, Name string
	ChannelID                                           string // the asking channel
	Principal                                           string // the caller (spec 0032: its share of the queue)
	Lazy                                                bool   // a lazy mirror's cell: an ask
}

// AnyTakes reports whether an upstream's "*" entry may take a name of packageType (the asking
// channel's): any name but an alias.
func AnyTakes(packageType, name string) bool {
	return aliases.Canonical(packageType, name) == ""
}
