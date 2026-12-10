package release_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0031: a channel serves a name from one source. The first placement sets it (spec 0053: the
// manual rule); another source's release is refused, naming it; a switch serves the other source's
// releases at once; the same body brought by another source is a release of its own, in its slot
// (spec 0053 phase 5a-3: the tenant's own source, its key's and its administrators' builds, and an
// upstream).
func TestSources(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.staging(t)
		tn, _ := en.st.GetTenant(ctx, "acme")
		own := store.TenantSource(tn.ID)
		u := upstreamOf(t, en, "theirs")
		up := store.UpstreamSource(u.ID)
		pubs := *en.rel // the key's calls, allowed
		pubs.Authz = allowAll{}
		v1 := built(t, cpp("1.0"), "tresor_duckdb_cpp_init")
		served := func(channel string) []string {
			t.Helper()
			sc, err := en.st.GetServeChannel(ctx, "acme", channel)
			if err != nil {
				t.Fatal(err)
			}
			snap, err := (&release.Snapshots{Store: en.st}).Get(ctx, sc.Channel)
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, r := range snap.Releases {
				out = append(out, r.PackageVersion+"@"+r.Source)
			}
			return out
		}
		placeUp := func(channel, version string) ([]store.Release, bool, error) {
			return en.rel.Place(ctx, admin, "acme", channel, "tresor", release.PlaceOptions{Source: "upstream:theirs", Version: version})
		}
		// the key's build placed sets the name's source in staging
		r1, _, err := publishPlaced(t, en, &pubs, keyActor, "staging", v1, "tresor", "1.0")
		if err != nil || r1.Source != own {
			t.Fatalf("publish: %+v %v", r1, err)
		}
		// the upstream's release of the name is refused, naming the source
		landUpstream(t, en, u, "tresor", "2.0", "v2.0.0")
		var se *release.SourceError
		if _, _, err = placeUp("staging", "2.0"); !errors.Is(err, release.ErrOtherSource) || !errors.As(err, &se) || se.Source != "tenant:acme" {
			t.Fatalf("another source: %v", err)
		}
		// a placement in another channel sets the source there
		rs, _, err := en.rel.Place(ctx, admin, "acme", "prod", "tresor", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"})
		if err != nil || len(rs) != 1 || rs[0].Source != own {
			t.Fatalf("place: %+v %v", rs, err)
		}
		if sel, _ := en.st.ChannelSources(ctx, channel(t, en).ID); sel["tresor"].Source != own {
			t.Fatalf("prod's source: %+v", sel)
		}
		// switched to the upstream: its release is placed and is the one served; the tenant's stays
		// stored, unserved
		v, err := en.rel.SetSource(ctx, admin, "acme", "staging", "tresor", "upstream:theirs", "")
		if err != nil || v.Source != "upstream:theirs" || v.Available["tenant:acme"] != 1 {
			t.Fatalf("switch: %+v %v", v, err)
		}
		if got := served("staging"); len(got) != 0 {
			t.Fatalf("served after the switch: %v", got)
		}
		if _, _, err := placeUp("staging", "2.0"); err != nil {
			t.Fatal(err)
		}
		if got := served("staging"); strings.Join(got, " ") != "2.0@"+up {
			t.Fatalf("served: %v", got)
		}
		// the same body as the tenant's, brought by the upstream: a release of the upstream's own, in its
		// slot (spec 0033: a slot is a source's)
		landUpstreamBody(t, en, u, "tresor", "1.0", "v2.0.0", bodyOf(t, en, r1.BuildID))
		if rs, existed, err := placeUp("staging", "1.0"); err != nil || existed || len(rs) != 1 || rs[0].Source != up {
			t.Fatalf("the same body again: %+v %v %v", rs, existed, err)
		}
		if got := served("staging"); strings.Join(got, " ") != "2.0@"+up+" 1.0@"+up {
			t.Fatalf("served: %v", got)
		}
		// cleared: nothing serves the name until a placement sets it again
		if err := en.rel.ClearSource(ctx, admin, "acme", "staging", "tresor"); err != nil {
			t.Fatal(err)
		}
		if err := en.rel.ClearSource(ctx, admin, "acme", "staging", "tresor"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("cleared twice: %v", err)
		}
		if got := served("staging"); len(got) != 0 {
			t.Fatalf("served without a source: %v", got)
		}
		v3 := built(t, cpp("3.0"), "tresor_duckdb_cpp_init")
		if _, _, err := publishPlaced(t, en, &pubs, keyActor, "staging", v3, "tresor", "3.0"); err != nil {
			t.Fatal(err)
		}
		// the tenant's releases are served again, its 1.0 among them
		if got := served("staging"); strings.Join(got, " ") != "1.0@"+own+" 3.0@"+own {
			t.Fatalf("served after the arrival: %v", got)
		}
		// a source the channel may not take: none, or another tenant's upstream (spec 0053 phase 5b-5: the
		// interim until 5b-6)
		must(t, func() error { _, err := en.ten.CreateTenant(ctx, admin, "beta", ""); return err })
		upstreamIn(t, en, "beta", "betas")
		for _, bad := range []string{"upstream:nope", "publisher:nope", "tenant", "upstream:betas", "everyone"} {
			if _, err := en.rel.SetSource(ctx, admin, "acme", "staging", "tresor", bad, ""); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v", bad, err)
			}
		}
		if _, err := en.rel.SetSource(ctx, admin, "acme", "staging", "tresor", "upstream:betas", ""); err == nil ||
			!strings.Contains(err.Error(), "another tenant's upstream") {
			t.Errorf("another tenant's upstream: %v", err)
		}
		if _, err := en.rel.SetSource(ctx, admin, "acme", "staging", "Bad-Name", "tenant:acme", ""); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("a bad name: %v", err)
		}
		vs, err := en.rel.Sources(ctx, admin, "acme", "staging")
		if err != nil || len(vs) != 1 || vs[0].Name != "tresor" || vs[0].Source != "tenant:acme" || vs[0].Available["tenant:acme"] != 2 ||
			vs[0].Available["upstream:theirs"] != 2 {
			t.Fatalf("sources: %+v %v", vs, err)
		}
		// spec 0053 phase 5b-5: another tenant's own source is a channel's rule like any
		if v, err := en.rel.SetSource(ctx, admin, "acme", "staging", "geo", "tenant:beta", ""); err != nil || v.Source != "tenant:beta" ||
			v.Mode != store.RuleManual {
			t.Fatalf("another tenant's own source: %+v %v", v, err)
		}
	})
}

