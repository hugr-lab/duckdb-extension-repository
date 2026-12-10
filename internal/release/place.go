package release

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033: placing builds of the catalogue into a channel, by hand and by the channel's rules.

// placer is the placement pass's actor.
var placer = authz.Actor{Kind: authz.ActorSystem, ID: "placement"}

// PlaceOptions name what to place by hand: a version of the name from a source of the tenant (as
// answers name it: tenant:<the tenant's name>, upstream:<name>).
type PlaceOptions struct {
	Source, Version string
	// PackageType is the build's type a caller names ("": the channel's); another type than the
	// channel's is refused (spec 0034: ErrPackageType).
	PackageType string
	Private     bool // narrow the visibility (a placement never widens it)
	NotCurrent  bool
}

// Place releases a source's builds of a version of name, those the channel serves, into a signed
// channel, all or none (spec 0033). The caller needs promote on (channel, name). Placing by hand is
// the manual rule (spec 0053): it needs none set before; the insert writes a name's manual rule,
// with the release, where it has none. A channel administrator may place any checked build of the
// catalogue; anyone else (a promote holder) only builds live (active or deprecated) in the channel's
// previous channel of the order (spec 0043), which must serve the name from the source, private
// where they are private there, and learns nothing else (404): spec 0053 phase 4d, what a promotion
// did.
func (s *Service) Place(ctx context.Context, a authz.Actor, tenant, channel, name string, o PlaceOptions) ([]store.Release, bool, error) {
	res := authz.Resource{Tenant: tenant, Channel: channel, Package: name}
	if err := s.Authz.Allow(ctx, a, authz.VerbPromote, res); err != nil {
		return nil, false, err
	}
	if o.Source == "" || o.Version == "" {
		return nil, false, fmt.Errorf("%w: source and version are required", store.ErrInvalid)
	}
	admin := true
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant, Channel: channel}); errors.Is(err, authz.ErrDenied) {
		admin = false
	} else if err != nil {
		return nil, false, err
	}
	missing := fmt.Errorf("%w: release", store.ErrNotFound) // what a non-administrator learns
	sc, err := s.Store.GetServeChannel(ctx, tenant, channel)
	if err != nil {
		return nil, false, err
	}
	ch := sc.Channel
	if ch.Kind != store.ChannelSigned {
		return nil, false, fmt.Errorf("%w: placement is into a signed channel", ErrState)
	}
	if o.PackageType != "" && o.PackageType != ch.PackageType { // spec 0034: a channel takes its type's builds only
		return nil, false, fmt.Errorf("%w: the channel %s serves %s, not %s", ErrPackageType, ch.Name, ch.PackageType, o.PackageType)
	}
	if _, err := activeKey(ctx, s.Store, ch.ID); err != nil {
		return nil, false, err
	}
	src, err := s.Store.ResolveSource(ctx, o.Source)
	switch {
	case errors.Is(err, store.ErrNoSource) && !admin:
		return nil, false, missing
	case errors.Is(err, store.ErrNoSource):
		return nil, false, fmt.Errorf("%w: %q is no source (tenant:<a tenant>, upstream:<an upstream>)", store.ErrInvalid, o.Source)
	case err != nil:
		return nil, false, err
	}
	// spec 0053 phase 5b-5: a removed source brings no new release (phase 5b-6: whosever it was, a
	// removed upstream being no tenant's); read without a lock, checked again under the channel's lock
	if live, err := s.Store.LiveSource(ctx, src); err != nil {
		return nil, false, err
	} else if !live {
		if !admin {
			return nil, false, missing
		}
		return nil, false, leftover(o.Source)
	}
	var placed map[string][]store.Placed
	prev := "" // the previous channel of the order, whose live releases a promote holder places (spec 0053)
	if !admin {
		prevID := ""
		if prevID, prev, err = s.Store.PreviousChannel(ctx, ch.ID); err != nil {
			return nil, false, err
		}
		if prev == "" {
			return nil, false, missing
		}
		// what the previous channel serves: its source for the name
		sel, err := s.Store.ChannelSources(ctx, prevID)
		if err != nil {
			return nil, false, err
		}
		if sel[name].Source != src {
			return nil, false, missing
		}
		if placed, err = s.Store.BuildPlacements(ctx, ch.TenantID, ch.PackageType, src, name); err != nil {
			return nil, false, err
		}
	}
	vis := s.visibilities()
	builds, err := s.Store.SourceBuilds(ctx, ch.PackageType, src, name)
	if err != nil {
		return nil, false, err
	}
	never, err := s.Store.NeverPlaced(ctx, ch.TenantID, ch.PackageType, src, name)
	if err != nil {
		return nil, false, err
	}
	capis, err := s.Store.ChannelCAPIs(ctx, ch.ID)
	if err != nil {
		return nil, false, err
	}
	var items []item
	for _, b := range builds {
		if b.PackageVersion != o.Version || servable(capis, b) != nil || never[b.ID] {
			continue
		}
		prevVis := ""
		if !admin {
			live, privately := liveIn(placed[b.ID], prev)
			if !live {
				continue
			}
			prevVis = store.Public
			if privately {
				prevVis = store.Private
			}
		}
		if !b.Checked { // one added unchecked before spec 0053 phase 4d, when release add took -unchecked
			return nil, false, fmt.Errorf("%w: %s %s %s was added unchecked; publish it to check it", ErrState, b.Name, b.PackageVersion, b.Platform)
		}
		if b.Withdrawn() { // spec 0033 phase B: checked again under the channel lock
			return nil, false, fmt.Errorf("%w: %s %s %s from %s", store.ErrWithdrawn, b.Name, b.PackageVersion, b.Platform, o.Source)
		}
		sv, err := vis.of(ctx, src)
		if err != nil {
			return nil, false, err
		}
		base := cmp.Or(sv, b.Visibility)
		if !admin {
			// a promote holder takes what the previous channel serves, as a promotion does: its
			// release's visibility, never wider than the build's (a mirror's: its upstream now) unless the
			// tenant is the build's source
			base = prevVis
			if b.Source != store.TenantSource(ch.TenantID) && cmp.Or(sv, b.Visibility) != store.Public {
				base = store.Private
			}
		}
		it := s.placement(ctx, tenant, b, src, base, a, "hand", o.Private)
		it.notCurrent, it.hand = o.NotCurrent, true
		items = append(items, it)
	}
	if len(items) == 0 {
		if !admin {
			return nil, false, missing
		}
		return nil, false, fmt.Errorf("%w: no build of %s %s from %s that the channel serves", store.ErrNotFound, name, o.Version, o.Source)
	}
	label, err := s.Store.SourceLabel(ctx, src) // the event names the source resolved, not as typed (spec 0053 phase 5c-1)
	if err != nil {
		return nil, false, err
	}
	return s.insert(ctx, a, ch.ID, items, placeEvent(ctx, name, label, "hand"))
}

