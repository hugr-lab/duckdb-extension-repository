package release

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-1: take-backs (spec 0033 phase B's withdrawals before). A source's version is
// taken back by its tenant's administrators (its own source) or a server administrator (any
// source): a row for each build of it and one for the version (store.Tx.TakeBack), so it is served
// and placed nowhere and never arrives again; only a server administrator lifts it. The take-back's
// act is told in the source's tenant and at the server; the other tenants whose channels hold its
// builds are told after the commit (fanOut, at least once), the placement pass's sweep finishing
// what a crash left.

// takeBackActor is the actor of a take-back's events in the other tenants holding its builds.
var takeBackActor = authz.Actor{Kind: authz.ActorSystem, ID: "take-back"}

// fanOutGrace is how long the placement pass leaves a take-back's own fan-out before writing the
// other tenants' events of its rows itself (a crash between the commit and the fan-out), and the
// least time between two tellings of a version's new reasons (post-PR review of 5b-1).
const fanOutGrace = 10 * time.Second

// TakeBack is what a take-back did: the source as the caller names it, the version, the reason that
// stands, the rows it wrote or gave the new reason, the builds it marked, and whether the version
// was taken back already.
type TakeBack struct {
	Source, PackageType, Name, Version, Reason string
	Rows                                       []store.TakenBack
	Builds                                     []store.Build
	Already                                    bool
	lastTold                                   time.Time // store.TakeBackResult.LastTold
}

// serverWritten reports whether a take-back's actor is the server's (a server administrator's, or
// the CLI's OS actor): a take-back the server wrote stays the server's (spec 0053 phase 5b-1, the
// owner's; post-PR review): the source's tenant does not take it back again over it.
func serverWritten(by string) bool {
	kind, _, _ := strings.Cut(by, ":")
	return kind == string(authz.ActorServer) || kind == string(authz.ActorOS)
}

// maskedBy is who took back or lifted, as the source's tenant reads it in its events (spec 0053 phase
// 5b-1, the post-PR review): a server administrator's or the CLI's actor masked (audit.MaskActor,
// "server"), as everything else a tenant reads shows it; the server's copy keeps it.
func maskedBy(a authz.Actor) string {
	shown, _ := audit.MaskActor(a.String())
	return shown
}

// Lift is what a lift did: the rows it deleted and the builds it unmarked.
type Lift struct {
	Source, PackageType, Name, Version string
	Rows                               []store.TakenBack
	Builds                             []store.Build
}

// TakenBackRow is a take-back's row with its source as the caller names it.
type TakenBackRow struct {
	store.TakenBack
	Label string
}

// takeBackScope is who acts on which source: a tenant's route (its own source) or the server's.
type takeBackScope struct {
	source string // the stored form
	owner  string // the tenant the source is attributed to (sources.tenant_id until 5b)
	label  string // as the caller names it
	tenant bool   // a tenant's route
}

// locks are the source's locks: its tenant's upstream lock (every release into its signed channels
// takes it), then the lock every intake of the source takes (the tenant's auth lock for its own
// source, the upstream's for an upstream's).
func (sc takeBackScope) locks() []string {
	var out []string
	if sc.owner != "" {
		out = append(out, store.TenantUpstreamLock(sc.owner))
	}
	if id, ok := strings.CutPrefix(sc.source, store.SourceUpstreamPrefix); ok {
		return append(out, store.UpstreamLock(id))
	}
	return append(out, store.PublisherAuthLock(sc.owner))
}

// scope authorises a take-back's act or read and resolves its source: on a tenant's route (tenant
// set) admin on the tenant (a tenant administrator's, never an extension administrator's, whatever
// the route names), the tenant's own source, named tenant:<its name>; on the server's a server
// administrator, source named tenant:<name>, upstream:<name> or upstream-id:<id> (store.ServerSource;
// spec 0053 phase 5b-5), its label the server's naming (store.ServerLabel).
func (s *Service) scope(ctx context.Context, a authz.Actor, tenant, source string) (takeBackScope, error) {
	if tenant == "" {
		if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
			return takeBackScope{}, err
		}
		src, owner, err := s.Store.ServerSource(ctx, source)
		if errors.Is(err, store.ErrNoSource) { // spec 0053 phase 5b-1: the answer hints the forms
			return takeBackScope{}, fmt.Errorf("%w: %w: %q (a tenant's is tenant:<name>, an upstream's upstream:<name>, a removed "+
				"upstream's upstream-id:<id>)", store.ErrNotFound, store.ErrNoSource, source)
		}
		if err != nil {
			return takeBackScope{}, err
		}
		label, err := s.Store.ServerLabel(ctx, src)
		if err != nil {
			return takeBackScope{}, err
		}
		return takeBackScope{source: src, owner: owner, label: label}, nil
	}
	if source != "" {
		return takeBackScope{}, fmt.Errorf("%w: a tenant takes back its own source only", store.ErrInvalid)
	}
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return takeBackScope{}, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return takeBackScope{}, err
	}
	return takeBackScope{source: store.TenantSource(t.ID), owner: t.ID, label: store.SourceTenantPrefix + t.Name, tenant: true}, nil
}

