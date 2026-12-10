package release

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033: a channel following a whole source.

// FollowView is a follow as answers show it: its source, its mode (spec 0053: auto or manual), who
// set it and when (spec 0053 phase 4d: a name it loses is an event, follow.skip, not a row).
type FollowView struct {
	Source string
	Mode   string
	SetBy  string
	SetAt  time.Time
}

// Follows lists a channel's follows (its administrators').
func (s *Service) Follows(ctx context.Context, a authz.Actor, tenant, channel string) ([]FollowView, error) {
	ch, err := s.mayAdminChannel(ctx, a, tenant, channel)
	if err != nil {
		return nil, err
	}
	fs, err := s.Store.Follows(ctx, ch.ID)
	if err != nil {
		return nil, err
	}
	sources := make([]string, len(fs))
	for i, f := range fs {
		sources[i] = f.Source
	}
	labels, err := s.Store.SourceLabelsOf(ctx, sources...)
	if err != nil {
		return nil, err
	}
	out := make([]FollowView, 0, len(fs))
	for _, f := range fs {
		out = append(out, FollowView{Source: store.Label(labels, f.Source), Mode: f.Mode, SetBy: f.SetBy, SetAt: f.SetAt})
	}
	return out, nil
}

// Follow is one follow's view, the source named in any form (spec 0053 phase 5c-1: upstream-id:<id>
// of a live upstream too), matched by the source it resolves to and answered by its label; a source
// the channel does not follow is not found.
func (s *Service) Follow(ctx context.Context, a authz.Actor, tenant, channel, label string) (FollowView, error) {
	ch, err := s.mayAdminChannel(ctx, a, tenant, channel)
	if err != nil {
		return FollowView{}, err
	}
	missing := fmt.Errorf("%w: the channel does not follow %s", store.ErrNotFound, label)
	src, err := s.Store.ResolveSource(ctx, label)
	if errors.Is(err, store.ErrNoSource) {
		return FollowView{}, missing
	}
	if err != nil {
		return FollowView{}, err
	}
	fs, err := s.Store.Follows(ctx, ch.ID)
	if err != nil {
		return FollowView{}, err
	}
	for _, f := range fs {
		if f.Source == src {
			shown, err := s.Store.SourceLabel(ctx, src)
			return FollowView{Source: shown, Mode: f.Mode, SetBy: f.SetBy, SetAt: f.SetAt}, err
		}
	}
	return FollowView{}, missing
}

