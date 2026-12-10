package upstream_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license/vectors"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// nameLicense is a tenant's first candidate of a package's one entry, whatever the entry (spec 0035: a
// licence per catalogue entry; spec 0053 phase 5b-3: its own row before the entry's server row, served
// while it counts); ErrNotFound for none.
func nameLicense(ctx context.Context, s *store.Store, tenantID, packageType, name string) (store.License, error) {
	ls, err := s.ListLicenses(ctx, tenantID, packageType)
	if err != nil {
		return store.License{}, err
	}
	var out []store.License
	for _, l := range ls {
		if l.Name == name {
			out = append(out, l)
		}
	}
	switch {
	case len(out) == 0:
		return store.License{}, store.ErrNotFound
	case slices.ContainsFunc(out, func(l store.License) bool { return l.Entry != out[0].Entry }):
		return store.License{}, fmt.Errorf("licences of %s in %d entries", name, len(out))
	}
	return out[0], nil
}

// licensor signs licences with the vectors' test-only key, as an issuer would; block is the key
// block its builds carry (spec 0021).
type licensor struct {
	key   *rsa.PrivateKey
	block []byte
	n     int
}

func newLicensor(t *testing.T) *licensor {
	t.Helper()
	k, err := vectors.LoadKey("../license/testdata", vectors.TrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	pemKey, err := extfile.MarshalPublicKeyPEM(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	block, err := extfile.EncodeLicenseKeys(pemKey)
	if err != nil {
		t.Fatal(err)
	}
	return &licensor{key: k, block: block}
}

// sign is a licence for ext at plan, issued at iat and expiring at exp (seconds).
func (l *licensor) sign(ext, plan string, iat, exp int64) string {
	return l.signFor("acme", ext, plan, iat, exp)
}

// signFor signs a licence of the holder sub.
func (l *licensor) signFor(sub, ext, plan string, iat, exp int64) string {
	l.n++
	p := fmt.Sprintf(`{"v":1,"iss":"https://issuer.example","jti":"lic-%d","sub":%q,"holder":"Acme","ext":%q,"plan":%q,"iat":%d,"exp":%d}`,
		l.n, sub, ext, plan, iat, exp)
	return vectors.Sign(l.key, vectors.Header(l.key), p)
}

func (en *env) answer(t *testing.T, tokens ...string) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"licenses": append([]string{}, tokens...)})
	if err != nil {
		t.Fatal(err)
	}
	en.repo.putRaw("/-/licenses", b)
}