// allowAll allows every call.
type allowAll struct{}

func (allowAll) Allow(context.Context, authz.Actor, authz.Verb, authz.Resource) error { return nil }

// Spec 0031: pull-through never offers a name another source holds in the channel. Spec 0053 phase
// 4b: a rule of the name (with a mode) names the upstream asked; without one, the first upstream the
// channel follows that lists the name for the cell decides, and nothing is asked when that one does
// not ask (an eager mirror); "*" takes a name no followed upstream lists; an upstream only a rule
// names takes the names whose rule names it; a version out of an upstream's matrix is never offered.
func TestPullThroughSource(t *testing.T) {
	s := release.NewSnapshot(store.Channel{Kind: store.ChannelSigned}, nil, map[string][]store.CAPI{"v2.0.0": nil, "v2.1.0": nil}, nil)
	lin := map[string]bool{"linux_amd64": true}
	both := map[string]bool{"v2.0.0": true, "v2.1.0": true}
	s.PullThrough = []store.PullThrough{
		{UpstreamID: "e1", Platforms: lin, Names: map[string]bool{"e": true}, Followed: true, Versions: both}, // an eager mirror
		{UpstreamID: "u1", Platforms: lin, Names: map[string]bool{"x": true, "e": true}, Followed: true, Asks: true, Lazy: true, Versions: both},
		{UpstreamID: "u3", Platforms: lin, Names: map[string]bool{"x": true, "y": true}, Asks: true, Ruled: map[string]bool{"x": true, "y": true},
			Versions: map[string]bool{"v2.0.0": true}},
		{UpstreamID: "u4", Platforms: lin, Any: true, Followed: true, Asks: true, Ruled: map[string]bool{"x": true}, Versions: both},
	}
	s.Listed = map[string]bool{"x": true, "e": true}
	for _, c := range []struct{ name, sel, version, want string }{
		{"x", "", "v2.0.0", "u1"}, {"x", "upstream:u1", "v2.0.0", ""}, {"x", "tenant:t", "v2.0.0", ""}, {"x", "upstream:u2", "v2.0.0", ""},
		// the first that lists it is an eager mirror: nothing is asked
		{"e", "", "v2.0.0", ""},
		// only a rule names u3: its names, by their rule, within its matrix
		{"x", "upstream:u3", "v2.0.0", "u3"}, {"x", "upstream:u3", "v2.1.0", ""}, {"y", "", "v2.0.0", "u4"}, {"y", "upstream:u3", "v2.0.0", "u3"},
		// "*" takes a name no followed upstream lists, or one its rule names
		{"z", "", "v2.0.0", "u4"}, {"x", "upstream:u4", "v2.0.0", "u4"}, {"z", "", "v9.9.9", ""},
	} {
		s.Selected = map[string]string{}
		if c.sel != "" {
			s.Selected[c.name] = c.sel
		}
		got := ""
		if p := s.PullThroughFor(c.version, "linux_amd64", c.name); p != nil {
			got = p.UpstreamID
		}
		if got != c.want {
			t.Errorf("%s selected %q in %s: %q, want %q", c.name, c.sel, c.version, got, c.want)
		}
	}
}