// liveIn reports whether a build is live (an active or deprecated release) in a channel (spec 0053:
// what a promote holder places from the previous channel of the order), and whether it is private
// there.
func liveIn(placed []store.Placed, channel string) (live, private bool) {
	for _, p := range placed {
		if p.Channel == channel && (p.State == store.ReleaseActive || p.State == store.ReleaseDeprecated) {
			live = true
			private = private || p.Visibility == store.Private
		}
	}
	return live, private
}

// placement is the item that places a catalogue build of a tenant (by name): as its arrival made its
// release (its origin and original signature for a mirrored build, its visibility narrowed as a
// private upstream's credential allows now, its provenance), with who placed it and how. base is the
// visibility it starts from: the build's now (a mirror's: its upstream's current setting,
// visibilities), or for a promote holder the previous channel's release's (spec 0053).
func (s *Service) placement(ctx context.Context, tenant string, b store.Build, source, base string, a authz.Actor, how string, private bool) item {
	vis := base
	cr := CredentialOf(store.Release{Origin: store.OriginPlacement, Provenance: b.Provenance})
	if private || cr != "" && (s.MayPublish == nil || !s.MayPublish(ctx, nil, cr, b.CreatedAt)) {
		vis = store.Private
	}
	pm := map[string]any{}
	if b.Provenance != "" {
		_ = json.Unmarshal([]byte(b.Provenance), &pm)
	}
	pm["placed_by"], pm["placed"] = a.String(), how
	prov, err := json.Marshal(pm)
	if err != nil || len(prov) > 4000 {
		prov, _ = json.Marshal(map[string]string{"placed_by": a.String(), "placed": how, "credential": cr})
	}
	it := item{b: b, visibility: vis, origin: store.OriginPlacement, provenance: string(prov), source: source}
	if b.Origin == store.OriginUpstream { // a mirror's build stays its mirror's (licences, usage, bundles)
		it.origin, it.originSignature = store.OriginUpstream, b.OriginSignature
	}
	return it
}

// placeEvent writes release.place, its source labelled (store.SourceLabel).
func placeEvent(ctx context.Context, name, source, how string) eventFn {
	return func(tx *store.Tx, c store.Channel, made []store.Release) error {
		ids := make([]string, len(made))
		for i, r := range made {
			ids[i] = r.ID
		}
		f := map[string]any{"releases": ids, "name": name, "version": made[0].PackageVersion, "source": source, "placed": how}
		return tx.Event(ctx, c.TenantID, made[0].CreatedBy, "release.place", "channel:"+c.Name+"/ext:"+name, f)
	}
}

// cell is a platform and a DuckDB version of a channel.
type cell struct{ platform, version string }

// served is what a source's releases of a name serve in a channel, per cell: the newest version any
// release has or had (any state), the newest active one, and per version whether it is active
// (held) and the narrowest visibility of its active releases. A withdrawn entry's release (spec 0033
// phase B) holds its version for no one, so nothing completes it, but it counts in the newest and the
// live: after a withdrawal an auto rule or a follow never goes back down to an older version by
// itself, and a completed older version is not made current where it was (the owner's decision).
type served struct {
	had          map[[3]string]bool // (version, platform, slot)
	newest, live map[cell]string
	held         map[string]bool
	private      map[string]bool
	capis        map[string][]store.CAPI
	order        versionOrder
}

