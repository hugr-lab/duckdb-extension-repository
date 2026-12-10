package release_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// placing is a tenant publishing with one of its keys into staging (spec 0053 phase 5a-3: the
// tenant's own source, tenant:acme), and a pass over every rule.
type placing struct {
	*env
	pubs     *release.Service
	pub      authz.Actor // a publisher key's actor, publisher:acme
	tenantID string
	own      string // the tenant's own source, tenant:<id>
}

func newPlacing(t *testing.T, en *env) placing {
	t.Helper()
	en.staging(t)
	prod, err := en.st.GetChannel(ctx, "acme", "prod")
	if err != nil {
		t.Fatal(err)
	}
	pubs := *en.rel
	pubs.Authz = allowAll{}
	return placing{env: en, pubs: &pubs, pub: keyActor, tenantID: prod.TenantID, own: store.TenantSource(prod.TenantID)}
}

// publish publishes a build of tresor into the catalogue with the tenant's key (spec 0053 phase 4d: the one
// publication) and places its version in staging by hand, as an administrator.
func (p placing) publish(t *testing.T, m extfile.Metadata) {
	t.Helper()
	p.publishWith(t, m, publish("tresor", m.ExtensionVersion, m.Platform))
}

func (p placing) publishWith(t *testing.T, m extfile.Metadata, o release.AddOptions) {
	t.Helper()
	entry := "tresor_duckdb_cpp_init"
	if m.ABI == extfile.ABICStruct {
		entry = "tresor_init_c_api"
	}
	if _, _, err := p.pubs.AddToCatalogue(ctx, p.pub, "acme", bytes.NewReader(built(t, m, entry)), o); err != nil {
		t.Fatalf("publish %s: %v", m.ExtensionVersion, err)
	}
	if _, _, err := p.rel.Place(ctx, admin, "acme", "staging", "tresor", release.PlaceOptions{Source: "tenant:acme", Version: m.ExtensionVersion,
		Private: o.Private}); err != nil {
		t.Fatalf("place %s in staging: %v", m.ExtensionVersion, err)
	}
}

// publishPlaced publishes a build into the catalogue as the actor a (spec 0053 phase 4d: the one
// publication) and places its version in channel by hand, as an administrator: what a publication on
// a channel's route did until then. It answers the build's release and whether it existed.
func publishPlaced(t *testing.T, en *env, pubs *release.Service, a authz.Actor, channel string, file []byte, name, version string) (store.Release, bool, error) {
	t.Helper()
	b, _, err := pubs.AddToCatalogue(ctx, a, "acme", bytes.NewReader(file), publish(name, version, "linux_amd64"))
	if err != nil {
		return store.Release{}, false, err
	}
	label, err := en.st.SourceLabel(ctx, b.Source)
	if err != nil {
		t.Fatal(err)
	}
	rs, existed, err := en.rel.Place(ctx, admin, "acme", channel, name, release.PlaceOptions{Source: label, Version: version})
	for _, r := range rs {
		if r.BuildID == b.ID {
			return r, existed, err
		}
	}
	return store.Release{}, existed, err
}

