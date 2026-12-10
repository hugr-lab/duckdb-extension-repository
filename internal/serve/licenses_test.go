package serve

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license/vectors"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// licenseEnv is an env with licensing on, and sign, which signs a licence for a name with the
// vectors' test key after recording that key on the name's builds as the tenant's own source's
// (spec 0021; spec 0053 phase 5a-3: the tenant's entry is tenant:<its name>).
func licenseEnv(t *testing.T, scheme string) (*env, *fakeIDP, *tenants.AuthAdmin, *licenses.Service, func(ext string) string) {
	t.Helper()
	en, idp, adm := authEnv(t, scheme)
	k, err := vectors.LoadKey("../license/testdata", vectors.TrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	svc := &licenses.Service{Store: en.st, Authz: authz.ServerAdmin{}, Enabled: true, Log: slog.New(slog.DiscardHandler)}
	en.h.o.Licenses = licenses.Served{Service: svc}
	n := 0
	sign := func(ext string) string {
		n++
		tn, err := en.st.GetTenant(ctx, "acme")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := storetest.LicenseKey(ctx, en.st, tn.ID, ext, store.KeySourceTenant, "", &k.PublicKey); err != nil {
			t.Fatal(err)
		}
		now := time.Now().Unix()
		return vectors.Sign(k, vectors.Header(k), fmt.Sprintf(
			`{"v":1,"iss":"https://issuer.example","jti":"lic-%d","sub":"acme","ext":%q,"plan":"pro","iat":%d,"exp":%d}`, n, ext, now-60, now+86400))
	}
	return en, idp, adm, svc, sign
}

// ownEntry is the tenant's own entry as the licence routes name it.
const ownEntry = "tenant:acme"

// toUpstream makes a release's build an upstream's (spec 0053 phase 5a-3: the tenant is one source,
// so another entry is an upstream's; phase 5b-6: the server's): an upstream of that name is made, the
// build and its releases become its, and prod's rule of the name names it. It returns the upstream's
// id.
func toUpstream(t *testing.T, en *env, name string, r store.Release) string {
	t.Helper()
	id := store.NewID()
	src := store.UpstreamSource(id)
	for _, q := range [][]any{
		{"INSERT INTO upstreams (id, name, kind, mode, visibility, state, version, request_dry_run, created_at, created_by) " +
			"VALUES (?, ?, 'repository', 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')", id, name, false, store.TimeArg(en.st, time.Now())},
		{"INSERT INTO sources (id, kind, name) VALUES (?, 'upstream', ?)", id, name}, // spec 0053 phase 5a-4
		{"UPDATE builds SET source = ? WHERE id = ?", src, r.BuildID},
		{"UPDATE releases SET source = ? WHERE build_id = ?", src, r.BuildID},
	} {
		if err := store.ExecRaw(ctx, en.st, q[0].(string), q[1:]...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := en.rel.SetSource(ctx, admin, "acme", "prod", r.Name, "upstream:"+name, ""); err != nil {
		t.Fatal(err)
	}
	return id
}

// Spec 0012: the licence routes decide as the binary routes do, and answer a caller who may not
// have a licence exactly as a missing path.
func TestLicenseRoutes(t *testing.T) {
	en, idp, adm, svc, sign := licenseEnv(t, "https")
	tresor := en.add(t, ext(t, 2000, 1, cpp("1.0")), addOpts{Name: "tresor"})
	secret := en.add(t, ext(t, 2000, 2, cpp("1.0")), addOpts{Name: "secret", Private: true})
	en.add(t, ext(t, 2000, 3, cpp("1.0")), addOpts{Name: "nolic"})
	tresorTok, secretTok := sign("tresor"), sign("secret")
	for _, tok := range []string{tresorTok, secretTok} {
		if _, err := svc.Import(ctx, admin, "acme", "", ownEntry, tok, licenses.Create); err != nil {
			t.Fatal(err)
		}
	}
	tok := idp.token(t, nil)
	get := func(path string, hdr map[string]string) answer { return en.do(t, "GET", path, hdr) }
	const (
		lic     = "/acme/prod/-/licenses/"
		binMiss = "/acme/prod/tresor/9.9/v2.0.0/linux_amd64/tresor.duckdb_extension.gz"
	)
	same := func(name string, a, b answer) {
		t.Helper()
		if a.status != b.status || !bytes.Equal(a.body, b.body) || !sameHeaders(a.header, b.header) {
			t.Fatalf("%s: %d %q %v, want %d %q %v", name, a.status, a.body, a.header, b.status, b.body, b.header)
		}
	}

	// no token: a private licence answers as a missing path (401), as does a missing licence
	same("anonymous, private licence", get(lic+"tresor", nil), get(binMiss, nil))
	same("anonymous, no licence", get(lic+"nolic", nil), get(binMiss, nil))
	same("anonymous, the list", get("/acme/prod/-/licenses", nil), get(binMiss, nil))
	// a token without install: 404, as a missing path for it
	same("no grant", get(lic+"tresor", bearerHdr(tok)), get(binMiss, bearerHdr(tok)))

	// install on tresor: its licence, never cached, with an ETag
	if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Package: "tresor"}); err != nil {
		t.Fatal(err)
	}
	a := get(lic+"tresor", bearerHdr(tok))
	if a.status != 200 || string(a.body) != tresorTok || a.header.Get("Content-Type") != "application/jwt" ||
		a.header.Get("Cache-Control") != "private, no-store" || a.header.Get("Vary") != "Authorization" || a.header.Get("ETag") == "" {
		t.Fatalf("granted: %d %q %v", a.status, a.body, a.header)
	}
	h := bearerHdr(tok)
	h["If-None-Match"] = a.header.Get("ETag")
	if c := get(lic+"tresor", h); c.status != 304 || len(c.body) != 0 {
		t.Fatalf("an unchanged licence: %d", c.status)
	}
	if c := en.do(t, "HEAD", lic+"tresor", bearerHdr(tok)); c.status != 200 || len(c.body) != 0 {
		t.Fatalf("HEAD: %d %d", c.status, len(c.body))
	}
	same("granted, another name", get(lic+"secret", bearerHdr(tok)), get(binMiss, bearerHdr(tok)))
	same("granted, no licence", get(lic+"nolic", bearerHdr(tok)), get(binMiss, bearerHdr(tok)))
	if c := en.do(t, "POST", lic+"tresor", bearerHdr(tok)); c.status != 405 {
		t.Fatalf("POST: %d", c.status)
	}

	// the list: the names the caller may use
	var out struct{ Licenses []string }
	if err := json.Unmarshal(get("/acme/prod/-/licenses", bearerHdr(tok)).body, &out); err != nil || !slices.Equal(out.Licenses, []string{tresorTok}) {
		t.Fatalf("the list: %v %v", out, err)
	}

	// a public licence: to whoever is served a public release of the name, and only then
	for _, name := range []string{"tresor", "secret"} {
		if _, err := svc.SetVisibility(ctx, admin, "acme", "", name, ownEntry, store.Public, 0); err != nil {
			t.Fatal(err)
		}
	}
	if c := get(lic+"tresor", nil); c.status != 200 || string(c.body) != tresorTok {
		t.Fatalf("a public licence, anonymous: %d", c.status)
	}
	same("a public licence of a private release, anonymous", get(lic+"secret", nil), get(binMiss, nil))

	// no live release, no licence: a yanked release takes it with it
	if _, err := en.rel.Apply(ctx, admin, "acme", "prod", "", secret.ID, release.Yank, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Package: "secret"}); err != nil {
		t.Fatal(err)
	}
	same("a yanked release's licence", get(lic+"secret", bearerHdr(tok)), get(binMiss, bearerHdr(tok)))

	// a passthrough channel has none; a refused key, or licensing off, serves none
	if c := get("/acme/mirror/-/licenses/tresor", nil); c.status != 404 {
		t.Fatalf("passthrough: %d", c.status)
	}
	v, err := svc.Get(ctx, admin, "acme", "", "tresor", "")
	if err != nil {
		t.Fatal(err)
	}
	svc.Refuse = map[string]bool{v.Key: true}
	same("a refused key", get(lic+"tresor", bearerHdr(tok)), get(binMiss, bearerHdr(tok)))
	svc.Refuse = nil
	svc.Enabled = false
	same("licensing off", get(lic+"tresor", bearerHdr(tok)), get(binMiss, bearerHdr(tok)))
	svc.Enabled = true

	// spec 0021: served only where a live build declares its key: tresor 1.0 is yanked
	if _, err := en.rel.Apply(ctx, admin, "acme", "prod", "", tresor.ID, release.Yank, 0); err != nil {
		t.Fatal(err)
	}
	same("no live build declares the key", get(lic+"tresor", bearerHdr(tok)), get(binMiss, bearerHdr(tok)))
	// spec 0035: a channel serves the licence of the entry it serves the name from: an upstream's 1.1
	// (spec 0053 phase 5a-3: another entry is an upstream's), even with the tenant's record of the key
	// on it, gets none of the tenant's licence
	other := en.add(t, ext(t, 2000, 4, cpp("1.1")), addOpts{Name: "tresor"})
	toUpstream(t, en, "mirror", other)
	if err := store.ExecRaw(ctx, en.st, `INSERT INTO build_license_keys (build_id, kid, pem, source_kind, source_id, recorded_at)
SELECT ?, kid, pem, source_kind, source_id, recorded_at FROM build_license_keys WHERE build_id = ?`, other.BuildID, tresor.BuildID); err != nil {
		t.Fatal(err)
	}
	if err := store.ExecRaw(ctx, en.st, "UPDATE channels SET release_version = release_version + 1"); err != nil {
		t.Fatal(err)
	}
	same("another source's channel", get(lic+"tresor", bearerHdr(tok)), get(binMiss, bearerHdr(tok)))
	var list struct{ Licenses []string }
	if err := json.Unmarshal(get("/acme/prod/-/licenses", bearerHdr(tok)).body, &list); err != nil || len(list.Licenses) != 0 {
		t.Fatalf("the list in another source's channel: %v %v", list, err)
	}
	if _, err := svc.Get(ctx, admin, "acme", "", "tresor", ""); err != nil {
		t.Fatalf("the licence is no longer stored: %v", err)
	}

	// paths under "-" that are not licence routes
	for _, p := range []string{"/acme/prod/-", "/acme/prod/-/x", "/acme/prod/-/licenses/Bad", "/acme/prod/-/licenses/a/b"} {
		if c := get(p, nil); c.status != 404 {
			t.Errorf("%s: %d", p, c.status)
		}
	}
}