// versionOrder orders a source's versions, older first, for channel cells (at; none: across every
// cell). The tenant's own are ordered by their strings (CompareVersions), wherever. An
// upstream's are not (spec 0053 phase 4b): core and community versions are often commit hashes, which
// kista does not order. What the upstream serves now is the newer, per cell: for a channel cell
// (DuckDB version, platform), the version whose body the upstream's own cell of that DuckDB version
// and platform holds is newer than any other (a DuckDB line served by its own builds, an LTS's
// patch beside a newer line's version), the first of at deciding. Otherwise, across cells: a version
// whose body a cell of the upstream holds is newer than one no cell holds, and among those held, the
// one a newer DuckDB version's cell holds; then the version that arrived later, by its earliest build
// (a version the catalogue holds no build of any more, a purged slot's, is the oldest).
type versionOrder func(at []cell, a, b string) int

// byStrings is the order of a source whose versions are ordered by their strings.
func byStrings(_ []cell, a, b string) int { return CompareVersions(a, b) }

// orderOf is a source's versionOrder, from its builds of a name and, for an upstream, the bodies its
// cells of the name hold now (store.CellBodies: (DuckDB version, platform) → body).
func orderOf(source string, builds []store.Build, cells map[[2]string]string) versionOrder {
	if !strings.HasPrefix(source, store.SourceUpstreamPrefix) {
		return byStrings
	}
	byBody := map[string]string{} // body → its version
	first, held := map[string]time.Time{}, map[string]string{}
	for _, b := range builds {
		byBody[b.BodyHash] = b.PackageVersion
		if t, ok := first[b.PackageVersion]; !ok || b.CreatedAt.Before(t) {
			first[b.PackageVersion] = b.CreatedAt
		}
	}
	at := map[cell]string{} // a cell of the upstream → the version its body is
	for k, h := range cells {
		v, ok := byBody[h]
		if !ok {
			continue
		}
		at[cell{k[1], k[0]}] = v
		if held[v] == "" || CompareVersions(k[0], held[v]) > 0 {
			held[v] = k[0]
		}
	}
	return func(cs []cell, a, b string) int {
		if a == b {
			return 0
		}
		for _, k := range cs {
			switch at[k] {
			case a:
				return 1
			case b:
				return -1
			}
		}
		ha, hb := held[a], held[b]
		switch {
		case ha != "" && hb == "":
			return 1
		case ha == "" && hb != "":
			return -1
		}
		if c := CompareVersions(ha, hb); c != 0 {
			return c
		}
		if c := first[a].Compare(first[b]); c != 0 {
			return c
		}
		return CompareVersions(a, b) // arrived at the same instant: any order, the same every time
	}
}

func newServed(cands []store.Candidate, capis map[string][]store.CAPI, order versionOrder) served {
	s := served{had: map[[3]string]bool{}, newest: map[cell]string{}, live: map[cell]string{}, held: map[string]bool{},
		private: map[string]bool{}, capis: capis, order: order}
	for i := range cands {
		c := &cands[i]
		s.had[[3]string{c.PackageVersion, c.Platform, c.Slot}] = true
		for v := range capis {
			if c.State == store.ReleasePurged && c.ABI != store.ABICStruct && c.Slot == v || Serves(c, v, capis) {
				k := cell{c.Platform, v}
				if cur, ok := s.newest[k]; !ok || order([]cell{k}, c.PackageVersion, cur) > 0 {
					s.newest[k] = c.PackageVersion
				}
				if c.State == store.ReleaseActive { // a withdrawn release too: completion never makes an older version current
					if cur, ok := s.live[k]; !ok || order([]cell{k}, c.PackageVersion, cur) > 0 {
						s.live[k] = c.PackageVersion
					}
				}
			}
		}
		if c.State == store.ReleaseActive && !c.Withdrawn {
			s.held[c.PackageVersion] = true
			s.private[c.PackageVersion] = s.private[c.PackageVersion] || c.Visibility == store.Private
		}
	}
	return s
}

// cells are the channel's cells a build serves, newest DuckDB version first (an upstream's order
// asks its cells in that order).
func (s served) cells(b store.Build) []cell {
	c := &store.Candidate{Release: store.Release{Platform: b.Platform}, ABI: b.ABI, DuckDBVersion: b.DuckDBVersion, CAPI: b.CAPI}
	var out []cell
	for v := range s.capis {
		if Serves(c, v, s.capis) {
			out = append(out, cell{b.Platform, v})
		}
	}
	slices.SortFunc(out, func(x, y cell) int { return CompareVersions(y.version, x.version) })
	return out
}