// pass runs the placement pass over the due rules, or every rule.
func (p placing) pass(t *testing.T, sweep bool) {
	t.Helper()
	(&release.Placer{Service: p.rel, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, sweep)
}

// prod lists prod's releases of tresor as version@slot:state, oldest first.
func (p placing) prod(t *testing.T) string {
	t.Helper()
	ch, err := p.st.GetChannel(ctx, "acme", "prod")
	if err != nil {
		t.Fatal(err)
	}
	rs, err := p.st.ListReleases(ctx, ch.ID, "tresor")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rs {
		out = append(out, r.PackageVersion+"@"+r.Slot+":"+r.State)
	}
	slices.Reverse(out)
	return strings.Join(out, " ")
}

// Spec 0033: an auto rule places, per cell, each newer version of its source that the channel
// serves; a version yanked there is not placed again, nor one older than what the cell had.
func TestPlaceAuto(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		p.publish(t, cpp("1.0"))
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "tresor", "tenant:acme", "auto"); err != nil {
			t.Fatal(err)
		}
		p.pass(t, false)
		if got := p.prod(t); got != "1.0@v2.0.0:active" {
			t.Fatalf("after the first pass: %q", got)
		}
		p.publish(t, cpp("1.1"))
		p.pass(t, false)
		if got := p.prod(t); got != "1.0@v2.0.0:active 1.1@v2.0.0:active" {
			t.Fatalf("a newer version: %q", got)
		}
		ch, _ := p.st.GetChannel(ctx, "acme", "prod")
		rs, _ := p.st.ListReleases(ctx, ch.ID, "tresor")
		if _, err := p.rel.Apply(ctx, admin, "acme", "prod", "tresor", rs[0].ID, release.Yank, 0); err != nil {
			t.Fatal(err)
		}
		p.publish(t, cpp("1.0.5")) // older than 1.1, which the cell had
		p.pass(t, true)
		if got := p.prod(t); got != "1.0@v2.0.0:active 1.1@v2.0.0:yanked" {
			t.Fatalf("yanked or older placed: %q", got)
		}
		// a C API build newer than everything serves the DuckDB version; an older cpp one after it does not
		p.publish(t, capi("2.0", "v1.2.0"))
		p.publish(t, cpp("1.5"))
		p.pass(t, false)
		if got := p.prod(t); got != "1.0@v2.0.0:active 1.1@v2.0.0:yanked 2.0@capi:1:active" {
			t.Fatalf("a C API build, then an older cpp one: %q", got)
		}
		// the rule's view: its mode, the version held and the newest in the catalogue
		v, err := p.rel.Source(ctx, admin, "acme", "prod", "tresor")
		if err != nil || v.Mode != "auto" || v.Current != "2.0" || v.Newest != "2.0" {
			t.Fatalf("the view: %+v %v", v, err)
		}
		// a pass again places nothing more
		p.pass(t, false)
		if got := p.prod(t); got != "1.0@v2.0.0:active 1.1@v2.0.0:yanked 2.0@capi:1:active" {
			t.Fatalf("after a pass again: %q", got)
		}
	})
}

// Spec 0033 (the owner's choice): a manual rule places no new version, but completes the versions the
// channel holds: a build of one for a DuckDB version the channel serves is placed, when the channel
// starts serving that version too; not current where a newer version serves the cell, and private
// where the version is private in the channel.
func TestPlaceManualCompletes(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		must(t, func() error {
			_, err := p.ten.AddVersion(ctx, admin, "v2.1.0", "release", []string{"v1.5.6", "v2.0.0"})
			return err
		})
		must(t, func() error {
			_, err := p.ten.SetChannelVersions(ctx, admin, "acme", "staging", []string{"v2.1.0"}, nil)
			return err
		})
		p.publish(t, cpp("1.0"))
		p.publish(t, cpp("1.1"))
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "tresor", "tenant:acme", "manual"); err != nil {
			t.Fatal(err)
		}
		for _, v := range []string{"1.0", "1.1"} {
			if _, _, err := p.rel.Place(ctx, admin, "acme", "prod", "tresor", release.PlaceOptions{Source: "tenant:acme", Version: v}); err != nil {
				t.Fatal(err)
			}
		}
		ch, _ := p.st.GetChannel(ctx, "acme", "prod")
		rs, _ := p.st.ListReleases(ctx, ch.ID, "tresor")
		for _, r := range rs {
			if r.PackageVersion == "1.0" {
				if _, err := p.rel.Apply(ctx, admin, "acme", "prod", "tresor", r.ID, release.SetPrivate, 0); err != nil {
					t.Fatal(err)
				}
			}
		}
		p.publish(t, cpp("2.0"))
		on21 := func(v string) extfile.Metadata {
			m := cpp(v)
			m.DuckDBVersion = "v2.1.0"
			return m
		}
		p.publish(t, on21("1.1"))
		p.pass(t, false)
		if got := p.prod(t); got != "1.0@v2.0.0:active 1.1@v2.0.0:active" {
			t.Fatalf("placed for a DuckDB version prod does not serve: %q", got)
		}
		must(t, func() error {
			_, err := p.ten.SetChannelVersions(ctx, admin, "acme", "prod", []string{"v2.1.0"}, nil)
			return err
		})
		p.pass(t, false) // the version added makes the rule due again
		if got := p.prod(t); got != "1.0@v2.0.0:active 1.1@v2.0.0:active 1.1@v2.1.0:active" {
			t.Fatalf("after v2.1.0: %q", got)
		}
		p.publish(t, on21("1.0")) // older than the cell's 1.1: placed, not current
		p.pass(t, false)
		if got := p.prod(t); got != "1.0@v2.0.0:active 1.1@v2.0.0:active 1.1@v2.1.0:active 1.0@v2.1.0:active" {
			t.Fatalf("after 1.0 for v2.1.0: %q", got)
		}
		rs, _ = p.st.ListReleases(ctx, ch.ID, "tresor")
		for _, r := range rs {
			if r.Slot != "v2.1.0" {
				continue
			}
			if r.PackageVersion == "1.0" && (r.Seq != 0 || r.Visibility != store.Private) || r.PackageVersion == "1.1" && r.Seq == 0 {
				t.Fatalf("a completion: %s seq %d %s", r.PackageVersion, r.Seq, r.Visibility)
			}
		}
	})
}