// Over plain http a token is ignored: only a public licence of a public release is served.
func TestLicenseOverHTTP(t *testing.T) {
	en, idp, adm, svc, sign := licenseEnv(t, "http")
	en.add(t, ext(t, 2000, 1, cpp("1.0")), addOpts{Name: "tresor"})
	if _, err := svc.Import(ctx, admin, "acme", "", ownEntry, sign("tresor"), licenses.Create); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Package: "tresor"}); err != nil {
		t.Fatal(err)
	}
	if c := en.do(t, "GET", "/acme/prod/-/licenses/tresor", bearerHdr(idp.token(t, nil))); c.status != 401 {
		t.Fatalf("a private licence over http with a token: %d", c.status)
	}
	if _, err := svc.SetVisibility(ctx, admin, "acme", "", "tresor", ownEntry, store.Public, 0); err != nil {
		t.Fatal(err)
	}
	if c := en.do(t, "GET", "/acme/prod/-/licenses/tresor", nil); c.status != 200 {
		t.Fatalf("a public licence over http: %d", c.status)
	}
}

// Spec 0035: one name from two entries that declare the same key, the tenant's own and an upstream's
// copy (spec 0053 phase 5a-3): the channel serves the licence of the entry it serves the name from,
// and a switch of its rule switches the answer, both ways.
func TestLicenseEntrySwitch(t *testing.T) {
	en, idp, adm, svc, sign := licenseEnv(t, "https")
	en.add(t, ext(t, 2000, 1, cpp("1.0")), addOpts{Name: "tresor"})
	tok := sign("tresor") // the key recorded on the tenant's 1.0
	if _, err := svc.Import(ctx, admin, "acme", "", ownEntry, tok, licenses.Create); err != nil {
		t.Fatal(err)
	}
	// an upstream's copy 1.1, declaring the same key as its own, and prod's rule naming the copy
	copied := en.add(t, ext(t, 2000, 2, cpp("1.1")), addOpts{Name: "tresor"})
	uid := toUpstream(t, en, "copy", copied)
	if err := store.ExecRaw(ctx, en.st, `INSERT INTO build_license_keys (build_id, kid, pem, source_kind, source_id, recorded_at)
SELECT ?, kid, pem, 'upstream', ?, recorded_at FROM build_license_keys WHERE build_id <> ?`, copied.BuildID, uid, copied.BuildID); err != nil {
		t.Fatal(err)
	}
	if err := store.ExecRaw(ctx, en.st, "UPDATE channels SET release_version = release_version + 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Package: "tresor"}); err != nil {
		t.Fatal(err)
	}
	h := bearerHdr(idp.token(t, nil))
	get := func() answer { return en.do(t, "GET", "/acme/prod/-/licenses/tresor", h) }
	// an entry without a licence answers exactly as a missing path does for the caller
	missing := func(name string) {
		t.Helper()
		a, b := get(), en.do(t, "GET", "/acme/prod/tresor/9.9/v2.0.0/linux_amd64/tresor.duckdb_extension.gz", h)
		if a.status != 404 || a.status != b.status || !bytes.Equal(a.body, b.body) || !sameHeaders(a.header, b.header) {
			t.Fatalf("%s: %d %q %v, want %d %q %v", name, a.status, a.body, a.header, b.status, b.body, b.header)
		}
	}
	missing("the copy's entry, unlicensed")
	if _, err := en.rel.SetSource(ctx, admin, "acme", "prod", "tresor", ownEntry, ""); err != nil {
		t.Fatal(err)
	}
	if a := get(); a.status != 200 || string(a.body) != tok {
		t.Fatalf("switched to the licensed entry: %d %q", a.status, a.body)
	}
	if _, err := en.rel.SetSource(ctx, admin, "acme", "prod", "tresor", "upstream:copy", ""); err != nil {
		t.Fatal(err)
	}
	missing("switched back")
}