// inSourceTx runs fn under the source's locks: on a tenant's route in a transaction of the writable
// tenant (spec 0019); on the server's in any, writable telling whether the source's tenant still is
// (a deleted tenant's builds stay in the catalogue: the server takes them back, told at the server
// only).
func (s *Service) inSourceTx(ctx context.Context, sc takeBackScope, fn func(tx *store.Tx, writable bool) error) error {
	return s.inSourceTxLocks(ctx, sc, sc.locks(), fn)
}

// inSourceTxLocks is inSourceTx under the locks given (the source's, then others: spec 0053 phase
// 5b-1, a purge's channels).
func (s *Service) inSourceTxLocks(ctx context.Context, sc takeBackScope, locks []string, fn func(tx *store.Tx, writable bool) error) error {
	if sc.tenant {
		return s.Store.InTenantTx(ctx, sc.owner, locks, func(tx *store.Tx) error { return fn(tx, true) })
	}
	return s.Store.InTxLocks(ctx, locks, func(tx *store.Tx) error {
		writable := sc.owner != ""
		if writable {
			switch err := tx.WritableTenant(ctx, sc.owner, false); {
			case errors.Is(err, store.ErrDeleting), errors.Is(err, store.ErrNotFound):
				writable = false
			case err != nil:
				return err
			}
		}
		return fn(tx, writable)
	})
}

func (s *Service) takeBackArgs(packageType, name, version string) (string, error) {
	if packageType == "" {
		packageType = pkgtype.Default
	}
	if !pkgtype.Known(packageType) {
		return "", fmt.Errorf("%w: package type %q", store.ErrInvalid, packageType)
	}
	if err := ValidExtVersion(version); err != nil { // the builds' grammar (spec 0008)
		return "", err
	}
	return packageType, ValidName(name)
}

func rowIDs(rows []store.TakenBack) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

func buildIDs(bs []store.Build) []string {
	out := make([]string, len(bs))
	for i, b := range bs {
		out[i] = b.ID
	}
	return out
}

// TakeBack takes back a version of a name from a source, with a reason (spec 0053 phase 5b-1). On a
// tenant's route (tenant set, source "") its administrators take back its own source's, a version
// of which the source holds a build (a purged build's tombstone included; none is not found); on the
// server's (tenant "") a server administrator any source's, named tenant:<name>, upstream:<name> or
// upstream-id:<id>, a version that has not arrived too. In one transaction under the source's locks, a row is written
// for each build of the version and one for the version (none arrives again), the builds are
// marked, and every channel of any tenant holding a release of them gets its release version
// bumped: such a release is served nowhere from then on and never made active again. The act is
// told in the source's tenant and at the server (catalogue.withdrawn), and, after the commit, to
// every other tenant whose channels hold the builds (without who took it back). A version taken back
// already (Already) is taken back again: its rows take the new actor and reason, the channels
// holding its builds are bumped, the source's tenant and the server are told, and the other tenants
// are told again only when the reason changed, at most once per fanOutGrace (a second telling
// within it is the sweep's); the same reason by the same actor changes nothing. On a tenant's route
// a version the server took back (a server administrator or the CLI) stays as the server wrote it:
// the answer is Already, with the server's reason. Only a server administrator lifts a take-back.
func (s *Service) TakeBack(ctx context.Context, a authz.Actor, tenant, source, packageType, name, version, reason string) (TakeBack, error) {
	packageType, err := s.takeBackArgs(packageType, name, version)
	if err != nil {
		return TakeBack{}, err
	}
	sc, err := s.scope(ctx, a, tenant, source)
	if err != nil {
		return TakeBack{}, err
	}
	shown, err := s.Store.SourceLabel(ctx, sc.source) // as events name it
	if err != nil {
		return TakeBack{}, err
	}
	var out TakeBack
	err = s.inSourceTx(ctx, sc, func(tx *store.Tx, writable bool) error {
		var err error
		out, err = takeBackTx(ctx, tx, a, sc, shown, writable, packageType, name, version, reason)
		return err
	})
	if err != nil {
		return TakeBack{}, err
	}
	var fresh []store.TakenBack
	for _, r := range out.Rows {
		if r.FannedAt.IsZero() {
			fresh = append(fresh, r)
		}
	}
	// the take-back is made: the other tenants' events are told now, or, when that fails, by the
	// placement pass's sweep (fanOutPending), which finds the rows not marked fanned; a new reason
	// told (or due) within the grace waits for the sweep, which tells it once the rows are quiet for
	// the grace (their taken_at the second take-back's): at most once per grace
	recent := !out.lastTold.IsZero() && s.Store.Now().Sub(out.lastTold) < fanOutGrace
	if len(fresh) > 0 && !recent && s.fanOut(ctx, fresh) == nil {
		now := s.Store.Now()
		for i := range out.Rows {
			if out.Rows[i].FannedAt.IsZero() {
				out.Rows[i].FannedAt = now
			}
		}
	}
	return out, nil
}