// Spec 0031: a cleared source is set again by the same body arriving again; a promotion takes only
// the releases the source channel serves, and is refused where another source holds the name; a
// slot's release taken by the name's source is recorded.
func TestSourcesPromotionAndClear(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.staging(t)
		snaps := &release.Snapshots{Store: en.st} // one cache: a change must bump release_version
		served := func(channel string) string {
			t.Helper()
			sc, err := en.st.GetServeChannel(ctx, "acme", channel)
			if err != nil {
				t.Fatal(err)
			}
			snap, err := snaps.Get(ctx, sc.Channel)
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, r := range snap.Releases {
				out = append(out, r.PackageVersion+"@"+r.Source)
			}
			return strings.Join(out, " ")
		}
		tn, _ := en.st.GetTenant(ctx, "acme")
		own := store.TenantSource(tn.ID)
		u := upstreamOf(t, en, "theirs")
		up := store.UpstreamSource(u.ID)
		placeUp := func(channel, version string) ([]store.Release, bool, error) {
			return en.rel.Place(ctx, admin, "acme", channel, "tresor", release.PlaceOptions{Source: "upstream:theirs", Version: version})
		}
		v1 := built(t, cpp("1.0"), "tresor_duckdb_cpp_init")
		r1, _, err := en.addTo(t, "staging", v1, release.AddedOptions{Name: "tresor"})
		if err != nil {
			t.Fatal(err)
		}
		if got := served("staging"); got != "1.0@"+own {
			t.Fatalf("served: %q", got)
		}
		// cleared, then the same body again: the source is set again, and served
		if err := en.rel.ClearSource(ctx, admin, "acme", "staging", "tresor"); err != nil {
			t.Fatal(err)
		}
		if got := served("staging"); got != "" {
			t.Fatalf("served after the clear: %q", got)
		}
		if _, existed, err := en.addTo(t, "staging", v1, release.AddedOptions{Name: "tresor"}); err != nil || !existed {
			t.Fatalf("the same body again: %v %v", existed, err)
		}
		if got := served("staging"); got != "1.0@"+own {
			t.Fatalf("served after the same body again: %q", got)
		}
		// switched to the upstream, which brings 2.0: 1.0 (the tenant's) is not promoted
		if _, err := en.rel.SetSource(ctx, admin, "acme", "staging", "tresor", "upstream:theirs", ""); err != nil {
			t.Fatal(err)
		}
		landUpstream(t, en, u, "tresor", "2.0", "v2.0.0")
		if _, _, err := placeUp("staging", "2.0"); err != nil {
			t.Fatal(err)
		}
		if got := served("staging"); got != "2.0@"+up {
			t.Fatalf("served: %q", got)
		}
		if _, _, err := placeUp("prod", "1.0"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a version the upstream never brought, placed: %v", err)
		}
		// prod's name is the tenant's (spec 0053 phase 4d: a new rule set without a mode is manual): the
		// upstream's 2.0 is refused there, naming the source
		if v, err := en.rel.SetSource(ctx, admin, "acme", "prod", "tresor", "tenant:acme", ""); err != nil || v.Mode != store.RuleManual {
			t.Fatalf("a new rule without a mode: %+v %v", v, err)
		}
		_, _, err = placeUp("prod", "2.0")
		var se *release.SourceError
		if !errors.As(err, &se) || se.Source != "tenant:acme" {
			t.Fatalf("a placement under another source: %v", err)
		}
		// the upstream brings the tenant's 1.0 body: a release of its own in its own slot (spec 0033),
		// the tenant's left as it was
		landUpstreamBody(t, en, u, "tresor", "1.0", "v2.0.0", bodyOf(t, en, r1.BuildID))
		if rs, existed, err := placeUp("staging", "1.0"); err != nil || existed || len(rs) != 1 || rs[0].Source != up {
			t.Fatalf("the upstream's same body: %+v %v %v", rs, existed, err)
		}
		if got := served("staging"); got != "2.0@"+up+" 1.0@"+up {
			t.Fatalf("served: %q", got)
		}
		vs, err := en.rel.Sources(ctx, admin, "acme", "staging")
		if err != nil || len(vs) != 1 || vs[0].Available["tenant:acme"] != 1 || vs[0].Available["upstream:theirs"] != 2 {
			t.Fatalf("sources: %+v %v", vs, err)
		}
	})
}

