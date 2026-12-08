package release

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"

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
	labels, err := s.Store.SourceLabels(ctx, ch.TenantID)
	if err != nil {
		return nil, err
	}
	out := make([]FollowView, 0, len(fs))
	for _, f := range fs {
		out = append(out, FollowView{Source: store.Label(labels, f.Source), Mode: f.Mode, SetBy: f.SetBy, SetAt: f.SetAt})
	}
	return out, nil
}

// Follow is one follow's view; a source the channel does not follow is not found.
func (s *Service) Follow(ctx context.Context, a authz.Actor, tenant, channel, label string) (FollowView, error) {
	vs, err := s.Follows(ctx, a, tenant, channel)
	if err != nil {
		return FollowView{}, err
	}
	for _, v := range vs {
		if v.Source == label {
			return v, nil
		}
	}
	return FollowView{}, fmt.Errorf("%w: the channel does not follow %s", store.ErrNotFound, label)
}

// SetFollow makes a signed channel follow a source of the tenant (an upstream or a publisher; never
// the tenant's own, which is everyone who may publish in it), in a mode (spec 0053: auto, the
// default, places each new version of the source's names; manual takes the names and leaves their
// versions to an administrator; "" keeps a follow's mode). The placement pass takes its names. A
// new follow of an upstream takes over the channel's rules of the names it lists that name a removed
// upstream (Succeed). A passthrough channel's one follow is followPassthrough's.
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
	if label == store.SourceTenant {
		return FollowView{}, fmt.Errorf("%w: the tenant's own source is everyone who may publish in it: it is not followed", store.ErrInvalid)
	}
	src, err := s.Store.ResolveSource(ctx, ch.TenantID, label)
	if errors.Is(err, store.ErrNoSource) {
		return FollowView{}, fmt.Errorf("%w: %q is not a source of the tenant (upstream:<an upstream>, publisher:<a publisher>)", store.ErrInvalid, label)
	}
	if err != nil {
		return FollowView{}, err
	}
	if err := s.sourceOfType(ctx, ch, src, label); err != nil {
		return FollowView{}, err
	}
	locks := []string{lockKey(ch.ID)}
	upstreamID, isUpstream := strings.CutPrefix(src, store.SourceUpstreamPrefix)
	if isUpstream { // its succession takes the tenant's upstream lock first, as a placement does
		locks = []string{store.TenantUpstreamLock(ch.TenantID), lockKey(ch.ID)}
	}
	if err := s.Store.InTxLocks(ctx, locks, func(tx *store.Tx) error {
		c, err := tx.GetChannel(ctx, tenant, channel) // a deleting tenant's refuses (spec 0019)
		if err != nil {
			return err
		}
		created, before, err := tx.SetFollow(ctx, c.ID, src, mode, a.String())
		if err != nil || !created && (mode == store.RuleNone || mode == before) {
			return err
		}
		f := map[string]any{"source": label, "mode": cmp.Or(mode, store.RuleAuto)}
		if !created {
			f["before"] = before
		}
		if err := tx.Event(ctx, c.TenantID, a.String(), "follow.set", "channel:"+c.Name, f); err != nil {
			return err
		}
		if created && isUpstream {
			u, err := tx.GetUpstreamByID(ctx, upstreamID)
			if err != nil {
				return err
			}
			if _, err := Succeed(ctx, tx, a, c, src, ListedNames(u)); err != nil {
				return err
			}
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
// (store.PassthroughUpstream), under the tenant's upstream lock a change of the upstream takes: its
// one follow, auto. The channel's rules of names the upstream lists that name a removed upstream
// become its (mode follow), with the removed one's releases (Succeed). A channel that follows an
// upstream already is refused: its follow is never changed.
func (s *Service) followPassthrough(ctx context.Context, a authz.Actor, ch store.Channel, tenant, channel, label, mode string) error {
	// choosing a passthrough channel's upstream is a tenant administrator's, as at its creation
	// (spec 0053 phase 4c, review): never its channel's administrators alone
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return err
	}
	if mode == store.RuleManual {
		return fmt.Errorf("%w: a passthrough channel's one follow is auto", store.ErrInvalid)
	}
	src, err := s.Store.ResolveSource(ctx, ch.TenantID, label)
	id, isUpstream := strings.CutPrefix(src, store.SourceUpstreamPrefix)
	switch {
	case errors.Is(err, store.ErrNoSource) || err == nil && !isUpstream:
		return fmt.Errorf("%w: %q is not an upstream of the tenant: a passthrough channel follows a duckdb-core upstream", store.ErrInvalid, label)
	case err != nil:
		return err
	}
	return s.Store.InTxLocks(ctx, []string{store.TenantUpstreamLock(ch.TenantID), lockKey(ch.ID)}, func(tx *store.Tx) error {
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
		if err := tx.Event(ctx, c.TenantID, a.String(), "follow.set", "channel:"+c.Name,
			map[string]any{"source": label, "mode": store.RuleAuto}); err != nil {
			return err
		}
		if _, err := Succeed(ctx, tx, a, c, src, ListedNames(u)); err != nil {
			return err
		}
		return tx.BumpReleaseVersion(ctx, c.ID)
	})
}

// ListedNames are the names an upstream lists or discovered (spec 0039), "*" not one: those whose
// rules naming a removed upstream it takes over (Succeed).
func ListedNames(u store.Upstream) []string {
	var out []string
	for _, e := range u.Names() {
		if e.Name != "*" {
			out = append(out, e.Name)
		}
	}
	return out
}

// Succeed makes a channel's rules of names that name a removed upstream the rules of src, an
// upstream the channel follows (spec 0031's succession, until spec 0053 phase 5a; phase 4d: in each
// channel that follows it, an upstream having no home channel): each rule's mode kept (an
// administrator's auto or manual), but in a passthrough channel, whose rules are its follow's (mode
// follow), with the removed one's releases, yanks and purged slots of the name (TakeReleases). Each
// is a source.set. The caller holds the tenant's upstream lock and the channel's, and renews the
// channel's snapshot; it reports whether a rule changed.
func Succeed(ctx context.Context, tx *store.Tx, a authz.Actor, c store.Channel, src string, names []string) (bool, error) {
	label, err := tx.SourceLabel(ctx, src)
	if err != nil {
		return false, err
	}
	changed := false
	for _, name := range names {
		r, ok, err := tx.ChannelSourceOf(ctx, c.ID, name)
		if err != nil {
			return changed, err
		}
		if !ok || r.Source == src {
			continue
		}
		if removed, err := tx.UpstreamRemoved(ctx, r.Source); err != nil {
			return changed, err
		} else if !removed {
			continue // another live source's rule wins over the follow (spec 0053's precedence)
		}
		before, err := tx.SourceLabel(ctx, r.Source)
		if err != nil {
			return changed, err
		}
		mode := r.Mode
		if c.Kind == store.ChannelPassthrough {
			mode = store.RuleFollow
		}
		if _, err := tx.SetChannelRule(ctx, c.ID, name, src, mode, a.String()); err != nil {
			return changed, err
		}
		if _, err := tx.TakeReleases(ctx, c.ID, name, r.Source, src); err != nil {
			return changed, err
		}
		changed = true
		if err := tx.Event(ctx, c.TenantID, a.String(), "source.set", "channel:"+c.Name+"/ext:"+name,
			map[string]any{"name": name, "source": label, "before": before, "arrival": false, "mode": mode}); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

// SucceedInFollowers is Succeed in every channel that follows an upstream (src), each in its own
// transaction under the tenant's upstream lock and the channel's: names the upstream took after its
// follows were set (an entry added, a name its "*" discovered). A channel that stopped following it
// meanwhile is left alone.
func (s *Service) SucceedInFollowers(ctx context.Context, a authz.Actor, tenantID, src string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	var chs []store.Channel
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		chs, err = tx.Followers(ctx, src)
		return err
	}); err != nil {
		return err
	}
	for _, c := range chs {
		if err := s.Store.InTxLocks(ctx, []string{store.TenantUpstreamLock(tenantID), lockKey(c.ID)}, func(tx *store.Tx) error {
			if mode, err := tx.FollowModeTx(ctx, c.ID, src); err != nil || mode == store.RuleNone {
				return err
			}
			changed, err := Succeed(ctx, tx, a, c, src, names)
			if err != nil || !changed {
				return err
			}
			return tx.BumpReleaseVersion(ctx, c.ID)
		}); err != nil {
			return err
		}
	}
	return nil
}

// RemoveFollow stops a channel following a source: nothing more is placed by it; what it placed
// stays, and the rules it wrote complete the versions they hold (mode follow acts as manual). A
// passthrough channel's follow is its upstream's: removing it is refused (spec 0053).
func (s *Service) RemoveFollow(ctx context.Context, a authz.Actor, tenant, channel, label string) error {
	ch, err := s.mayAdminChannel(ctx, a, tenant, channel)
	if err != nil {
		return err
	}
	src, err := s.Store.ResolveSource(ctx, ch.TenantID, label)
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
		if err := tx.Event(ctx, ch.TenantID, a.String(), "follow.clear", "channel:"+ch.Name, map[string]any{"source": label}); err != nil {
			return err
		}
		return tx.BumpReleaseVersion(ctx, ch.ID) // serving asks the upstreams the channel follows (spec 0053 phase 4b)
	})
}