// Spec 0012 phase 1a: the relay of an upstream's licences, its rules, and what removes them.
func TestLicenseRelay(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en, tokenFile := privateEnv(t, e)
			en.repo.token = "T-sub"
			if err := os.WriteFile(tokenFile, []byte("T-sub\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			lic := newLicensor(t)
			// the build declares the licensor's key: the mirror run records it for the upstream (spec 0021)
			en.repo.put("v2.0.0", "linux_amd64", "tresor", signedWith(t, en.key, cpp("1.0", "v2.0.0"), lic.block, "tresor_duckdb_cpp_init"))
			sp := en.spec(store.UpstreamEntry{Name: "tresor"})
			sp.Credential = "sub"
			u, err := en.add(sp)
			if err != nil {
				t.Fatal(err)
			}
			if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
				t.Fatalf("a run: %+v", r)
			}
			svc := &licenses.Service{Store: en.st, Authz: authz.ServerAdmin{}, Enabled: true, Fetch: en.up.Fetch,
				Credentials: en.up.Credentials, Interval: time.Hour, Log: slog.New(slog.DiscardHandler)}
			now := en.st.Now().Unix()
			day := int64(24 * 3600)
			due := func() bool {
				ids, err := en.st.DueLicenseSyncs(ctx, en.st.Now(), time.Hour)
				if err != nil {
					t.Fatal(err)
				}
				return slices.Contains(ids, u.ID)
			}
			run := func() licenses.Result {
				t.Helper()
				res, err := svc.RunUpstream(ctx, u.ID)
				if err != nil {
					t.Fatal(err)
				}
				return res
			}
			stored := func() (store.License, bool) {
				l, err := nameLicense(ctx, en.st, en.tenantID(t), pkgtype.DuckDBExtension, "tresor")
				if errors.Is(err, store.ErrNotFound) {
					return l, false
				}
				if err != nil {
					t.Fatal(err)
				}
				return l, true
			}
			if !due() {
				t.Fatal("a credentialed upstream that never relayed is not due")
			}

			// stored for a name it supplies; refused for another name and for a broken token
			first := lic.sign("tresor", "pro", now-60, now+30*day)
			en.answer(t, first, lic.sign("httpfs", "pro", now-60, now+30*day), "not.a.licence")
			res := run()
			if res.Error != "" || res.Counts["received"] != 3 || res.Counts["stored"] != 1 || res.Counts["refused"] != 2 {
				t.Fatalf("first relay: %+v", res)
			}
			rules := []string{res.Refused[0].Rule, res.Refused[1].Rule}
			slices.Sort(rules)
			if !slices.Equal(rules, []string{"base64", "not_supplied"}) {
				t.Fatalf("refusals: %+v", res.Refused)
			}
			if a := en.repo.authorizations(); a[len(a)-1] != "Bearer T-sub" {
				t.Fatalf("the relay's Authorization: %q", a[len(a)-1])
			}
			// spec 0053 phase 5b-3: a server row, which every tenant whose channel follows the upstream serves
			l, ok := stored()
			if !ok || l.Source() != store.LicenseUpstream || l.Upstream() != u.ID || l.Visibility != store.Private || l.Plan != "pro" ||
				l.TenantID != "" || l.Level() != store.LevelServer {
				t.Fatalf("stored: %+v", l)
			}
			server := func() store.License {
				t.Helper()
				ls, err := en.st.ServerLicenses(ctx, pkgtype.DuckDBExtension, "")
				if err != nil || len(ls) != 1 || ls[0].Entry != store.UpstreamSource(u.ID) {
					t.Fatalf("the server rows: %+v %v", ls, err)
				}
				return ls[0]
			}
			server()
			if due() {
				t.Fatal("due right after a run")
			}
			if run().Counts["unchanged"] != 1 {
				t.Fatal("the same answer again is not unchanged")
			}

			// a changed plan replaces it, keeping its visibility: the server's (the tenant's write is
			// refused, spec 0053 phase 5b-3)
			if _, err := svc.SetVisibility(ctx, admin, "acme", "", "tresor", "upstream:acme-repo", store.Public, 0); !errors.Is(err, licenses.ErrServerRow) {
				t.Fatalf("the tenant makes a server row public: %v", err)
			}
			if err := svc.Remove(ctx, admin, "acme", "", "tresor", "upstream:acme-repo", 0); !errors.Is(err, licenses.ErrServerRow) {
				t.Fatalf("the tenant removes a server row: %v", err)
			}
			if _, err := svc.ServerSetVisibility(ctx, admin, "", "tresor", "upstream:"+u.Name, store.Public, 0); err != nil {
				t.Fatal(err)
			}
			en.answer(t, lic.sign("tresor", "enterprise", now-30, now+30*day))
			if res := run(); res.Counts["replaced"] != 1 {
				t.Fatalf("an upgrade: %+v", res)
			}
			if l, _ := stored(); l.Plan != "enterprise" || l.Visibility != store.Public {
				t.Fatalf("after the upgrade: %+v", l)
			}

			// a 404 and a refused token change nothing; an empty list revokes
			en.repo.mu.Lock()
			delete(en.repo.files, "/-/licenses")
			en.repo.mu.Unlock()
			if res := run(); res.Error != "" || len(res.Counts) != 0 {
				t.Fatalf("a 404: %+v", res)
			}
			en.answer(t)
			_ = os.WriteFile(tokenFile, []byte("other"), 0o600)
			if res := run(); res.Error == "" {
				t.Fatalf("a refused token: %+v", res)
			}
			if _, ok := stored(); !ok {
				t.Fatal("a failed relay removed the licence")
			}
			_ = os.WriteFile(tokenFile, []byte("T-sub"), 0o600)
			if res := run(); res.Counts["removed"] != 1 {
				t.Fatalf("revocation: %+v", res)
			}
			if _, ok := stored(); ok {
				t.Fatal("a revoked licence is still stored")
			}

			// spec 0053 phase 5b-3: an import into the upstream's entry is the tenant's own row, which wins
			// in the tenant; the relay changes only its server row beside it, never the import
			imported := lic.sign("tresor", "pro", now-10, now+60*day)
			if _, err := svc.Import(ctx, admin, "acme", "", "upstream:acme-repo", imported, licenses.Create); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Import(ctx, admin, "acme", "", "upstream:acme-repo", imported, licenses.Create); !errors.Is(err, licenses.ErrExists) {
				t.Fatalf("an import over a stored licence without If-Match: %v", err)
			}
			en.answer(t, lic.sign("tresor", "pro", now, now+30*day))
			if res := run(); res.Counts["stored"] != 1 || res.Counts["refused"] != 0 {
				t.Fatalf("a relayed licence beside an import: %+v", res)
			}
			if l, _ := stored(); l.Level() != store.LevelTenant || l.Token != imported {
				t.Fatalf("the tenant serves its import: %+v", l)
			}
			if sv, err := svc.Serve(ctx, en.tenantID(t), pkgtype.DuckDBExtension, "tresor", store.UpstreamSource(u.ID)); err != nil || len(sv) != 2 ||
				sv[0].Token != imported || sv[1].Level() != store.LevelServer {
				t.Fatalf("the candidates served from: %+v %v", sv, err)
			}
			longer := lic.sign("tresor", "pro", now, now+90*day)
			en.answer(t, longer)
			if res := run(); res.Counts["replaced"] != 1 {
				t.Fatalf("a longer relayed licence: %+v", res)
			}
			// spec 0037: an older one (a remote restored from a backup, a stale token), though it lasts
			// longer, is refused by the rule older within the server rows; the stored licence stays
			en.answer(t, lic.sign("tresor", "pro", now-20, now+120*day))
			if res := run(); res.Counts["refused"] != 1 || res.Refused[0].Rule != licenses.RuleOlder || res.Counts["replaced"] != 0 {
				t.Fatalf("an older relayed licence: %+v", res)
			}
			if l := server(); l.ExpiresAt != now+90*day {
				t.Fatalf("after an older relayed licence: %+v", l)
			}
			if l, _ := stored(); l.Token != imported {
				t.Fatalf("the import after the relays: %+v", l)
			}
			// the import removed, the tenant serves the server row again
			if err := svc.Remove(ctx, admin, "acme", "", "tresor", "upstream:acme-repo", 0); err != nil {
				t.Fatal(err)
			}
			if l, _ := stored(); l.Level() != store.LevelServer || l.Token != longer {
				t.Fatalf("the server row served again: %+v", l)
			}
			// the replacement's wiring (the coordinator's review of 5b-3): the same iat with an earlier
			// end is refused superseded, the server row unchanged; a stored row whose key no live build
			// declares any more holds the entry for nobody, so a shorter licence replaces it
			en.answer(t, lic.sign("tresor", "pro", now, now+60*day))
			if res := run(); res.Counts["refused"] != 1 || res.Refused[0].Rule != "superseded" || server().Token != longer ||
				strings.Contains(res.Refused[0].Reason, "(") {
				t.Fatalf("a licence of the same iat ending earlier: %+v", res)
			}
			must(t, func() error {
				return en.st.InTxLocks(ctx, []string{store.ServerLicenseLock(store.UpstreamSource(u.ID))}, func(tx *store.Tx) error {
					l, err := tx.GetLicense(ctx, "", pkgtype.DuckDBExtension, "tresor", store.UpstreamSource(u.ID))
					if err != nil {
						return err
					}
					l.Key = "sha256:" + strings.Repeat("0", 64) // a key no live build declares
					return tx.PutLicense(ctx, &l, l.Version)
				})
			})
			shorter := lic.sign("tresor", "pro", now, now+20*day)
			en.answer(t, shorter)
			if res := run(); res.Counts["replaced"] != 1 || server().Token != shorter {
				t.Fatalf("a shorter licence over a dead key's: %+v", res)
			}
			en.answer(t, longer)

			// the relay is the server's (spec 0053 phase 5b-6, the coordinator's review): a tenant's
			// administrator or principal neither requests a run nor reads the last one, nothing requested
			for _, who := range []authz.Actor{{Kind: authz.ActorPrincipal, ID: "acme-admin", Tenant: "acme"},
				{Kind: authz.ActorPrincipal, ID: "acme/dev", Tenant: "acme"}} {
				if err := svc.Sync(ctx, who, u.Name); !errors.Is(err, authz.ErrDenied) {
					t.Fatalf("%s requests the relay: %v", who.ID, err)
				}
				if _, _, err := svc.LastSync(ctx, who, u.Name); !errors.Is(err, authz.ErrDenied) {
					t.Fatalf("%s reads the relay's last run: %v", who.ID, err)
				}
			}
			if due() {
				t.Fatal("a refused request made the relay due")
			}
			if at, _, err := svc.LastSync(ctx, admin, u.Name); err != nil || at.IsZero() {
				t.Fatalf("the server reads the relay's last run: %v %v", at, err)
			}
			// a requested run is due again; a paused upstream is not
			if err := svc.Sync(ctx, admin, u.Name); err != nil {
				t.Fatal(err)
			}
			if !due() {
				t.Fatal("a requested relay is not due")
			}
			run()
			if due() {
				t.Fatal("a request survived its run")
			}

			// a promotion keeps the name supplied: the build is the upstream's, whatever its mirror
			// channel holds now
			rs := en.releases(t, "tresor")
			if _, _, err := en.rel.Place(ctx, admin, "acme", "other", "tresor", release.PlaceOptions{Source: "upstream:acme-repo", Version: rs[0].PackageVersion}); err != nil {
				t.Fatal(err)
			}
			if _, err := en.rel.Apply(ctx, admin, "acme", "prod", "", rs[0].ID, release.Yank, 0); err != nil {
				t.Fatal(err)
			}
			if res := run(); res.Counts["unchanged"] != 1 || res.Counts["refused"] != 0 {
				t.Fatalf("after the mirror's copy was yanked, the promoted one supplies it: %+v", res)
			}

			// the relay is the server's (spec 0053 phase 5b-6): a follower suspended does not stop it
			if _, err := en.ten.SetTenantState(ctx, admin, "acme", store.TenantSuspended, 0); err != nil {
				t.Fatal(err)
			}
			if err := svc.Sync(ctx, admin, u.Name); err != nil {
				t.Fatal(err)
			}
			if !due() {
				t.Fatal("the relay is not due, its follower's tenant suspended")
			}
			run()
			if _, err := en.ten.SetTenantState(ctx, admin, "acme", store.TenantActive, 0); err != nil {
				t.Fatal(err)
			}
			// a paused upstream takes no request
			if _, err := en.up.Set(ctx, admin, u.Name, "", store.UpstreamPaused, 0); err != nil {
				t.Fatal(err)
			}
			if err := svc.Sync(ctx, admin, u.Name); !errors.Is(err, licenses.ErrPaused) {
				t.Fatalf("a paused upstream's sync: %v", err)
			}
			if _, err := en.up.Set(ctx, admin, u.Name, "", store.UpstreamActive, 0); err != nil {
				t.Fatal(err)
			}

			// removing the upstream keeps what it relayed (spec 0053 phase 5b-3: removing a source keeps
			// its licences): a server row bound to its id, served nowhere, removable by the server
			if err := en.up.Remove(ctx, admin, u.Name, 0); err != nil {
				t.Fatal(err)
			}
			if l, ok := stored(); !ok || l.Level() != store.LevelServer || l.Entry != store.UpstreamSource(u.ID) {
				t.Fatalf("the removed upstream's server row: %+v %v", l, ok)
			}
			if cands, err := svc.Serve(ctx, en.tenantID(t), pkgtype.DuckDBExtension, "tresor", store.UpstreamSource(u.ID)); err != nil ||
				len(cands) != 1 || svc.Refuse[cands[0].Key] {
				t.Fatalf("the removed upstream's candidates: %+v %v", cands, err)
			}
			// each server row's change told at the server and in the tenant whose sources hold its entry
			reasons := func(tenantID string) map[string]bool { // "<reason> <source>"
				t.Helper()
				evs, err := en.st.ListEvents(ctx, tenantID, store.EventFilter{Kind: "license.remove", Limit: 100})
				if err != nil {
					t.Fatal(err)
				}
				out := map[string]bool{}
				for _, ev := range evs {
					var d map[string]any
					_ = json.Unmarshal([]byte(ev.Data), &d)
					out[fmt.Sprint(d["reason"], " ", d["source"])] = true
				}
				return out
			}
			if err := svc.ServerRemove(ctx, admin, "", "tresor", "upstream-id:"+u.ID, 0); err != nil {
				t.Fatalf("the server removes a removed upstream's row: %v", err)
			}
			// spec 0053 phase 5b-5: the server names a live upstream by its name, a removed one by its id
			if r := reasons(audit.ServerTenant); !r["revoked upstream:acme-repo"] || !r["admin upstream-id:"+u.ID] || len(r) != 2 {
				t.Fatalf("license.remove at the server: %v", r)
			}
			// in the tenant: the revocation and the server's removal, the tenant's own removal of its import
			if r := reasons(en.tenantID(t)); !r["revoked upstream:acme-repo"] || !r["admin upstream-id:"+u.ID] || !r["admin upstream:acme-repo"] {
				t.Fatalf("license.remove in the tenant: %v", r)
			}

			// an upstream added again under the same name supplies nothing it did not bring
			if u, err = en.add(sp); err != nil {
				t.Fatal(err)
			}
			en.answer(t, lic.sign("tresor", "pro", now, now+30*day))
			if res := run(); res.Counts["refused"] != 1 || res.Refused[0].Rule != "not_supplied" {
				t.Fatalf("a re-added upstream: %+v", res)
			}
		})
	}
}

