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
// skips one the publisher may not publish in the channel. Precedence: a named rule wins over a
// follow; between two follows the first set wins, taking over a name a later follow took first; the
// loser is told once per new build (follow.skip). Once removed, a follow places nothing more, and its
// rules keep completing the versions they hold; a removed source's follows go with it.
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
		if err != nil || len(v.Skips) != 1 || v.Skips["shared"] != "a follow of the channel set before this one takes it" {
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
		// a sweep with nothing new tells nothing again; ci's late takes the name over from the later follow
		p.pass(t, true)
		if n := len(p.followSkips(t)); n != 2 {
			t.Fatalf("losses told again: %d", n)
		}
		p.land(t, "late", "1.1")
		p.land(t, "tresor", "1.1")
		p.pass(t, false)
		if s, err := p.rel.Source(ctx, admin, "acme", "prod", "late"); err != nil || s.Source != "publisher:ci" || s.Mode != store.RuleFollow {
			t.Fatalf("late, taken over by the follow set first: %+v %v", s, err)
		}
		if got := p.names(t); got != "arrived@0.9 arrived@1.0 geo@1.0 shared@1.0 tresor@1.0 late@1.0 late@1.1 tresor@1.1" {
			t.Fatalf("a new version, and a name taken over: %q", got)
		}
		byOther("shared", "2.1") // a new build of a lost name: told again
		byOther("late", "2.0")
		p.pass(t, false)
		if got := strings.Join(p.followSkips(t)[2:], ", "); got != "publisher:other late publisher:ci, publisher:other shared publisher:ci" {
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
		if got := p.names(t); got != "arrived@0.9 arrived@1.0 geo@1.0 shared@1.0 tresor@1.0 late@1.0 late@1.1 tresor@1.1 tresor@1.1" {
			t.Fatalf("after the follow was removed: %q", got)
		}
		// a removed source's follows go with it
		if _, err := p.rel.SetFollow(ctx, admin, "acme", "staging", "publisher:other", ""); err != nil {
			t.Fatal(err)
		}
		must(t, func() error {
			return p.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.DeletePublisher(ctx, other.TenantID, "other") })
		})
		if fs, err := p.rel.Follows(ctx, admin, "acme", "staging"); err != nil || len(fs) != 0 {
			t.Fatalf("a removed source's follow: %+v %v", fs, err)
		}
	})
}

// Spec 0053 phase 4a: a follow has a mode as a rule has. A manual follow takes its source's names
// (their rules, mode follow) and places no new version: each waits for an administrator (and is told,
// source.waiting); made auto, the pass places what waits; back to manual, nothing more is placed. A
// follow's mode is told (follow.set with before), and setting the same mode again changes nothing.
func TestFollowMode(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.rel.Authz = publishes{"tresor": true, "geo": true}
		p := newPlacing(t, en)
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
		p.pass(t, false) // due: the mode changed
		if got := p.names(t); got != "tresor@1.0" {
			t.Fatalf("made auto: %q", got)
		}
		if _, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "publisher:ci", store.RuleManual); err != nil {
			t.Fatal(err)
		}
		p.land(t, "tresor", "1.1")
		p.land(t, "geo", "1.0")
		p.pass(t, false)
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
