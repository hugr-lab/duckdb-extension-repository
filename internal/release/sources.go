package release

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0031: switching a name's source in a channel.

// SourceView is a name's source in a channel as answers show it: the selected source ("": none),
// who set it and when, and the sources that have releases of the name in the channel, each with
// its count. Spec 0033: the rule's mode, the newest version of the source the channel holds
// (Current, an active or deprecated release) and the newest available in the catalogue (Newest: a
// version taken back is not, phase B; spec 0053 phase 5b-1),
// and the placement pass's last outcome. Spec 0041: what waits under the rule (Waiting: the newest
// version it could take that the channel has not had, as the pass's candidates), and, under a rule
// placing automatically, when its next placement can happen while it waits for the channel's delay
// (WaitsUntil, zero for none).
type SourceView struct {
	Name      string
	Source    string
	SetBy     string
	SetAt     time.Time
	Available map[string]int
	Mode      string
	Current   string
	Newest    string
	Outcome   string
	OutcomeAt time.Time
	// spec 0041
	Waiting    string
	WaitsUntil time.Time
	WaitsFor   string // the version WaitsUntil is of
	// Serving is the removed source the rule replaced, whose releases the channel serves until the
	// rule's source has a current release of the name (spec 0053 phase 4d, store.Served), by its
	// label; "" when the rule's source is served. Current is the served source's.
	Serving string
}

// mayAdminChannel allows a channel's administrators (admin on the channel; tenant administrators).
func (s *Service) mayAdminChannel(ctx context.Context, a authz.Actor, tenant, channel string) (store.Channel, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant, Channel: channel}); err != nil {
		return store.Channel{}, err
	}
	return s.Store.GetChannel(ctx, tenant, channel)
}

// sourceOfType refuses a rule or a follow of a channel on a source of another package type (spec
// 0034: an upstream's names are DuckDB extensions; 409).
func (s *Service) sourceOfType(ctx context.Context, ch store.Channel, src, label string) error {
	t, err := s.Store.SourceType(ctx, src)
	if err != nil || t == "" || t == ch.PackageType {
		return err
	}
	return fmt.Errorf("%w: %s brings %s, the channel %s serves %s", ErrPackageType, label, t, ch.Name, ch.PackageType)
}

// takesSource refuses another tenant's upstream as a channel's source (spec 0053 phase 5b-5, the
// interim until 5b-6; 400): a rule, a follow or a placement by hand takes any source, another tenant's
// own source too, but an upstream's credential, privacy, licence relay, passthrough guards and the
// delays it is held by stay its tenant's until upstreams are the server's. tx nil reads outside a
// transaction.
func (s *Service) takesSource(ctx context.Context, tx *store.Tx, tenantID, src, label string) error {
	var foreign bool
	var err error
	if tx != nil {
		foreign, err = tx.ForeignUpstream(ctx, tenantID, src)
	} else {
		foreign, err = s.Store.ForeignUpstream(ctx, tenantID, src)
	}
	if err != nil || !foreign {
		return err
	}
	return fmt.Errorf("%w: %s is another tenant's upstream: a channel takes another tenant's own source, not its upstreams, "+
		"until upstreams are the server's", store.ErrInvalid, label)
}

// leftover refuses a placement by hand from a removed source (spec 0053 phase 5b-5, the owner's: a
// removed source's releases stay in their channels, no new ones), but for the channel's tenant's own
// removed upstream (owner: the source's tenant), whose leftovers its administrators still place
// (phase 4d); 400, naming the source as label does. Until 5b-6 another tenant's removed upstream is
// refused before this, as another tenant's upstream (takesSource).
func leftover(tenantID, src, owner, label string) error {
	if strings.HasPrefix(src, store.SourceUpstreamPrefix) && owner == tenantID {
		return nil
	}
	return fmt.Errorf("%w: %s was removed: it brings no new release", store.ErrInvalid, label)
}

// Sources lists a channel's names with their sources: every name with a selected source or a
// release, by name.
func (s *Service) Sources(ctx context.Context, a authz.Actor, tenant, channel string) ([]SourceView, error) {
	return s.sources(ctx, a, tenant, channel, "")
}