// Spec 0031: two sources' first placements of a name at once (the tenant's upload and an upstream's
// build placed by hand): one sets the source, the other is refused. Both start together; only PostgreSQL and SQL Server really overlap the transactions
// (SQLite serialises its writers).
func TestSourceArrivalRace(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		landUpstream(t, en, upstreamOf(t, en, "theirs"), "tresor", "2.0", "v2.0.0")
		a := built(t, cpp("1.0"), "tresor_duckdb_cpp_init")
		errs, start := make(chan error, 2), make(chan struct{})
		go func() { <-start; _, _, err := en.add(t, a, release.AddedOptions{Name: "tresor"}); errs <- err }()
		go func() {
			<-start
			_, _, err := en.rel.Place(ctx, admin, "acme", "prod", "tresor", release.PlaceOptions{Source: "upstream:theirs", Version: "2.0"})
			errs <- err
		}()
		close(start)
		e1, e2 := <-errs, <-errs
		ok, refused := 0, 0
		for _, err := range []error{e1, e2} {
			switch {
			case err == nil:
				ok++
			case errors.Is(err, release.ErrOtherSource):
				refused++
			default:
				t.Fatal(err)
			}
		}
		if ok != 1 || refused != 1 {
			t.Fatalf("%v %v", e1, e2)
		}
	})
}

