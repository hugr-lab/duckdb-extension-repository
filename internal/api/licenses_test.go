package api_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license/vectors"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

func (m *mgmt) tenantID(t *testing.T) string {
	t.Helper()
	tn, err := m.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	return tn.ID
}

// repoUpstream inserts a repository upstream, the server's (spec 0053 phase 5b-6), its row alone (a
// licence entry's source that tests may remove as a raw row).
func (m *mgmt) repoUpstream(t *testing.T, name string) string {
	t.Helper()
	id := store.NewID()
	if err := store.ExecRaw(ctx, m.st, "INSERT INTO upstreams (id, name, kind, mode, visibility, state, version, "+
		"request_dry_run, created_at, created_by) VALUES (?, ?, 'repository', 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')",
		id, name, false, store.TimeArg(m.st, time.Now())); err != nil {
		t.Fatal(err)
	}
	// spec 0053 phase 5a-4: its source's row
	if err := store.ExecRaw(ctx, m.st, "INSERT INTO sources (id, kind, name) VALUES (?, 'upstream', ?)", id, name); err != nil {
		t.Fatal(err)
	}
	return id
}

func (m *mgmt) licence(ext, plan string) string {
	now := time.Now().Unix()
	return vectors.Sign(m.licKey, vectors.Header(m.licKey), fmt.Sprintf(
		`{"v":1,"iss":"https://issuer.example","jti":"lic-%s-%s","sub":"acme","ext":%q,"plan":%q,"limits":{"sources":5},"iat":%d,"exp":%d}`,
		ext, plan, ext, plan, now-60, now+86400))
}

