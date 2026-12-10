package release

import (
	"context"
	"fmt"
	"io"
	"slices"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// AddedOptions are AddPlaced's choices.
type AddedOptions struct {
	Name                           string
	Private, NotCurrent, Unchecked bool
}

// AddPlaced puts a test's build into a signed channel as the tenant's own source: landed in the
// catalogue, then placed by hand (spec 0053: the manual rule where the name has none), which is what
// release add did until spec 0053 phase 4d removed it. It is for the tests of what a release is (its
// slot, signatures, keys, states, serving), whose bodies are random bytes with a footer: Unchecked
// marks such a body checked without spec 0008's file checks. It refuses before anything is stored
// what the channel's slot refuses. It returns the release and whether it existed.
func AddPlaced(ctx context.Context, s *Service, a authz.Actor, tenant, channel string, r io.Reader, o AddedOptions) (store.Release, bool, error) {
	sc, err := s.Store.GetServeChannel(ctx, tenant, channel)
	if err != nil {
		return store.Release{}, false, err
	}
	ch := sc.Channel
	if ch.Kind != store.ChannelSigned {
		return store.Release{}, false, fmt.Errorf("%w: placement is into a signed channel", ErrState)
	}
	sp, err := s.Blob.Spool(ctx, store.DefaultDomain, r)
	if err != nil {
		return store.Release{}, false, err
	}
	defer sp.Close()
	b, err := BuildFrom(sp.File(), o.Name, a.String())
	if err != nil {
		return store.Release{}, false, err
	}
	vis := store.Public
	if o.Private {
		vis = store.Private
	}
	it := item{b: b, tenant: sc.Tenant.ID, visibility: vis, notCurrent: o.NotCurrent, origin: store.OriginAdmin, source: store.TenantSource(sc.Tenant.ID), hand: true}
	it.b.Source = it.source
	if !o.Unchecked {
		if err := CheckFile(sp.File(), o.Name); err != nil {
			return store.Release{}, false, err
		}
	}
	it.b.Checked = true
	if blocked, err := s.Store.Blocked(ctx, sc.Tenant.ID, b.BodyHash); err != nil || blocked {
		if err == nil {
			err = ErrBlocked
		}
		return store.Release{}, false, err
	}
	var existing *store.Release
	selected := false // the name has a rule the release keeps
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		if selected, err = checkSource(ctx, tx, sc.Tenant.ID, ch.ID, b.Name, it.source); err != nil {
			return err
		}
		cands, err := tx.SlotCandidates(ctx, ch.ID, it.source, b.Name, b.PackageVersion, b.Platform)
		if err != nil {
			return err
		}
		existing, err = checkSlot(cands, it)
		return err
	}); err != nil {
		return store.Release{}, false, err
	}
	capis, err := s.Store.ChannelCAPIs(ctx, ch.ID)
	if err != nil {
		return store.Release{}, false, err
	}
	if existing == nil {
		if err := servable(capis, b); err != nil {
			return store.Release{}, false, err
		}
	}
	if err := s.land(ctx, sp, &it, func(tx *store.Tx, bb store.Build, inserted bool) error {
		if !inserted {
			return nil
		}
		return arrivalEvent(ctx, tx, a, store.SourceTenantPrefix+sc.Tenant.Name, it, bb)
	}); err != nil {
		return store.Release{}, false, slotErr(it.origin, err)
	}
	if existing != nil && selected {
		return *existing, true, nil
	}
	rs, existed, err := s.insert(ctx, a, ch.ID, []item{it}, placeEvent(ctx, b.Name, store.SourceTenantPrefix+sc.Tenant.Name, "hand"))
	if err != nil {
		return store.Release{}, false, err
	}
	return rs[0], existed, nil
}

// SetBeforeResign sets a hook run between reading a re-sign batch and inserting its signatures.
func SetBeforeResign(s *Service, f func([]store.Release)) { s.beforeResign = f }

// CheckUpstreamSlot is an upstream item's slot check.
var CheckUpstreamSlot = checkUpstreamSlot