// Spec 0012: what an import takes, and licences past their grace removed.
func TestLicenseImport(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			lic := newLicensor(t)
			svc := &licenses.Service{Store: en.st, Authz: authz.ServerAdmin{}, Enabled: true, Log: slog.New(slog.DiscardHandler)}
			now := en.st.Now().Unix()
			day := int64(24 * 3600)
			ok := lic.sign("tresor", "pro", now-60, now+day)
			off := &licenses.Service{Store: en.st, Authz: authz.ServerAdmin{}}
			if _, err := off.Import(ctx, admin, "acme", "", ownLabel, ok, licenses.Create); !errors.Is(err, licenses.ErrOff) {
				t.Fatalf("licensing off: %v", err)
			}
			// spec 0021: a name with no live build declaring a key takes no licence (spec 0035: in the
			// entry the import names, the tenant's own here)
			if _, err := svc.Import(ctx, admin, "acme", "", ownLabel, ok, licenses.Create); !errors.Is(err, license.ErrUntrustedKey) ||
				!strings.Contains(err.Error(), "no live build of tresor from tenant:acme declares a licence key") {
				t.Fatalf("no keys: %v", err)
			}
			// spec 0053 phase 5a-3: an administrator's add is the tenant's own source, which records its
			// build's keys; released in prod, they count
			if _, _, err := placeOwn(en.rel, "prod", signedWith(t, nil, cpp("1.0", "v2.0.0"), lic.block,
				"tresor_duckdb_cpp_init"), "tresor"); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Import(ctx, admin, "acme", "", ownLabel, lic.sign("tresor", "pro", now-40*day, now-30*day), licenses.Create); !errors.Is(err, licenses.ErrNotLive) {
				t.Fatalf("an expired licence: %v", err)
			}
			swapped := ok[:strings.LastIndex(ok, ".")] + lic.sign("tresor", "pro", now, now+day)[strings.LastIndex(ok, "."):]
			if _, err := svc.Import(ctx, admin, "acme", "", ownLabel, swapped, licenses.Create); !errors.Is(err, licenses.ErrRefused) || !errors.Is(err, license.ErrSignature) {
				t.Fatalf("a broken signature: %v", err)
			}
			v, err := svc.Import(ctx, admin, "acme", "", ownLabel, ok, licenses.Create)
			if err != nil || v.Name != "tresor" || v.Status != license.Valid || v.Source != store.LicenseImport {
				t.Fatalf("an import: %+v %v", v, err)
			}
			if _, err := svc.Import(ctx, admin, "acme", "", ownLabel, lic.sign("tresor", "max", now, now+day), v.Version+1); !errors.Is(err, store.ErrConflict) {
				t.Fatalf("a stale If-Match: %v", err)
			}
			if v, err = svc.Import(ctx, admin, "acme", "", ownLabel, lic.sign("tresor", "max", now, now+day), v.Version); err != nil || v.Plan != "max" {
				t.Fatalf("a replacement: %+v %v", v, err)
			}
			// past its grace: served no more, and removed by the expiry pass
			l, _ := nameLicense(ctx, en.st, en.tenantID(t), pkgtype.DuckDBExtension, "tresor")
			if err := en.st.InTxLocks(ctx, nil, func(tx *store.Tx) error {
				l.GraceUntil = now - 1
				return tx.PutLicense(ctx, &l, l.Version)
			}); err != nil {
				t.Fatal(err)
			}
			if cands, _ := svc.Serve(ctx, en.tenantID(t), pkgtype.DuckDBExtension, "tresor", l.Entry); len(cands) != 0 {
				t.Fatal("served past its grace")
			}
			if err := svc.ExpireOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := nameLicense(ctx, en.st, en.tenantID(t), pkgtype.DuckDBExtension, "tresor"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("after the expiry pass: %v", err)
			}
		})
	}
}