// Spec 0053 phase 5a-3: the tenant's own source is the pass's as any source is (before, everyone
// who may publish in it, never placed by the pass): its manual rule in prod completes the version it
// holds with the build of it for another DuckDB version, arrived through staging.
func TestPlaceTenantSource(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		must(t, func() error {
			_, err := p.ten.AddVersion(ctx, admin, "v2.1.0", "release", []string{"v1.5.6", "v2.0.0"})
			return err
		})
		for _, ch := range []string{"staging", "prod"} {
			must(t, func() error {
				_, err := p.ten.SetChannelVersions(ctx, admin, "acme", ch, []string{"v2.1.0"}, nil)
				return err
			})
		}
		if _, _, err := en.addTo(t, "prod", built(t, cpp("1.0"), "tresor_duckdb_cpp_init"), release.AddedOptions{Name: "tresor"}); err != nil {
			t.Fatal(err)
		}
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "tresor", "tenant:acme", "manual"); err != nil {
			t.Fatal(err)
		}
		m := cpp("1.0")
		m.DuckDBVersion = "v2.1.0"
		if _, err := p.rel.SetSource(ctx, admin, "acme", "staging", "tresor", "tenant:acme", ""); err != nil {
			t.Fatal(err)
		}
		if _, _, err := en.addTo(t, "staging", built(t, m, "tresor_duckdb_cpp_init", "other"), release.AddedOptions{Name: "tresor"}); err != nil {
			t.Fatal(err)
		}
		p.pass(t, true)
		if got := p.prod(t); got != "1.0@v2.0.0:active 1.0@v2.1.0:active" {
			t.Fatalf("the tenant's version completed in prod: %q", got)
		}
	})
}

// promoter allows promote, administering nothing: a promote holder (spec 0053: it places what the
// previous channel of the order serves).
type promoter struct{}

func (promoter) Allow(_ context.Context, _ authz.Actor, v authz.Verb, _ authz.Resource) error {
	if v == authz.VerbPromote {
		return nil
	}
	return authz.ErrDenied
}