// common are the cells two builds serve both, in a's order.
func common(a, b []cell) []cell {
	var out []cell
	for _, x := range a {
		if slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

// newer reports whether version is newer than what every cell has or had (live: what it serves), in
// the source's order.
func newer(version string, cells []cell, by map[cell]string, order versionOrder) bool {
	for _, k := range cells {
		if v, ok := by[k]; ok && order([]cell{k}, version, v) <= 0 {
			return false
		}
	}
	return true
}

// complete adjusts an item that completes a held version (spec 0033): not current where a newer
// version serves one of its cells, and private where the version is private in the channel.
func (s served) complete(it *item) {
	if !newer(it.b.PackageVersion, s.cells(it.b), s.live, s.order) {
		it.notCurrent = true
	}
	if s.private[it.b.PackageVersion] {
		it.visibility = store.Private
	}
}

// candidate is a build of a rule's source the channel could take (spec 0033: the placement pass's
// candidates): checked, for a DuckDB version the channel serves, not purged for good, in a slot that
// neither has nor had the version, not taken back.
type candidate struct {
	b store.Build
	// at is when an automatic placement may take it: its arrival plus the channel's delay (spec 0053:
	// the one delay; DelayedIn)
	at time.Time
	// newer: newer than every version its cells have or had from the source (any state; yanked,
	// purged)
	newer bool
}

// ruleLook is what a look at a rule reads (spec 0041: the pass and the sources answer share it):
// what the source's releases serve in the channel, the source's candidates, the newest version the
// channel holds from the source (an active or deprecated release, not withdrawn), and the source's
// order of its versions.
type ruleLook struct {
	sv      served
	cands   []candidate
	current string
	order   versionOrder
}

// lookAt reads a rule's look: the source's builds of the name in the channel's catalogue, and the
// source's releases of it in the channel.
func (s *Service) lookAt(ctx context.Context, ch store.Channel, source, name string) (ruleLook, error) {
	builds, err := s.Store.SourceBuilds(ctx, ch.PackageType, source, name)
	if err != nil || len(builds) == 0 {
		return ruleLook{}, err
	}
	capis, err := s.Store.ChannelCAPIs(ctx, ch.ID)
	if err != nil {
		return ruleLook{}, err
	}
	never, err := s.Store.NeverPlaced(ctx, ch.TenantID, ch.PackageType, source, name)
	if err != nil {
		return ruleLook{}, err
	}
	var rels []store.Candidate
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		rels, err = tx.SourceReleases(ctx, ch.ID, source, name)
		return err
	}); err != nil {
		return ruleLook{}, err
	}
	var cells map[[2]string]string
	if id, ok := strings.CutPrefix(source, store.SourceUpstreamPrefix); ok { // what orders an upstream's versions
		all, err := s.Store.CellBodies(ctx, id, name)
		if err != nil {
			return ruleLook{}, err
		}
		cells = all[name]
	}
	return lookOf(ch, source, capis, builds, never, rels, cells), nil
}

// lookOf is a rule's look from what was read of it: the channel's DuckDB versions, the source's
// builds of the name (never: those never placed again, purged for good or yanked by their upstream),
// its releases and purged slots there, and for an upstream the bodies its cells hold now.
func lookOf(ch store.Channel, source string, capis map[string][]store.CAPI, builds []store.Build, never map[string]bool,
	rels []store.Candidate, cells map[[2]string]string) ruleLook {
	order := orderOf(source, builds, cells)
	lk := ruleLook{sv: newServed(rels, capis, order), order: order}
	for _, r := range rels {
		if (r.State == store.ReleaseActive || r.State == store.ReleaseDeprecated) && !r.Withdrawn &&
			(lk.current == "" || order(nil, r.PackageVersion, lk.current) > 0) {
			lk.current = r.PackageVersion
		}
	}
	for _, b := range builds {
		if !b.Checked || servable(capis, b) != nil || never[b.ID] || lk.sv.had[[3]string{b.PackageVersion, b.Platform, b.Slot()}] {
			continue
		}
		if b.Withdrawn() { // spec 0033 phase B; spec 0053 phase 5b-1: taken back, no one places it
			continue
		}
		lk.cands = append(lk.cands, candidate{b: b, at: b.DelayedIn(ch.Hold), newer: newer(b.PackageVersion, lk.sv.cells(b), lk.sv.newest, order)})
	}
	return lk
}

// blockedFn reports whether a body is blocked in the tenant.
type blockedFn func(ctx context.Context, hash string) (bool, error)

// blockedNow reads each body's block as it is asked (the pass's look, a candidate or two).
func (s *Service) blockedNow(tenantID string) blockedFn {
	return func(ctx context.Context, hash string) (bool, error) {
		return s.Store.Blocked(ctx, tenantID, hash)
	}
}

// waitingOf is a rule's waiting version (spec 0041): the newest of its candidates newer than what
// their cells had whose body is not blocked in the tenant; "" for none. A
// candidate of a version the channel holds is not one: the pass completes it by itself. Under a rule
// placing automatically (auto) it is what the next look places, once the channel's delay has passed
// (spec 0053: the one delay; WaitsUntil says when): per platform and slot the newest candidate, so
// a blocked newest one, which the pass tries all the same (its refusal is the rule's outcome), leaves
// that slot nothing waiting. Under a manual rule it is what an administrator may place by hand (an
// administrator may take an older one).
func waitingOf(ctx context.Context, lk ruleLook, auto bool, blocked blockedFn) (string, error) {
	var cands []store.Build
	for _, c := range lk.cands {
		if c.newer && !lk.sv.held[c.b.PackageVersion] {
			cands = append(cands, c.b)
		}
	}
	slices.SortFunc(cands, func(x, y store.Build) int { return lk.order(nil, y.PackageVersion, x.PackageVersion) })
	if auto {
		return autoWaiting(ctx, lk, cands, blocked)
	}
	for _, b := range cands {
		bl, err := blocked(ctx, b.BodyHash)
		if err != nil {
			return "", err
		}
		if !bl {
			return b.PackageVersion, nil
		}
	}
	return "", nil
}