func (en *env) tenantID(t *testing.T) string {
	t.Helper()
	tn, err := en.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	return tn.ID
}

// Spec 0053 phase 5b-3: the expiry pass takes a server row past its grace, told at the server (its
// entry upstream:<id>) and in the tenant whose sources hold the entry (upstream:<name>), and a
// tenant's own row past its grace, told in the tenant only; with that tenant being deleted, a server
// row's expiry is told at the server only.
func TestServerRowExpiry(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			u, err := en.add(en.spec(store.UpstreamEntry{Name: "tresor"}))
			if err != nil {
				t.Fatal(err)
			}
			svc := &licenses.Service{Store: en.st, Authz: authz.ServerAdmin{}, Enabled: true, Log: slog.New(slog.DiscardHandler)}
			entry := store.UpstreamSource(u.ID)
			now := en.st.Now().Unix()
			for _, tid := range []string{"", en.tenantID(t)} {
				l := store.License{TenantID: tid, PackageType: pkgtype.DuckDBExtension, Name: "tresor", Entry: entry, LicenseID: "lic-" + tid,
					Issuer: "i", HolderID: "acme", Plan: "pro", Token: "t", Key: "k", IssuedAt: now - 10, ExpiresAt: now - 5, GraceUntil: now - 1,
					Visibility: store.Private, Actor: "system:licenses"}
				must(t, func() error {
					return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.PutLicense(ctx, &l, 0) })
				})
			}
			if err := svc.ExpireOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if n, err := store.CountRaw(ctx, en.st, "licenses", "entry_source = ?", entry); err != nil || n != 0 {
				t.Fatalf("left after the expiry pass: %d %v", n, err)
			}
			told := func(tenantID string) []string {
				t.Helper()
				evs, err := en.st.ListEvents(ctx, tenantID, store.EventFilter{Kind: "license.remove", Limit: 10})
				if err != nil {
					t.Fatal(err)
				}
				var out []string
				for _, ev := range evs {
					var d map[string]any
					_ = json.Unmarshal([]byte(ev.Data), &d)
					out = append(out, fmt.Sprint(d["reason"], " ", d["license"], " ", d["source"]))
				}
				slices.Sort(out)
				return out
			}
			if got := told(audit.ServerTenant); !slices.Equal(got, []string{"expired lic- upstream:acme-repo"}) {
				t.Fatalf("at the server: %v", got)
			}
			if got := told(en.tenantID(t)); !slices.Equal(got, []string{"expired lic- upstream:acme-repo", "expired lic-" + en.tenantID(t) + " upstream:acme-repo"}) {
				t.Fatalf("in the tenant: %v", got)
			}
			// a tenant being deleted: a server row's expiry is told at the server only
			tid := en.tenantID(t)
			l := store.License{PackageType: pkgtype.DuckDBExtension, Name: "tresor", Entry: entry, LicenseID: "lic-late", Issuer: "i", HolderID: "acme",
				Plan: "pro", Token: "t", Key: "k", IssuedAt: now - 10, ExpiresAt: now - 5, GraceUntil: now - 1, Visibility: store.Private,
				Actor: "system:licenses"}
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.PutLicense(ctx, &l, 0) })
			})
			must(t, func() error {
				return store.ExecRaw(ctx, en.st, "UPDATE tenants SET deleting_at = ? WHERE id = ?", store.TimeArg(en.st, en.st.Now()), tid)
			})
			if err := svc.ExpireOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if n, err := store.CountRaw(ctx, en.st, "licenses", "entry_source = ?", entry); err != nil || n != 0 {
				t.Fatalf("left after the expiry pass in a deleting tenant: %d %v", n, err)
			}
			if got := told(audit.ServerTenant); !slices.Equal(got, []string{"expired lic- upstream:acme-repo", "expired lic-late upstream:acme-repo"}) {
				t.Fatalf("at the server, its tenant deleting: %v", got)
			}
			if got := told(tid); len(got) != 2 {
				t.Fatalf("told in a deleting tenant: %v", got)
			}
		})
	}
}

