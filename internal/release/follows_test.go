package release_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// land publishes a name's version into the catalogue only, as the publisher ci.
func (p placing) land(t *testing.T, name, version string) {
	t.Helper()
	if _, _, err := p.pubs.AddToCatalogue(ctx, p.pub, "acme", bytes.NewReader(built(t, cpp(version), name+"_duckdb_cpp_init")),
		publish(name, version, "linux_amd64")); err != nil {
		t.Fatalf("%s %s: %v", name, version, err)
	}
}

// names lists prod's releases as name@version, oldest first.
func (p placing) names(t *testing.T) string {
	t.Helper()
	ch, _ := p.st.GetChannel(ctx, "acme", "prod")
	rs, err := p.st.ListReleases(ctx, ch.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i := len(rs) - 1; i >= 0; i-- {
		out = append(out, rs[i].Name+"@"+rs[i].PackageVersion)
	}
	return strings.Join(out, " ")
}

// publishes allows administrators as authz.ServerAdmin does, and a publisher the names it holds
// publish on (in every channel).
type publishes map[string]bool

func (g publishes) Allow(ctx context.Context, a authz.Actor, v authz.Verb, r authz.Resource) error {
	if a.Kind == authz.ActorPublisher {
		if v == authz.VerbPublish && g[r.Package] {
			return nil
		}
		return authz.ErrDenied
	}
	return authz.ServerAdmin{}.Allow(ctx, a, v, r)
}

// followSkips are the tenant's follow.skip events as "source name winner", oldest first.
func (p placing) followSkips(t *testing.T) []string {
	t.Helper()
	tn, _ := p.st.GetTenant(ctx, "acme")
	evs, err := p.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "follow.skip", Ascending: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		var d struct{ Source, Name, Winner string }
		if err := json.Unmarshal([]byte(e.Data), &d); err != nil {
			t.Fatal(err)
		}
		out = append(out, d.Source+" "+d.Name+" "+d.Winner)
	}
	return out
}