// takeBackTx is a take-back's step in the caller's transaction (spec 0053 phase 5b-1), under the
// source's locks: the rows, the marks and the bumps (store.Tx.TakeBack), and the act told in the
// source's tenant (when it is writable) and at the server. shown is the source as events name it.
func takeBackTx(ctx context.Context, tx *store.Tx, a authz.Actor, sc takeBackScope, shown string, writable bool,
	packageType, name, version, reason string) (TakeBack, error) {
	out := TakeBack{Source: sc.label, PackageType: packageType, Name: name, Version: version, Reason: reason}
	if sc.tenant {
		// a take-back the server wrote stays the server's: the tenant's answer is that the version is
		// taken back already, with the reason that stands (post-PR review of 5b-1)
		row, ok, err := tx.VersionTakeBack(ctx, sc.source, packageType, name, version)
		if err != nil {
			return out, err
		}
		if ok && serverWritten(row.By) {
			out.Already, out.Reason = true, row.Reason
			return out, nil
		}
	}
	res, err := tx.TakeBack(ctx, sc.source, packageType, name, version, reason, a.String(), sc.tenant)
	if err != nil {
		return out, err
	}
	out.Rows, out.Builds, out.Already, out.lastTold = res.Rows, res.Builds, res.Already, res.LastTold
	if len(res.Rows) == 0 && len(res.Builds) == 0 {
		return out, nil // taken back already, with this reason by this actor
	}
	f := func(by string, channels int) map[string]any {
		m := map[string]any{"source": shown, "name": name, "version": version, "reason": reason, "by": by,
			"builds": buildIDs(res.Builds), "rows": rowIDs(res.Rows), "channels": channels}
		if res.Already {
			m["already"] = true
		}
		return typedEvent(m, packageType)
	}
	if writable {
		// spec 0053 phase 5b-5 (the coordinator's review): the source's tenant counts its own channels;
		// the server's copy, every one
		if err := tx.Event(ctx, sc.owner, a.String(), "catalogue.withdrawn", "ext:"+name, f(maskedBy(a), channelsOf(res.Holding, sc.owner))); err != nil {
			return out, err
		}
	}
	return out, tx.Event(ctx, "", a.String(), "catalogue.withdrawn", "ext:"+name, f(a.String(), res.Channels))
}

// channelsOf counts the distinct channels of a tenant among those holding releases.
func channelsOf(holding []store.HoldingRelease, tenantID string) int {
	chs := map[string]bool{}
	for _, h := range holding {
		if h.TenantID == tenantID {
			chs[h.ChannelID] = true
		}
	}
	return len(chs)
}

// KeyTakeBackReason is the reason of a take-back by a publisher key's removal (spec 0053 phase 5b-1):
// the reason is served with the mark wherever it is shown, so it names no key (the key's fingerprint
// is in publisher.key.remove, which its tenant and the server read).
const KeyTakeBackReason = "its publisher key was removed"