// SetFollow makes a signed channel follow a source (an upstream, the server's: spec 0053 phase 5b-6;
// the tenant itself: phase 5a-3, its keys' and its administrators' builds; or another tenant: phase
// 5b-5), in a mode (spec 0053: auto, the default, places each
// new version of the source's names; manual takes the names and leaves their versions to an
// administrator; "" keeps a follow's mode). The placement pass takes its names (spec 0053 phase 4d,
// the owner's: a rule naming a removed source counts as none; nothing succeeds it). A passthrough
// channel's one follow is followPassthrough's.
func (s *Service) SetFollow(ctx context.Context, a authz.Actor, tenant, channel, label, mode string) (FollowView, error) {
	ch, err := s.mayAdminChannel(ctx, a, tenant, channel)
	if err != nil {
		return FollowView{}, err
	}
	if mode != store.RuleNone {
		if err := store.ValidRuleMode(mode); err != nil {
			return FollowView{}, err
		}
	}
	if ch.Kind == store.ChannelPassthrough {
		if err := s.followPassthrough(ctx, a, ch, tenant, channel, label, mode); err != nil {
			return FollowView{}, err
		}
		return s.Follow(ctx, a, tenant, channel, label)
	}
	if ch.Kind != store.ChannelSigned {
		return FollowView{}, fmt.Errorf("%w: a %s channel follows nothing", store.ErrInvalid, ch.Kind)
	}
	src, err := s.Store.ResolveSource(ctx, label)
	if errors.Is(err, store.ErrNoSource) {
		return FollowView{}, fmt.Errorf("%w: %q is no source (upstream:<an upstream>, tenant:<a tenant>)", store.ErrInvalid, label)
	}
	if err != nil {
		return FollowView{}, err
	}
	// a removed source (a deleted tenant's too) brings nothing new, whosever it was (read again under
	// the lock below)
	if live, err := s.Store.LiveSource(ctx, src); err != nil {
		return FollowView{}, err
	} else if !live {
		return FollowView{}, fmt.Errorf("%w: %q was removed", store.ErrInvalid, label)
	}
	if err := s.sourceOfType(ctx, ch, src, label); err != nil {
		return FollowView{}, err
	}
	if err := s.Store.InTx(ctx, lockKey(ch.ID), func(tx *store.Tx) error {
		c, err := tx.GetChannel(ctx, tenant, channel) // a deleting tenant's refuses (spec 0019)
		if err != nil {
			return err
		}
		// the source read outside: still there under the lock (removed since: nothing to follow)
		if live, err := tx.LiveSource(ctx, src); err != nil {
			return err
		} else if !live {
			return fmt.Errorf("%w: %q was removed", store.ErrInvalid, label)
		}
		created, before, err := tx.SetFollow(ctx, c.ID, src, mode, a.String())
		if err != nil || !created && (mode == store.RuleNone || mode == before) {
			return err
		}
		// the event names the source resolved, not as typed (spec 0053 phase 5c-1)
		shown, err := tx.SourceLabel(ctx, src)
		if err != nil {
			return err
		}
		f := map[string]any{"source": shown, "mode": cmp.Or(mode, store.RuleAuto)}
		if !created {
			f["before"] = before
		}
		if err := tx.Event(ctx, c.TenantID, a.String(), "follow.set", "channel:"+c.Name, f); err != nil {
			return err
		}
		// spec 0053 phase 4b: serving asks the lazy and pull-through upstreams the channel follows
		return tx.BumpReleaseVersion(ctx, c.ID)
	}); err != nil {
		return FollowView{}, err
	}
	return s.Follow(ctx, a, tenant, channel, label)
}

// followPassthrough makes a passthrough channel with no follow (none chosen at its creation, or its
// upstream removed) follow a duckdb-core upstream (spec 0053 phase 4c, review), a tenant
// administrator's, with tenants.CreatePassthrough's checks of the upstream
// (store.PassthroughUpstream), under the upstream's lock a change of the upstream takes: its
// one follow, auto. The channel's rules of names that name the removed upstream count as none: the
// follow takes those names as it does any (spec 0053 phase 4d, the owner's). A channel that follows
// an upstream already is refused: its follow is never changed.
func (s *Service) followPassthrough(ctx context.Context, a authz.Actor, ch store.Channel, tenant, channel, label, mode string) error {
	// choosing a passthrough channel's upstream is a tenant administrator's, as at its creation
	// (spec 0053 phase 4c, review): never its channel's administrators alone
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return err
	}
	if mode == store.RuleManual {
		return fmt.Errorf("%w: a passthrough channel's one follow is auto", store.ErrInvalid)
	}
	src, err := s.Store.ResolveSource(ctx, label)
	id, isUpstream := strings.CutPrefix(src, store.SourceUpstreamPrefix)
	switch {
	case errors.Is(err, store.ErrNoSource) || err == nil && !isUpstream:
		return fmt.Errorf("%w: %q is no upstream: a passthrough channel follows a duckdb-core upstream", store.ErrInvalid, label)
	case err != nil:
		return err
	}
	return s.Store.InTxLocks(ctx, []string{store.Shared(store.UpstreamLock(id)), lockKey(ch.ID)}, func(tx *store.Tx) error {
		c, err := tx.GetChannel(ctx, tenant, channel) // a deleting tenant's refuses (spec 0019)
		if err != nil {
			return err
		}
		if fs, err := tx.FollowsTx(ctx, c.ID); err != nil {
			return err
		} else if len(fs) > 0 {
			return fmt.Errorf("%w: a passthrough channel has exactly one follow, of its duckdb-core upstream: "+
				"removing the upstream, or the channel, ends it", store.ErrInvalid)
		}
		u, err := tx.GetUpstreamByID(ctx, id)
		if err != nil {
			return err
		}
		if err := store.PassthroughUpstream(u); err != nil {
			return err
		}
		if _, _, err := tx.SetFollow(ctx, c.ID, src, store.RuleAuto, a.String()); err != nil {
			return err
		}
		shown, err := tx.SourceLabel(ctx, src)
		if err != nil {
			return err
		}
		if err := tx.Event(ctx, c.TenantID, a.String(), "follow.set", "channel:"+c.Name,
			map[string]any{"source": shown, "mode": store.RuleAuto}); err != nil {
			return err
		}
		return tx.BumpReleaseVersion(ctx, c.ID)
	})
}