// Spec 0053 phase 5b-3: a server row (as an upstream's relay or a bundle writes one) in the entry a
// channel serves the name from is served there, on both licence routes, while a live build of the
// entry declares its key. The tenant's own row of the entry wins while it counts (the coordinator's
// review): one signed with a key no live build declares, one whose key the server refuses and one
// past its grace before the expiry pass each leave the server row served. The choice never falls
// back on visibility: the tenant's own private row that counts is no licence for an anonymous caller,
// whatever the server row's visibility. A server row of an undeclared key is not served.
func TestServerLicenceServed(t *testing.T) {
	en, idp, adm, svc, _ := licenseEnv(t, "https")
	k, err := vectors.LoadKey("../license/testdata", vectors.TrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	other, err := vectors.LoadKey("../license/testdata", vectors.UntrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	undeclared, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tn, err := en.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	r := en.add(t, ext(t, 2000, 1, cpp("1.0")), addOpts{Name: "tresor"})
	uid := toUpstream(t, en, "relay", r)
	entry := store.UpstreamSource(uid)
	// the upstream's build declares both vector keys
	for _, key := range []*rsa.PrivateKey{k, other} {
		if _, err := storetest.LicenseKey(ctx, en.st, tn.ID, "tresor", store.KeySourceUpstream, uid, &key.PublicKey); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Unix()
	n := 0
	signed := func(key *rsa.PrivateKey) string {
		n++
		return vectors.Sign(key, vectors.Header(key), fmt.Sprintf(
			`{"v":1,"iss":"https://issuer.example","jti":"lic-%d","sub":"acme","ext":"tresor","plan":"pro","iat":%d,"exp":%d}`, n, now-60, now+86400))
	}
	put := func(tenantID, token string, key *rsa.PrivateKey, grace int64, visibility string) store.License {
		t.Helper()
		l := store.License{TenantID: tenantID, Name: "tresor", Entry: entry, LicenseID: fmt.Sprintf("lic-%d", n), Issuer: "https://issuer.example",
			HolderID: "acme", Plan: "pro", Token: token, Key: licenceKid(t, key), IssuedAt: now - 60, ExpiresAt: now + 86400, GraceUntil: grace,
			Visibility: visibility, Actor: "os:1:t"}
		if tenantID != "" { // one tenant row at a time
			if err := store.ExecRaw(ctx, en.st, "DELETE FROM licenses WHERE tenant_id = ?", tenantID); err != nil {
				t.Fatal(err)
			}
		}
		if err := en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.PutLicense(ctx, &l, 0) }); err != nil {
			t.Fatal(err)
		}
		return l
	}
	relayed := signed(k)
	server := put("", relayed, k, now+2*86400, store.Private)
	if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Package: "tresor"}); err != nil {
		t.Fatal(err)
	}
	h := bearerHdr(idp.token(t, nil))
	get := func(path string, hdr map[string]string) answer { return en.do(t, "GET", path, hdr) }
	const lic = "/acme/prod/-/licenses/tresor"
	list := func() []string {
		t.Helper()
		var out struct{ Licenses []string }
		if err := json.Unmarshal(get("/acme/prod/-/licenses", h).body, &out); err != nil {
			t.Fatal(err)
		}
		return out.Licenses
	}
	serves := func(name, want string) {
		t.Helper()
		if a := get(lic, h); a.status != 200 || string(a.body) != want || !slices.Equal(list(), []string{want}) {
			t.Fatalf("%s: %d %q %v", name, a.status, a.body, list())
		}
	}
	serves("the server row", relayed)
	// the tenant's own row of the entry wins while it counts
	own := signed(other)
	put(tn.ID, own, other, now+2*86400, store.Private)
	serves("the tenant's own row", own)
	put(tn.ID, signed(undeclared), undeclared, now+2*86400, store.Private)
	serves("the tenant's own row of a key no live build declares", relayed)
	svc.Refuse = map[string]bool{licenceKid(t, other): true}
	put(tn.ID, signed(other), other, now+2*86400, store.Private)
	serves("the tenant's own row of a refused key", relayed)
	svc.Refuse = nil
	put(tn.ID, signed(other), other, now-1, store.Private)
	serves("the tenant's own row past its grace, before the expiry pass", relayed)
	// never a fallback on visibility: the tenant's own private row counts, so an anonymous caller gets
	// no licence though the server row is public
	if err := en.st.InTx(ctx, "", func(tx *store.Tx) error {
		return tx.SetLicenseVisibility(ctx, &server, store.Public, "os:1:t", server.Version)
	}); err != nil {
		t.Fatal(err)
	}
	if a := get(lic, nil); a.status != 200 || string(a.body) != relayed {
		t.Fatalf("a public server row, anonymous: %d %q", a.status, a.body)
	}
	put(tn.ID, own, other, now+2*86400, store.Private)
	miss := get("/acme/prod/tresor/9.9/v2.0.0/linux_amd64/tresor.duckdb_extension.gz", nil)
	if a := get(lic, nil); a.status != miss.status || !bytes.Equal(a.body, miss.body) {
		t.Fatalf("the tenant's own private row, anonymous: %d %q", a.status, a.body)
	}
	serves("the tenant's own row to an installer", own)
	// the keys check: a server row signed with a key no live build of the entry declares
	if err := store.ExecRaw(ctx, en.st, "DELETE FROM licenses"); err != nil {
		t.Fatal(err)
	}
	put("", signed(undeclared), undeclared, now+2*86400, store.Private)
	missing := get("/acme/prod/tresor/9.9/v2.0.0/linux_amd64/tresor.duckdb_extension.gz", h)
	if a := get(lic, h); a.status != missing.status || !bytes.Equal(a.body, missing.body) || len(list()) != 0 {
		t.Fatalf("a server row of an undeclared key: %d %q", a.status, a.body)
	}
}