// followLook is what a follow's look reads once: the tenant's catalogue names by live source, the
// channel's follows in their order (spec 0053: the first set first), their labels, and how to ask a
// followed publisher's grants.
type followLook struct {
	tenant  store.Tenant
	channel store.Channel
	label   string
	labels  map[string]string
	byName  map[string][]string // name → the live sources with builds of it
	order   map[string]int      // a followed source → its follow's place in the order
	follows []store.Follow
	offered map[[2]string]bool // (source, name) a follow of the channel offers: a build of it the channel can serve
}

// FollowLoss is a name a follow does not take because another rule wins it (spec 0053's
// precedence), or because its publisher may not publish it in the channel (Winner ""): told once, as
// an event (follow.skip), when the follow's source brings a build of it the follow's last look did
// not see.
type FollowLoss struct {
	Name, Reason, Winner string
}

// PlaceFollow takes, for a follow, every name of its source the channel has no rule for (spec 0033):
// it writes the name's rule (mode follow) and places as its mode says (spec 0053: auto, or manual).
// Precedence (spec 0053): a rule of the name stays, whoever wrote it: a follow whose source it names
// leaves it as it is, and one whose source it does not name loses the name, unless it names a removed
// upstream (taken over, takeRemoved); a name with no rule goes to the first set of the follows that
// offer it (a build of it the channel can serve), writing its rule. A follow takes any name; for a
// publisher, only one it may publish in the channel (spec 0033's grants check, until spec 0053 phase
// 5a). It returns how many builds it placed and the first failure's text; a failure on one name does
// not stop the others. A name lost or skipped is told once as follow.skip (FollowLoss), when the
// source brought a build of it since the follow's last look.
func (s *Service) PlaceFollow(ctx context.Context, f store.DueFollow, renew func(context.Context) error) (int, string, error) {
	lk, ok, err := s.followLook(ctx, f)
	if err != nil || !ok {
		return 0, "", err
	}
	names := []string{}
	for n, srcs := range lk.byName {
		if slices.Contains(srcs, f.Source) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	sel, err := s.Store.ChannelSources(ctx, f.ChannelID)
	if err != nil {
		return 0, "", err
	}
	fresh, err := s.Store.SourceNamesSince(ctx, f.TenantID, lk.channel.PackageType, f.Source, f.CheckedAt.Add(placeSkew))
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
		res, taken, loss, skip, err := s.followName(ctx, lk, f, name, r, ruled, renew)
		if errors.Is(err, errLeaseLost) {
			return placed, failure, err
		}
		if err != nil {
			fail(name, err)
			continue
		}
		if skip != "" {
			loss = FollowLoss{Name: name, Reason: skip}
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
		f := map[string]any{"source": lk.label, "name": l.Name, "reason": l.Reason}
		if l.Winner != "" {
			f["winner"] = l.Winner
		}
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
// it), a publisher's grants check (skip, its reason), then the name's follow rule written (takeName)
// and its builds placed by it (placeRule; taken, with that look's result). r is the channel's rule
// for the name (ruled: it has one); a rule of the follow's source places by itself, untaken.
func (s *Service) followName(ctx context.Context, lk followLook, f store.DueFollow, name string, r store.ChannelSource, ruled bool,
	renew func(context.Context) error) (res lookResult, taken bool, loss FollowLoss, skip string, err error) {
	// spec 0053 phase 4c (post-PR review; phase 4d: in every channel, an upstream having no home
	// channel to succeed in): a follow of an upstream takes over a rule naming a removed upstream when
	// it takes the name, with the removed one's releases (spec 0031's succession); then places it by
	// that rule
	if _, live := lk.labels[r.Source]; ruled && !live && strings.HasPrefix(r.Source, store.SourceUpstreamPrefix) &&
		strings.HasPrefix(f.Source, store.SourceUpstreamPrefix) {
		mode, err := s.takeRemoved(ctx, lk, f, name, r.Source)
		if err != nil {
			return lookResult{}, false, FollowLoss{}, "", err
		}
		if mode != store.RuleNone {
			rule := store.DueRule{TenantID: f.TenantID, ChannelID: f.ChannelID, Name: name, Source: f.Source, Mode: mode,
				PackageType: lk.channel.PackageType}
			res, err = s.placeRule(ctx, rule, renew)
			return res, true, FollowLoss{}, "", err
		}
	}
	loss, take, err := s.followWinner(ctx, lk, f, name, r, ruled)
	if err != nil || loss.Reason != "" || !take {
		return lookResult{}, false, loss, "", err // !take: nothing of it the channel can serve yet, taken when there is
	}
	if ruled && r.Source == f.Source {
		return lookResult{}, false, FollowLoss{}, "", nil // its rule places it (the follow's, or one an administrator set)
	}
	if skip, err = s.followLimit(ctx, lk, f.Source, name); err != nil || skip != "" {
		return lookResult{}, false, FollowLoss{}, skip, err
	}
	wrote, err := s.takeName(ctx, lk, f, name)
	if err != nil || !wrote {
		return lookResult{}, false, FollowLoss{}, "", err
	}
	rule := store.DueRule{TenantID: f.TenantID, ChannelID: f.ChannelID, Name: name, Source: f.Source, Mode: store.RuleFollow,
		PackageType: lk.channel.PackageType}
	res, err = s.placeRule(ctx, rule, renew)
	return res, true, FollowLoss{}, "", err
}

// followWinner applies spec 0053's precedence to a name a follow's source has builds of: the loss
// (its reason and the winning source) when another rule or follow wins it, and whether the follow
// takes it. r is the channel's rule for the name (ruled: it has one). A rule stays, whoever wrote it:
// one naming another source wins the name. A name with no rule goes to the first set of the
// channel's follows that offer it: whose source has a build of it the channel can serve (offers);
// a follow offering nothing of it takes nothing, and loses nothing, until it does.
func (s *Service) followWinner(ctx context.Context, lk followLook, f store.DueFollow, name string, r store.ChannelSource,
	ruled bool) (loss FollowLoss, take bool, err error) {
	if ruled {
		if r.Source != f.Source {
			return FollowLoss{Name: name, Reason: "a rule of the channel names another source", Winner: store.Label(lk.labels, r.Source)}, false, nil
		}
		return FollowLoss{}, true, nil
	}
	if !lk.offered[[2]string{f.Source, name}] {
		return FollowLoss{}, false, nil
	}
	for _, g := range lk.follows[:lk.order[f.Source]] {
		if !lk.offered[[2]string{g.Source, name}] {
			continue
		}
		if reason, err := s.followLimit(ctx, lk, g.Source, name); err != nil {
			return FollowLoss{}, false, err
		} else if reason == "" {
			return FollowLoss{Name: name, Reason: "a follow of the channel set before this one takes it", Winner: store.Label(lk.labels, g.Source)},
				false, nil
		}
	}
	return FollowLoss{}, true, nil
}

// offered reads, in one statement, what the channel's follows offer (spec 0053): (source, name) with a
// build the channel can serve (one of its DuckDB versions, or a C API one of them accepts), checked,
// neither withdrawn nor revoked nor purged for good, its body blocked neither in the tenant nor by its
// upstream: what the placement pass could place.
func (s *Service) offered(ctx context.Context, lk followLook, names ...string) (map[[2]string]bool, error) {
	capis, err := s.Store.ChannelCAPIs(ctx, lk.channel.ID)
	if err != nil {
		return nil, err
	}
	var upstreams []string
	for _, f := range lk.follows {
		if id, ok := strings.CutPrefix(f.Source, store.SourceUpstreamPrefix); ok {
			upstreams = append(upstreams, id)
		}
	}
	bs, err := s.Store.FollowOffers(ctx, lk.tenant.ID, lk.channel.PackageType, lk.channel.ID, upstreams, names...)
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
// arrival's look; none: every name); ok is false when the source is gone or the channel does not
// follow it any more.
func (s *Service) followLook(ctx context.Context, f store.DueFollow, names ...string) (followLook, bool, error) {
	var lk followLook
	if mode, err := s.Store.FollowMode(ctx, f.ChannelID, f.Source); err != nil || mode == store.RuleNone {
		return lk, false, err
	}
	labels, err := s.Store.SourceLabels(ctx, f.TenantID)
	if err != nil {
		return lk, false, err
	}
	if _, ok := labels[f.Source]; !ok {
		return lk, false, nil // a removed source's (its follows go with it)
	}
	lk.label, lk.labels = labels[f.Source], labels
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
	vers, err := s.Store.SourceVersions(ctx, f.TenantID, lk.channel.PackageType, names...)
	if err != nil {
		return lk, false, err
	}
	lk.byName = map[string][]string{}
	for k := range vers {
		if _, live := labels[k[0]]; live { // a removed source's builds offer nothing
			lk.byName[k[1]] = append(lk.byName[k[1]], k[0])
		}
	}
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		lk.follows, err = tx.FollowsTx(ctx, f.ChannelID)
		return err
	}); err != nil {
		return lk, false, err
	}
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

// followLimit says why a follow of source does not take a name ("" when it does): for a publisher, a
// name it may not publish in the channel (spec 0033: a follow is consent to a source, not to every
// grant anyone gives it; spec 0053 phase 5a removes it with publishers as rows).
func (s *Service) followLimit(ctx context.Context, lk followLook, source, name string) (string, error) {
	id, ok := strings.CutPrefix(source, store.SourcePublisherPrefix)
	if !ok {
		return "", nil
	}
	a := authz.Actor{Kind: authz.ActorPublisher, ID: lk.tenant.Name + "/" + strings.TrimPrefix(store.Label(lk.labels, source), store.SourcePublisherPrefix),
		Tenant: lk.tenant.Name, Principals: auth.Principals{auth.PublisherKey(id): true}}
	err := s.Authz.Allow(ctx, a, authz.VerbPublish, authz.Resource{Tenant: lk.tenant.Name, Channel: lk.channel.Name, Package: name})
	switch {
	case errors.Is(err, authz.ErrDenied):
		return "the publisher may not publish it in the channel: a rule naming it takes it", nil
	case err != nil:
		return "", err
	}
	return "", nil
}

// takeRemoved is Succeed of one name at a follow's look (spec 0053 phase 4c, review; phase 4d: in
// every channel): under the tenant's upstream lock and the channel's, checking again that the channel
// still follows the source and the rule still names the removed upstream. It answers the rule's
// mode, RuleNone when it took nothing.
func (s *Service) takeRemoved(ctx context.Context, lk followLook, f store.DueFollow, name, removed string) (string, error) {
	took := store.RuleNone
	err := s.Store.InTxLocks(ctx, []string{store.TenantUpstreamLock(f.TenantID), lockKey(f.ChannelID)}, func(tx *store.Tx) error {
		if mode, err := tx.FollowModeTx(ctx, f.ChannelID, f.Source); err != nil || mode == store.RuleNone {
			return err
		}
		if cur, had, err := tx.ChannelSourceOf(ctx, f.ChannelID, name); err != nil || !had || cur.Source != removed {
			return err
		}
		changed, err := Succeed(ctx, tx, placer, lk.channel, f.Source, []string{name})
		if err != nil || !changed {
			return err
		}
		cur, _, err := tx.ChannelSourceOf(ctx, f.ChannelID, name)
		if err != nil {
			return err
		}
		took = cur.Mode
		return tx.BumpReleaseVersion(ctx, f.ChannelID)
	})
	if err != nil {
		return store.RuleNone, err
	}
	return took, nil
}

// takeName writes a name's follow rule under the channel lock, checking again that the channel
// still follows the source and the name is still free: no rule (spec 0053: a rule stays; nothing but
// a removed upstream's is taken over, takeRemoved).
func (s *Service) takeName(ctx context.Context, lk followLook, f store.DueFollow, name string) (bool, error) {
	wrote := false
	err := s.Store.InTx(ctx, lockKey(f.ChannelID), func(tx *store.Tx) error {
		if mode, err := tx.FollowModeTx(ctx, f.ChannelID, f.Source); err != nil || mode == store.RuleNone {
			return err
		}
		if _, had, err := tx.ChannelSourceOf(ctx, f.ChannelID, name); err != nil || had {
			return err
		}
		if _, err := tx.SetChannelRule(ctx, f.ChannelID, name, f.Source, store.RuleFollow, placer.String()); err != nil {
			return err
		}
		wrote = true
		return tx.Event(ctx, f.TenantID, placer.String(), "source.set", "channel:"+lk.channel.Name+"/ext:"+name,
			map[string]any{"name": name, "source": lk.label, "before": "", "arrival": true, "mode": store.RuleFollow})
	})
	return wrote, err
}
