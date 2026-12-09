package release_test

import (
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
		es, err := en.rel.Catalogue(ctx, admin, "beta", pkgtype.DuckDBExtension, "tenant:acme", "tresor")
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

		// acme's upstream: no channel of beta's takes it (the interim until 5b-6)
		upstreamOf(t, en, "theirs")
		landUpstream(t, en, upstreamOf(t, en, "mirror"), "json", "1.0", "v2.0.0")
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