// autoWaiting is what the next look of a rule placing automatically places, as placeRule chooses it:
// per platform and slot the newest candidate (in the order of its cells), less one a newer one of
// another slot shadows (it serves a cell in common, newer there), less a blocked one (the pass tries
// it, and its refusal is the rule's outcome); the newest of what remains. cands are newest first
// across cells.
func autoWaiting(ctx context.Context, lk ruleLook, cands []store.Build, blocked blockedFn) (string, error) {
	var best []store.Build // per (platform, slot), in cands' order
	at := map[[2]string]int{}
	for _, b := range cands {
		k := [2]string{b.Platform, b.Slot()}
		i, ok := at[k]
		switch {
		case !ok:
			at[k] = len(best)
			best = append(best, b)
		case lk.order(lk.sv.cells(b), b.PackageVersion, best[i].PackageVersion) > 0:
			best[i] = b
		}
	}
	for i, b := range best {
		shadowed := false
		for j, o := range best {
			if j == i {
				continue
			}
			if both := common(lk.sv.cells(b), lk.sv.cells(o)); len(both) > 0 && lk.order(both, o.PackageVersion, b.PackageVersion) > 0 {
				shadowed = true
				break
			}
		}
		if shadowed {
			continue
		}
		bl, err := blocked(ctx, b.BodyHash)
		if err != nil {
			return "", err
		}
		if !bl {
			return b.PackageVersion, nil
		}
	}
	return "", nil
}

// waitsUntil is when a rule's next automatic placement can happen when it waits for the channel's
// delay (spec 0041; spec 0053: the one delay): the earliest end of the delay of its candidates newer
// than what their cells had, with that candidate's version (the newest of those ending then); zero
// for none.
func (lk ruleLook) waitsUntil(now time.Time) (time.Time, string) {
	var at time.Time
	version := ""
	for _, c := range lk.cands {
		if !c.newer || !c.at.After(now) {
			continue
		}
		if at.IsZero() || c.at.Before(at) || c.at.Equal(at) && lk.order(nil, c.b.PackageVersion, version) > 0 {
			at, version = c.at, c.b.PackageVersion
		}
	}
	return at, version
}