// Spec 0033, spec 0053 phase 4a: a channel following a source takes any name of it the channel has
// no rule for, each new version as it lands, a rule an arrival wrote for the source included, and
// skips one the publisher may not publish in the channel. Precedence: a rule of the name stays,
// whoever wrote it (an administrator, an arrival, another follow): a follow whose source it does not
// name loses the name, told once per new build (follow.skip); between two follows the first set wins
// a name with no rule. Once removed, a follow places nothing more, and its rules keep completing the
// versions they hold; a removed source's follows go with it.
func TestFollow(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.rel.Authz = publishes{"tresor": true, "geo": true, "shared": true, "arrived": true, "named": true, "late": true}
		p := newPlacing(t, en)
		other := store.Publisher{TenantID: p.ci.TenantID, Name: "other"}
		must(t, func() error {
			return p.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &other) })
		})
		otherPub := *p.pubs
		byOther := func(name, version string) {
			t.Helper()
			if _, _, err := otherPub.AddToCatalogue(ctx, authzOf(other), "acme", bytes.NewReader(built(t, cpp(version), name+"_duckdb_cpp_init", "x")),
				publish(name, version, "linux_amd64")); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "tenant", ""); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("following the tenant: %v", err)
		}
		if _, err := p.rel.SetFollow(ctx, admin, "acme", "mirror", "publisher:ci", ""); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a passthrough channel following: %v", err)
		}
		if _, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "publisher:ci", "follow"); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a follow's mode: %v", err)
		}
		for _, n := range []string{"tresor", "geo", "shared", "secret", "named"} {
			p.land(t, n, "1.0")
		}
		// a publication of ci's straight into prod: its rule has no mode, the follow takes it over
		if _, _, err := p.pubs.Add(ctx, p.pub, "acme", "prod", bytes.NewReader(built(t, cpp("0.9"), "arrived_duckdb_cpp_init")),
			publish("arrived", "0.9", "linux_amd64")); err != nil {
			t.Fatal(err)
		}
		p.land(t, "arrived", "1.0")
		// the tenant serves geo from its own source in staging: no limit in prod (a follow takes any name)
		if _, _, err := en.addTo(t, "staging", built(t, cpp("0.1"), "geo_duckdb_cpp_init"), release.AddOptions{Name: "geo"}); err != nil {
			t.Fatal(err)
		}
		// a rule an administrator named in prod wins over the follow
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "named", "publisher:other", "manual"); err != nil {
			t.Fatal(err)
		}
		clock := en.st.Now
		for i, src := range []string{"publisher:ci", "publisher:other"} { // ci set first, a second before
			en.st.Now = func() time.Time { return clock().Add(time.Duration(i-1) * time.Second) }
			if _, err := p.rel.SetFollow(ctx, admin, "acme", "prod", src, ""); err != nil {
				t.Fatal(err)
			}
		}
		en.st.Now = clock
		byOther("shared", "2.0")
		byOther("late", "1.0") // ci has no late yet: other's follow takes it
		p.pass(t, false)
		if got := p.names(t); got != "arrived@0.9 arrived@1.0 geo@1.0 shared@1.0 tresor@1.0 late@1.0" {
			t.Fatalf("after the first pass: %q", got)
		}
		v, err := p.rel.Follow(ctx, admin, "acme", "prod", "publisher:ci")
		if err != nil || v.Mode != store.RuleAuto || len(v.Skips) != 2 || v.Skips["named"] != "a rule of the channel names another source" ||
			!strings.HasPrefix(v.Skips["secret"], "the publisher may not publish it") {
			t.Fatalf("ci's skips: %+v %v", v, err)
		}
		v, err = p.rel.Follow(ctx, admin, "acme", "prod", "publisher:other")
		if err != nil || len(v.Skips) != 1 || v.Skips["shared"] != "a rule of the channel names another source" {
			t.Fatalf("other's skips: %+v %v", v, err)
		}
		if got := strings.Join(p.followSkips(t), ", "); got != "publisher:ci named publisher:other, publisher:other shared publisher:ci" {
			t.Fatalf("the losses told: %q", got)
		}
		s, err := p.rel.Source(ctx, admin, "acme", "prod", "arrived")
		if err != nil || s.Mode != store.RuleFollow {
			t.Fatalf("the arrival's rule, taken over: %+v %v", s, err)
		}
		if s, err := p.rel.Source(ctx, admin, "acme", "prod", "late"); err != nil || s.Source != "publisher:other" || s.Mode != store.RuleFollow {
			t.Fatalf("late, the later follow's: %+v %v", s, err)
		}
		// a sweep with nothing new tells nothing again; ci's late does not take the name from the later
		// follow's rule, which stays (spec 0053: no takeover)
		p.pass(t, true)
		if n := len(p.followSkips(t)); n != 2 {
			t.Fatalf("losses told again: %d", n)
		}
		p.land(t, "late", "1.1")
		p.land(t, "tresor", "1.1")
		p.pass(t, false)
		if s, err := p.rel.Source(ctx, admin, "acme", "prod", "late"); err != nil || s.Source != "publisher:other" || s.Mode != store.RuleFollow {
			t.Fatalf("late, still the later follow's: %+v %v", s, err)
		}
		if got := p.names(t); got != "arrived@0.9 arrived@1.0 geo@1.0 shared@1.0 tresor@1.0 late@1.0 tresor@1.1" {
			t.Fatalf("a new version, and a name kept: %q", got)
		}
		byOther("shared", "2.1") // a new build of a lost name: told again
		byOther("late", "2.0")
		p.pass(t, false)
		if got := strings.Join(p.followSkips(t)[2:], ", "); got != "publisher:ci late publisher:other, publisher:other shared publisher:ci" {
			t.Fatalf("the losses told for new builds: %q", got)
		}
		if err := p.rel.RemoveFollow(ctx, admin, "acme", "prod", "publisher:ci"); err != nil {
			t.Fatal(err)
		}
		if err := p.rel.RemoveFollow(ctx, admin, "acme", "prod", "publisher:ci"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("removed twice: %v", err)
		}
		if err := p.rel.RemoveFollow(ctx, admin, "acme", "prod", "publisher:other"); err != nil {
			t.Fatal(err)
		}
		// unfollowed: no new version, but the version held is completed (mode follow acts as manual)
		must(t, func() error {
			_, err := p.ten.AddVersion(ctx, admin, "v2.1.0", "release", []string{"v1.5.6", "v2.0.0"})
			return err
		})
		must(t, func() error {
			_, err := p.ten.SetChannelVersions(ctx, admin, "acme", "prod", []string{"v2.1.0"}, nil)
			return err
		})
		p.land(t, "tresor", "1.2")
		on21 := cpp("1.1")
		on21.DuckDBVersion = "v2.1.0"
		if _, _, err := p.pubs.AddToCatalogue(ctx, p.pub, "acme", bytes.NewReader(built(t, on21, "tresor_duckdb_cpp_init")),
			publish("tresor", "1.1", "linux_amd64")); err != nil {
			t.Fatal(err)
		}
		p.pass(t, true)
		if got := p.names(t); got != "arrived@0.9 arrived@1.0 geo@1.0 shared@1.0 tresor@1.0 late@1.0 tresor@1.1 late@2.0 tresor@1.1" {
			t.Fatalf("after the follow was removed: %q", got)
		}
		// a removed source's follows go with it
		if _, err := p.rel.SetFollow(ctx, admin, "acme", "staging", "publisher:other", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := (&tenants.AuthAdmin{Store: p.st, Authz: authz.ServerAdmin{}}).RemovePublisher(ctx, admin, "acme", "other"); err != nil {
			t.Fatal(err)
		}
		if fs, err := p.rel.Follows(ctx, admin, "acme", "staging"); err != nil || len(fs) != 0 {
			t.Fatalf("a removed source's follow: %+v %v", fs, err)
		}
		tn, _ := p.st.GetTenant(ctx, "acme")
		evs, err := p.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "follow.clear"})
		if err != nil || len(evs) == 0 || evs[0].Subject != "channel:staging" || !strings.Contains(evs[0].Data, `"source":"publisher:other"`) ||
			!strings.Contains(evs[0].Data, `"reason":"the source was removed"`) {
			t.Fatalf("the removed publisher's follow told: %+v %v", evs, err)
		}
	})
}