// Spec 0033: a slot is its source's. Two sources (the tenant's own and an upstream, spec 0053 phase
// 5a-3) release one version under different bodies in one channel; the channel serves the selected
// one's, and a switch serves the other's. A purge keeps the slot taken for its source only.
func TestSlotsPerSource(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		ch, err := en.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		u := upstreamOf(t, en, "theirs")
		up := store.UpstreamSource(u.ID)
		mine := built(t, cpp("1.0"), "tresor_duckdb_cpp_init")
		served := func() string {
			t.Helper()
			sc, err := en.st.GetServeChannel(ctx, "acme", "prod")
			if err != nil {
				t.Fatal(err)
			}
			snap, err := (&release.Snapshots{Store: en.st}).Get(ctx, sc.Channel)
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, r := range snap.Releases {
				out = append(out, r.PackageVersion+"@"+r.Source+"#"+r.BodyHash[:8])
			}
			return strings.Join(out, " ")
		}
		switchTo := func(source string) {
			t.Helper()
			if _, err := en.rel.SetSource(ctx, admin, "acme", "prod", "tresor", source, ""); err != nil {
				t.Fatal(err)
			}
		}
		placeUp := func() ([]store.Release, bool, error) {
			return en.rel.Place(ctx, admin, "acme", "prod", "tresor", release.PlaceOptions{Source: "upstream:theirs", Version: "1.0"})
		}
		t1, _, err := en.add(t, mine, release.AddedOptions{Name: "tresor"})
		if err != nil {
			t.Fatal(err)
		}
		landUpstream(t, en, u, "tresor", "1.0", "v2.0.0")
		switchTo("upstream:theirs")
		ps, existed, err := placeUp()
		if err != nil || existed || len(ps) != 1 || ps[0].Slot != t1.Slot || ps[0].BuildID == t1.BuildID {
			t.Fatalf("the upstream's 1.0 beside the tenant's: %+v %v %v", ps, existed, err)
		}
		p1 := ps[0]
		hashes := map[string]string{}
		cands, err := en.st.ListReleases(ctx, ch.ID, "tresor")
		if err != nil || len(cands) != 2 {
			t.Fatalf("releases: %+v %v", cands, err)
		}
		for _, c := range cands {
			hashes[c.ID] = c.BodyHash[:8]
		}
		if hashes[t1.ID] == hashes[p1.ID] {
			t.Fatal("one body")
		}
		if got := served(); got != "1.0@"+up+"#"+hashes[p1.ID] {
			t.Fatalf("served: %q", got)
		}
		switchTo("tenant:acme")
		if got := served(); got != "1.0@"+t1.Source+"#"+hashes[t1.ID] {
			t.Fatalf("served after the switch: %q", got)
		}
		// the upstream's 1.0 yanked and purged: its slot stays taken for it, not for the tenant
		if _, err := en.rel.Apply(ctx, admin, "acme", "prod", "tresor", p1.ID, release.Yank, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := en.rel.Purge(ctx, admin, "acme", "prod", "tresor", p1.ID, 0); err != nil {
			t.Fatal(err)
		}
		switchTo("upstream:theirs")
		if _, _, err := placeUp(); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the upstream's purged slot refilled: %v", err)
		}
		switchTo("tenant:acme")
		if r, existed, err := en.add(t, mine, release.AddedOptions{Name: "tresor"}); err != nil || !existed || r.ID != t1.ID {
			t.Fatalf("the tenant's 1.0 again: %+v %v %v", r, existed, err)
		}
	})
}

// Spec 0053 phase 5b-5 (the coordinator's review): a removed upstream a rule replaced orders its
// versions as they arrived, as it did while live (phase 4b), so the channel's current version of the
// name is the one that arrived last, not the highest.
func TestReplacedArrivalOrder(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		newPlacing(t, en)
		old := upstreamOf(t, en, "old")
		first := landUpstream(t, en, old, "json", "2.0", "v2.0.0")
		last := landUpstream(t, en, old, "json", "1.5", "v2.0.0")
		now := en.st.Now()
		for b, at := range map[string]time.Time{first.ID: now.Add(-time.Hour), last.ID: now} {
			must(t, func() error {
				return store.ExecRaw(ctx, en.st, "UPDATE builds SET created_at = ? WHERE id = ?", store.TimeArg(en.st, at), b)
			})
		}
		for _, v := range []string{"2.0", "1.5"} {
			if _, _, err := en.rel.Place(ctx, admin, "acme", "staging", "json", release.PlaceOptions{Source: "upstream:old", Version: v}); err != nil {
				t.Fatalf("place %s: %v", v, err)
			}
		}
		must(t, func() error {
			_, err := en.rel.SetSource(ctx, admin, "acme", "staging", "json", "upstream:old", store.RuleManual)
			return err
		})
		if sv, err := en.rel.Source(ctx, admin, "acme", "staging", "json"); err != nil || sv.Current != "1.5" {
			t.Fatalf("the live upstream's current: %+v %v", sv, err)
		}
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.DeleteUpstream(ctx, old, 0) })
		})
		upstreamOf(t, en, "new")
		must(t, func() error {
			_, err := en.rel.SetSource(ctx, admin, "acme", "staging", "json", "upstream:new", store.RuleManual)
			return err
		})
		sv, err := en.rel.Source(ctx, admin, "acme", "staging", "json")
		if err != nil || sv.Source != "upstream:new" || sv.Serving == "" || sv.Current != "1.5" {
			t.Fatalf("the removed upstream it replaced: %+v %v", sv, err)
		}
	})
}