// earliest is the earlier of two times, a zero one being none.
func earliest(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

// tellWaiting writes source.waiting for a version waiting under a manual rule (or a follow's rule
// acting as manual) newer than the one the rule last told of (spec 0041), once per version: with
// told_version, in one transaction, only if the rule is as its look read it (store.TellWaiting).
func (s *Service) tellWaiting(ctx context.Context, r store.DueRule, start time.Time, res lookResult) error {
	if res.waiting == "" || r.Told != "" && res.order(nil, res.waiting, r.Told) <= 0 {
		return nil
	}
	ch, err := s.channelByID(ctx, r.ChannelID)
	if err != nil {
		return err
	}
	label, err := s.Store.SourceLabel(ctx, r.Source)
	if err != nil {
		return err
	}
	f := map[string]any{"source": label, "version": res.waiting, "current": res.current, "mode": r.Mode}
	if ch.PackageType != pkgtype.Default {
		f["package_type"] = ch.PackageType
	}
	if s.beforeTell != nil {
		if err := s.beforeTell(); err != nil {
			return err
		}
	}
	_, err = s.Store.TellWaiting(ctx, r, start, res.waiting, func(tx *store.Tx) error {
		return tx.Event(ctx, ch.TenantID, placer.String(), "source.waiting", "channel:"+ch.Name+"/ext:"+r.Name, f)
	})
	return err
}

// PlaceRule places what a channel's rule takes (spec 0033): for an auto rule, per cell the newest
// build of its source the channel serves when it is newer than every version the cells it serves
// have or had; for both modes, a build of a version the channel holds (an active release of the
// source) in a slot it lacks, not current where a newer version serves and private where the version
// is. Never a build whose slot has or had the version (a yanked or purged one stays out), nor one
// purged for good, nor one within the channel's delay (spec 0053: the one delay), nor one taken back.
// Each build is placed on its own, renewing the caller's lease first; it returns how many were placed
// and the first failure's text ("" for none).
func (s *Service) PlaceRule(ctx context.Context, r store.DueRule, renew func(context.Context) error) (int, string, error) {
	res, err := s.placeRule(ctx, r, renew)
	return res.placed, res.failure, err
}

// lookResult is a look at a rule: how many builds it placed, the first failure's text ("" for none),
// when the first hold it waits for ends (zero for none: the pass looks at the rule again then), and,
// under a manual rule (or a follow's rule acting as manual), the version waiting for an administrator
// with the newest version the channel holds from the source (spec 0041: what source.waiting tells).
type lookResult struct {
	placed           int
	failure          string
	due              time.Time
	waiting, current string
	order            versionOrder // the source's (tellWaiting compares the version it last told of)
}

// placeRule is PlaceRule, with the rest of its look (lookResult).
func (s *Service) placeRule(ctx context.Context, r store.DueRule, renew func(context.Context) error) (lookResult, error) {
	how := r.Mode
	if r.Mode == store.RuleFollow { // a follow's rule: as the follow's mode (spec 0053), manual once the channel no longer follows
		mode, err := s.Store.FollowMode(ctx, r.ChannelID, r.Source)
		if err != nil {
			return lookResult{}, err
		}
		r.Mode = store.RuleManual
		if mode == store.RuleAuto {
			r.Mode = store.RuleAuto
		}
		how = r.Mode
	}
	ch, err := s.channelByID(ctx, r.ChannelID)
	if err != nil {
		return lookResult{}, err
	}
	// a passthrough channel whose upstream does not fit it takes nothing (P25, the coordinator's
	// review of 5b-6); the pass records no look of it
	if unfit, err := s.unfitNow(ctx, ch); err != nil || unfit {
		if err == nil {
			err = errUnfit
		}
		return lookResult{}, err
	}
	if r.PackageType == "" { // a rule read without its channel's type: the channel's
		r.PackageType = ch.PackageType
	}
	if !pkgtype.Known(r.PackageType) { // spec 0034: a rule of a channel of a type this binary does not know places nothing
		return lookResult{}, nil
	}
	now := s.Store.Now() // what is held is held at the look's start
	lk, err := s.lookAt(ctx, ch, r.Source, r.Name)
	if err != nil || len(lk.cands) == 0 {
		return lookResult{}, err
	}
	// spec 0053 phase 4d (post-PR review): a removed source places nothing, not even a version it
	// held within a delay, nor the rest of a held version (insert checks it again under the lock)
	var live bool
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		live, err = tx.LiveSource(ctx, r.Source)
		return err
	}); err != nil || !live {
		return lookResult{}, err
	}
	tn, err := s.Store.GetTenantAnyByID(ctx, r.TenantID)
	if err != nil {
		return lookResult{}, err
	}
	label, err := s.Store.SourceLabel(ctx, r.Source)
	if err != nil {
		return lookResult{}, err
	}
	vis := s.visibilities()
	base := func(b store.Build) (string, error) {
		v, err := vis.of(ctx, r.Source)
		return cmp.Or(v, b.Visibility), err
	}
	sv := lk.sv
	var items []item
	var due time.Time                   // when the first delay this look waits for ends
	best := map[[2]string]store.Build{} // (platform, slot) → the newest new version
	for _, c := range lk.cands {
		b := c.b
		// spec 0053: an entry within the channel's delay (the one delay) waits, and the pass looks again
		// when the first delay ends; then only a version newer than what the channel had, so an older
		// version whose delay ends later does not overtake a newer one
		if c.at.After(now) {
			due = earliest(due, c.at)
			continue
		}
		if sv.held[b.PackageVersion] {
			bv, err := base(b)
			if err != nil {
				return lookResult{}, err
			}
			it := s.placement(ctx, tn.Name, b, r.Source, bv, placer, how, false)
			it.auto = true
			sv.complete(&it)
			items = append(items, it)
			continue
		}
		if r.Mode != store.RuleAuto || !c.newer {
			continue
		}
		k := [2]string{b.Platform, b.Slot()}
		if cur, ok := best[k]; !ok || lk.order(sv.cells(b), b.PackageVersion, cur.PackageVersion) > 0 {
			best[k] = b
		}
	}
	// a new version is placed only where no newer one placed with it serves the same cell (a C API
	// build serves the DuckDB versions an exact-version build of another slot does), newer there
	for k, b := range best {
		cells := sv.cells(b)
		shadowed := false
		for k2, o := range best {
			if both := common(cells, sv.cells(o)); k2 != k && len(both) > 0 && lk.order(both, o.PackageVersion, b.PackageVersion) > 0 {
				shadowed = true
				break
			}
		}
		if !shadowed {
			bv, err := base(b)
			if err != nil {
				return lookResult{}, err
			}
			it := s.placement(ctx, tn.Name, b, r.Source, bv, placer, how, false)
			it.auto = true
			items = append(items, it)
		}
	}
	// oldest version first, so the newest placed is current
	slices.SortFunc(items, func(x, y item) int {
		if c := lk.order(nil, x.b.PackageVersion, y.b.PackageVersion); c != 0 {
			return c
		}
		return strings.Compare(x.b.Platform+"/"+x.b.Slot(), y.b.Platform+"/"+y.b.Slot())
	})
	res := lookResult{current: lk.current, order: lk.order}
	if r.Mode == store.RuleManual {
		if res.waiting, err = waitingOf(ctx, lk, false, s.blockedNow(r.TenantID)); err != nil {
			return lookResult{}, err
		}
	}
	if s.beforeInsert != nil {
		s.beforeInsert(r, items)
	}
	for _, it := range items {
		if renew != nil {
			if err := renew(ctx); err != nil {
				res.due = due
				return res, err
			}
		}
		_, existed, err := s.insert(ctx, placer, r.ChannelID, []item{it}, placeEvent(ctx, r.Name, label, how))
		switch {
		// a delay raised since the read, or (spec 0053 phase 4c) a newer version placed since the look:
		// looked at again shortly (a held version it completes is then placed not current)
		case errors.Is(err, errDelayed), errors.Is(err, errSuperseded):
			if soon := s.Store.Now().Add(time.Minute); due.IsZero() || soon.Before(due) {
				due = soon
			}
		case err != nil && res.failure == "":
			res.failure = fmt.Sprintf("%s %s %s: %v", it.b.PackageVersion, it.b.Platform, it.b.Slot(), err)
		case err == nil && !existed:
			res.placed++
		}
	}
	res.due = due
	return res, nil
}