// Spec 0053 phase 4a: a follow has a mode as a rule has. A manual follow takes its source's names
// (their rules, mode follow) and places no new version: each waits for an administrator (and is told,
// source.waiting), and no automatic placement waits for the channel's delay; made auto, the pass
// places what waits once the delay has passed; back to manual, nothing more is placed. A follow's mode
// is told (follow.set with before), and setting the same mode again changes nothing.
func TestFollowMode(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		clock := pastClock()
		en.st.Now = func() time.Time { return clock }
		en.rel.Authz = publishes{"tresor": true, "geo": true}
		p := newPlacing(t, en)
		if _, err := p.rel.SetChannelHold(ctx, admin, "acme", "prod", time.Hour); err != nil {
			t.Fatal(err)
		}
		p.land(t, "tresor", "1.0")
		if v, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "publisher:ci", store.RuleManual); err != nil || v.Mode != store.RuleManual {
			t.Fatalf("a manual follow: %+v %v", v, err)
		}
		p.pass(t, false)
		if got := p.names(t); got != "" {
			t.Fatalf("a manual follow placed: %q", got)
		}
		s, err := p.rel.Source(ctx, admin, "acme", "prod", "tresor")
		if err != nil || s.Mode != store.RuleFollow || s.Source != "publisher:ci" || s.Waiting != "1.0" || !s.WaitsUntil.IsZero() {
			t.Fatalf("the name a manual follow took: %+v %v", s, err)
		}
		p.pass(t, true) // the rule's own look tells of what waits
		if got := strings.Join(p.waitingEvents(t), ", "); got != "tresor 1.0  follow" {
			t.Fatalf("told: %q", got)
		}
		if v, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "publisher:ci", ""); err != nil || v.Mode != store.RuleManual {
			t.Fatalf("a follow set again without a mode keeps it: %+v %v", v, err)
		}
		if _, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "publisher:ci", store.RuleAuto); err != nil {
			t.Fatal(err)
		}
		// auto: what waits is placed once the channel's delay has passed (waits_until)
		if s, err := p.rel.Source(ctx, admin, "acme", "prod", "tresor"); err != nil || s.Waiting != "1.0" || s.WaitsUntil.IsZero() {
			t.Fatalf("an auto follow's rule within the channel's delay: %+v %v", s, err)
		}
		p.pass(t, false) // due: the mode changed
		if got := p.names(t); got != "" {
			t.Fatalf("made auto, within the channel's delay: %q", got)
		}
		clock = clock.Add(61 * time.Minute)
		p.pass(t, false)
		if got := p.names(t); got != "tresor@1.0" {
			t.Fatalf("made auto: %q", got)
		}
		if _, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "publisher:ci", store.RuleManual); err != nil {
			t.Fatal(err)
		}
		p.land(t, "tresor", "1.1")
		p.land(t, "geo", "1.0")
		p.pass(t, false)
		clock = clock.Add(61 * time.Minute)
		p.pass(t, true)
		if got := p.names(t); got != "tresor@1.0" {
			t.Fatalf("back to manual: %q", got)
		}
		if s, err := p.rel.Source(ctx, admin, "acme", "prod", "geo"); err != nil || s.Mode != store.RuleFollow || s.Waiting != "1.0" {
			t.Fatalf("a new name of a manual follow: %+v %v", s, err)
		}
		tn, _ := p.st.GetTenant(ctx, "acme")
		evs, err := p.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "follow.set"})
		if err != nil || len(evs) != 3 || !strings.Contains(evs[0].Data, `"before":"auto"`) || !strings.Contains(evs[0].Data, `"mode":"manual"`) ||
			!strings.Contains(evs[2].Data, `"mode":"manual"`) || strings.Contains(evs[2].Data, "before") {
			t.Fatalf("follow.set: %+v %v", evs, err)
		}
	})
}