// Spec 0053 phase 5b-3 (the coordinator's review of the fix round): Get, Token and Exportable choose
// of an entry's two rows the one the tenant serves. Both counting, the tenant's own; its own with a
// key no live build declares, a refused key or its grace ended (before the expiry pass), the server
// row; its own counting but of another holder than the export's, nothing (never the server row in
// its place); neither counting, Get and Token the first (its own), nothing exported.
func TestServedChoice(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		lic := newLicensor(t)
		other, err := vectors.LoadKey("../license/testdata", vectors.UntrustedKey)
		if err != nil {
			t.Fatal(err)
		}
		trustedPEM, err := extfile.MarshalPublicKeyPEM(&lic.key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		otherPEM, err := extfile.MarshalPublicKeyPEM(&other.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		block, err := extfile.EncodeLicenseKeys(trustedPEM, otherPEM) // the build declares both keys
		if err != nil {
			t.Fatal(err)
		}
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signedWith(t, en.key, cpp("1.0", "v2.0.0"), block, "tresor_duckdb_cpp_init"))
		u, err := en.add(en.spec(store.UpstreamEntry{Name: "tresor"}))
		if err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the run: %+v", r)
		}
		svc := &licenses.Service{Store: en.st, Authz: authz.ServerAdmin{}, Enabled: true, Log: slog.New(slog.DiscardHandler)}
		entry, tid := store.UpstreamSource(u.ID), en.tenantID(t)
		now := en.st.Now().Unix()
		day := int64(24 * 3600)
		row := func(tenantID, holder, id, token string, key *rsa.PrivateKey, grace int64) {
			t.Helper()
			l := store.License{TenantID: tenantID, PackageType: pkgtype.DuckDBExtension, Name: "tresor", Entry: entry, LicenseID: id,
				Issuer: "https://issuer.example", HolderID: holder, Plan: "pro", Token: token, Key: extfile.Fingerprint(&key.PublicKey),
				IssuedAt: now - 60, ExpiresAt: now + day, GraceUntil: grace, Visibility: store.Private, Actor: "os:1:t"}
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					old, err := tx.GetLicense(ctx, tenantID, pkgtype.DuckDBExtension, "tresor", entry)
					if errors.Is(err, store.ErrNotFound) {
						return tx.PutLicense(ctx, &l, 0)
					}
					if err != nil {
						return err
					}
					return tx.PutLicense(ctx, &l, old.Version)
				})
			})
		}
		// the tokens: valid licences of each key, so the export's status check passes
		serverTok := lic.signFor("acme", "tresor", "pro", now-60, now+day)
		ownTok := vectors.Sign(other, vectors.Header(other), fmt.Sprintf(
			`{"v":1,"iss":"https://issuer.example","jti":"own","sub":"acme","ext":"tresor","plan":"pro","iat":%d,"exp":%d}`, now-60, now+day))
		row("", "acme", "server", serverTok, lic.key, now+2*day)
		chosen := func(holder string) (string, string, string) {
			t.Helper()
			v, err := svc.Get(ctx, admin, "acme", "", "tresor", "upstream:acme-repo")
			if err != nil {
				t.Fatal(err)
			}
			tok, err := svc.Token(ctx, admin, "acme", "", "tresor", "upstream:acme-repo")
			if err != nil {
				t.Fatal(err)
			}
			ls, err := svc.Exportable(ctx, tid, pkgtype.DuckDBExtension, holder)
			if err != nil {
				t.Fatal(err)
			}
			exported := "none"
			if len(ls) > 1 {
				t.Fatalf("an entry exported twice: %+v", ls)
			}
			if len(ls) == 1 {
				exported = ls[0].Level() + ":" + ls[0].LicenseID
			}
			return v.Level + ":" + v.ID, tok, exported
		}
		check := func(name, get, tok, exported, holder string) {
			t.Helper()
			g, k, x := chosen(holder)
			if g != get || k != tok || x != exported {
				t.Errorf("%s: Get %s, Token %s, exported %s; want %s, %s, %s", name, g, k, x, get, tok, exported)
			}
		}
		check("the server row alone", "server:server", serverTok, "server:server", "")
		row(tid, "acme", "own", ownTok, other, now+2*day)
		check("both counting: the tenant's own", "tenant:own", ownTok, "tenant:own", "")
		check("both counting, the export of its holder", "tenant:own", ownTok, "tenant:own", "acme")
		// its own of a key no live build declares
		undeclared, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		row(tid, "acme", "own", "own-undeclared", undeclared, now+2*day)
		check("its own of an undeclared key", "server:server", serverTok, "server:server", "")
		// its own of a refused key
		row(tid, "acme", "own", ownTok, other, now+2*day)
		svc.Refuse = map[string]bool{extfile.Fingerprint(&other.PublicKey): true}
		check("its own of a refused key", "server:server", serverTok, "server:server", "")
		svc.Refuse = nil
		// its own past its grace, before the expiry pass
		row(tid, "acme", "own", ownTok, other, now-1)
		check("its own past its grace", "server:server", serverTok, "server:server", "")
		// its own counting, of another holder than the export's: nothing, never the server row
		row(tid, "org-2", "own", ownTok, other, now+2*day)
		check("its own of another holder", "tenant:own", ownTok, "none", "acme")
		// neither counting (its own of an undeclared key, the server row past its grace): Get and Token
		// answer the first, its own; nothing is exported
		row(tid, "acme", "own", "own-undeclared", undeclared, now+2*day)
		row("", "acme", "server", serverTok, lic.key, now-1)
		check("neither counting", "tenant:own", "own-undeclared", "none", "")
	})
}