// Spec 0033, spec 0053 phase 4a: a placement by hand takes promote and is the manual rule (it needs
// none set before; the insert writes it with the release); a channel administrator places any build
// of the catalogue; a promote holder only a version live (active or deprecated) in the channel's
// previous channel of the order, which serves the name from the source, private where it is private
// there; anything else (no previous channel, another channel, no such source or version, a previous
// channel serving the name from another source) it learns nothing of (404), a withdrawn version is
// refused; never another source's name.
func TestPlaceByHand(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		p.publish(t, cpp("1.0")) // the key's 1.0, active and public in staging
		promoting := *p.rel
		promoting.Authz = promoter{}
		place := func(s *release.Service, v string) ([]store.Release, bool, error) {
			return s.Place(ctx, admin, "acme", "prod", "tresor", release.PlaceOptions{Source: "tenant:acme", Version: v})
		}
		if _, _, err := place(&promoting, "1.0"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a promote holder where prod has no previous channel: %v", err)
		}
		if _, err := p.ten.SetChannelOrder(ctx, admin, "acme", "", []store.OrderEdge{{Channel: "staging", Next: "prod"}}, ""); err != nil {
			t.Fatal(err)
		}
		if _, _, err := promoting.Place(ctx, admin, "acme", "prod", "tresor", release.PlaceOptions{Source: "upstream:nope", Version: "1.0"}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a promote holder naming no source: %v", err)
		}
		if _, _, err := p.rel.Place(ctx, admin, "acme", "prod", "tresor", release.PlaceOptions{Source: "tenant:acme", Version: "9.9"}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a version the catalogue lacks: %v", err)
		}
		// 1.1 is in the catalogue only: not live in staging, so not the promote holder's to place
		p.toCatalogue(t, cpp("1.1"))
		if _, _, err := place(&promoting, "1.1"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a promote holder placing a version staging does not serve: %v", err)
		}
		if v, err := p.rel.Source(ctx, admin, "acme", "prod", "tresor"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a refused placement wrote a rule: %+v %v", v, err)
		}
		// nor once live in another channel than the previous one
		must(t, func() error {
			_, err := en.ten.CreateChannel(ctx, admin, "acme", "beta", store.ChannelSigned, "")
			return err
		})
		must(t, func() error {
			_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "beta", []string{"v2.0.0"}, nil)
			return err
		})
		en.addKey(t, "beta", "b.pem", true)
		if _, _, err := p.rel.Place(ctx, admin, "acme", "beta", "tresor", release.PlaceOptions{Source: "tenant:acme", Version: "1.1"}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := place(&promoting, "1.1"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a promote holder placing a version live in another channel: %v", err)
		}
		// what staging serves, where prod has no rule: placed, private as it is private in staging, and
		// the placement is the manual rule
		rels, err := p.rel.List(ctx, admin, "acme", "staging", "tresor")
		if err != nil || len(rels) != 1 {
			t.Fatalf("staging's release: %+v %v", rels, err)
		}
		if _, err := p.rel.Apply(ctx, admin, "acme", "staging", "tresor", rels[0].ID, release.SetPrivate, 0); err != nil {
			t.Fatal(err)
		}
		rs, existed, err := place(&promoting, "1.0")
		if err != nil || existed || len(rs) != 1 || rs[0].Origin != store.OriginPlacement || rs[0].Visibility != store.Private {
			t.Fatalf("placed by a promote holder: %+v %v %v", rs, existed, err)
		}
		v, err := p.rel.Source(ctx, admin, "acme", "prod", "tresor")
		if err != nil || v.Mode != "manual" || v.Source != "tenant:acme" {
			t.Fatalf("the rule the placement wrote: %+v %v", v, err)
		}
		tn, _ := p.st.GetTenant(ctx, "acme")
		if evs, err := p.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "source.set"}); err != nil || len(evs) == 0 ||
			evs[0].Subject != "channel:prod/ext:tresor" || strings.Contains(evs[0].Data, `"arrival"`) || !strings.Contains(evs[0].Data, `"mode":"manual"`) {
			t.Fatalf("the manual rule's event: %+v %v", evs, err)
		}
		if _, existed, err := place(&promoting, "1.0"); err != nil || !existed {
			t.Fatalf("placed again: %v %v", existed, err)
		}
		// a channel administrator places any build of the catalogue
		if rs, _, err := place(p.rel, "1.1"); err != nil || len(rs) != 1 {
			t.Fatalf("an administrator placing 1.1: %+v %v", rs, err)
		}
		// a version live in staging, taken back since: refused
		p.publish(t, cpp("1.3"))
		if _, err := p.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "tresor", "1.3", "CVE"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := place(&promoting, "1.3"); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("a promote holder placing a withdrawn version: %v", err)
		}
		// a key's private build (the tenant's own source), made public in staging: a promote holder
		// places it public, as the previous channel serves it (as a promotion would)
		o := publish("tresor", "1.5", "linux_amd64")
		o.Private = true
		p.publishWith(t, cpp("1.5"), o)
		rels, err = p.rel.List(ctx, admin, "acme", "staging", "tresor")
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rels {
			if r.PackageVersion == "1.5" {
				if _, err := p.rel.Apply(ctx, admin, "acme", "staging", "tresor", r.ID, release.SetPublic, 0); err != nil {
					t.Fatal(err)
				}
			}
		}
		if rs, _, err := place(&promoting, "1.5"); err != nil || len(rs) != 1 || rs[0].Visibility != store.Public {
			t.Fatalf("the tenant's private build, public in staging, placed by a promote holder: %+v %v", rs, err)
		}
		// an upstream's build placed into staging, which serves the name from the tenant: refused
		u := upstreamOf(t, en, "theirs")
		landUpstream(t, en, u, "tresor", "3.0", "v2.0.0")
		if _, _, err := p.rel.Place(ctx, admin, "acme", "staging", "tresor", release.PlaceOptions{Source: "upstream:theirs", Version: "3.0"}); !errors.Is(err, release.ErrOtherSource) {
			t.Fatalf("the upstream's in staging: %v", err)
		}
		// staging switched to the upstream: the tenant's 1.4, live there, is no longer what staging serves
		p.publish(t, cpp("1.4"))
		if _, err := p.rel.SetSource(ctx, admin, "acme", "staging", "tresor", "upstream:theirs", ""); err != nil {
			t.Fatal(err)
		}
		if _, _, err := place(&promoting, "1.4"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a promote holder placing what staging no longer serves: %v", err)
		}
		if _, _, err := p.rel.Place(ctx, admin, "acme", "prod", "tresor", release.PlaceOptions{Source: "upstream:theirs", Version: "1.0"}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the upstream has no build of 1.0: %v", err)
		}
		// the catalogue: the entry, its versions, its builds and where they are released
		es, err := p.rel.Catalogue(ctx, admin, "acme", pkgtype.DuckDBExtension, []string{"tenant:acme"}, "tresor")
		if err != nil || len(es) != 1 || es[0].Source != "tenant:acme" || strings.Join(es[0].Versions, " ") != "1.5 1.4 1.3 1.1 1.0" ||
			es[0].Rules["prod"] != "manual" || es[0].Rules["staging"] != "" {
			t.Fatalf("the catalogue: %+v %v", es, err)
		}
		vs, err := p.rel.CatalogueVersions(ctx, admin, "acme", pkgtype.DuckDBExtension, "tenant:acme", "tresor")
		if err != nil || len(vs) != 5 || vs[4].Version != "1.0" || len(vs[4].Builds) != 1 || len(vs[4].Builds[0].Placed) != 2 {
			t.Fatalf("the entry: %+v %v", vs, err)
		}
	})
}