// Spec 0033's grants check under the API's authorizer, the tenant's grants (as the placement pass
// runs in kista serve): a follow of a publisher takes the name the publisher holds publish on, and
// skips one it does not.
func TestFollowUnderGrants(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		en.rel.Authz = authz.Grants{Store: en.st, Auths: &auth.TenantAuths{Store: en.st}}
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error {
				return tx.InsertGrant(ctx, &store.Grant{TenantID: p.ci.TenantID, Kind: store.PrincipalPublisher, PublisherID: p.ci.ID,
					Package: "geo", PackageType: pkgtype.Default, Verbs: []string{store.VerbPublish}, CreatedBy: "os:1:t"})
			})
		})
		if _, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "publisher:ci", ""); err != nil {
			t.Fatal(err)
		}
		p.land(t, "geo", "1.0")
		p.land(t, "secret", "1.0")
		p.pass(t, false)
		if got := p.names(t); got != "geo@1.0" {
			t.Fatalf("the follow took %q", got)
		}
		v, err := p.rel.Follow(ctx, admin, "acme", "prod", "publisher:ci")
		if err != nil || len(v.Skips) != 1 || !strings.HasPrefix(v.Skips["secret"], "the publisher may not publish it") {
			t.Fatalf("the follow's skips: %+v %v", v, err)
		}
	})
}