// Placer runs the placement pass (spec 0033): every Interval, the rules whose source has builds
// the pass has not looked at, and every SweepEvery all of them; a channel's rules on one replica at a
// time, Workers channels at once (spec 0053 phase 5b-6, the coordinator's review: one upstream's
// arrival reaches the channels of every tenant that follows it). Kick makes it look now at a
// source's follows and rules: an arrival placed where it is placed at once leaves the other channels
// to the pass.
type Placer struct {
	Service    *Service
	Holder     string // this replica
	Interval   time.Duration
	SweepEvery time.Duration
	// Workers is how many channels a pass looks at at once (catalogue.placement_workers); 0:
	// DefaultPlacementWorkers.
	Workers int
	Log     *slog.Logger

	kickOnce sync.Once
	kicks    chan struct{}
	kickMu   sync.Mutex
	kicked   map[string]bool // the sources kicked since the last kicked pass

	afterPass func(kicked []string) // tests: after each pass of Run (kicked: its sources, nil for a timed pass)
}

// DefaultPlacementWorkers is catalogue.placement_workers' default: channels a pass looks at at once.
const DefaultPlacementWorkers = 4

func (p *Placer) kickChan() chan struct{} {
	p.kickOnce.Do(func() { p.kicks = make(chan struct{}, 1) })
	return p.kicks
}

// Kick asks the pass to look now at a source's follows and rules, without waiting for its interval;
// kicks while one waits are one pass over their sources. It never blocks.
func (p *Placer) Kick(source string) {
	p.kickMu.Lock()
	if p.kicked == nil {
		p.kicked = map[string]bool{}
	}
	p.kicked[source] = true
	p.kickMu.Unlock()
	select {
	case p.kickChan() <- struct{}{}:
	default:
	}
}

// takeKicked takes the sources kicked since the last kicked pass.
func (p *Placer) takeKicked() []string {
	p.kickMu.Lock()
	defer p.kickMu.Unlock()
	out := slices.Sorted(maps.Keys(p.kicked))
	p.kicked = nil
	return out
}

var errLeaseLost = errors.New("release: the placement lease was lost")

// placeSkew is how far back the pass's look starts: a build whose transaction began before a look
// and committed after it is still found by the next.
const placeSkew = 5 * time.Minute

// Run loops until ctx is done.
func (p *Placer) Run(ctx context.Context) {
	if p.Interval == 0 {
		p.Interval = time.Minute
	}
	if p.SweepEvery == 0 {
		p.SweepEvery = time.Hour
	}
	t := time.NewTicker(p.Interval)
	defer t.Stop()
	kicks := p.kickChan()
	last := time.Time{}
	for tick := true; ; {
		if tick {
			sweep := time.Since(last) >= p.SweepEvery
			if sweep {
				last = time.Now()
			}
			p.Once(ctx, sweep)
			if p.afterPass != nil {
				p.afterPass(nil)
			}
		} else if sources := p.takeKicked(); len(sources) > 0 {
			p.once(ctx, false, sources) // the kicked sources' follows and rules only
			if p.afterPass != nil {
				p.afterPass(sources)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick = true
		case <-kicks:
			tick = false
		}
	}
}

// Once makes one pass: the due follows and rules, or every one (sweep); a sweep also lets the
// collector take landed builds the catalogue keeps no more (catalogue.keep_landed), and tells the
// other tenants of the take-backs whose fan-out did not finish (spec 0053 phase 5b-1).
func (p *Placer) Once(ctx context.Context, sweep bool) { p.once(ctx, sweep, nil) }

// once is Once over every source's follows and rules, or sources' only (a kicked pass).
func (p *Placer) once(ctx context.Context, sweep bool, sources []string) {
	if sweep {
		if n, err := p.Service.TrimLanded(ctx); err != nil {
			p.Log.Error("release: trimming landed builds", "error", err)
		} else if n > 0 {
			p.Log.Info("release: landed builds left to the collector", "builds", n)
		}
		if n, err := p.Service.fanOutPending(ctx); err != nil {
			p.Log.Error("release: telling the tenants of take-backs", "error", err)
		} else if n > 0 {
			p.Log.Info("release: take-backs told to the tenants holding them", "rows", n)
		}
	}
	follows, err := p.Service.Store.DueFollows(ctx, sweep, sources...)
	if err != nil {
		p.Log.Error("release: listing the follows to place", "error", err)
		return
	}
	rules, err := p.Service.Store.DueRules(ctx, sweep, sources...)
	if err != nil {
		p.Log.Error("release: listing the rules to place", "error", err)
		return
	}
	byFollow, byRule := map[string][]store.DueFollow{}, map[string][]store.DueRule{}
	var channels []string
	for _, f := range follows {
		if byFollow[f.ChannelID] == nil && byRule[f.ChannelID] == nil {
			channels = append(channels, f.ChannelID)
		}
		byFollow[f.ChannelID] = append(byFollow[f.ChannelID], f)
	}
	for _, r := range rules {
		if byFollow[r.ChannelID] == nil && byRule[r.ChannelID] == nil {
			channels = append(channels, r.ChannelID)
		}
		byRule[r.ChannelID] = append(byRule[r.ChannelID], r)
	}
	// Workers channels at once, each under its own lease (the order of a channel's looks is its own)
	workers := p.Workers
	if workers <= 0 {
		workers = DefaultPlacementWorkers
	}
	next := make(chan string)
	var wg sync.WaitGroup
	for range min(workers, len(channels)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ch := range next {
				p.channel(ctx, ch, byFollow[ch], byRule[ch])
			}
		}()
	}
	for _, ch := range channels {
		if ctx.Err() != nil {
			break
		}
		next <- ch
	}
	close(next)
	wg.Wait()
}