// keyActor is a publisher key's actor, as its signed request makes it (spec 0053 phase 5a-3: every
// key of the tenant is one actor, publisher:acme).
var keyActor = authz.Actor{Kind: authz.ActorPublisher, ID: "acme", Tenant: "acme"}

// upstreamOf adds an upstream of the tenant (a second source, beside the tenant's own).
func upstreamOf(t *testing.T, en *env, name string) store.Upstream {
	t.Helper()
	return upstreamIn(t, en, "acme", name)
}

// upstreamIn adds an upstream of a tenant.
func upstreamIn(t *testing.T, en *env, tenant, name string) store.Upstream {
	t.Helper()
	tn, err := en.st.GetTenant(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	u := store.Upstream{TenantID: tn.ID, Name: name, Kind: store.UpstreamRepo, Prefix: "https://" + name + ".example/acme/stable",
		Mode: store.ModeMirror, FetchMode: store.FetchEager, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t"}
	must(t, func() error {
		return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
	})
	return u
}

// landUpstream lands an upstream's build of a name's version for a DuckDB version in the catalogue,
// its cell holding it: what a run brings (checked, public). Its body hash is the build's own.
func landUpstream(t *testing.T, en *env, u store.Upstream, name, version, duckdb string) store.Build {
	t.Helper()
	sum := sha256.Sum256([]byte(u.ID + "/" + name + "/" + version + "/" + duckdb))
	return landUpstreamBody(t, en, u, name, version, duckdb, hex.EncodeToString(sum[:]))
}

// landUpstreamBody is landUpstream with a given body (its hash).
func landUpstreamBody(t *testing.T, en *env, u store.Upstream, name, version, duckdb, hash string) store.Build {
	t.Helper()
	b := store.Build{Source: store.UpstreamSource(u.ID), Name: name, PackageVersion: version, Platform: "linux_amd64",
		ABI: store.ABICPP, DuckDBVersion: duckdb, BodyHash: hash, Origin: store.OriginUpstream, Visibility: store.Public,
		Checked: true, CreatedBy: "system:upstream:acme/" + u.Name}
	must(t, func() error {
		return en.st.InTx(ctx, "", func(tx *store.Tx) error {
			if err := tx.FindOrInsertBuild(ctx, u.TenantID, &b); err != nil {
				return err
			}
			if err := tx.SetLanded(ctx, b.ID); err != nil {
				return err
			}
			return tx.PutCell(ctx, store.UpstreamCell{UpstreamID: u.ID, DuckDBVersion: duckdb, Platform: "linux_amd64", Name: name,
				BodyHash: hash, Outcome: store.CellLanded, FetchedAt: time.Now()})
		})
	})
	return b
}

// bodyOf is a build's body hash.
func bodyOf(t *testing.T, en *env, buildID string) string {
	t.Helper()
	var hash string
	must(t, func() error {
		return en.st.InTx(ctx, "", func(tx *store.Tx) error {
			b, err := tx.GetBuild(ctx, buildID)
			hash = b.BodyHash
			return err
		})
	})
	return hash
}
