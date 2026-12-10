package release_test

import (
	"bytes"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-5: every tenant reads every source. A tenant follows another tenant's own source,
// and the placement pass places what that source publishes into the follower's channel, the newer
// version as it arrives; the follower reads the source's entry in its catalogue, its rules beside it;
// a rule and a placement by hand take it as well. Another tenant's upstream is followed, ruled and
// placed by no one but its tenant until 5b-6 (400, the interim).
func TestFollowAnotherTenant(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		must(t, func() error { _, err := en.ten.CreateTenant(ctx, admin, "beta", ""); return err })
		for _, ch := range []string{"prod", "dev"} {
			must(t, func() error {
				_, err := en.ten.CreateChannel(ctx, admin, "beta", ch, store.ChannelSigned, "")
				return err
			})
			must(t, func() error {
				_, err := en.ten.SetChannelVersions(ctx, admin, "beta", ch, []string{"v2.0.0"}, nil)
				return err
			})
			must(t, func() error { return signer.GenerateKeyFile(filepath.Join(en.dir, "beta-"+ch+".pem")) })
			must(t, func() error { _, err := en.keys.Add(ctx, admin, "beta", ch, "file:beta-"+ch+".pem", true); return err })
		}
		betaProd, err := en.st.GetChannel(ctx, "beta", "prod")
		if err != nil {
			t.Fatal(err)
		}
		pass := func() {
			(&release.Placer{Service: en.rel, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, false)
		}
		served := func(ch store.Channel) []string {
			t.Helper()
			rs, err := en.st.ListReleases(ctx, ch.ID, "tresor")
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, r := range rs {
				if r.Source != p.own {
					t.Errorf("a release of another source: %+v", r)
				}
				out = append(out, r.PackageVersion)
			}
			slices.Sort(out)
			return out
		}

		// acme publishes; beta follows acme's own source: the pass places it, and the next version
		p.publish(t, cpp("1.0"))
		if v, err := en.rel.SetFollow(ctx, admin, "beta", "prod", "tenant:acme", ""); err != nil || v.Source != "tenant:acme" || v.Mode != store.RuleAuto {
			t.Fatalf("beta follows acme: %+v %v", v, err)
		}
		pass()
		if got := served(betaProd); !slices.Equal(got, []string{"1.0"}) {
			t.Fatalf("placed in beta: %v", got)
		}
		p.publish(t, cpp("1.1"))
		pass()
		if got := served(betaProd); !slices.Equal(got, []string{"1.0", "1.1"}) {
			t.Fatalf("the next version placed in beta: %v", got)
		}
		sv, err := en.rel.Source(ctx, admin, "beta", "prod", "tresor")
		if err != nil || sv.Source != "tenant:acme" || sv.Mode != store.RuleFollow || sv.Current != "1.1" {
			t.Fatalf("beta's rule of the name: %+v %v", sv, err)
		}
		// beta's catalogue: acme's entry, beta's rule beside it
		es, err := en.rel.Catalogue(ctx, admin, "beta", pkgtype.DuckDBExtension, []string{"tenant:acme"}, "tresor")
		if err != nil || len(es) != 1 || strings.Join(es[0].Versions, " ") != "1.1 1.0" || es[0].Rules["prod"] != store.RuleFollow {
			t.Fatalf("beta's catalogue of acme's entry: %+v %v", es, err)
		}
		vs, err := en.rel.CatalogueVersions(ctx, admin, "beta", pkgtype.DuckDBExtension, "tenant:acme", "tresor")
		if err != nil || len(vs) != 2 || len(vs[0].Builds) != 1 || len(vs[0].Builds[0].Placed) != 1 || vs[0].Builds[0].Placed[0].Channel != "prod" {
			t.Fatalf("beta's versions of acme's entry, where beta placed them: %+v %v", vs, err)
		}
		// a rule and a placement by hand take it too
		if _, err := en.rel.SetSource(ctx, admin, "beta", "dev", "tresor", "tenant:acme", store.RuleManual); err != nil {
			t.Fatalf("beta's rule of acme's source: %v", err)
		}
		if rs, _, err := en.rel.Place(ctx, admin, "beta", "dev", "tresor", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"}); err != nil ||
			len(rs) != 1 || rs[0].Source != p.own || rs[0].TenantID == p.tenantID {
			t.Fatalf("beta places acme's build by hand: %+v %v", rs, err)
		}

		// a take-back and its lift, told in acme, count acme's channels holding the version (staging);
		// the server's copy counts every one (beta's prod and dev too) (spec 0053 phase 5b-5, the
		// coordinator's review)
		channelsIn := func(tenant, kind string) string {
			t.Helper()
			evs := takeBackEvents(t, en, tenant, kind)
			if len(evs) != 1 {
				t.Fatalf("%q's %s events: %+v", tenant, kind, evs)
			}
			_, after, _ := strings.Cut(evs[0].Data, `"channels":`)
			n, _, _ := strings.Cut(after, ",")
			return strings.TrimSuffix(n, "}")
		}
		if _, err := en.rel.TakeBack(ctx, admin, "", "tenant:acme", "", "tresor", "1.0", "CVE-2026-0002"); err != nil {
			t.Fatal(err)
		}
		if a, srv := channelsIn("acme", "catalogue.withdrawn"), channelsIn("", "catalogue.withdrawn"); a != "1" || srv != "3" {
			t.Fatalf("the take-back's channels: acme %s, the server %s", a, srv)
		}
		if _, err := en.rel.LiftTakeBack(ctx, admin, "tenant:acme", "", "tresor", "1.0"); err != nil {
			t.Fatal(err)
		}
		if a, b, srv := channelsIn("acme", "catalogue.lift"), channelsIn("beta", "catalogue.lift"), channelsIn("", "catalogue.lift"); a != "1" || b != "2" || srv != "3" {
			t.Fatalf("the lift's channels: acme %s, beta %s, the server %s", a, b, srv)
		}

		// a build only beta's channel holds: acme's purge is refused, saying how it goes (the coordinator's
		// review: take the version back, after which a server administrator drops the releases); one its
		// own channel holds too, as before
		b12, _, err := p.pubs.AddToCatalogue(ctx, p.pub, "acme", bytes.NewReader(built(t, cpp("1.2"), "tresor_duckdb_cpp_init")),
			publish("tresor", "1.2", "linux_amd64"))
		if err != nil {
			t.Fatal(err)
		}
		pass()
		if got := served(betaProd); !slices.Equal(got, []string{"1.0", "1.1", "1.2"}) {
			t.Fatalf("1.2 placed in beta: %v", got)
		}
		if _, err := en.rel.PurgeEntry(ctx, admin, "acme", b12.ID); !errors.Is(err, store.ErrReleased) ||
			!strings.Contains(err.Error(), "in another tenant's channel: take the version back") {
			t.Errorf("acme purges a build beta holds: %v", err)
		}
		if _, err := en.rel.PurgeEntry(ctx, admin, "acme", vs[0].Builds[0].ID); !errors.Is(err, store.ErrReleased) ||
			!strings.Contains(err.Error(), "yank and purge its releases first") {
			t.Errorf("acme purges a build its staging holds: %v", err)
		}

		// a removed source is followed by no one, whosever it was: acme's removed upstream (by its id),
		// a deleted tenant (by its name) (the coordinator's review)
		gone := upstreamOf(t, en, "gone")
		landUpstream(t, en, gone, "json", "1.0", "v2.0.0")
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.DeleteUpstream(ctx, gone, 0) })
		})
		gamma, err := en.ten.CreateTenant(ctx, admin, "gamma", "")
		if err != nil {
			t.Fatal(err)
		}
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error {
				b := store.Build{Source: store.TenantSource(gamma.ID), Name: "geo", PackageVersion: "1.0", Platform: "linux_amd64",
					ABI: store.ABICPP, DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("7", 64), Origin: "admin", Visibility: store.Public,
					Checked: true, CreatedBy: "os:1:t"}
				if err := tx.FindOrInsertBuild(ctx, gamma.ID, &b); err != nil {
					return err
				}
				if err := tx.SetLanded(ctx, b.ID); err != nil {
					return err
				}
				cur, err := tx.GetTenantForUpdate(ctx, "gamma")
				if err != nil {
					return err
				}
				return tx.SetTenantState(ctx, &cur, store.TenantSuspended)
			})
		})
		must(t, func() error { _, _, err := en.ten.Delete(ctx, admin, "gamma", 0, 0); return err })
		// a removed upstream (by its id) answers "was removed"; a deleted tenant answers as an unknown
		// name, "is no source" (the coordinator's review: deletion history is not read by typing names)
		for label, want := range map[string]string{"upstream-id:" + gone.ID: "was removed", "tenant:gamma": `"tenant:gamma" is no source`} {
			for _, tenant := range []string{"acme", "beta"} {
				if _, err := en.rel.SetFollow(ctx, admin, tenant, "prod", label, ""); !errors.Is(err, store.ErrInvalid) ||
					!strings.Contains(err.Error(), want) {
					t.Errorf("%s follows %s: %v", tenant, label, err)
				}
			}
		}
		// nor placed by hand (spec 0053 phase 5b-5, the owner's: a removed source brings no new release),
		// but for the channel's tenant's own removed upstream, whose leftovers its administrators place
		// (phase 4d); another tenant's removed upstream is refused as another tenant's upstream first
		if _, _, err := en.rel.Place(ctx, admin, "beta", "dev", "geo", release.PlaceOptions{Source: "tenant:gamma", Version: "1.0"}); !errors.Is(err, store.ErrInvalid) ||
			!strings.Contains(err.Error(), `"tenant:gamma" is no source`) {
			t.Errorf("beta places a deleted tenant's build: %v", err)
		}
		if _, _, err := en.rel.Place(ctx, admin, "beta", "dev", "json", release.PlaceOptions{Source: "upstream-id:" + gone.ID, Version: "1.0"}); !errors.Is(err, store.ErrInvalid) ||
			!strings.Contains(err.Error(), "upstream-id:"+gone.ID+" is another tenant's upstream") {
			t.Errorf("beta places acme's removed upstream's build: %v", err)
		}
		if rs, _, err := en.rel.Place(ctx, admin, "acme", "prod", "json", release.PlaceOptions{Source: "upstream-id:" + gone.ID, Version: "1.0"}); err != nil || len(rs) != 1 {
			t.Errorf("acme places its removed upstream's leftover: %+v %v", rs, err)
		}

		// acme's upstream: no channel of beta's takes it (the interim until 5b-6)
		upstreamOf(t, en, "theirs")
		mirror := upstreamOf(t, en, "mirror")
		landUpstream(t, en, mirror, "json", "1.0", "v2.0.0")
		// the catalogue's ?source= matches the source a form resolves to, whatever the form (the
		// coordinator's review: upstream-id:<id> names a live upstream too), several at once
		// an empty value is no source: every entry
		if es, err := en.rel.Catalogue(ctx, admin, "beta", pkgtype.DuckDBExtension, []string{""}, ""); err != nil || len(es) < 2 {
			t.Errorf("beta's catalogue of ?source= empty: %+v %v", es, err)
		}
		for _, q := range [][]string{{"upstream-id:" + mirror.ID}, {"upstream:mirror"}, {"upstream:mirror", "tenant:acme"}} {
			es, err := en.rel.Catalogue(ctx, admin, "beta", pkgtype.DuckDBExtension, q, "")
			var got []string
			for _, e := range es {
				got = append(got, e.Source+"/"+e.Name)
			}
			want := []string{"upstream:mirror/json"}
			if len(q) == 2 {
				want = []string{"tenant:acme/tresor", "upstream:mirror/json"}
			}
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("beta's catalogue of %v: %v %v", q, got, err)
			}
		}
		for _, label := range []string{"upstream:theirs", "upstream:mirror"} {
			if _, err := en.rel.SetFollow(ctx, admin, "beta", "prod", label, ""); !errors.Is(err, store.ErrInvalid) ||
				!strings.Contains(err.Error(), "another tenant's upstream") {
				t.Errorf("beta follows %s: %v", label, err)
			}
			if _, err := en.rel.SetSource(ctx, admin, "beta", "prod", "json", label, ""); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("beta's rule of %s: %v", label, err)
			}
		}
		if _, _, err := en.rel.Place(ctx, admin, "beta", "dev", "json", release.PlaceOptions{Source: "upstream:mirror", Version: "1.0"}); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("beta places acme's upstream's build by hand: %v", err)
		}
		// acme's own channels take its upstream as before
		if _, _, err := en.rel.Place(ctx, admin, "acme", "staging", "json", release.PlaceOptions{Source: "upstream:mirror", Version: "1.0"}); err != nil {
			t.Errorf("acme places its upstream's build: %v", err)
		}
	})
}