// TakeBackKey takes back, in the caller's transaction, every version of a tenant's own source that
// has a build a publisher key published at or after since (spec 0053 phase 5b-1: a key's removal
// with take_back_since covers a stolen key), each wholly as its administrators take back a version
// (a row for each build and the version's), with the reason KeyTakeBackReason. The caller authorised
// it (a tenant administrator removing the key) and holds the source's locks
// (store.TenantUpstreamLock, then store.PublisherAuthLock) in a transaction of the writable tenant;
// after its commit it gives the rows to FanOut. It answers the versions it took back; one taken
// back already keeps its reason (an administrator's, more telling than the key's) and is left out.
func TakeBackKey(ctx context.Context, tx *store.Tx, a authz.Actor, t store.Tenant, keyID string, since time.Time) ([]TakeBack, error) {
	sc := takeBackScope{source: store.TenantSource(t.ID), owner: t.ID, label: store.SourceTenantPrefix + t.Name, tenant: true}
	versions, err := tx.KeyVersions(ctx, sc.source, keyID, since)
	if err != nil {
		return nil, err
	}
	var out []TakeBack
	for _, v := range versions {
		if taken, err := tx.VersionTakenBack(ctx, sc.source, v.PackageType, v.Name, v.Version); err != nil {
			return nil, err
		} else if taken {
			continue
		}
		tb, err := takeBackTx(ctx, tx, a, sc, sc.label, true, v.PackageType, v.Name, v.Version, KeyTakeBackReason)
		if err != nil {
			return nil, err
		}
		out = append(out, tb)
	}
	return out, nil
}

// fanOut is FanOut, after the tests' hook.
func (s *Service) fanOut(ctx context.Context, rows []store.TakenBack) error {
	if len(rows) == 0 {
		return nil
	}
	if s.beforeFanOut != nil {
		if err := s.beforeFanOut(); err != nil {
			return err
		}
	}
	return FanOut(ctx, s.Store, rows)
}

// FanOut tells every tenant other than a source's whose channels hold releases of the builds the
// rows take back (catalogue.withdrawn, with the reason but not who took it back: spec 0053 phase
// 5b-1), once per version and tenant, then marks the rows fanned. A tenant being deleted is skipped.
// A take-back calls it after its commit; when it fails, the placement pass's sweep finishes it.
func FanOut(ctx context.Context, st *store.Store, rows []store.TakenBack) error {
	if len(rows) == 0 {
		return nil
	}
	type version struct{ source, packageType, name, version string }
	var order []version
	groups := map[version][]store.TakenBack{}
	for _, r := range rows {
		k := version{r.Source, r.PackageType, r.Name, r.Version}
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}
	for _, k := range order {
		rs := groups[k]
		holding, err := st.TakeBackHolders(ctx, rs)
		if err != nil {
			return err
		}
		owner, err := st.SourceOwner(ctx, k.source)
		if err != nil {
			return err
		}
		var tenants []string
		builds, channels := map[string][]string{}, map[string]map[string]bool{}
		for _, h := range holding {
			if h.TenantID == owner {
				continue
			}
			if channels[h.TenantID] == nil {
				tenants, channels[h.TenantID] = append(tenants, h.TenantID), map[string]bool{}
			}
			channels[h.TenantID][h.ChannelID] = true
			if !slices.Contains(builds[h.TenantID], h.BuildID) {
				builds[h.TenantID] = append(builds[h.TenantID], h.BuildID)
			}
		}
		reason := rs[0].Reason // a version's rows have one reason (a second take-back gives them all its own)
		if len(tenants) > 0 {
			label, err := st.SourceLabel(ctx, k.source)
			if err != nil {
				return err
			}
			for _, tid := range tenants {
				err := st.InTenantTx(ctx, tid, nil, func(tx *store.Tx) error {
					return tx.Event(ctx, tid, takeBackActor.String(), "catalogue.withdrawn", "ext:"+k.name, typedEvent(map[string]any{
						"source": label, "name": k.name, "version": k.version, "reason": reason, "builds": builds[tid], "rows": rowIDs(rs),
						"channels": len(channels[tid])}, k.packageType))
				})
				if err != nil && !errors.Is(err, store.ErrDeleting) && !errors.Is(err, store.ErrNotFound) {
					return err
				}
			}
		}
		if err := st.MarkTakeBacksFanned(ctx, rowIDs(rs), reason); err != nil {
			return err
		}
	}
	return nil
}

// fanOutPending tells the other tenants of the rows whose fan-out did not finish (spec 0053 phase
// 5b-1: a crash between a take-back's commit and its fan-out), those taken back before the grace
// its own fan-out has; it returns how many rows it fanned out.
func (s *Service) fanOutPending(ctx context.Context) (int, error) {
	n := 0
	for {
		rows, err := s.Store.UnfannedTakeBacks(ctx, s.Store.Now().Add(-fanOutGrace), 100)
		if err != nil || len(rows) == 0 {
			return n, err
		}
		if err := s.fanOut(ctx, rows); err != nil {
			return n, err
		}
		n += len(rows)
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
	}
}