// RemoveFollow stops a channel following a source: nothing more is placed by it; what it placed
// stays, and the rules it wrote complete the versions they hold (mode follow acts as manual). A
// passthrough channel's follow is its upstream's: removing it is refused (spec 0053).
func (s *Service) RemoveFollow(ctx context.Context, a authz.Actor, tenant, channel, label string) error {
	ch, err := s.mayAdminChannel(ctx, a, tenant, channel)
	if err != nil {
		return err
	}
	src, err := s.Store.ResolveSource(ctx, label)
	if errors.Is(err, store.ErrNoSource) {
		return fmt.Errorf("%w: the channel does not follow %s", store.ErrNotFound, label)
	}
	if err != nil {
		return err
	}
	return s.Store.InTx(ctx, lockKey(ch.ID), func(tx *store.Tx) error {
		if ch.Kind == store.ChannelPassthrough {
			if mode, err := tx.FollowModeTx(ctx, ch.ID, src); err != nil || mode != store.RuleNone {
				if err == nil {
					err = fmt.Errorf("%w: a passthrough channel has exactly one follow, of its duckdb-core upstream: "+
						"removing the upstream, or the channel, ends it", store.ErrInvalid)
				}
				return err
			}
		}
		if err := tx.RemoveFollow(ctx, ch.ID, src); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("%w: the channel does not follow %s", store.ErrNotFound, label)
			}
			return err
		}
		shown, err := tx.SourceLabel(ctx, src)
		if err != nil {
			return err
		}
		if err := tx.Event(ctx, ch.TenantID, a.String(), "follow.clear", "channel:"+ch.Name, map[string]any{"source": shown}); err != nil {
			return err
		}
		return tx.BumpReleaseVersion(ctx, ch.ID) // serving asks the upstreams the channel follows (spec 0053 phase 4b)
	})
}

// followLook is what a follow's look reads once: the names its source has builds of, the channel's
// follows in their order (spec 0053: the first set first), and the labels of the sources it names
// (the follows', and those of the rules of the names looked at), a removed one marked Removed.
type followLook struct {
	tenant  store.Tenant
	channel store.Channel
	label   string
	labels  map[string]store.SourceName
	names   []string       // the names the follow's source has builds of
	order   map[string]int // a followed source → its follow's place in the order
	follows []store.Follow
	offered map[[2]string]bool // (source, name) a follow of the channel offers: a build of it the channel can serve
}

// FollowLoss is a name a follow does not take because another rule wins it (spec 0053's
// precedence): told once, as an event (follow.skip), when the follow's source brings a build of it
// the follow's last look did not see.
type FollowLoss struct {
	Name, Reason, Winner string
}