// serves is what a channel's snapshot serves of a name on v2.0.0 linux_amd64, as source@version
// (the publisher's name, or tenant), "" for nothing.
func (p placing) serves(t *testing.T, channel, name string, names map[string]string) string {
	t.Helper()
	ch, err := p.st.GetChannel(ctx, "acme", channel)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := (&release.Snapshots{Store: p.st}).Get(ctx, ch)
	if err != nil {
		t.Fatal(err)
	}
	c := snap.Flat("v2.0.0", "linux_amd64", name, release.Everything)
	if c == nil {
		return ""
	}
	return names[c.Source] + "@" + c.PackageVersion
}

// skipsIn are a channel's follow.skip events as "name source winner", oldest first.
func (p placing) skipsIn(t *testing.T, channel string) []string {
	t.Helper()
	tn, _ := p.st.GetTenant(ctx, "acme")
	evs, err := p.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "follow.skip", Ascending: true, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		var d struct{ Source, Name, Winner string }
		if err := json.Unmarshal([]byte(e.Data), &d); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(e.Subject, "channel:"+channel+"/") {
			out = append(out, d.Name+" "+d.Source+" "+d.Winner)
		}
	}
	return out
}

// precedence is a placing with a second publisher, other, and prod following ci (set first) and
// other (set a second later), ci's follow in mode ciMode.
type precedence struct {
	placing
	other  store.Publisher
	byName map[string]string // a source → the publisher's name
	clock  *time.Time
}

func newPrecedence(t *testing.T, en *env, ciMode string) precedence {
	t.Helper()
	clock := pastClock()
	en.st.Now = func() time.Time { return clock }
	en.rel.Authz = allowAll{}
	p := newPlacing(t, en)
	other := store.Publisher{TenantID: p.ci.TenantID, Name: "other"}
	must(t, func() error {
		return p.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &other) })
	})
	if _, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "publisher:ci", ciMode); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Second)
	if _, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "publisher:other", ""); err != nil {
		t.Fatal(err)
	}
	return precedence{placing: p, other: other, clock: &clock,
		byName: map[string]string{store.PublisherSource(p.ci.ID): "ci", store.PublisherSource(other.ID): "other"}}
}

// by lands a build of a name's version into the catalogue as ci or other (for a DuckDB version).
func (pr precedence) by(t *testing.T, who, name, version, duckdb string) {
	t.Helper()
	m := cpp(version)
	m.DuckDBVersion = duckdb
	a := pr.pub
	if who == "other" {
		a = authzOf(pr.other)
	}
	if _, _, err := pr.pubs.AddToCatalogue(ctx, a, "acme", bytes.NewReader(built(t, m, name+"_duckdb_cpp_init", who)),
		publish(name, version, "linux_amd64")); err != nil {
		t.Fatalf("%s's %s %s: %v", who, name, version, err)
	}
}