func (p *Placer) channel(ctx context.Context, channelID string, follows []store.DueFollow, rules []store.DueRule) {
	lease := "placement/" + channelID
	held, err := p.Service.Store.AcquireLease(ctx, lease, p.Holder, 2*time.Minute)
	if err != nil || !held {
		if err != nil {
			p.Log.Error("release: taking the placement lease", "channel", channelID, "error", err)
		}
		return
	}
	defer func() { _ = p.Service.Store.ReleaseLease(context.WithoutCancel(ctx), lease, p.Holder) }()
	renew := func(ctx context.Context) error {
		if ok, err := p.Service.Store.AcquireLease(ctx, lease, p.Holder, 2*time.Minute); err != nil || !ok {
			return errLeaseLost
		}
		return nil
	}
	for _, f := range follows {
		if renew(ctx) != nil {
			return // the lease was lost: another replica goes on
		}
		start := p.Service.Store.Now()
		placed, failure, err := p.Service.PlaceFollow(ctx, f, renew)
		if errors.Is(err, errLeaseLost) {
			return
		}
		if errors.Is(err, errUnfit) {
			continue // no look recorded: looked at again once its upstream fits
		}
		if err != nil {
			p.Log.Error("release: placing a follow's names", "channel", channelID, "source", f.Source, "error", err)
			continue
		}
		if placed > 0 || failure != "" {
			p.Log.Info("release: placed a follow's names", "channel", channelID, "source", f.Source, "placed", placed, "failure", failure)
		}
		if err := p.Service.Store.FollowLook(ctx, f, start, start.Add(-placeSkew)); err != nil {
			p.Log.Error("release: recording a follow's look", "channel", channelID, "source", f.Source, "error", err)
		}
	}
	for _, r := range rules {
		if ok, err := p.Service.Store.AcquireLease(ctx, lease, p.Holder, 2*time.Minute); err != nil || !ok {
			return // the lease was lost: another replica goes on
		}
		start := p.Service.Store.Now()
		res, err := p.Service.placeRule(ctx, r, renew)
		if errors.Is(err, errLeaseLost) {
			return // another replica goes on
		}
		if errors.Is(err, errUnfit) {
			continue // no look recorded: looked at again once its upstream fits
		}
		if res.placed > 0 {
			p.Log.Info("release: placed a rule's builds", "channel", r.ChannelID, "name", r.Name, "placed", res.placed)
		}
		if err != nil {
			// the look did not finish: its outcome is the error, and when it looked and what it waits
			// for stay as they were, so the next pass looks again
			p.Log.Error("release: placing a rule's builds", "channel", r.ChannelID, "name", r.Name, "error", err)
			if err := p.Service.Store.SetRuleOutcome(ctx, r, start, cmp.Or(res.failure, err.Error())); err != nil {
				p.Log.Error("release: recording a rule's look", "channel", r.ChannelID, "name", r.Name, "error", err)
			}
			continue
		}
		if err := p.Service.Store.SetRuleChecked(ctx, r, start, start.Add(-placeSkew), res.failure, res.due); err != nil {
			p.Log.Error("release: recording a rule's look", "channel", r.ChannelID, "name", r.Name, "error", err)
		}
		// spec 0041: a failed tell is logged, never the rule's outcome; the next look tries again
		if err := p.Service.tellWaiting(ctx, r, start, res); err != nil {
			p.Log.Error("release: telling of a version waiting under a rule", "channel", r.ChannelID, "name", r.Name, "error", err)
		}
	}
}