// Spec 0012: a tenant's licences over the API, to its administrators.
func TestLicenseRoutes(t *testing.T) {
	m := newMgmt(t)
	const T = "/api/v1/tenants/acme/licenses"
	tom := m.toks["tenant admin"]

	// spec 0035: every write names its entry; an entry whose builds declare no key takes no licence
	pro := m.licence("tresor", "pro")
	if r := m.call(t, "POST", T, tom, pro); r.status != 400 || !strings.Contains(string(r.body), "?source=") {
		t.Fatalf("an import without its entry: %d %s", r.status, r.body)
	}
	// spec 0053 phase 5a-3: the entries are the tenant sources and the repository upstreams; phase 5b-5:
	// any tenant's, verified against the entry's live keys in the importing tenant
	other := m.repoUpstream(t, "other")
	for _, entry := range []string{"upstream:other", "tenant:other"} {
		if r := m.call(t, "POST", T+"?source="+entry, tom, pro); r.status != 400 || !strings.Contains(string(r.body), "kid_untrusted") ||
			!strings.Contains(string(r.body), entry) {
			t.Fatalf("an import into an entry with no key, %s: %d %s", entry, r.status, r.body)
		}
	}
	// spec 0053 phase 5b-6: an upstream is the server's, any tenant's entry (5b-5's interim gone): the
	// other tenant's import is verified as acme's, against the entry's live keys
	if r := m.call(t, "POST", "/api/v1/tenants/other/licenses?source=upstream:other", m.toks["other admin"], pro); r.status != 400 ||
		!strings.Contains(string(r.body), "kid_untrusted") || strings.Contains(string(r.body), "another tenant's upstream") {
		t.Fatalf("an import into an upstream by another tenant: %d %s", r.status, r.body)
	}
	for _, bad := range []string{"tenant", "tenant:nope", "publisher:nope", "upstream-id:", "tenant-id:" + m.tenantID(t), "nonsense"} {
		if r := m.call(t, "POST", T+"?source="+bad, tom, pro); r.status != 400 || !strings.Contains(string(r.body), "?source=") {
			t.Fatalf("an import into %s: %d %s", bad, r.status, r.body)
		}
	}
	// the old keys route is gone: licenses/{name} is a server row's, removed only (spec 0053 phase 5b-3)
	if r := m.call(t, "GET", "/api/v1/licenses/keys", m.toks["server admin"], ""); r.status != 405 {
		t.Fatalf("the old keys route: %d", r.status)
	}
	kid, err := storetest.LicenseKey(ctx, m.st, m.tenantID(t), "tresor", store.KeySourceTenant, "", &m.licKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	// the keys: each with the entries it is live for and their builds; of one entry with ?source=
	r := m.call(t, "GET", "/api/v1/tenants/acme/license-keys/tresor", tom, "")
	if ks := fmt.Sprint(r.json(t)["names"]); r.status != 200 || !strings.Contains(ks, kid) || !strings.Contains(ks, "builds:3") ||
		!strings.Contains(ks, "kind:tenant") || !strings.Contains(ks, "name:acme") || strings.Contains(ks, "owner") {
		t.Fatalf("license keys: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", "/api/v1/tenants/acme/license-keys/tresor?source=tenant:acme", tom, ""); r.status != 200 ||
		!strings.Contains(string(r.body), kid) {
		t.Fatalf("one entry's keys: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", "/api/v1/tenants/acme/license-keys?source=upstream:other", tom, ""); r.status != 200 ||
		len(r.json(t)["names"].([]any)) != 0 {
		t.Fatalf("an entry with no key: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", "/api/v1/tenants/acme/license-keys?source=tenant:other", tom, ""); r.status != 200 ||
		len(r.json(t)["names"].([]any)) != 0 {
		t.Fatalf("another tenant's entry with no key: %d %s", r.status, r.body)
	}
	for _, bad := range []string{"publisher:nope", "tenant", "tenant:nope", "x"} {
		if r := m.call(t, "GET", "/api/v1/tenants/acme/license-keys?source="+bad, tom, ""); r.status != 400 {
			t.Fatalf("the keys of %s: %d %s", bad, r.status, r.body)
		}
	}
	if r := m.call(t, "GET", "/api/v1/tenants/acme/license-keys", m.toks["install"], ""); r.status != 404 {
		t.Fatalf("license keys to an installer: %d", r.status)
	}
	// a second entry, a repository upstream, declaring the same kid on a build of its own (spec 0053
	// phase 4d: an upstream's in the catalogue counts): the key lists both, each with its builds
	twin := m.repoUpstream(t, "twin")
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		b := store.Build{Source: store.UpstreamSource(twin), Name: "tresor", PackageVersion: "9.0", Platform: "linux_amd64",
			ABI: store.ABICPP, DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("9", 64), Origin: store.OriginUpstream, CreatedBy: "os:1:t", Checked: true}
		if err := tx.FindOrInsertBuild(ctx, "", &b); err != nil { // an upstream's intake names no tenant
			return err
		}
		pemKey, err := extfile.MarshalPublicKeyPEM(&m.licKey.PublicKey)
		if err != nil {
			return err
		}
		if _, err = tx.RecordLicenseKeys(ctx, b.ID, store.KeySourceUpstream, twin, []store.LicenseKey{{Kid: kid, PEM: pemKey}}); err != nil {
			return err
		}
		staging, err := tx.GetChannel(ctx, "acme", "staging")
		if err != nil {
			return err
		}
		r := store.Release{TenantID: staging.TenantID, ChannelID: staging.ID, BuildID: b.ID, Name: b.Name, Source: b.Source, PackageVersion: b.PackageVersion,
			Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPlacement}
		if err := tx.InsertRelease(ctx, &r, "os:1:t"); err != nil {
			return err
		}
		_, err = tx.SetChannelRule(ctx, staging.ID, "tresor", b.Source, store.RuleManual, "os:1:t")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r = m.call(t, "GET", "/api/v1/tenants/acme/license-keys/tresor", tom, "")
	if ks := fmt.Sprint(r.json(t)["names"]); r.status != 200 || strings.Count(ks, kid) != 1 || !strings.Contains(ks, "name:acme") ||
		!strings.Contains(ks, "builds:1 kind:upstream name:twin") || !strings.Contains(ks, "builds:3 kind:tenant name:acme") {
		t.Fatalf("one kid, two entries: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", "/api/v1/tenants/acme/license-keys?source=upstream:twin&source=tenant:acme", tom, ""); r.status != 400 {
		t.Fatalf("?source= given twice: %d %s", r.status, r.body)
	}
	// the owner route is gone
	if r := m.call(t, "PUT", "/api/v1/tenants/acme/license-keys/tresor/"+kid+"/owner", tom, `{"source":"tenant:acme"}`); r.status != 404 {
		t.Fatalf("the owner route: %d %s", r.status, r.body)
	}

	// an import, then one over it without If-Match, then with it
	r = m.call(t, "POST", T+"?source=tenant:acme", tom, pro)
	if r.status != 201 || r.header.Get("Location") != T+"/tresor?source=tenant%3Aacme" || r.json(t)["plan"] != "pro" ||
		r.json(t)["status"] != "valid" || r.json(t)["source"] != "import" || r.json(t)["entry"] != "tenant:acme" || r.json(t)["owner"] != nil {
		t.Fatalf("an import: %d %s", r.status, r.body)
	}
	etag := r.header.Get("ETag")
	if r := m.call(t, "POST", T+"?source=tenant:acme", tom, m.licence("tresor", "max")); r.status != 409 {
		t.Fatalf("an import over a licence without If-Match: %d %s", r.status, r.body)
	}
	// spec 0053 phase 5b-3: a server row's tag makes the tenant's own row: a create, here over one
	if r := m.call(t, "POST", T+"?source=tenant:acme", tom, m.licence("tresor", "max"), "If-Match", `"s1"`); r.status != 409 {
		t.Fatalf("an import with a server row's tag over the tenant's licence: %d %s", r.status, r.body)
	}
	r = m.call(t, "POST", T+"?source=tenant:acme", tom, m.licence("tresor", "max"), "If-Match", etag)
	if r.status != 200 || r.json(t)["plan"] != "max" {
		t.Fatalf("a replacement: %d %s", r.status, r.body)
	}
	etag = r.header.Get("ETag")
	if r := m.call(t, "POST", T+"?source=tenant:acme", tom, "not.a.licence"); r.status != 400 {
		t.Fatalf("a broken licence: %d %s", r.status, r.body)
	}

	// reading: the claims and the state, never the token; by its entry (its source's label or id
	// form), or without one while it is the name's only licence
	r = m.call(t, "GET", T+"/tresor", tom, "")
	if r.status != 200 || r.header.Get("ETag") != etag || r.json(t)["limits"] == nil {
		t.Fatalf("get: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", T+"/tresor?source=tenant:acme", tom, ""); r.status != 200 || r.header.Get("ETag") != etag {
		t.Fatalf("get by entry: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", T+"/tresor?source=upstream:nobody", tom, ""); r.status != 404 {
		t.Fatalf("get of another entry: %d %s", r.status, r.body)
	}
	if got := names(m.call(t, "GET", T, tom, "").json(t), "licenses", "name"); !slices.Equal(got, []string{"tresor"}) {
		t.Fatalf("list: %v", got)
	}
	if got := names(m.call(t, "GET", T+"?source=upstream:other", tom, "").json(t), "licenses", "name"); len(got) != 0 {
		t.Fatalf("list of another entry: %v", got)
	}
	// licences in two entries: without ?source= a read is 409 naming them; by the id form
	put := func(entry string) {
		t.Helper()
		if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
			l := store.License{TenantID: m.tenantID(t), Name: "tresor", Entry: entry, LicenseID: "lic-" + entry, Issuer: "i", HolderID: "acme",
				Plan: "old", Token: "t", Key: kid, IssuedAt: 1, ExpiresAt: 2, GraceUntil: 4102444800, Visibility: store.Private, Actor: "os:1:t"}
			return tx.PutLicense(ctx, &l, 0)
		}); err != nil {
			t.Fatal(err)
		}
	}
	put(store.UpstreamSource(other))
	if r := m.call(t, "GET", T+"/tresor", tom, ""); r.status != 409 || r.json(t)["type"] != "urn:kista:problem:conflict" ||
		!strings.Contains(fmt.Sprint(r.json(t)["detail"]), "several entries: tenant:acme, upstream:other; name one with ?source=") {
		t.Fatalf("a name in two entries: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", T+"/tresor?source=tenant:acme", tom, ""); r.status != 200 || r.json(t)["entry"] != "tenant:acme" {
		t.Fatalf("by the entry: %d %s", r.status, r.body)
	}
	// the tenant's own entry has no id form (spec 0053 phase 5a-3: only a removed upstream's): it names
	// no licence
	if r := m.call(t, "GET", T+"/tresor?source=tenant-id:"+m.tenantID(t), tom, ""); r.status != 404 {
		t.Fatalf("by a tenant-id form: %d %s", r.status, r.body)
	}
	// a write without its entry: 400, whatever the name holds
	for _, c := range []struct{ method, path string }{{"DELETE", T + "/tresor"}, {"POST", T + "/tresor/public"}, {"POST", T + "/tresor/private"}} {
		if r := m.call(t, c.method, c.path, tom, "", "If-Match", "*"); r.status != 400 || !strings.Contains(string(r.body), "?source=") {
			t.Fatalf("%s %s without ?source=: %d %s", c.method, c.path, r.status, r.body)
		}
	}
	if r := m.call(t, "DELETE", T+"/tresor?source=upstream:other", tom, "", "If-Match", versionTag(1)); r.status != 204 {
		t.Fatalf("removing the other one: %d %s", r.status, r.body)
	}
	// a removed source's licence: listed under its id form, removable by it, then 400
	put(store.UpstreamSource(other))
	if err := store.ExecRaw(ctx, m.st, "DELETE FROM upstreams WHERE id = ?", other); err != nil {
		t.Fatal(err)
	}
	// its source's row marked, as a removal marks it (spec 0053 phase 5b-5: the labels read it)
	if err := store.ExecRaw(ctx, m.st, "UPDATE sources SET removed_at = ? WHERE kind = 'upstream' AND id = ?", store.TimeArg(m.st, time.Now()), other); err != nil {
		t.Fatal(err)
	}
	gone := "upstream-id:" + other
	if r := m.call(t, "GET", T+"/tresor?source="+gone, tom, ""); r.status != 200 || r.json(t)["entry"] != gone {
		t.Fatalf("a removed source's: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", T+"/tresor/private?source="+gone, tom, "", "If-Match", "*"); r.status != 400 {
		t.Fatalf("a removed source's visibility: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", T+"/tresor?source=upstream:other", tom, "", "If-Match", "*"); r.status != 400 {
		t.Fatalf("a removed source by its name: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", T+"/tresor?source="+gone, tom, "", "If-Match", "*"); r.status != 204 {
		t.Fatalf("a removed source's removal: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", T+"/tresor?source="+gone, tom, "", "If-Match", "*"); r.status != 400 {
		t.Fatalf("a removed source's entry with no licence: %d %s", r.status, r.body)
	}
	for _, who := range []string{"install", "ext admin", "channel adm", "no grants"} {
		if r := m.call(t, "GET", T, m.toks[who], ""); r.status != 404 {
			t.Errorf("%s lists licences: %d", who, r.status)
		}
	}
	for _, who := range []string{"anonymous", "other admin"} { // another tenant's token is none here
		if r := m.call(t, "GET", T, m.toks[who], ""); r.status != 401 {
			t.Errorf("%s lists licences: %d", who, r.status)
		}
	}

	// visibility and removal take If-Match
	if r := m.call(t, "POST", T+"/tresor/public", tom, ""); r.status != 428 {
		t.Fatalf("public without If-Match: %d", r.status)
	}
	r = m.call(t, "POST", T+"/tresor/public?source=tenant:acme", tom, "", "If-Match", etag)
	if r.status != 200 || r.json(t)["visibility"] != "public" {
		t.Fatalf("public: %d %s", r.status, r.body)
	}
	// spec 0053 phase 2: tresor of tenant:acme has a public release in prod, and the answer warns
	// of nothing (spec 0035 phase 2's warnings are removed)
	if strings.Contains(string(r.body), "warnings") || r.header.Get("ETag") != `"v3"` {
		t.Fatalf("the public licence's answer: %s %s", r.header.Get("ETag"), r.body)
	}
	if r := m.call(t, "DELETE", T+"/tresor?source=tenant:acme", tom, "", "If-Match", etag); r.status != 412 {
		t.Fatalf("a stale delete: %d", r.status)
	}
	if r := m.call(t, "DELETE", T+"/tresor?source=tenant:acme", tom, "", "If-Match", r.header.Get("ETag")); r.status != 204 {
		t.Fatalf("delete: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", T+"/tresor", tom, ""); r.status != 404 {
		t.Fatalf("after delete: %d", r.status)
	}

	// an upstream's relay: a missing upstream is 404
	if r := m.call(t, "POST", "/api/v1/tenants/acme/upstreams/nope/licenses/sync", tom, ""); r.status != 404 {
		t.Fatalf("sync of a missing upstream: %d %s", r.status, r.body)
	}
}

func versionTag(v int64) string { return `"v` + strconv.FormatInt(v, 10) + `"` }

// Spec 0053 phase 5b-5 (the coordinator's review): a deleted tenant's versions stay in the channels
// that took them, and its keys count there, so a licence of its entry is imported where the importing
// tenant still releases its build (a renewal); elsewhere the entry is removed (400).
func TestLicenseDeletedTenantEntry(t *testing.T) {
	m := newMgmt(t)
	pemKey, err := extfile.MarshalPublicKeyPEM(&m.licKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := m.env.ten.CreateTenant(ctx, admin, "gone", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.env.ten.CreateChannel(ctx, admin, "other", "prod", store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	// gone's build of geo, its key recorded, released in other's prod under its rule
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		b := store.Build{Source: store.TenantSource(gone.ID), Name: "geo", PackageVersion: "1.0", Platform: "linux_amd64",
			ABI: store.ABICPP, DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("8", 64), Origin: "admin", CreatedBy: "os:1:t", Checked: true}
		if err := tx.FindOrInsertBuild(ctx, gone.ID, &b); err != nil {
			return err
		}
		if _, err := tx.RecordLicenseKeys(ctx, b.ID, store.KeySourceTenant, gone.ID, []store.LicenseKey{{Kid: vectors.Kid(&m.licKey.PublicKey), PEM: pemKey}}); err != nil {
			return err
		}
		prod, err := tx.GetChannel(ctx, "other", "prod")
		if err != nil {
			return err
		}
		r := store.Release{TenantID: prod.TenantID, ChannelID: prod.ID, BuildID: b.ID, Name: b.Name, Source: b.Source, PackageVersion: b.PackageVersion,
			Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Public, Origin: store.OriginPlacement}
		if err := tx.InsertRelease(ctx, &r, "os:1:t"); err != nil {
			return err
		}
		if _, err := tx.SetChannelRule(ctx, prod.ID, b.Name, b.Source, store.RuleManual, "os:1:t"); err != nil {
			return err
		}
		cur, err := tx.GetTenantForUpdate(ctx, "gone")
		if err != nil {
			return err
		}
		return tx.SetTenantState(ctx, &cur, store.TenantSuspended)
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.env.ten.Delete(ctx, admin, "gone", 0, 0); err != nil {
		t.Fatal(err)
	}
	// other releases it: its import (a renewal) is taken, its keys read, and it made public (the
	// renewal path); acme has nothing to do with it: no source, exactly as an unknown name
	const OL = "/api/v1/tenants/other/licenses"
	oa, ta := m.toks["other admin"], m.toks["tenant admin"]
	if r := m.call(t, "POST", OL+"?source=tenant:gone", oa, m.licence("geo", "pro")); r.status != 201 ||
		r.json(t)["entry"] != "tenant:gone" || r.json(t)["status"] != "valid" {
		t.Fatalf("other's licence of the deleted tenant's entry: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", "/api/v1/tenants/other/license-keys/geo?source=tenant:gone", oa, ""); r.status != 200 ||
		!strings.Contains(string(r.body), vectors.Kid(&m.licKey.PublicKey)) {
		t.Fatalf("other's keys of the deleted tenant's entry: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", OL+"/geo/public?source=tenant:gone", oa, "", "If-Match", "*"); r.status != 200 || r.json(t)["visibility"] != "public" {
		t.Fatalf("other makes the renewal public: %d %s", r.status, r.body)
	}
	unknown := m.call(t, "POST", "/api/v1/tenants/acme/licenses?source=tenant:nope", ta, m.licence("geo", "pro"))
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/api/v1/tenants/acme/licenses?source=tenant:gone", m.licence("geo", "pro")},
		{"GET", "/api/v1/tenants/acme/license-keys?source=tenant:gone", ""},
	} {
		r := m.call(t, c.method, c.path, ta, c.body)
		if r.status != 400 || strings.ReplaceAll(string(r.body), "gone", "nope") != string(unknown.body) {
			t.Fatalf("acme's %s %s: %d %s (an unknown name: %s)", c.method, c.path, r.status, r.body, unknown.body)
		}
	}
	// other's release yanked: it holds the licence, so the entry is named, but renews nothing: removed
	if err := store.ExecRaw(ctx, m.st, "UPDATE releases SET state = 'yanked' WHERE source = ?", store.TenantSource(gone.ID)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ method, path, body string }{
		{"POST", OL + "?source=tenant:gone", m.licence("geo", "max")},
		{"GET", "/api/v1/tenants/other/license-keys/geo?source=tenant:gone", ""},
		{"POST", OL + "/geo/private?source=tenant:gone", ""},
	} {
		h := []string{}
		if c.method == "POST" && strings.HasSuffix(c.path, "private?source=tenant:gone") {
			h = []string{"If-Match", "*"}
		}
		if r := m.call(t, c.method, c.path, oa, c.body, h...); r.status != 400 || !strings.Contains(string(r.body), "is removed") {
			t.Fatalf("other's %s %s once nothing is released: %d %s", c.method, c.path, r.status, r.body)
		}
	}
}
