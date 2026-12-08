package upstream_test

import (
	"bytes"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// Spec 0053 phase 4d (post-PR review): an upstream build's licence keys count once it is in the
// catalogue, so a bundle import into a site channel with a delay takes the licences it carries.
func TestBundleLicenceWithinDelay(t *testing.T) {
	for _, e := range storetest.Engines(t)[:1] {
		t.Run(e.Name, func(t *testing.T) {
			g := newGateway(t, e)
			g.repo.token = "T-sub"
			if err := os.WriteFile(g.tokenFile, []byte("T-sub\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			lic := newLicensor(t)
			g.repo.put("v2.0.0", "linux_amd64", "tresor", signedWith(t, g.key, cpp("1.0", "v2.0.0"), lic.block, "tresor_duckdb_cpp_init"))
			sp := g.spec(store.UpstreamEntry{Name: "tresor"})
			sp.Credential = "sub"
			if _, err := g.up.Add(ctx, admin, "acme", sp); err != nil {
				t.Fatal(err)
			}
			g.sync(t, false)
			svc := &licenses.Service{Store: g.st, Authz: authz.ServerAdmin{}, Enabled: true, Log: slog.New(slog.DiscardHandler)}
			g.up.Licenses = svc
			now := g.st.Now().Unix()
			if _, err := svc.Import(ctx, admin, "acme", "", "upstream:acme-repo", lic.sign("tresor", "pro", now-60, now+30*86400), licenses.Create); err != nil {
				t.Fatal(err)
			}
			g.air(t, "tresor")
			if _, err := g.rel.SetChannelHold(ctx, admin, "site", "prod", 24*time.Hour); err != nil {
				t.Fatal(err)
			}
			p, err := g.up.Plan(ctx, admin, "site", upstream.PlanTargets{Licenses: true}, []string{g.fp})
			if err != nil {
				t.Fatal(err)
			}
			_, data := g.export(t, p, upstream.ExportOptions{Private: []string{g.repo.srv.URL}, Licenses: true})
			res, err := g.up.Import(ctx, admin, "site", bytes.NewReader(data), upstream.ImportOptions{BundleKeys: []string{g.fp}, Holder: "test"})
			if err != nil {
				t.Fatal(err)
			}
			if l := res.Licenses; l != nil {
				if l.Counts["refused"] > 0 || l.Counts["stored"] != 1 {
					t.Errorf("the bundle's licence at an import into a channel with a delay: %+v %+v", l.Counts, l.Refused)
				}
			}
			// importing the same bundle again within the delay changes nothing
			res, err = g.up.Import(ctx, admin, "site", bytes.NewReader(data), upstream.ImportOptions{BundleKeys: []string{g.fp}, Holder: "test"})
			if err != nil {
				t.Fatal(err)
			}
			if l := res.Licenses; l != nil && l.Counts["refused"] > 0 {
				t.Errorf("again: %+v %+v", l.Counts, l.Refused)
			}
		})
	}
}

// Spec 0053 phase 4d (post-PR review): the licence relay keeps a relayed licence while the
// upstream's build is in the catalogue: a yank of its only release removes nothing.
func TestRelayKeepsLicenceAfterYank(t *testing.T) {
	for _, e := range storetest.Engines(t)[:1] {
		t.Run(e.Name, func(t *testing.T) {
			en, tokenFile := privateEnv(t, e)
			en.repo.token = "T-sub"
			if err := os.WriteFile(tokenFile, []byte("T-sub\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			lic := newLicensor(t)
			en.repo.put("v2.0.0", "linux_amd64", "tresor", signedWith(t, en.key, cpp("1.0", "v2.0.0"), lic.block, "tresor_duckdb_cpp_init"))
			sp := en.spec(store.UpstreamEntry{Name: "tresor"})
			sp.Credential = "sub"
			u, err := en.up.Add(ctx, admin, "acme", sp)
			if err != nil {
				t.Fatal(err)
			}
			en.sync(t, false)
			svc := &licenses.Service{Store: en.st, Authz: authz.ServerAdmin{}, Enabled: true, Fetch: en.up.Fetch,
				Credentials: en.up.Credentials, Interval: time.Hour, Log: slog.New(slog.DiscardHandler)}
			now := en.st.Now().Unix()
			en.answer(t, lic.sign("tresor", "pro", now-60, now+30*86400))
			res, err := svc.RunUpstream(ctx, u.ID)
			if err != nil {
				t.Fatal(err)
			}
			if res.Counts["stored"] != 1 {
				t.Fatalf("the first relay: %+v %+v", res.Counts, res.Refused)
			}
			rs := en.releases(t, "tresor")
			if len(rs) != 1 {
				t.Fatalf("releases: %+v", rs)
			}
			if _, err := en.rel.Apply(ctx, admin, "acme", "prod", "tresor", rs[0].ID, release.Yank, 0); err != nil {
				t.Fatal(err)
			}
			res, err = svc.RunUpstream(ctx, u.ID)
			if err != nil {
				t.Fatal(err)
			}
			if res.Counts["removed"] > 0 {
				t.Errorf("the relayed licence removed after a yank: %+v", res.Counts)
			}
		})
	}
}