// Spec 0053 phase 4a, the precedence decided after review: a rule of a name stays, whoever wrote it.
// An arrival's rule of a later follow's source becomes that follow's, the earlier follow offering the
// name losing it; an administrator's rule naming the later follow's source stays as it is; a name
// the later follow took first stays its own when the earlier follow's source brings it, even builds
// the channel cannot serve; a name with no rule goes to the follow set first among those offering it
// (a build of it the channel can serve): an earlier follow whose builds do not fit the channel
// neither takes it nor stands in the way of the later one. Each serves what the rule names, and a
// loss is told as follow.skip.
func TestFollowPrecedence(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		pr := newPrecedence(t, en, "")
		must(t, func() error {
			_, err := pr.ten.AddVersion(ctx, admin, "v2.1.0", "release", []string{"v1.5.6", "v2.0.0"})
			return err
		})
		// arr: other's publication straight into prod (an arrival's rule of other's source)
		if _, _, err := pr.pubs.Add(ctx, authzOf(pr.other), "acme", "prod", bytes.NewReader(built(t, cpp("0.9"), "arr_duckdb_cpp_init", "other")),
			publish("arr", "0.9", "linux_amd64")); err != nil {
			t.Fatal(err)
		}
		pr.by(t, "ci", "arr", "1.0", "v2.0.0")
		pr.by(t, "other", "arr", "1.1", "v2.0.0")
		// adm: an administrator's auto rule naming other
		if _, err := pr.rel.SetSource(ctx, admin, "acme", "prod", "adm", "publisher:other", store.RuleAuto); err != nil {
			t.Fatal(err)
		}
		pr.by(t, "ci", "adm", "1.0", "v2.0.0")
		pr.by(t, "other", "adm", "2.0", "v2.0.0")
		// both: no rule, both offer it
		pr.by(t, "ci", "both", "1.0", "v2.0.0")
		pr.by(t, "other", "both", "2.0", "v2.0.0")
		// fit: no rule, ci's builds are for a DuckDB version prod does not serve
		pr.by(t, "ci", "fit", "1.0", "v2.1.0")
		pr.by(t, "other", "fit", "1.0", "v2.0.0")
		// blk: no rule, ci's build blocked in the tenant: other's is placed
		pr.by(t, "ci", "blk", "1.0", "v2.0.0")
		pr.by(t, "other", "blk", "1.0", "v2.0.0")
		vs, err := pr.rel.CatalogueVersions(ctx, admin, "acme", "duckdb_extension", "publisher:ci", "blk")
		if err != nil || len(vs) != 1 {
			t.Fatal(vs, err)
		}
		if _, _, err := pr.rel.Block(ctx, admin, "acme", vs[0].Builds[0].BodyHash, "CVE"); err != nil {
			t.Fatal(err)
		}
		// kept: other's first; ci's (another DuckDB version) comes later
		pr.by(t, "other", "kept", "1.0", "v2.0.0")
		pr.pass(t, false)
		want := map[string]string{"arr": "other@1.1", "adm": "other@2.0", "both": "ci@1.0", "fit": "other@1.0", "blk": "other@1.0", "kept": "other@1.0"}
		for n, w := range want {
			if got := pr.serves(t, "prod", n, pr.byName); got != w {
				t.Errorf("prod serves %s: %q, want %q", n, got, w)
			}
		}
		if s, err := pr.rel.Source(ctx, admin, "acme", "prod", "adm"); err != nil || s.Mode != store.RuleAuto || s.Source != "publisher:other" {
			t.Fatalf("the administrator's rule: %+v %v", s, err)
		}
		if s, err := pr.rel.Source(ctx, admin, "acme", "prod", "arr"); err != nil || s.Mode != store.RuleFollow || s.Source != "publisher:other" {
			t.Fatalf("the arrival's rule, the later follow's: %+v %v", s, err)
		}
		if s, err := pr.rel.Source(ctx, admin, "acme", "prod", "fit"); err != nil || s.Mode != store.RuleFollow || s.Source != "publisher:other" {
			t.Fatalf("fit, the follow offering a build prod serves: %+v %v", s, err)
		}
		skips := strings.Join(pr.skipsIn(t, "prod"), ", ")
		for _, s := range []string{"arr publisher:ci publisher:other", "adm publisher:ci publisher:other", "both publisher:other publisher:ci"} {
			if !strings.Contains(skips, s) {
				t.Errorf("follow.skip %q missing: %q", s, skips)
			}
		}
		if strings.Contains(skips, "kept") || strings.Contains(skips, "fit publisher:other") || strings.Contains(skips, "blk publisher:other") ||
			strings.Count(skips, ",")+1 > 5 {
			t.Fatalf("follow.skip: %q", skips)
		}
		// ci brings kept (a build prod cannot serve, then one it can): other's rule stays, and serves
		*pr.clock = pr.clock.Add(time.Minute)
		pr.by(t, "ci", "kept", "2.0", "v2.1.0")
		pr.by(t, "ci", "kept", "3.0", "v2.0.0")
		pr.by(t, "other", "kept", "1.1", "v2.0.0")
		pr.pass(t, false)
		if got := pr.serves(t, "prod", "kept", pr.byName); got != "other@1.1" {
			t.Fatalf("prod serves kept: %q", got)
		}
		if skips := pr.skipsIn(t, "prod"); skips[len(skips)-1] != "kept publisher:ci publisher:other" {
			t.Fatalf("kept's loss: %q", skips)
		}
	})
}

