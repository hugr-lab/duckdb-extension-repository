package upstream_test

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0035: licences per catalogue entry, on one engine (the store suite covers the three). The
// tenant's own source (spec 0053 phase 5a-3: what its keys publish) and a pull-through "*" upstream
// of one name: the tenant's licence imports into its own entry, named, with no other act; a write
// names its entry, which must declare the key; the keys listing is what an import accepts (an
// available build's); a mirror relays into its own entry beside the tenant's licence, a second
// upstream of the remote into its own, each storing its copy and revoking only its own; an import is
// replaced by a relayed licence of its key that lasts longer, then governed by the relay; removals
// keep imports under the id form, and a successor starts with nothing; the tenant's entry is named
// by its id form too.
func TestLicenseSources(t *testing.T) {
	en, tokenFile := privateEnv(t, storetest.Engines(t)[0])
	// a store clock half a day back: moved forward by hours, a blob commit's claim (until a deadline
	// on the real clock) stays live
	clock := time.Now().UTC().Add(-12 * time.Hour).Truncate(time.Second)
	en.st.Now = func() time.Time { return clock }
	en.repo.token = "T-sub"
	if err := os.WriteFile(tokenFile, []byte("T-sub\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lic := newLicensor(t)
	kid := extfile.Fingerprint(&lic.key.PublicKey)
	pemKey, err := extfile.MarshalPublicKeyPEM(&lic.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	en.repo.put("v2.0.0", "linux_amd64", "tresor", signedWith(t, en.key, cpp("1.0", "v2.0.0"), lic.block, "tresor_duckdb_cpp_init"))
	sp := en.spec(store.UpstreamEntry{Name: "tresor"})
	sp.Credential = "sub"
	u, err := en.up.Add(ctx, admin, "acme", sp)
	if err != nil {
		t.Fatal(err)
	}
	if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
		t.Fatalf("a run: %+v", r)
	}
	// a pull-through upstream of every name, in channel other
	pt := en.spec(store.UpstreamEntry{Name: "*"})
	pt.Name, pt.FollowIn, pt.Mode = "pt", "other", store.ModePullThrough
	if _, err := en.up.Add(ctx, admin, "acme", pt); err != nil {
		t.Fatal(err)
	}
	svc := &licenses.Service{Store: en.st, Authz: authz.ServerAdmin{}, Enabled: true, Fetch: en.up.Fetch,
		Credentials: en.up.Credentials, Interval: time.Hour, Log: slog.New(slog.DiscardHandler)}
	tid, ext := en.tenantID(t), pkgtype.DuckDBExtension
	now := clock.Unix()
	day := int64(24 * 3600)
	us, ul := store.UpstreamSource(u.ID), "upstream:acme-repo"
	other, err := en.st.GetChannel(ctx, "acme", "other")
	if err != nil {
		t.Fatal(err)
	}

	// the tenant's own builds declaring tresor's key (the issuer's genuine product, published with
	// one of its keys), released in other
	ps, pl := store.TenantSource(tid), ownLabel
	n := 0
	build := func(name string, ch *store.Channel) store.Build {
		t.Helper()
		n++
		b := store.Build{Source: ps, Name: name, PackageVersion: fmt.Sprintf("1.%d", n),
			Platform: "linux_amd64", ABI: store.ABICPP, DuckDBVersion: "v2.0.0", BodyHash: fmt.Sprintf("%064x", 1000+n),
			Origin: store.OriginPublication, CreatedBy: "os:1:t", Checked: true}
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, tid, &b) })
		})
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error {
				if _, err := tx.RecordLicenseKeys(ctx, b.ID, store.KeySourceTenant, tid, []store.LicenseKey{{Kid: kid, PEM: pemKey}}); err != nil {
					return err
				}
				if ch == nil {
					return nil
				}
				r := store.Release{TenantID: tid, ChannelID: ch.ID, BuildID: b.ID, Name: name, Source: b.Source, PackageVersion: b.PackageVersion,
					Platform: "linux_amd64", Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPublication}
				if err := tx.InsertRelease(ctx, &r, "os:1:t"); err != nil {
					return err
				}
				_, err := tx.SetChannelRule(ctx, ch.ID, name, b.Source, store.RuleManual, "os:1:t")
				return err
			})
		})
		return b
	}
	build("tresor", &other)
	// served is what a channel serving tresor from an entry serves: of the entry's candidates in force
	// (Serve: the tenant's own row, then the server row), the first whose key a live build of the
	// entry declares (the route's own check, against its snapshot)
	served := func(src string) string {
		t.Helper()
		cands, err := svc.Serve(ctx, tid, ext, "tresor", src)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range cands {
			live := false
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					keys, err := tx.LiveLicenseKeys(ctx, tid, ext, "tresor", src)
					for _, k := range keys {
						live = live || k.Kid == l.Key
					}
					return err
				})
			})
			if live {
				return l.Token
			}
		}
		return ""
	}
	rule := func(err error) string {
		var le *license.Error
		if errors.As(err, &le) {
			return le.Rule
		}
		return fmt.Sprint(err)
	}

	// a write names its entry, which must be a live source that can carry a licence
	bought := lic.sign("tresor", "ent", now-60, now+30*day)
	for _, bad := range []string{"", "tenant", "upstream:nope", "tenant:other", "tenant-id:", "tenant-id:" + tid, "publisher:ci", "publisher-id:x", "x"} {
		if _, err := svc.Import(ctx, admin, "acme", "", bad, bought, licenses.Create); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("an import into %q: %v", bad, err)
		}
	}
	// an entry whose builds do not declare the key: kid_untrusted, naming it
	if _, err := svc.Import(ctx, admin, "acme", "", "upstream:pt", bought, licenses.Create); rule(err) != license.RuleKeyUntrusted ||
		!strings.Contains(err.Error(), "upstream:pt") {
		t.Fatalf("an import into an entry without the key: %v", err)
	}
	// the regression case: the issuer's licence imports into the tenant's own entry beside a
	// pull-through "*" upstream, with no other act
	v, err := svc.Import(ctx, admin, "acme", "", pl, bought, licenses.Create)
	if err != nil || v.Entry != pl || !v.Created {
		t.Fatalf("the tenant's licence: %+v %v", v, err)
	}
	if served(ps) != bought {
		t.Fatal("the tenant's entry serves its licence")
	}
	// the keys listing shows the kid live for every entry with a build declaring it that counts
	keys := func(name, source string) string {
		t.Helper()
		nks, err := svc.LicenseKeys(ctx, admin, "acme", "", name, source)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, nk := range nks {
			for _, k := range nk.Keys {
				for _, s := range k.Sources {
					out = append(out, s.Kind+":"+s.Name+"="+fmt.Sprint(s.Builds))
				}
			}
		}
		return strings.Join(out, ",")
	}
	if got := keys("tresor", ""); got != "tenant:acme=1,upstream:acme-repo=1" {
		t.Fatalf("tresor's keys: %q", got)
	}

	// the listing matches what an import accepts (spec 0053 phase 4d): a build in the catalogue only
	// counts for nothing, so a channel's delay covers a stolen key; released, its key is live
	geo := build("geo", nil)
	geoLic := lic.sign("geo", "pro", now-60, now+30*day)
	if got := keys("geo", pl); got != "" {
		t.Fatalf("in the catalogue only, listed: %q", got)
	}
	if _, err := svc.Import(ctx, admin, "acme", "", pl, geoLic, licenses.Create); rule(err) != license.RuleKeyUntrusted {
		t.Fatalf("an import against a key of a build in the catalogue only: %v", err)
	}
	if _, _, err := en.rel.Place(ctx, admin, "acme", "prod", "geo", release.PlaceOptions{Source: pl, Version: geo.PackageVersion}); err != nil {
		t.Fatal(err)
	}
	if got := keys("geo", pl); got != "tenant:acme=1" {
		t.Fatalf("released, not listed: %q", got)
	}
	if _, err := svc.Import(ctx, admin, "acme", "", pl, geoLic, licenses.Create); err != nil {
		t.Fatalf("an import against a released build's key: %v", err)
	}

	// the mirror relays into its own entry, beside the tenant's licence of the same key
	relayed := lic.sign("tresor", "pro", now-60, now+30*day)
	en.answer(t, relayed)
	if res, err := svc.RunUpstream(ctx, u.ID); err != nil || res.Counts["stored"] != 1 || len(res.Refused) != 0 {
		t.Fatalf("the relay: %+v %v", res, err)
	}
	if served(us) != relayed || served(ps) != bought {
		t.Fatalf("after the relay: the mirror's %q, the tenant's %q", served(us), served(ps))
	}

	// a second upstream of the remote, followed in its own channel: its relay stores its own copy (its
	// build released, its key live, at its first run)
	if err := signer.GenerateKeyFile(filepath.Join(en.dir, "nightly.pem")); err != nil {
		t.Fatal(err)
	}
	must(t, func() error {
		_, err := en.ten.CreateChannel(ctx, admin, "acme", "nightly", store.ChannelSigned, "")
		return err
	})
	must(t, func() error {
		_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "nightly", []string{"v2.0.0"}, nil)
		return err
	})
	must(t, func() error { _, err := en.ks.Add(ctx, admin, "acme", "nightly", "file:nightly.pem", true); return err })
	sp2 := en.spec(store.UpstreamEntry{Name: "tresor"})
	sp2.Name, sp2.FollowIn, sp2.Credential = "acme-nightly", "nightly", "sub"
	u2, err := en.up.Add(ctx, admin, "acme", sp2)
	if err != nil {
		t.Fatal(err)
	}
	us2 := store.UpstreamSource(u2.ID)
	syncNightly := func() {
		t.Helper()
		if _, err := en.up.Sync(ctx, admin, "acme", "acme-nightly", false); err != nil {
			t.Fatal(err)
		}
		en.run.Once(ctx)
	}
	syncNightly()
	if res, err := svc.RunUpstream(ctx, u2.ID); err != nil || res.Counts["stored"] != 1 || served(us2) != relayed || served(us) != relayed {
		t.Fatalf("the second upstream's relay: %+v %v", res, err)
	}
	// a renewal reaching either first: each entry takes it at its own run
	renewed := lic.sign("tresor", "pro", now, now+60*day)
	en.answer(t, renewed)
	if res, err := svc.RunUpstream(ctx, u2.ID); err != nil || res.Counts["replaced"] != 1 || served(us2) != renewed || served(us) != relayed {
		t.Fatalf("the renewal through the second upstream first: %+v %v", res, err)
	}
	if res, err := svc.RunUpstream(ctx, u.ID); err != nil || res.Counts["replaced"] != 1 || served(us) != renewed {
		t.Fatalf("the renewal through the first: %+v %v", res, err)
	}
	// each relay's revocation takes its own entry's licence only
	en.answer(t)
	if res, err := svc.RunUpstream(ctx, u2.ID); err != nil || res.Counts["removed"] != 1 || served(us2) != "" || served(us) != renewed ||
		served(ps) != bought {
		t.Fatalf("the second upstream's revocation: %+v %v", res, err)
	}
	if res, err := svc.RunUpstream(ctx, u.ID); err != nil || res.Counts["removed"] != 1 || served(us) != "" || served(ps) != bought {
		t.Fatalf("the first's revocation: %+v %v", res, err)
	}

	// an import in the mirror's entry (spec 0053 phase 5b-3): the tenant's own row, which wins in the
	// tenant whatever the relay brings; the relay keeps its server row beside it, and governs only that
	imported := lic.sign("tresor", "own", now, now+70*day)
	if v, err := svc.Import(ctx, admin, "acme", "", ul, imported, licenses.Create); err != nil || v.Entry != ul || v.Source != store.LicenseImport ||
		v.Level != store.LevelTenant {
		t.Fatalf("an import into the mirror's entry: %+v %v", v, err)
	}
	en.answer(t, renewed)
	if res, err := svc.RunUpstream(ctx, u.ID); err != nil || res.Counts["stored"] != 1 || len(res.Refused) != 0 || served(us) != imported {
		t.Fatalf("a relayed licence beside an import: %+v %v", res, err)
	}
	longer := lic.sign("tresor", "pro", now, now+90*day)
	en.answer(t, longer)
	if res, err := svc.RunUpstream(ctx, u.ID); err != nil || res.Counts["replaced"] != 1 || served(us) != imported {
		t.Fatalf("a relayed licence lasting longer than the import: %+v %v", res, err)
	}
	if v, err := svc.Get(ctx, admin, "acme", "", "tresor", ul); err != nil || v.Source != store.LicenseImport || v.Level != store.LevelTenant {
		t.Fatalf("the tenant's row stays its own: %+v %v", v, err)
	}
	if evs, err := en.st.ListEvents(ctx, tid, store.EventFilter{Kind: "license.change", Limit: 1}); err != nil || len(evs) != 0 {
		t.Fatalf("the relay changed the tenant's row: %+v %v", evs, err)
	}
	// the import removed, the server row is served; the relay's revocation then takes it
	if err := svc.Remove(ctx, admin, "acme", "", "tresor", ul, 0); err != nil || served(us) != longer {
		t.Fatalf("the server row served once the import is removed: %q %v", served(us), err)
	}
	en.answer(t)
	if res, err := svc.RunUpstream(ctx, u.ID); err != nil || res.Counts["removed"] != 1 || served(us) != "" {
		t.Fatalf("governed by the relay: %+v %v", res, err)
	}

	// removals. The second upstream's: its relayed licence stays, a server row bound to its id (spec
	// 0053 phase 5b-3: removing a source keeps its licences), served nowhere, and its successor (the
	// upstream added again) is another entry, starting with nothing
	en.answer(t, renewed)
	if res, err := svc.RunUpstream(ctx, u2.ID); err != nil || res.Counts["stored"] != 1 {
		t.Fatalf("the second upstream's relay again: %+v %v", res, err)
	}
	if err := en.up.Remove(ctx, admin, "acme", "acme-nightly", 0); err != nil {
		t.Fatal(err)
	}
	// named from its source's row (the coordinator's review of the fix round), in a read and the list
	if v, err := svc.Get(ctx, admin, "acme", "", "tresor", "upstream-id:"+u2.ID); err != nil || v.Level != store.LevelServer ||
		v.Entry != "upstream-id:"+u2.ID || v.Upstream != "acme-nightly" || served(us2) != "" {
		t.Fatalf("a removed upstream's relayed licence: %+v %v", v, err)
	}
	if vs, err := svc.List(ctx, admin, "acme", "", "upstream-id:"+u2.ID); err != nil || len(vs) != 1 || vs[0].Upstream != "acme-nightly" {
		t.Fatalf("a removed upstream's relayed licence listed: %+v %v", vs, err)
	}
	if err := svc.Remove(ctx, admin, "acme", "", "tresor", "upstream-id:"+u2.ID, 0); !errors.Is(err, licenses.ErrServerRow) {
		t.Fatalf("the tenant removes a removed upstream's server row: %v", err)
	}
	// an import in the removed upstream's entry (put there as one the migration converted would be):
	// its successor gets nothing from it, and neither entry serves it
	must(t, func() error {
		return en.st.InTx(ctx, "", func(tx *store.Tx) error {
			l := store.License{TenantID: tid, PackageType: ext, Name: "tresor", Entry: us2, LicenseID: "lic-old", Issuer: "i", HolderID: "acme",
				Plan: "old", Token: renewed, Key: kid, IssuedAt: now, ExpiresAt: now + 60*day, GraceUntil: now + 61*day,
				Visibility: store.Private, Actor: "os:1:t"}
			return tx.PutLicense(ctx, &l, 0)
		})
	})
	u3, err := en.up.Add(ctx, admin, "acme", sp2)
	if err != nil {
		t.Fatal(err)
	}
	// (spec 0053 phase 4d: nothing succeeds the removed one: the successor supplies no build of
	// tresor until its run brings one)
	if res, err := svc.RunUpstream(ctx, u3.ID); err != nil || res.Counts["stored"] != 0 || len(res.Refused) != 1 ||
		res.Refused[0].Rule != "not_supplied" || served(store.UpstreamSource(u3.ID)) != "" || served(us2) != "" {
		t.Fatalf("the successor's relay: %+v %v", res, err)
	}
	if n, err := store.CountRaw(ctx, en.st, "licenses", "entry_source = ?", store.UpstreamSource(u3.ID)); err != nil || n != 0 {
		t.Fatalf("the successor's entry: %d %v", n, err)
	}
	if err := svc.Remove(ctx, admin, "acme", "", "tresor", "upstream-id:"+u2.ID, 0); err != nil {
		t.Fatal(err)
	}
	// a server administrator reaches the removed upstream's server row by its id, and removes it
	if vs, err := svc.ServerList(ctx, admin, "", "upstream-id:"+u2.ID); err != nil || len(vs) != 1 || vs[0].Upstream != "acme-nightly" ||
		vs[0].UpstreamTenant != "acme" || vs[0].Entry != "upstream-id:"+u2.ID {
		t.Fatalf("the removed upstream's server rows: %+v %v", vs, err)
	}
	if err := svc.ServerRemove(ctx, admin, "", "tresor", "upstream-id:"+u2.ID, 0); err != nil {
		t.Fatalf("the server removes a removed upstream's server row: %v", err)
	}
	// the mirror's: an import in its entry stays, under the id form, live for no key, removable by it
	if _, err := svc.Import(ctx, admin, "acme", "", ul, imported, licenses.Create); err != nil {
		t.Fatal(err)
	}
	if err := en.up.Remove(ctx, admin, "acme", "acme-repo", 0); err != nil {
		t.Fatal(err)
	}
	gone := "upstream-id:" + u.ID
	if vs, err := svc.List(ctx, admin, "acme", "", gone); err != nil || len(vs) != 1 || vs[0].Entry != gone {
		t.Fatalf("a removed upstream's import: %+v %v", vs, err)
	}
	if got := keys("tresor", ""); strings.Contains(got, "upstream:") || served(us) != "" {
		t.Fatalf("a removed upstream's keys: %q", got)
	}
	// served nowhere, so no bundle carries it either
	if ls, err := svc.Exportable(ctx, tid, ext, ""); err != nil || slices.ContainsFunc(ls, func(l store.License) bool { return l.Entry == us }) ||
		!slices.ContainsFunc(ls, func(l store.License) bool { return l.Entry == ps }) {
		t.Fatalf("what a bundle may carry: %+v %v", ls, err)
	}
	if _, err := svc.Import(ctx, admin, "acme", "", gone, imported, 0); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("an import into a removed source's entry: %v", err)
	}
	if err := svc.Remove(ctx, admin, "acme", "", "tresor", gone, 0); err != nil {
		t.Fatalf("removing a removed upstream's import: %v", err)
	}
	// nothing passed to another entry: the tenant's licences are as they were
	if got := keys("tresor", ""); got != "tenant:acme=1" {
		t.Fatalf("after the removals, tresor's keys: %q", got)
	}
	if vs, err := svc.List(ctx, admin, "acme", "", ""); err != nil || len(vs) != 2 || served(ps) != bought {
		t.Fatalf("the licences left: %+v %v", vs, err)
	}
	// the tenant's entry has no id form (spec 0053 phase 5a-3: only a removed upstream's): by its label
	if _, err := svc.Get(ctx, admin, "acme", "", "tresor", "tenant-id:"+tid); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the tenant's licence by an id form: %v", err)
	}
	if err := svc.Remove(ctx, admin, "acme", "", "tresor", "tenant-id:"+tid, 0); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("a removal by an id form of the tenant: %v", err)
	}
	if v, err := svc.Get(ctx, admin, "acme", "", "tresor", pl); err != nil || v.Entry != pl || v.Plan != "ent" {
		t.Fatalf("the tenant's licence: %+v %v", v, err)
	}
	if err := svc.Remove(ctx, admin, "acme", "", "tresor", pl, 0); err != nil || served(ps) != "" {
		t.Fatalf("a removal of the tenant's licence: %v", err)
	}
}