// PlaceFollow takes, for a follow, every name of its source the channel has no rule for (spec 0033):
// it writes the name's rule (mode follow) and places as its mode says (spec 0053: auto, or manual).
// Precedence (spec 0053): a rule of the name stays, whoever wrote it: a follow whose source it names
// leaves it as it is, and one whose source it does not name loses the name; a rule naming a removed
// source counts as none (spec 0053 phase 4d, the owner's); a name with no rule goes to the first set
// of the follows that offer it (a build of it the channel can serve), writing its rule. A follow
// takes any name (spec 0053 phase 5a-3: no grants check, publishers gone). It returns how many builds
// it placed and the first failure's text; a failure on one name does not stop the others. A name
// lost is told once as follow.skip (FollowLoss), when the source brought a build of it since the
// follow's last look.
func (s *Service) PlaceFollow(ctx context.Context, f store.DueFollow, renew func(context.Context) error) (int, string, error) {
	// a passthrough channel whose upstream does not fit it takes nothing, and its look is not
	// recorded: looked at again once it fits (P25, the coordinator's reviews of 5b-6), checked before
	// the look reads anything else
	ch, err := s.channelByID(ctx, f.ChannelID)
	if errors.Is(err, store.ErrNotFound) {
		return 0, "", nil // removed since it was listed
	}
	if err != nil {
		return 0, "", err
	}
	if unfit, err := s.unfitNow(ctx, ch); err != nil || unfit {
		if err == nil {
			err = errUnfit
		}
		return 0, "", err
	}
	sel, err := s.Store.ChannelSources(ctx, f.ChannelID)
	if err != nil {
		return 0, "", err
	}
	lk, ok, err := s.followLook(ctx, f, sel)
	if err != nil || !ok {
		return 0, "", err
	}
	names := lk.names
	fresh, err := s.Store.SourceNamesSince(ctx, lk.channel.PackageType, f.Source, f.CheckedAt.Add(placeSkew))
	if err != nil {
		return 0, "", err
	}
	var lost []FollowLoss
	placed, failure := 0, ""
	fail := func(name string, err error) {
		if failure == "" {
			failure = name + ": " + err.Error()
		}
	}
	for i, name := range names {
		if renew != nil && i%50 == 0 {
			if err := renew(ctx); err != nil {
				return placed, failure, err
			}
		}
		r, ruled := sel[name]
		start := s.Store.Now()
		res, taken, loss, err := s.followName(ctx, lk, f, name, r, ruled, renew)
		if errors.Is(err, errLeaseLost) {
			return placed, failure, err
		}
		if err != nil {
			fail(name, err)
			continue
		}
		if loss.Reason != "" {
			if f.CheckedAt.IsZero() || fresh[name] {
				lost = append(lost, loss)
			}
			continue
		}
		if !taken {
			continue
		}
		placed += res.placed
		if res.failure != "" {
			fail(name, errors.New(res.failure))
		}
		rule := store.DueRule{TenantID: f.TenantID, ChannelID: f.ChannelID, Name: name, Source: f.Source, Mode: store.RuleFollow,
			PackageType: lk.channel.PackageType}
		if err := s.Store.SetRuleChecked(ctx, rule, start, start.Add(-placeSkew), res.failure, res.due); err != nil {
			fail(name, err)
		}
	}
	for _, l := range lost {
		f := map[string]any{"source": lk.label, "name": l.Name, "reason": l.Reason, "winner": l.Winner}
		if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
			return tx.Event(ctx, lk.tenant.ID, placer.String(), "follow.skip", "channel:"+lk.channel.Name+"/ext:"+l.Name,
				typedEvent(f, lk.channel.PackageType))
		}); err != nil {
			fail(l.Name, err)
		}
	}
	return placed, failure, nil
}