// ServedHeld is what a source's releases of a name hold in a channel, by version (newServed's held).
func ServedHeld(cands []store.Candidate, capis map[string][]store.CAPI) map[string]bool {
	return newServed(cands, capis, byStrings).held
}

// SetBeforeMetaCommit sets a hook run between a metadata write's checks (and its upload) and its
// transaction (spec 0036).
func SetBeforeMetaCommit(s *Service, f func()) { s.beforeMetaCommit = f }

// SetBeforeTell sets a hook run before a tell's transaction; an error it returns fails the tell
// (spec 0041).
func SetBeforeTell(s *Service, f func() error) { s.beforeTell = f }

// LookAndTell is the placement pass's look at a rule and its tell (spec 0041), as Placer makes them
// for a rule it read once.
func LookAndTell(ctx context.Context, s *Service, r store.DueRule) error {
	start := s.Store.Now()
	res, err := s.placeRule(ctx, r, nil)
	if err != nil {
		return err
	}
	return s.tellWaiting(ctx, r, start, res)
}

// UsageErr is a room check's error as an intake answers it (spec 0038).
var UsageErr = usageErr

// ByVersion is the pass's grouping of its retirements, (source, name, version) each, by (name,
// version): what one transaction and one release.retire take.
func ByVersion(items [][3]string) [][]string {
	var its []retireItem
	for _, x := range items {
		its = append(its, retireItem{source: x[0], name: x[1], version: x[2]})
	}
	var out [][]string
	for _, g := range byVersion(its) {
		var keys []string
		for _, it := range g {
			keys = append(keys, it.source+"/"+it.name+"@"+it.version)
		}
		out = append(out, keys)
	}
	return out
}

// SetBeforeRetire sets a hook run between the retention pass's look and each retirement's
// transaction (spec 0042).
func SetBeforeRetire(s *Service, f func()) { s.beforeRetire = f }

// Retire is the retention computation over a channel's releases (spec 0042): the ids it retires,
// each (source, name, line)'s kept versions (key source/name@line), and the releases another line
// keeps (by id).
func Retire(rels []store.Candidate, capis map[string][]store.CAPI, pins []store.RetentionPin, keep int) ([]string, map[string][]string, map[string][]string) {
	keys, by := groups(rels)
	var retired []string
	kept, keptBy := map[string][]string{}, map[string][]string{}
	for _, k := range keys {
		g := computeGroup(by[k], capis, pins, keep, false)
		for _, c := range g.retire {
			retired = append(retired, c.ID)
		}
		for l, vs := range g.kept {
			kept[k[0]+"/"+k[1]+"@"+l] = vs
		}
		for id, ls := range g.keptBy {
			keptBy[id] = ls
		}
	}
	slices.Sort(retired)
	return retired, kept, keptBy
}

// SetAfterPass sets a hook Run calls after each pass it makes, with the kicked sources it looked at
// (nil for a timed pass), so a test waits for a pass to end instead of sleeping. Set it before Run.
func SetAfterPass(p *Placer, f func(kicked []string)) { p.afterPass = f }

// SetBeforeInsert sets a hook run between a rule's look and its inserts (spec 0053 phase 4c), with
// the rule's name and the versions the look chose.
func SetBeforeInsert(s *Service, f func(name string, versions []string)) {
	if f == nil {
		s.beforeInsert = nil
		return
	}
	s.beforeInsert = func(r store.DueRule, items []item) {
		var vs []string
		for _, it := range items {
			vs = append(vs, it.b.PackageVersion)
		}
		f(r.Name, vs)
	}
}

// SetBeforeFanOut sets a hook run before a take-back's fan-out (spec 0053 phase 5b-1); an error it
// returns fails the fan-out, which the placement pass's sweep then finishes.
func SetBeforeFanOut(s *Service, f func() error) { s.beforeFanOut = f }

// FanOutGrace is how long the placement pass leaves a take-back's own fan-out.
const FanOutGrace = fanOutGrace
