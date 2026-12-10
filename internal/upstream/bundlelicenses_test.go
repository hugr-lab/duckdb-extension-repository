package upstream_test

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bundle"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// carriedNames lists a manifest's licences as source-less names.
func carriedNames(m *bundle.Manifest) []string {
	var out []string
	for _, s := range m.Sources {
		for _, l := range s.Licenses {
			out = append(out, l.Name)
		}
	}
	return out
}

// resign rewrites an exported bundle with its manifest edited, signed with the bundle key again:
// what an exporter holding the key could send.
func (g *gateway) resign(t *testing.T, data []byte, edit func(*bundle.Manifest)) []byte {
	t.Helper()
	b, err := bundle.Open(bytes.NewReader(data), time.Now(), func(fp string) bool { return fp == g.fp })
	if err != nil {
		t.Fatal(err)
	}
	type entry struct {
		path string
		data []byte
	}
	var entries []entry
	for {
		it, err := b.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case it.WellKnown != nil:
			entries = append(entries, entry{it.WellKnown.WellKnown.Path, it.Data})
		case it.File != "":
			raw, err := io.ReadAll(it.R)
			if err != nil {
				t.Fatal(err)
			}
			entries = append(entries, entry{it.File, raw})
		}
	}
	m := *b.Manifest
	edit(&m)
	md, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	w := bundle.NewWriter(&out)
	if err := bundle.WriteHead(w, md, g.priv); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := w.Entry(e.path, int64(len(e.data)), bytes.NewReader(e.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// serverLicense stores a licence as the server row of an upstream's entry, as the relay does: an
// export carries an upstream source's server rows, no tenant's (spec 0053 phase 5b-6, P26).
func serverLicense(t *testing.T, st *store.Store, u store.Upstream, token string) {
	t.Helper()
	tok, err := license.Parse(token)
	if err != nil {
		t.Fatal(err)
	}
	entry := store.UpstreamSource(u.ID)
	l := store.License{PackageType: pkgtype.DuckDBExtension, Name: tok.Extension, Entry: entry, LicenseID: tok.ID, Issuer: tok.Issuer,
		HolderID: tok.HolderID, Holder: tok.Holder, Plan: tok.Plan, Token: token, Key: tok.Key, IssuedAt: tok.IssuedAt,
		ExpiresAt: tok.ExpiresAt, GraceUntil: tok.GraceUntil(), Visibility: store.Private, Actor: "system:licenses"}
	must(t, func() error {
		return st.InTxLocks(ctx, []string{store.ServerLicenseLock(entry)}, func(tx *store.Tx) error {
			old, err := tx.GetLicense(ctx, "", l.PackageType, l.Name, entry)
			if errors.Is(err, store.ErrNotFound) {
				return tx.PutLicense(ctx, &l, 0)
			} else if err != nil {
				return err
			}
			return tx.PutLicense(ctx, &l, old.Version)
		})
	})
}

// Spec 0021: a bundle carries the licences a site's plan asks for, when the exporter agrees, for
// the names whose files come; the site takes each into the entry of every bundle-mode upstream of
// the source that supplies the name (spec 0035), verified with that entry's keys, counted per
// target, never replacing an administrator's import and never revoking.
func TestBundleLicenses(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			g := newGateway(t, e)
			g.repo.token = "T-sub"
			if err := os.WriteFile(g.tokenFile, []byte("T-sub\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			lic := newLicensor(t)
			for _, n := range []string{"tresor", "extra"} {
				g.repo.put("v2.0.0", "linux_amd64", n, signedWith(t, g.key, cpp("1.0", "v2.0.0"), lic.block, n+"_duckdb_cpp_init"))
			}
			g.put(t, "plain", "1.0", 2)
			sp := g.spec(store.UpstreamEntry{Name: "tresor"}, store.UpstreamEntry{Name: "extra"}, store.UpstreamEntry{Name: "plain"})
			sp.Credential = "sub"
			src, err := g.add(sp)
			if err != nil {
				t.Fatal(err)
			}
			g.sync(t, false)
			svc := &licenses.Service{Store: g.st, Authz: authz.ServerAdmin{}, Enabled: true, Log: slog.New(slog.DiscardHandler)}
			g.up.Licenses = svc
			now := g.st.Now().Unix()
			for _, n := range []string{"tresor", "extra"} {
				serverLicense(t, g.st, src, lic.sign(n, "pro", now-60, now+30*86400))
			}
			// the site: two bundle-mode upstreams of the source, in prod and in staging
			g.air(t, "tresor", "plain")
			must(t, func() error {
				_, err := g.ten.CreateChannel(ctx, admin, "site", "staging", store.ChannelSigned, "")
				return err
			})
			must(t, func() error {
				_, err := g.ten.SetChannelVersions(ctx, admin, "site", "staging", []string{"v2.0.0"}, nil)
				return err
			})
			if err := signer.GenerateKeyFile(filepath.Join(g.dir, "site2.pem")); err != nil {
				t.Fatal(err)
			}
			must(t, func() error { _, err := g.ks.Add(ctx, admin, "site", "staging", "file:site2.pem", true); return err })
			sp2 := g.bundleSpec("air2", "tresor")
			sp2.Prefix = g.repo.srv.URL
			air2, err := g.addTo(sp2, "site", "staging")
			if err != nil {
				t.Fatal(err)
			}
			air, err := g.up.Get(ctx, admin, "air")
			if err != nil {
				t.Fatal(err)
			}
			site, err := g.st.GetTenant(ctx, "site")
			if err != nil {
				t.Fatal(err)
			}
			// the licence of tresor the site serves in an upstream's entry (zero: none): its own row, else
			// the server row (spec 0053 phase 5b-3)
			in := func(u store.Upstream) store.License {
				t.Helper()
				ls, err := g.st.ListLicenses(ctx, site.ID, pkgtype.DuckDBExtension)
				if err != nil {
					t.Fatal(err)
				}
				for _, l := range ls {
					if l.Name == "tresor" && l.Entry == store.UpstreamSource(u.ID) {
						return l
					}
				}
				return store.License{}
			}
			stored := func() store.License {
				t.Helper()
				l := in(air)
				if l.Token == "" {
					t.Fatal("the site's licence: none in air's entry")
				}
				return l
			}
			// the server row a bundle wrote in an upstream's entry (zero: none)
			serverRow := func(u store.Upstream) store.License {
				t.Helper()
				var l store.License
				err := g.st.InTx(ctx, "", func(tx *store.Tx) error {
					var err error
					l, err = tx.GetLicense(ctx, "", pkgtype.DuckDBExtension, "tresor", store.UpstreamSource(u.ID))
					return err
				})
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					t.Fatal(err)
				}
				return l
			}
			// the site's own rows and the server rows of both targets' entries removed
			removeAll := func() {
				t.Helper()
				for _, u := range []store.Upstream{air, air2} {
					if err := svc.Remove(ctx, admin, "site", "", "tresor", "upstream:"+u.Name, 0); err != nil && !errors.Is(err, licenses.ErrServerRow) &&
						!errors.Is(err, store.ErrNotFound) {
						t.Fatal(err)
					}
					if err := svc.ServerRemove(ctx, admin, "", "tresor", "upstream:"+u.Name, 0); err != nil && !errors.Is(err, store.ErrNotFound) {
						t.Fatal(err)
					}
				}
			}
			plan := func(holder string) bundle.Plan {
				t.Helper()
				p, err := g.up.Plan(ctx, admin, upstream.PlanTargets{Licenses: true, LicenseHolder: holder}, []string{g.fp})
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			importSite := func(data []byte, dryRun bool) upstream.ImportResult {
				t.Helper()
				res, err := g.up.Import(ctx, admin, bytes.NewReader(data), upstream.ImportOptions{BundleKeys: []string{g.fp}, Holder: "test", DryRun: dryRun})
				if err != nil {
					t.Fatalf("import: %v", err)
				}
				return res
			}
			private := []string{g.repo.srv.URL}

			// a plan that asks for none carries none, even with -licenses
			res, data := g.export(t, g.plan(t), upstream.ExportOptions{Private: private, Licenses: true})
			if m, _, _ := g.open(t, data); len(carriedNames(m)) != 0 || m.Plan.Licenses || !strings.Contains(res.LicenseNote, "asks for no licences") {
				t.Fatalf("a plan without licences: %v %q", carriedNames(m), res.LicenseNote)
			}
			// the plan asks, the exporter does not agree
			res, data = g.export(t, plan(""), upstream.ExportOptions{Private: private})
			if m, _, _ := g.open(t, data); len(carriedNames(m)) != 0 || !m.Plan.Licenses || !strings.Contains(res.LicenseNote, "-licenses") {
				t.Fatalf("without -licenses: %v %q", carriedNames(m), res.LicenseNote)
			}
			// both: tresor's only; extra's files are not in the bundle, plain has no licence
			res, data = g.export(t, plan(""), upstream.ExportOptions{Private: private, Licenses: true})
			m, _, _ := g.open(t, data)
			if got := carriedNames(m); len(got) != 1 || got[0] != "tresor" || res.LicenseNote != "" {
				t.Fatalf("carried: %v %q", got, res.LicenseNote)
			}
			if ls := res.Sources[0].Licenses; len(ls) != 1 || ls[0].Name != "tresor" || ls[0].HolderID != "acme" || ls[0].Holder != "Acme" {
				t.Fatalf("what the exporter is shown: %+v", ls)
			}
			// a dry run first: no release is taken, so no upstream supplies the name yet
			if l := importSite(data, true).Licenses; l.Counts["refused"] != 1 || l.Refused[0].Rule != "not_supplied" {
				t.Fatalf("a dry run before the first import: %+v", l)
			}
			if in(air).Token != "" || in(air2).Token != "" {
				t.Fatal("a dry run stored a licence")
			}
			// private releases leave only with -private, and their names' licences with them
			if res, data := g.export(t, plan(""), upstream.ExportOptions{Licenses: true}); len(res.Sources[0].Licenses) != 0 {
				t.Fatalf("without -private: %+v", res.Sources[0].Licenses)
			} else if m, _, _ := g.open(t, data); len(carriedNames(m)) != 0 {
				t.Fatalf("without -private, carried: %v", carriedNames(m))
			}
			// a key the exporting server refuses carries nothing
			svc.Refuse = map[string]bool{vectorsKid(lic): true}
			if res, _ := g.export(t, plan(""), upstream.ExportOptions{Private: private, Licenses: true}); len(res.Sources[0].Licenses) != 0 {
				t.Fatalf("a refused key: %+v", res.Sources[0].Licenses)
			}
			svc.Refuse = nil

			// every target that supplies the name takes it into its own entry: air and air2, counted
			// per target (spec 0035)
			ir := importSite(data, false)
			if l := ir.Licenses; l == nil || l.Counts["received"] != 1 || l.Counts["stored"] != 2 || l.Counts["refused"] != 0 ||
				l.Targets["air"]["stored"] != 1 || l.Targets["air2"]["stored"] != 1 {
				t.Fatalf("the import's licences: %+v", ir.Licenses)
			}
			if l := stored(); l.Source() != store.LicenseUpstream || l.Upstream() != air.ID {
				t.Fatalf("the stored licence: %s %s, not air %s", l.Source(), l.Upstream(), air.ID)
			}
			if l := in(air2); l.Source() != store.LicenseUpstream || l.Upstream() != air2.ID || l.Token != stored().Token {
				t.Fatalf("air2's licence: %+v", l)
			}
			rec, err := g.up.GetImport(ctx, admin, ir.Import.ID)
			if err != nil || !strings.Contains(rec.Counts, `"licenses":{"counts":{`) {
				t.Fatalf("the record: %s %v", rec.Counts, err)
			}
			if evs, err := g.st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "bundle.import", Limit: 1}); err != nil || len(evs) == 0 ||
				!strings.Contains(evs[0].Data, `"licenses":{"counts":{`) {
				t.Fatalf("the event: %+v", evs)
			}
			// the site holds the files now: their licences still come, unchanged
			res, data = g.export(t, plan(""), upstream.ExportOptions{Private: private, Licenses: true})
			if outcomes(res)[bundle.Unchanged] == 0 || importSite(data, false).Licenses.Counts["unchanged"] != 2 {
				t.Fatalf("an unchanged bundle: %+v", res)
			}

			// a later licence: a dry run counts it and stores nothing; the import replaces
			later := lic.sign("tresor", "max", now, now+60*86400)
			serverLicense(t, g.st, src, later)
			_, data = g.export(t, plan(""), upstream.ExportOptions{Private: private, Licenses: true})
			if l := importSite(data, true).Licenses; l.Counts["replaced"] != 2 || stored().Token == later {
				t.Fatalf("a dry run: %+v", l)
			}
			if l := importSite(data, false).Licenses; l.Counts["replaced"] != 2 || stored().Token != later || in(air2).Token != later {
				t.Fatalf("the later licence: %+v", l)
			}

			// the site's own checks, through a bundle the exporter's key signed: a licence signed with a
			// key only another source of the tenant declares (recorded on the upstreams' builds too,
			// which counts for neither) is refused by each target, and the stored ones stay (no
			// revocation)
			other := &licensor{key: otherKey(t)}
			if _, err := storetest.LicenseKey(ctx, g.st, site.ID, "tresor", store.KeySourceTenant, "", &other.key.PublicKey); err != nil {
				t.Fatal(err)
			}
			_, data = g.export(t, plan(""), upstream.ExportOptions{Private: private, Licenses: true})
			forged := g.resign(t, data, func(m *bundle.Manifest) {
				m.Sources[0].Licenses[0].Token = other.sign("tresor", "max", now, now+365*86400)
			})
			if l := importSite(forged, false).Licenses; l.Counts["refused"] != 2 || l.Refused[0].Rule != license.RuleKeyUntrusted || stored().Token != later ||
				in(air2).Token != later {
				t.Fatalf("another source's key: %+v", l)
			}
			// the holder the manifest repeats from the plan, in a bundle the targets take
			_, data = g.export(t, plan(""), upstream.ExportOptions{Private: private, Licenses: true})
			forged = g.resign(t, data, func(m *bundle.Manifest) { m.Plan.LicenseHolder = "someone-else" })
			if ir := importSite(forged, false); target(t, ir, "air").Status != upstream.TargetImported || ir.Licenses.Counts["refused"] != 1 ||
				ir.Licenses.Refused[0].Rule != licenses.RuleHolder {
				t.Fatalf("another holder: %+v", ir.Licenses)
			}
			// a bundle older than the last one imported takes no licence: its targets are stale
			older := data
			_, data = g.export(t, plan(""), upstream.ExportOptions{Private: private, Licenses: true})
			importSite(data, false)
			if l := importSite(older, false).Licenses; l.Counts["refused"] != 1 || l.Refused[0].Rule != licenses.RuleNoTarget {
				t.Fatalf("a stale bundle: %+v", l)
			}

			// spec 0053 phase 5b-3: an administrator's import at the site is the site's own row, which a
			// bundle never touches and which wins in the site; the bundle replaces each target's server
			// row beside it
			own := lic.sign("tresor", "site", now, now+90*86400)
			if v, err := svc.Import(ctx, admin, "site", "", "upstream:air", own, licenses.Create); err != nil || v.Level != store.LevelTenant {
				t.Fatalf("the site's import: %+v %v", v, err)
			}
			newer := lic.sign("tresor", "max", now, now+120*86400)
			serverLicense(t, g.st, src, newer)
			_, data = g.export(t, plan(""), upstream.ExportOptions{Private: private, Licenses: true})
			if l := importSite(data, false).Licenses; l.Counts["refused"] != 0 || l.Counts["replaced"] != 2 ||
				stored().Token != own || in(air2).Token != newer || serverRow(air).Token != newer {
				t.Fatalf("beside an administrator's import: %+v", l)
			}
			// spec 0037: an older licence (a bundle imported again), though it lasts longer, is refused
			// by each target with the rule older, within the server rows; the stored ones stay
			if r := svc.ApplyBundle(ctx, "test", "", []licenses.BundleLicense{{Name: "tresor", Token: lic.sign("tresor", "max", now-5, now+365*86400),
				Upstreams: []store.Upstream{air, air2}}}, false); r.Error != "" || r.Counts["refused"] != 2 || r.Refused[0].Rule != licenses.RuleOlder ||
				r.Refused[1].Rule != licenses.RuleOlder || r.Targets["air"]["refused"] != 1 || stored().Token != own || in(air2).Token != newer ||
				serverRow(air).Token != newer {
				t.Fatalf("an older licence: %+v", r)
			}
			// the replacement's wiring (the coordinator's review of 5b-3): the same iat with an earlier end
			// is refused superseded by each target, the server rows unchanged; a stored row whose key no
			// live build declares any more holds the entry for nobody, so a shorter licence replaces it
			if r := svc.ApplyBundle(ctx, "test", "", []licenses.BundleLicense{{Name: "tresor", Token: lic.sign("tresor", "max", now, now+100*86400),
				Upstreams: []store.Upstream{air, air2}}}, false); r.Error != "" || r.Counts["refused"] != 2 || r.Refused[0].Rule != "superseded" ||
				r.Refused[1].Rule != "superseded" || serverRow(air).Token != newer || in(air2).Token != newer ||
				strings.Contains(r.Refused[0].Reason, "(upstream)") {
				t.Fatalf("a licence of the same iat ending earlier: %+v", r)
			}
			must(t, func() error {
				return g.st.InTxLocks(ctx, []string{store.ServerLicenseLock(store.UpstreamSource(air.ID))}, func(tx *store.Tx) error {
					l, err := tx.GetLicense(ctx, "", pkgtype.DuckDBExtension, "tresor", store.UpstreamSource(air.ID))
					if err != nil {
						return err
					}
					l.Key = "sha256:" + strings.Repeat("0", 64) // a key no live build declares
					return tx.PutLicense(ctx, &l, l.Version)
				})
			})
			shorter := lic.sign("tresor", "max", now, now+10*86400)
			if r := svc.ApplyBundle(ctx, "test", "", []licenses.BundleLicense{{Name: "tresor", Token: shorter, Upstreams: []store.Upstream{air}}},
				false); r.Error != "" || r.Counts["replaced"] != 1 || serverRow(air).Token != shorter || stored().Token != own {
				t.Fatalf("a shorter licence over a dead key's: %+v", r)
			}

			// the holder the plan names: the exporter carries only that holder's
			res, data = g.export(t, plan("someone-else"), upstream.ExportOptions{Private: private, Licenses: true})
			if m, _, _ := g.open(t, data); len(carriedNames(m)) != 0 || m.Plan.LicenseHolder != "someone-else" || len(res.Sources[0].Licenses) != 0 ||
				!strings.Contains(res.LicenseNote, `of holder "someone-else"`) {
				t.Fatalf("another holder: %v", carriedNames(m))
			}
			if _, err := g.up.Plan(ctx, admin, upstream.PlanTargets{LicenseHolder: "x"}, []string{g.fp}); !errors.Is(err, bundle.ErrInvalid) {
				t.Fatalf("a holder without licences: %v", err)
			}

			// the site's own checks, as a carrier cannot pass them by the exporter
			removeAll()
			tok := lic.sign("tresor", "pro", now, now+86400)
			apply := func(holder string, ls ...licenses.BundleLicense) licenses.Result {
				t.Helper()
				r := svc.ApplyBundle(ctx, "test", holder, ls, false)
				if r.Error != "" {
					t.Fatal(r.Error)
				}
				return r
			}
			for _, c := range []struct {
				holder string
				bl     licenses.BundleLicense
				rule   string
			}{
				{"someone-else", licenses.BundleLicense{Name: "tresor", Token: tok, Upstreams: []store.Upstream{air}}, licenses.RuleHolder},
				{"", licenses.BundleLicense{Name: "plain", Token: tok, Upstreams: []store.Upstream{air}}, license.RuleExtMismatch},
				{"", licenses.BundleLicense{Name: "tresor", Token: tok}, licenses.RuleNoTarget},
				{"", licenses.BundleLicense{Name: "extra", Token: lic.sign("extra", "pro", now, now+86400), Upstreams: []store.Upstream{air}}, "not_supplied"},
			} {
				if r := apply(c.holder, c.bl); r.Counts["refused"] != 1 || r.Refused[0].Rule != c.rule {
					t.Errorf("%s: %+v", c.rule, r)
				}
			}
			// a bundle with one of another holder than the plan names: refused, the other stored
			mixed := apply("acme", licenses.BundleLicense{Name: "tresor", Token: lic.signFor("org-x", "tresor", "max", now, now+86400),
				Upstreams: []store.Upstream{air}}, licenses.BundleLicense{Name: "tresor", Token: tok, Upstreams: []store.Upstream{air}})
			if mixed.Counts["received"] != 2 || mixed.Counts["refused"] != 1 || mixed.Refused[0].Rule != licenses.RuleHolder ||
				mixed.Counts["stored"] != 1 || stored().Token != tok {
				t.Fatalf("a mixed bundle: %+v", mixed)
			}
			removeAll()
			// every target of a licence, each once: one gone is passed over, one named twice counts once
			gone := store.Upstream{ID: "0192f0c4-1b2a-7c3d-8e4f-0123456789ab", Name: "gone"}
			if r := apply("acme", licenses.BundleLicense{Name: "tresor", Token: tok, Upstreams: []store.Upstream{gone, air2, air, air2}}); r.Counts["stored"] != 2 ||
				stored().Upstream() != air.ID || in(air2).Upstream() != air2.ID {
				t.Fatalf("every target: %+v", r)
			}
			// licensing off at the site
			svc.Enabled = false
			if r := apply("", licenses.BundleLicense{Name: "tresor", Token: tok, Upstreams: []store.Upstream{air}}); r.Refused[0].Rule != licenses.RuleOff {
				t.Fatalf("licensing off: %+v", r)
			}
		})
	}
}

// otherKey is a licence key no build of the gateway's source declares.
func otherKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}