// followName is a follow's look at one name its source has builds of (PlaceFollow's, and an
// arrival's, PlaceArrivals): the precedence (followWinner: loss, when another rule or follow wins
// it), then the name's follow rule written (takeName) and its builds placed by it (placeRule; taken,
// with that look's result). r is the channel's rule for the name (ruled: it has one); a rule of the
// follow's source places by itself, untaken.
func (s *Service) followName(ctx context.Context, lk followLook, f store.DueFollow, name string, r store.ChannelSource, ruled bool,
	renew func(context.Context) error) (res lookResult, taken bool, loss FollowLoss, err error) {
	// spec 0053 phase 4d (the owner's): a rule naming a removed source counts as none: the name goes
	// to the first follow set that offers it, whose rule replaces it (takeName); the removed source's
	// releases stay served until that source places its own (Snapshots.build)
	if ruled && store.Removed(lk.labels, r.Source) {
		ruled = false
	}
	loss, take := followWinner(lk, f, name, r, ruled)
	if loss.Reason != "" || !take {
		return lookResult{}, false, loss, nil // !take: nothing of it the channel can serve yet, taken when there is
	}
	if ruled && r.Source == f.Source {
		return lookResult{}, false, FollowLoss{}, nil // its rule places it (the follow's, or one an administrator set)
	}
	wrote, err := s.takeName(ctx, lk, f, name)
	if err != nil || !wrote {
		return lookResult{}, false, FollowLoss{}, err
	}
	rule := store.DueRule{TenantID: f.TenantID, ChannelID: f.ChannelID, Name: name, Source: f.Source, Mode: store.RuleFollow,
		PackageType: lk.channel.PackageType}
	res, err = s.placeRule(ctx, rule, renew)
	return res, true, FollowLoss{}, err
}

// followWinner applies spec 0053's precedence to a name a follow's source has builds of: the loss
// (its reason and the winning source) when another rule or follow wins it, and whether the follow
// takes it. r is the channel's rule for the name (ruled: it has one). A rule stays, whoever wrote it:
// one naming another source wins the name. A name with no rule goes to the first set of the
// channel's follows that offer it: whose source has a build of it the channel can serve (offers);
// a follow offering nothing of it takes nothing, and loses nothing, until it does.
func followWinner(lk followLook, f store.DueFollow, name string, r store.ChannelSource, ruled bool) (loss FollowLoss, take bool) {
	if ruled {
		if r.Source != f.Source {
			return FollowLoss{Name: name, Reason: "a rule of the channel names another source", Winner: store.Label(lk.labels, r.Source)}, false
		}
		return FollowLoss{}, true
	}
	if !lk.offered[[2]string{f.Source, name}] {
		return FollowLoss{}, false
	}
	for _, g := range lk.follows[:lk.order[f.Source]] {
		if lk.offered[[2]string{g.Source, name}] {
			return FollowLoss{Name: name, Reason: "a follow of the channel set before this one takes it", Winner: store.Label(lk.labels, g.Source)}, false
		}
	}
	return FollowLoss{}, true
}

// offered reads, in one statement, what the channel's follows offer (spec 0053): (source, name) with a
// build the channel can serve (one of its DuckDB versions, or a C API one of them accepts), checked,
// neither taken back nor purged for good, its body not blocked in the tenant: what the placement
// pass could place.
func (s *Service) offered(ctx context.Context, lk followLook, names ...string) (map[[2]string]bool, error) {
	capis, err := s.Store.ChannelCAPIs(ctx, lk.channel.ID)
	if err != nil {
		return nil, err
	}
	bs, err := s.Store.FollowOffers(ctx, lk.tenant.ID, lk.channel.PackageType, lk.channel.ID, names...)
	if err != nil {
		return nil, err
	}
	out := map[[2]string]bool{}
	for _, b := range bs {
		if servable(capis, b) == nil {
			out[[2]string{b.Source, b.Name}] = true
		}
	}
	return out, nil
}