// Spec 0053 phase 5b-3 with two tenants: acme serves the server row of the upstream's entry its
// channel takes, beta its own row of its own entry; neither serves the other's (phase 5b-6: beta's
// candidates hold every server row, but its channel takes no build of the upstream).
func TestServerLicenceTwoTenants(t *testing.T) {
	en, _, _, _, _ := licenseEnv(t, "https")
	k, err := vectors.LoadKey("../license/testdata", vectors.TrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	ten := &tenants.Service{Store: en.st, Authz: authz.ServerAdmin{}}
	mustDo(t, func() error { _, err := ten.CreateTenant(ctx, admin, "beta", ""); return err })
	mustDo(t, func() error {
		_, err := ten.CreateChannel(ctx, admin, "beta", "prod", store.ChannelSigned, "")
		return err
	})
	mustDo(t, func() error {
		_, err := ten.SetChannelVersions(ctx, admin, "beta", "prod", []string{"v2.0.0"}, nil)
		return err
	})
	if err := signer.GenerateKeyFile(filepath.Join(en.keyDir, "b.pem")); err != nil {
		t.Fatal(err)
	}
	mustDo(t, func() error { _, err := en.keys.Add(ctx, admin, "beta", "prod", "file:b.pem", true); return err })
	acme, err := en.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	beta, err := en.st.GetTenant(ctx, "beta")
	if err != nil {
		t.Fatal(err)
	}
	uid := toUpstream(t, en, "relay", en.add(t, ext(t, 2000, 1, cpp("1.0")), addOpts{Name: "tresor"}))
	if _, err := storetest.LicenseKey(ctx, en.st, acme.ID, "tresor", store.KeySourceUpstream, uid, &k.PublicKey); err != nil {
		t.Fatal(err)
	}
	en.add(t, ext(t, 2000, 2, cpp("1.0")), addOpts{Name: "tresor", Tenant: "beta"})
	if _, err := storetest.LicenseKey(ctx, en.st, beta.ID, "tresor", store.KeySourceTenant, "", &k.PublicKey); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	row := func(tenantID, entry, token string) {
		t.Helper()
		l := store.License{TenantID: tenantID, Name: "tresor", Entry: entry, LicenseID: token, Issuer: "https://issuer.example", HolderID: "acme",
			Plan: "pro", Token: token, Key: licenceKid(t, k), IssuedAt: now - 60, ExpiresAt: now + 86400, GraceUntil: now + 2*86400,
			Visibility: store.Public, Actor: "os:1:t"}
		if err := en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.PutLicense(ctx, &l, 0) }); err != nil {
			t.Fatal(err)
		}
	}
	row("", store.UpstreamSource(uid), "relayed")
	row(beta.ID, store.TenantSource(beta.ID), "beta-own")
	for path, want := range map[string]string{"/acme/prod/-/licenses/tresor": "relayed", "/beta/prod/-/licenses/tresor": "beta-own"} {
		if a := en.do(t, "GET", path, nil); a.status != 200 || string(a.body) != want {
			t.Fatalf("%s: %d %q, want %q", path, a.status, a.body, want)
		}
	}
	// beta's candidates hold the server row too (spec 0053 phase 5b-6: an upstream is the server's),
	// its own first
	if ls, err := en.st.ListLicenses(ctx, beta.ID, pkgtype.Default); err != nil || len(ls) != 2 || ls[0].Token != "beta-own" ||
		ls[1].Token != "relayed" {
		t.Fatalf("beta's licences: %+v %v", ls, err)
	}
}