// LiftTakeBack lifts the take-back of a source's version (spec 0053 phase 5b-1): a server
// administrator's alone (a take-back is server-wide), every row of the version, the source named
// tenant:<name>, upstream:<name> or upstream-id:<id>. In one transaction under the source's locks the
// rows are deleted, the builds unmarked, every channel of any tenant holding a release of them bumped
// (served again) and the source's rules and follows of the name made due (the placement pass places
// what it never placed); an upstream's cells that refused the version fetch it again at its next
// run. The act is told in the source's tenant and at the server, and every other tenant holding the
// builds is told without who lifted it (catalogue.lift).
func (s *Service) LiftTakeBack(ctx context.Context, a authz.Actor, source, packageType, name, version string) (Lift, error) {
	packageType, err := s.takeBackArgs(packageType, name, version)
	if err != nil {
		return Lift{}, err
	}
	sc, err := s.scope(ctx, a, "", source)
	if err != nil {
		return Lift{}, err
	}
	shown, err := s.Store.SourceLabel(ctx, sc.source)
	if err != nil {
		return Lift{}, err
	}
	out := Lift{Source: sc.label, PackageType: packageType, Name: name, Version: version}
	err = s.inSourceTx(ctx, sc, func(tx *store.Tx, writable bool) error {
		res, err := tx.LiftTakeBack(ctx, sc.source, packageType, name, version)
		if err != nil {
			return err
		}
		out.Rows, out.Builds = res.Rows, res.Builds
		fields := func(tenant string, act bool) map[string]any {
			f := map[string]any{"source": shown, "name": name, "version": version, "rows": rowIDs(res.Rows)}
			if act {
				by := a.String() // the server's copy; the source's tenant reads it masked
				if tenant != "" {
					by = maskedBy(a)
				}
				// spec 0053 phase 5b-5 (the coordinator's review): the source's tenant counts its own
				// channels; the server's copy, every one
				channels := res.Channels
				if tenant != "" {
					channels = channelsOf(res.Holding, tenant)
				}
				f["by"], f["builds"], f["channels"] = by, buildIDs(res.Builds), channels
			} else {
				var bs []string
				chs := map[string]bool{}
				for _, h := range res.Holding {
					if h.TenantID == tenant {
						chs[h.ChannelID] = true
						if !slices.Contains(bs, h.BuildID) {
							bs = append(bs, h.BuildID)
						}
					}
				}
				f["builds"], f["channels"] = bs, len(chs)
			}
			return typedEvent(f, packageType)
		}
		if writable {
			if err := tx.Event(ctx, sc.owner, a.String(), "catalogue.lift", "ext:"+name, fields(sc.owner, true)); err != nil {
				return err
			}
		}
		if err := tx.Event(ctx, "", a.String(), "catalogue.lift", "ext:"+name, fields("", true)); err != nil {
			return err
		}
		told := map[string]bool{sc.owner: true}
		for _, h := range res.Holding {
			if told[h.TenantID] {
				continue
			}
			told[h.TenantID] = true
			if err := tx.Event(ctx, h.TenantID, takeBackActor.String(), "catalogue.lift", "ext:"+name, fields(h.TenantID, false)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Lift{}, err
	}
	return out, nil
}

// TakeBacks lists take-backs (spec 0053 phase 5b-1): on a tenant's route (tenant set) its
// administrators read its own source's rows; on the server's a server administrator reads every
// row, f.Source a source named tenant:<name>, upstream:<name> or upstream-id:<id> ("": every source).
// A row's source is named as the route names it (the server's naming: store.ServerLabel).
func (s *Service) TakeBacks(ctx context.Context, a authz.Actor, tenant string, f store.TakeBackFilter) ([]TakenBackRow, error) {
	if f.PackageType != "" && !pkgtype.Known(f.PackageType) {
		return nil, fmt.Errorf("%w: package type %q", store.ErrInvalid, f.PackageType)
	}
	var sc takeBackScope
	var err error
	if tenant != "" || f.Source != "" {
		label := f.Source
		if tenant != "" {
			label = ""
		}
		if sc, err = s.scope(ctx, a, tenant, label); err != nil {
			return nil, err
		}
		f.Source = sc.source
	} else if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return nil, err
	}
	rows, err := s.Store.TakeBacks(ctx, f)
	if err != nil {
		return nil, err
	}
	labels := map[string]string{}
	out := make([]TakenBackRow, 0, len(rows))
	for _, r := range rows {
		l, ok := labels[r.Source]
		switch {
		case ok:
		case sc.source == r.Source && sc.label != "":
			l = sc.label
		default:
			if l, err = s.Store.ServerLabel(ctx, r.Source); err != nil {
				return nil, err
			}
		}
		labels[r.Source] = l
		out = append(out, TakenBackRow{TakenBack: r, Label: l})
	}
	return out, nil
}