// Spec 0053 phase 4a: a DuckDB version added to a channel makes its follows look again (due_at): a
// name whose only build was for that version is taken and placed by the next pass, not the hourly
// sweep.
func TestFollowDue(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		pr := newPrecedence(t, en, "")
		must(t, func() error {
			_, err := pr.ten.AddVersion(ctx, admin, "v2.1.0", "release", []string{"v1.5.6", "v2.0.0"})
			return err
		})
		pr.by(t, "ci", "late", "1.0", "v2.1.0")
		pr.pass(t, false)
		if s, err := pr.rel.Source(ctx, admin, "acme", "prod", "late"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a name prod cannot serve, taken: %+v %v", s, err)
		}
		*pr.clock = pr.clock.Add(time.Minute)
		must(t, func() error {
			_, err := pr.ten.SetChannelVersions(ctx, admin, "acme", "prod", []string{"v2.1.0"}, nil)
			return err
		})
		pr.pass(t, false) // not a sweep: the follow is due
		ch, _ := pr.st.GetChannel(ctx, "acme", "prod")
		rs, err := pr.st.ListReleases(ctx, ch.ID, "late")
		if err != nil || len(rs) != 1 || rs[0].PackageVersion != "1.0" {
			t.Fatalf("placed after the version was added: %+v %v", rs, err)
		}
	})
}

// Spec 0053 phase 4a, the precedence decided after review, with an earlier manual follow and a
// channel's delay: a name the later (auto) follow took stays its own, and is served once the delay
// has passed; the earlier manual follow bringing it loses it, and other's new version is placed after
// the delay; a name with no rule goes to the earlier manual follow, and nothing of it is served.
func TestFollowPrecedenceManualDelay(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		pr := newPrecedence(t, en, store.RuleManual)
		if _, err := pr.rel.SetChannelHold(ctx, admin, "acme", "prod", time.Hour); err != nil {
			t.Fatal(err)
		}
		pr.by(t, "other", "late", "1.0", "v2.0.0")
		pr.by(t, "ci", "both", "1.0", "v2.0.0")
		pr.by(t, "other", "both", "2.0", "v2.0.0")
		pr.pass(t, false)
		if got := pr.serves(t, "prod", "late", pr.byName); got != "" {
			t.Fatalf("within the delay: %q", got)
		}
		*pr.clock = pr.clock.Add(61 * time.Minute)
		pr.pass(t, false)
		if got := pr.serves(t, "prod", "late", pr.byName) + " " + pr.serves(t, "prod", "both", pr.byName); got != "other@1.0 " {
			t.Fatalf("after the delay: %q", got)
		}
		if s, err := pr.rel.Source(ctx, admin, "acme", "prod", "both"); err != nil || s.Source != "publisher:ci" || s.Waiting != "1.0" {
			t.Fatalf("both, the earlier manual follow's: %+v %v", s, err)
		}
		*pr.clock = pr.clock.Add(time.Minute)
		pr.by(t, "ci", "late", "2.0", "v2.0.0")
		pr.by(t, "other", "late", "1.1", "v2.0.0")
		pr.pass(t, false)
		*pr.clock = pr.clock.Add(61 * time.Minute)
		pr.pass(t, false)
		if got := pr.serves(t, "prod", "late", pr.byName); got != "other@1.1" {
			t.Fatalf("late after ci brought it: %q", got)
		}
		skips := strings.Join(pr.skipsIn(t, "prod"), ", ")
		if !strings.Contains(skips, "both publisher:other publisher:ci") || !strings.Contains(skips, "late publisher:ci publisher:other") {
			t.Fatalf("follow.skip: %q", skips)
		}
	})
}