// Spec 0053 phase 5b-3 (the coordinator's review of the fix round): the choice is the channel's. The
// tenant's own row is signed with a key the upstream's 1.0 declares, live in prod; nightly holds only
// its 1.1, which declares the server row's key alone: prod serves the tenant's own row, nightly the
// server row.
func TestServerLicencePerChannel(t *testing.T) {
	en, idp, adm, _, _ := licenseEnv(t, "https")
	k, err := vectors.LoadKey("../license/testdata", vectors.TrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	other, err := vectors.LoadKey("../license/testdata", vectors.UntrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	tn, err := en.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	uid := toUpstream(t, en, "relay", en.add(t, ext(t, 2000, 1, cpp("1.0")), addOpts{Name: "tresor"}))
	entry := store.UpstreamSource(uid)
	// the tenant's own row's key on 1.0 only
	if _, err := storetest.LicenseKey(ctx, en.st, tn.ID, "tresor", store.KeySourceUpstream, uid, &other.PublicKey); err != nil {
		t.Fatal(err)
	}
	ten := &tenants.Service{Store: en.st, Authz: authz.ServerAdmin{}}
	mustDo(t, func() error {
		_, err := ten.CreateChannel(ctx, admin, "acme", "nightly", store.ChannelSigned, "")
		return err
	})
	mustDo(t, func() error {
		_, err := ten.SetChannelVersions(ctx, admin, "acme", "nightly", []string{"v2.0.0"}, nil)
		return err
	})
	if err := signer.GenerateKeyFile(filepath.Join(en.keyDir, "n.pem")); err != nil {
		t.Fatal(err)
	}
	mustDo(t, func() error { _, err := en.keys.Add(ctx, admin, "acme", "nightly", "file:n.pem", true); return err })
	// the upstream's 1.1, in nightly only
	r2 := en.add(t, ext(t, 2000, 2, cpp("1.1")), addOpts{Name: "tresor", Channel: "nightly"})
	for _, q := range [][]any{{"UPDATE builds SET source = ? WHERE id = ?", entry, r2.BuildID}, {"UPDATE releases SET source = ? WHERE build_id = ?", entry, r2.BuildID}} {
		if err := store.ExecRaw(ctx, en.st, q[0].(string), q[1:]...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := en.rel.SetSource(ctx, admin, "acme", "nightly", "tresor", "upstream:relay", ""); err != nil {
		t.Fatal(err)
	}
	// the server row's key on both builds
	if _, err := storetest.LicenseKey(ctx, en.st, tn.ID, "tresor", store.KeySourceUpstream, uid, &k.PublicKey); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	row := func(tenantID, token string, key *rsa.PrivateKey) {
		t.Helper()
		l := store.License{TenantID: tenantID, Name: "tresor", Entry: entry, LicenseID: token, Issuer: "https://issuer.example", HolderID: "acme",
			Plan: "pro", Token: token, Key: licenceKid(t, key), IssuedAt: now - 60, ExpiresAt: now + 86400, GraceUntil: now + 2*86400,
			Visibility: store.Private, Actor: "os:1:t"}
		if err := en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.PutLicense(ctx, &l, 0) }); err != nil {
			t.Fatal(err)
		}
	}
	row("", "relayed", k)
	row(tn.ID, "own", other)
	if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Package: "tresor"}); err != nil {
		t.Fatal(err)
	}
	h := bearerHdr(idp.token(t, nil))
	for channel, want := range map[string]string{"prod": "own", "nightly": "relayed"} {
		if a := en.do(t, "GET", "/acme/"+channel+"/-/licenses/tresor", h); a.status != 200 || string(a.body) != want {
			t.Errorf("%s: %d %q, want %q", channel, a.status, a.body, want)
		}
		var out struct{ Licenses []string }
		if err := json.Unmarshal(en.do(t, "GET", "/acme/"+channel+"/-/licenses", h).body, &out); err != nil || !slices.Equal(out.Licenses, []string{want}) {
			t.Errorf("%s's list: %v %v, want %q", channel, out.Licenses, err, want)
		}
	}
}

// licenceKid is a private key's licence kid (spec 0021).
func licenceKid(t *testing.T, k *rsa.PrivateKey) string {
	t.Helper()
	kid := extfile.Fingerprint(&k.PublicKey)
	if kid == "" {
		t.Fatal("not a licence key")
	}
	return kid
}