// followLook reads what a follow's look needs, of the names given only (spec 0053 phase 4b: an
// arrival's look; none: every name), with the channel's rules of those names (sel: their sources'
// labels are read with the follows'); ok is false when the source is gone or the channel does not
// follow it any more.
func (s *Service) followLook(ctx context.Context, f store.DueFollow, sel map[string]store.ChannelSource, names ...string) (followLook, bool, error) {
	var lk followLook
	if mode, err := s.Store.FollowMode(ctx, f.ChannelID, f.Source); err != nil || mode == store.RuleNone {
		return lk, false, err
	}
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		lk.follows, err = tx.FollowsTx(ctx, f.ChannelID)
		return err
	}); err != nil {
		return lk, false, err
	}
	sources := []string{f.Source}
	for _, g := range lk.follows {
		sources = append(sources, g.Source)
	}
	for _, r := range sel {
		sources = append(sources, r.Source)
	}
	labels, err := s.Store.SourceLabelsOf(ctx, sources...)
	if err != nil {
		return lk, false, err
	}
	if store.Removed(labels, f.Source) {
		return lk, false, nil // a removed source's (its follows go with it: an upstream's removal, a tenant's deletion)
	}
	lk.label, lk.labels = labels[f.Source].Label, labels
	if lk.tenant, err = s.Store.GetTenantAnyByID(ctx, f.TenantID); err != nil {
		return lk, false, err
	}
	if lk.channel, err = s.channelByID(ctx, f.ChannelID); err != nil {
		return lk, false, err
	}
	if !pkgtype.Known(lk.channel.PackageType) {
		return lk, false, nil // spec 0034: a channel of a type this binary does not know places nothing
	}
	// spec 0034: a follow takes only its source's names of the channel's type
	vers, err := s.Store.SourceVersions(ctx, lk.channel.PackageType, []string{f.Source}, names)
	if err != nil {
		return lk, false, err
	}
	for k := range vers {
		lk.names = append(lk.names, k[1])
	}
	slices.Sort(lk.names)
	lk.order = map[string]int{}
	for i, g := range lk.follows {
		lk.order[g.Source] = i
	}
	if lk.offered, err = s.offered(ctx, lk, names...); err != nil {
		return lk, false, err
	}
	if _, ok := lk.order[f.Source]; !ok {
		return lk, false, nil // unfollowed meanwhile
	}
	return lk, true, nil
}

// takeName writes a name's follow rule under the channel lock, checking again that the channel
// still follows the source and the name is still free: no rule, or one naming a removed source (spec
// 0053: a rule stays; phase 4d, the owner's: a removed source's counts as none).
func (s *Service) takeName(ctx context.Context, lk followLook, f store.DueFollow, name string) (bool, error) {
	wrote := false
	err := s.Store.InTx(ctx, lockKey(f.ChannelID), func(tx *store.Tx) error {
		if mode, err := tx.FollowModeTx(ctx, f.ChannelID, f.Source); err != nil || mode == store.RuleNone {
			return err
		}
		before := ""
		if cur, had, err := tx.ChannelSourceOf(ctx, f.ChannelID, name); err != nil {
			return err
		} else if had {
			if live, err := tx.LiveSource(ctx, cur.Source); err != nil || live {
				return err
			}
			if before, err = tx.SourceLabel(ctx, cur.Source); err != nil {
				return err
			}
		}
		if _, err := tx.SetChannelRule(ctx, f.ChannelID, name, f.Source, store.RuleFollow, placer.String()); err != nil {
			return err
		}
		// what the channel serves of the name may change (spec 0053 phase 4d, post-PR review: the
		// source the rule replaced, or none), so its snapshot is renewed
		if err := tx.BumpReleaseVersion(ctx, f.ChannelID); err != nil {
			return err
		}
		wrote = true
		return tx.Event(ctx, f.TenantID, placer.String(), "source.set", "channel:"+lk.channel.Name+"/ext:"+name,
			map[string]any{"name": name, "source": lk.label, "before": before, "mode": store.RuleFollow})
	})
	return wrote, err
}