// sources is Sources, of one name only ("": every name).
func (s *Service) sources(ctx context.Context, a authz.Actor, tenant, channel, only string) ([]SourceView, error) {
	ch, err := s.mayAdminChannel(ctx, a, tenant, channel)
	if err != nil {
		return nil, err
	}
	sel, err := s.Store.ChannelSources(ctx, ch.ID)
	if err != nil {
		return nil, err
	}
	avail, err := s.Store.ChannelReleaseSources(ctx, ch.ID)
	if err != nil {
		return nil, err
	}
	replaced, err := s.Store.ChannelReplaced(ctx, ch.ID)
	if err != nil {
		return nil, err
	}
	// the sources the answer names, and the names it shows (spec 0053 phase 5b-5: the catalogue read for
	// the rules' sources and those names only, every tenant reading every source)
	var sources, ruled, shown []string
	for n, x := range sel {
		sources, ruled, shown = append(sources, x.Source, replaced[n]), append(ruled, x.Source), append(shown, n)
		if replaced[n] != "" { // the removed source it serves until then: its order too (the coordinator's review)
			ruled = append(ruled, replaced[n])
		}
	}
	for n, bySource := range avail {
		shown = append(shown, n)
		for src := range bySource {
			sources = append(sources, src)
		}
	}
	if only != "" {
		shown = []string{only}
	}
	labels, err := s.Store.SourceLabelsOf(ctx, sources...)
	if err != nil {
		return nil, err
	}
	served := make(map[string]string, len(sel)) // the source each name's releases are served from
	for n, x := range sel {
		served[n] = store.Served(x.Source, replaced[n], labels)
	}
	catalogue, withdrawn := map[[2]string][]string{}, map[[2]string][]string{}
	if len(ruled) > 0 { // what the rules' sources have of the names (none: a channel without rules reads nothing of it)
		ruled = slices.Compact(slices.Sorted(slices.Values(ruled)))
		if catalogue, err = s.Store.SourceVersions(ctx, ch.PackageType, ruled, shown); err != nil {
			return nil, err
		}
		if withdrawn, err = s.Store.WithdrawnVersions(ctx, ch.PackageType, ruled, shown); err != nil {
			return nil, err
		}
	}
	rels, err := s.Store.ListReleases(ctx, ch.ID, only)
	if err != nil {
		return nil, err
	}
	w, err := s.waitsOf(ctx, ch, only)
	if err != nil {
		return nil, err
	}
	// a source's order of its versions (spec 0053 phase 4b: an upstream's as the pass orders them)
	orderFor := func(source, name string) versionOrder {
		k := [2]string{source, name}
		if bs := w.reads.Builds[k]; len(bs) > 0 {
			return orderOf(source, bs, w.reads.Cells[k])
		}
		return sourceOrder(source, catalogue[k])
	}
	current := map[string]string{} // the newest version of the served source the channel holds
	for _, r := range rels {
		if src, ok := served[r.Name]; !ok || r.Source != src || r.State != store.ReleaseActive && r.State != store.ReleaseDeprecated || r.Withdrawn {
			continue
		}
		if v, ok := current[r.Name]; !ok || orderFor(r.Source, r.Name)(nil, r.PackageVersion, v) > 0 {
			current[r.Name] = r.PackageVersion
		}
	}
	names := map[string]bool{}
	for n := range sel {
		names[n] = only == "" || n == only
	}
	for n := range avail {
		names[n] = only == "" || n == only
	}
	out := make([]SourceView, 0, len(names))
	for n, ok := range names {
		if !ok {
			continue
		}
		v := SourceView{Name: n, Available: map[string]int{}}
		if x, ok := sel[n]; ok {
			v.Source, v.SetBy, v.SetAt = store.Label(labels, x.Source), x.SetBy, x.SetAt
			v.Mode, v.Outcome, v.OutcomeAt, v.Current = x.Mode, x.Outcome, x.OutcomeAt, current[n]
			if served[n] != x.Source {
				v.Serving = store.Label(labels, served[n])
			}
			k := [2]string{x.Source, n}
			order := orderFor(x.Source, n)
			for _, ver := range catalogue[k] {
				if slices.Contains(withdrawn[k], ver) {
					continue
				}
				if v.Newest == "" || order(nil, ver, v.Newest) > 0 {
					v.Newest = ver
				}
			}
		}
		for src, k := range avail[n] {
			v.Available[store.Label(labels, src)] += k
		}
		if x, ok := sel[n]; ok {
			if _, live := labels[x.Source]; live { // a removed source's leftovers wait for nothing
				if err := w.of(ctx, x, &v); err != nil {
					return nil, err
				}
			}
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(x, y SourceView) int { return strings.Compare(x.Name, y.Name) })
	return out, nil
}

// sourceOrder is a source's versionOrder from its versions in the order they arrived (SourceVersions),
// for a name of which the rule's source has no build: an upstream's by arrival, any other's by their
// strings (spec 0053 phase 4b).
func sourceOrder(source string, arrived []string) versionOrder {
	if !strings.HasPrefix(source, store.SourceUpstreamPrefix) {
		return byStrings
	}
	rank := make(map[string]int, len(arrived))
	for i, v := range arrived {
		rank[v] = i + 1 // a version the catalogue holds no build of: 0, the oldest
	}
	return func(_ []cell, a, b string) int {
		if c := rank[a] - rank[b]; c != 0 || a == b {
			return c
		}
		return CompareVersions(a, b)
	}
}

// waits are a channel's rules' reads for their Waiting and WaitsUntil (spec 0041), read at once
// (store.ChannelRuleReads), so a channel's answer costs the same statements however many rules it
// has; each rule's look is then the placement pass's (lookOf).
type waits struct {
	ch        store.Channel
	now       time.Time
	capis     map[string][]store.CAPI
	reads     store.RuleReads
	following map[string]bool // a follow's rules place automatically while the channel follows the source in auto (spec 0053)
	blocked   map[string]bool // the tenant's blocked bodies
}

// waitsOf reads a channel's rules (of one name, or every name: "") for their waits.
func (s *Service) waitsOf(ctx context.Context, ch store.Channel, name string) (*waits, error) {
	w := &waits{ch: ch, now: s.Store.Now(), following: map[string]bool{}}
	fs, err := s.Store.Follows(ctx, ch.ID)
	if err != nil {
		return nil, err
	}
	for _, f := range fs {
		w.following[f.Source] = f.Mode == store.RuleAuto
	}
	if w.capis, err = s.Store.ChannelCAPIs(ctx, ch.ID); err != nil {
		return nil, err
	}
	if w.reads, err = s.Store.ChannelRuleReads(ctx, ch, name); err != nil {
		return nil, err
	}
	if w.blocked, err = s.Store.BlockedHashes(ctx, ch.TenantID); err != nil {
		return nil, err
	}
	return w, nil
}

// of fills a rule's Waiting and WaitsUntil: WaitsUntil only for a rule placing automatically (auto,
// or a follow's while the channel follows its source in auto), since a channel's hold applies to
// automatic placements only.
func (w *waits) of(ctx context.Context, rule store.ChannelSource, v *SourceView) error {
	builds, rels := w.reads.Of(rule.Source, rule.Name)
	if len(builds) == 0 {
		return nil
	}
	lk := lookOf(w.ch, rule.Source, w.capis, builds, w.reads.NeverPlaced, rels, w.reads.Cells[[2]string{rule.Source, rule.Name}])
	auto := rule.Mode == store.RuleAuto || rule.Mode == store.RuleFollow && w.following[rule.Source]
	var err error
	if v.Waiting, err = waitingOf(ctx, lk, auto, w.isBlocked); err != nil {
		return err
	}
	if auto {
		v.WaitsUntil, v.WaitsFor = lk.waitsUntil(w.now)
	}
	return nil
}

// isBlocked reports whether a body is blocked in the tenant (read with the channel's rules).
func (w *waits) isBlocked(_ context.Context, hash string) (bool, error) {
	return w.blocked[hash], nil
}

// Source is one name's view (Sources); a name with neither a source nor a release is not found.
func (s *Service) Source(ctx context.Context, a authz.Actor, tenant, channel, name string) (SourceView, error) {
	vs, err := s.sources(ctx, a, tenant, channel, name)
	if err != nil {
		return SourceView{}, err
	}
	for _, v := range vs {
		if v.Name == name {
			return v, nil
		}
	}
	return SourceView{}, fmt.Errorf("%w: no source or release of %s in the channel", store.ErrNotFound, name)
}

// SetSource selects the source a channel serves a name from (tenant:<a tenant's name>, upstream:<an
// upstream of the tenant's name>: spec 0053 phase 5b-5, never another tenant's upstream until 5b-6),
// whether it has releases there yet or not: its stored releases are served at once, the others' stay
// stored and unserved. mode is the rule's (spec 0033: auto or
// manual; "" keeps it, manual for a new rule: spec 0053 phase 4d, a rule always has a mode); the
// placement pass places what the rule takes (spec 0053 phase 5a-3: the tenant's own source's too).
func (s *Service) SetSource(ctx context.Context, a authz.Actor, tenant, channel, name, label, mode string) (SourceView, error) {
	ch, err := s.mayAdminChannel(ctx, a, tenant, channel)
	if err != nil {
		return SourceView{}, err
	}
	if err := ValidName(name); err != nil {
		return SourceView{}, err
	}
	if mode != "" {
		if err := store.ValidRuleMode(mode); err != nil {
			return SourceView{}, err
		}
		if ch.Kind != store.ChannelSigned {
			return SourceView{}, fmt.Errorf("%w: a %s channel's rules take no mode: its mirrors fill it", store.ErrInvalid, ch.Kind)
		}
	}
	src, err := s.Store.ResolveSource(ctx, label)
	if errors.Is(err, store.ErrNoSource) {
		return SourceView{}, fmt.Errorf("%w: %q is no source (tenant:<a tenant>, upstream:<an upstream>)", store.ErrInvalid, label)
	}
	if err != nil {
		return SourceView{}, err
	}
	if err := s.takesSource(ctx, nil, ch.TenantID, src, label); err != nil {
		return SourceView{}, err
	}
	if err := s.sourceOfType(ctx, ch, src, label); err != nil {
		return SourceView{}, err
	}
	err = s.Store.InTx(ctx, lockKey(ch.ID), func(tx *store.Tx) error {
		if _, err := tx.GetChannel(ctx, tenant, channel); err != nil { // a deleting tenant's refuses (spec 0019)
			return err
		}
		// the source read outside: still there under the lock (removed since: an upstream, a tenant
		// whose deletion started)
		if live, err := tx.LiveSource(ctx, src); err != nil {
			return err
		} else if !live {
			return fmt.Errorf("%w: %q was removed", store.ErrInvalid, label)
		}
		if ch.Kind == store.ChannelPassthrough { // spec 0053: it serves its one follow's source, never another
			fs, err := tx.FollowsTx(ctx, ch.ID)
			if err != nil {
				return err
			}
			if len(fs) != 1 || fs[0].Source != src {
				return fmt.Errorf("%w: a passthrough channel serves its duckdb-core upstream's names only", store.ErrInvalid)
			}
		}
		if mode == store.RuleNone {
			cur, had, err := tx.ChannelSourceOf(ctx, ch.ID, name)
			if err != nil {
				return err
			}
			switch {
			case ch.Kind == store.ChannelPassthrough:
				mode = store.RuleFollow // spec 0053 phase 4c (review): its one follow's rule, which places it
			case !had:
				mode = store.RuleManual // spec 0053 phase 4d: a new rule has a mode
			case cur.Mode == store.RuleFollow && cur.Source != src:
				mode = store.RuleManual // a follow's rule moved to another source is the administrator's now
			}
		}
		prior, err := tx.SetChannelRule(ctx, ch.ID, name, src, mode, a.String())
		if err != nil {
			return err
		}
		after := mode
		if after == store.RuleNone {
			after = prior.Mode
		}
		if prior.Source == src && prior.Mode == after {
			return nil
		}
		bl, err := tx.SourceLabel(ctx, prior.Source)
		if err != nil {
			return err
		}
		if prior.Source == "" {
			bl = ""
		}
		if err := tx.Event(ctx, ch.TenantID, a.String(), "source.set", "channel:"+ch.Name+"/ext:"+name,
			map[string]any{"name": name, "source": label, "before": bl, "mode": after}); err != nil {
			return err
		}
		return tx.BumpReleaseVersion(ctx, ch.ID)
	})
	if err != nil {
		return SourceView{}, err
	}
	return s.Source(ctx, a, tenant, channel, name)
}

// ClearSource removes a name's source in a channel: nothing serves the name until a rule names a
// source again (a follow takes it, an administrator sets one, or a placement by hand writes the
// manual rule).
func (s *Service) ClearSource(ctx context.Context, a authz.Actor, tenant, channel, name string) error {
	ch, err := s.mayAdminChannel(ctx, a, tenant, channel)
	if err != nil {
		return err
	}
	return s.Store.InTx(ctx, lockKey(ch.ID), func(tx *store.Tx) error {
		if _, err := tx.GetChannel(ctx, tenant, channel); err != nil { // a deleting tenant's refuses (spec 0019)
			return err
		}
		before, err := tx.ClearChannelSource(ctx, ch.ID, name)
		if err != nil {
			return err
		}
		if before == "" {
			return fmt.Errorf("%w: %s has no source in the channel", store.ErrNotFound, name)
		}
		bl, err := tx.SourceLabel(ctx, before)
		if err != nil {
			return err
		}
		if err := tx.Event(ctx, ch.TenantID, a.String(), "source.clear", "channel:"+ch.Name+"/ext:"+name,
			map[string]any{"name": name, "before": bl}); err != nil {
			return err
		}
		return tx.BumpReleaseVersion(ctx, ch.ID)
	})
}
