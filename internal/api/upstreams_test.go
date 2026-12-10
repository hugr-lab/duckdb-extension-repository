package api_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// addUp adds an upstream, the server's (spec 0053 phase 5b-6), and makes acme's channel follow it
// ("": none), as the bootstrap's sugar does.
func (m *mgmt) addUp(t *testing.T, sp upstream.Spec, follow string) store.Upstream {
	t.Helper()
	u, err := m.ups.Add(ctx, admin, sp)
	if err != nil {
		t.Fatal(err)
	}
	if follow != "" {
		if _, err := m.apiRel.SetFollow(ctx, admin, "acme", follow, store.SourceUpstreamPrefix+u.Name, ""); err != nil {
			t.Fatal(err)
		}
	}
	return u
}

// Spec 0009 phase 1a: upstream management; spec 0053 phase 5b-6: the server's, a server
// administrator's, at /api/v1/upstreams (the tenant's routes are gone: 404).
func TestUpstreams(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["server admin"]
	const U = "/api/v1/upstreams"
	core := `{"name":"core","kind":"duckdb-core","platforms":["linux_amd64"],"extensions":[{"name":"tresor"}]}`
	// who: server administrators; a tenant's principals are refused, anonymous 401
	for who, want := range map[string]int{"anonymous": 401, "no grants": 404, "install": 404, "ext admin": 404, "channel adm": 404,
		"tenant admin": 404, "other admin": 404, "server user": 404} {
		if r := m.call(t, "POST", U, m.toks[who], core); r.status != want {
			t.Errorf("%s adds an upstream: %d", who, r.status)
		}
	}
	// the tenant's routes are gone, whoever asks
	for _, who := range []string{"tenant admin", "server admin"} {
		for _, c := range [][3]string{{"POST", "/api/v1/tenants/acme/upstreams", core}, {"GET", "/api/v1/tenants/acme/upstreams", ""},
			{"GET", "/api/v1/tenants/acme/upstreams/core", ""}, {"POST", "/api/v1/tenants/acme/upstreams/core/sync", ""},
			{"GET", "/api/v1/tenants/acme/upstreams/core/licenses", ""}} {
			if r := m.call(t, c[0], c[1], m.toks[who], c[2]); r.status != 404 {
				t.Errorf("%s %s %s: %d", who, c[0], c[1], r.status)
			}
		}
	}
	r := m.call(t, "POST", U, ta, core)
	if r.status != 201 || r.header.Get("Location") != U+"/core" || r.header.Get("ETag") != `"v1"` {
		t.Fatalf("add: %d %s %v", r.status, r.body, r.header)
	}
	if u := r.json(t); u["channel"] != nil || u["hold"] != nil || u["visibility"] != "private" || u["run"] != "idle" || u["prefix"] != nil {
		t.Errorf("the upstream: %v", u)
	}
	for name, tc := range map[string]struct {
		body, detail string
		want         int
	}{
		"the same name": {core, "", 409},
		"an alias":      {`{"name":"x","kind":"duckdb-core","platforms":["linux_amd64"],"extensions":[{"name":"postgres"}]}`, "", 400},
		// spec 0053 phase 4d: no channel and no hold member; the bodies are otherwise valid
		"a channel":        {`{"name":"x","kind":"duckdb-core","channel":"prod","platforms":["linux_amd64"],"extensions":[{"name":"json"}]}`, "unknown field", 400},
		"a hold":           {`{"name":"x","kind":"duckdb-core","hold":"1h","platforms":["linux_amd64"],"extensions":[{"name":"json"}]}`, "unknown field", 400},
		"a kind":           {`{"name":"x","kind":"enterest","platforms":["linux_amd64"]}`, "", 400},
		"an unknown field": {`{"name":"x","kind":"duckdb-core","platforms":["linux_amd64"],"bogus":1}`, "unknown field", 400},
	} {
		if r := m.call(t, "POST", U, ta, tc.body); r.status != tc.want || !strings.Contains(string(r.body), tc.detail) {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	// the same bodies without the removed members are taken
	if r := m.call(t, "POST", U, ta, `{"name":"x","kind":"duckdb-core","platforms":["linux_amd64"],"extensions":[{"name":"json"}]}`); r.status != 201 {
		t.Fatalf("the body without them: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", U+"/x", ta, "", "If-Match", "*"); r.status != 204 && r.status != 200 {
		t.Fatalf("x removed: %d %s", r.status, r.body)
	}
	// spec 0053 phase 4d: each upstream is its own source; two list one name
	if r := m.call(t, "POST", U, ta, `{"name":"twin","kind":"duckdb-core","platforms":["linux_amd64"],"extensions":[{"name":"tresor"}]}`); r.status != 201 {
		t.Errorf("a name on two: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", U+"/twin", ta, "", "If-Match", "*"); r.status != 204 && r.status != 200 {
		t.Errorf("the twin removed: %d %s", r.status, r.body)
	}
	// spec 0052: an index row carries no shadows label
	ix := m.call(t, "GET", "/api/v1/tenants/acme/channels/prod/extensions/tresor", m.toks["tenant admin"], "")
	if ix.status != 200 || strings.Contains(string(ix.body), `"shadows"`) {
		t.Errorf("the index's rows: %d %s", ix.status, ix.body)
	}
	// neither the extension's nor the tenant's administrator manages an upstream's entries
	for _, who := range []string{"ext admin", "tenant admin"} {
		if r := m.call(t, "DELETE", U+"/core/extensions/tresor", m.toks[who], ""); r.status != 404 {
			t.Errorf("%s removes an entry: %d", who, r.status)
		}
		if r := m.call(t, "GET", U+"/core", m.toks[who], ""); r.status != 404 {
			t.Errorf("%s reads the upstream: %d", who, r.status)
		}
	}
	// state changes need If-Match
	if r := m.call(t, "POST", U+"/core/pause", ta, ""); r.status != 428 {
		t.Errorf("pause without If-Match: %d", r.status)
	}
	if r := m.call(t, "POST", U+"/core/pause", ta, "", "If-Match", `"v9"`); r.status != 412 {
		t.Errorf("pause, stale: %d", r.status)
	}
	if r := m.call(t, "POST", U+"/core/pause", ta, "", "If-Match", `"v1"`); r.status != 200 || r.json(t)["state"] != "paused" {
		t.Fatalf("pause: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", U+"/core/sync", ta, ""); r.status != 409 {
		t.Errorf("sync a paused upstream: %d", r.status)
	}
	if r := m.call(t, "POST", U+"/core/resume", ta, "", "If-Match", "*"); r.status != 200 {
		t.Fatalf("resume: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", U+"/core/public", ta, "", "If-Match", "*"); r.status != 200 || r.json(t)["visibility"] != "public" {
		t.Fatalf("public: %d %s", r.status, r.body)
	}
	etag := m.call(t, "GET", U+"/core", ta, "").header.Get("ETag")
	if r := m.call(t, "POST", U+"/core/private", ta, "", "If-Match", etag); r.status != 200 || r.json(t)["visibility"] != "private" {
		t.Fatalf("private: %d %s", r.status, r.body)
	}
	// a change to the allowlist is a new version of the record
	before := m.call(t, "GET", U+"/core", ta, "").header.Get("ETag")
	m.call(t, "POST", U+"/core/platforms", ta, `{"platform":"linux_arm64"}`)
	if after := m.call(t, "GET", U+"/core", ta, "").header.Get("ETag"); after == before {
		t.Errorf("the ETag did not move: %s", after)
	}
	if r := m.call(t, "POST", U+"/core/sync", ta, ""); r.status != 202 || r.json(t)["run"] != "requested" {
		t.Errorf("sync: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", U+"/core/sync?dry_run=true", ta, ""); r.status != 202 || r.json(t)["run"] != "requested" {
		t.Errorf("a dry sync after a real one: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", U+"/core/sync?dry_run=maybe", ta, ""); r.status != 400 {
		t.Errorf("dry_run=maybe: %d", r.status)
	}
	// entries, platforms, keys
	if r := m.call(t, "POST", U+"/core/extensions", ta, `{"name":"json"}`); r.status != 201 {
		t.Errorf("add an entry: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", U+"/core/extensions", ta, `{"name":"json","versions":["abc"]}`); r.status != 200 {
		t.Errorf("replace an entry: %d %s", r.status, r.body)
	}
	// spec 0052: an entry has no override
	if r := m.call(t, "POST", U+"/core/extensions", ta, `{"name":"icu","allow_reserved":true}`); r.status != 400 {
		t.Errorf("an entry with allow_reserved: %d %s", r.status, r.body)
	}
	// the allowlist by name, paged, with a prefix (spec 0015 phase 2b)
	for _, n := range []string{"json_a", "json_b", "parquet"} {
		if r := m.call(t, "POST", U+"/core/extensions", ta, `{"name":"`+n+`"}`); r.status != 201 {
			t.Fatalf("add %s: %d %s", n, r.status, r.body)
		}
	}
	pg := m.call(t, "GET", U+"/core/extensions?prefix=json&limit=2", ta, "").json(t)
	nx, _ := pg["next"].(string)
	if got := names(pg, "extensions", "name"); !slices.Equal(got, []string{"json", "json_a"}) || nx == "" {
		t.Fatalf("first page: %v", pg)
	}
	if got := names(m.call(t, "GET", U+"/core/extensions?prefix=json&limit=2&cursor="+nx, ta, "").json(t), "extensions", "name"); !slices.Equal(got, []string{"json_b"}) {
		t.Errorf("second page: %v", got)
	}
	if r := m.call(t, "GET", U+"/core/extensions?prefix=json!", ta, ""); r.status != 400 {
		t.Errorf("an invalid prefix: %d", r.status)
	}
	if all := m.call(t, "GET", U+"/core/extensions", ta, "").json(t); all["next"] != nil || len(all["extensions"].([]any)) != 5 {
		t.Errorf("without a limit, the whole allowlist: %v", all)
	}
	for _, n := range []string{"json_a", "json_b", "parquet"} {
		if r := m.call(t, "DELETE", U+"/core/extensions/"+n, ta, ""); r.status != 204 {
			t.Errorf("remove %s: %d", n, r.status)
		}
	}
	if r := m.call(t, "DELETE", U+"/core/extensions/json", ta, ""); r.status != 204 {
		t.Errorf("remove an entry: %d", r.status)
	}
	if r := m.call(t, "POST", U+"/core/platforms", ta, `{"platform":"osx_arm64"}`); r.status != 201 {
		t.Errorf("add a platform: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", U+"/core/platforms/osx_arm64", ta, ""); r.status != 204 {
		t.Errorf("remove a platform: %d", r.status)
	}
	if r := m.call(t, "POST", U+"/core/keys", ta, `{"fingerprint":"sha256:`+strings.Repeat("a", 64)+`"}`); r.status != 400 {
		t.Errorf("a key on a core upstream: %d", r.status)
	}
	if r := m.call(t, "GET", U+"/core/cells", ta, ""); r.status != 200 || !strings.Contains(string(r.body), `"cells":[]`) {
		t.Errorf("cells: %d %s", r.status, r.body)
	}
	if l := m.call(t, "GET", U, ta, "").json(t)["upstreams"].([]any); len(l) != 1 {
		t.Errorf("list: %v", l)
	}
	// removal needs If-Match
	if r := m.call(t, "DELETE", U+"/core", ta, ""); r.status != 428 {
		t.Errorf("remove without If-Match: %d", r.status)
	}
	if r := m.call(t, "DELETE", U+"/core", ta, "", "If-Match", "*"); r.status != 204 {
		t.Errorf("remove: %d", r.status)
	}
	if r := m.call(t, "GET", U+"/core", ta, ""); r.status != 404 {
		t.Errorf("a removed upstream: %d", r.status)
	}
}

// Spec 0053 phase 5b-1 (the owner's): a remote's revocations are never read or applied: an
// upstream's revocations routes are gone (404), its answer has no switch, and an addition naming one
// is refused.
func TestUpstreamRevocationsGone(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["server admin"]
	const U = "/api/v1/upstreams"
	r := m.call(t, "POST", U, ta, `{"name":"core","kind":"duckdb-core","platforms":["linux_amd64"],"extensions":[{"name":"json"}]}`)
	if r.status != 201 || strings.Contains(string(r.body), `"revocations"`) {
		t.Fatalf("core: %d %s", r.status, r.body)
	}
	for _, c := range [][3]string{{"GET", "/core/revocations", ""}, {"POST", "/core/revocations", `{"revocations":true}`},
		{"DELETE", "/core/revocations/b1", ""}} {
		if r := m.call(t, c[0], U+c[1], ta, c[2], "If-Match", "*"); r.status != 404 {
			t.Errorf("%s %s: %d %s", c[0], c[1], r.status, r.body)
		}
	}
	if r := m.call(t, "POST", U, ta, `{"name":"air","kind":"duckdb-community","platforms":["linux_amd64"],"extensions":[{"name":"x"}],`+
		`"revocations":true}`); r.status != 400 {
		t.Errorf("an addition naming the switch: %d %s", r.status, r.body)
	}
}

// Spec 0039 PR 2: a mirror with "*" answers the number of names it discovered, and GET …/names lists
// them (server administrators, spec 0053 phase 5b-6; a name prefix); an upstream without "*" answers
// neither; "*" on a mirror of DuckDB's repositories is refused.
func TestUpstreamNames(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["server admin"]
	const U = "/api/v1/upstreams"
	if r := m.call(t, "POST", U, ta, `{"name":"core","kind":"duckdb-core","platforms":["linux_amd64"],"extensions":[{"name":"json"}]}`); r.status != 201 {
		t.Fatalf("core: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", U+"/core", ta, ""); r.status != 200 || r.json(t)["discovered"] != nil {
		t.Fatalf("no *: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", U+"/core/names", ta, ""); r.status != 200 || len(r.json(t)["names"].([]any)) != 0 {
		t.Fatalf("no * names: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", U+"/core/extensions", ta, `{"name":"*"}`); r.status != 400 {
		t.Errorf("* on a mirror of DuckDB: %d %s", r.status, r.body)
	}
	// as a run records them: "*" and the names it discovered
	u, err := m.ups.Get(ctx, admin, "core")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		if err := tx.PutUpstreamEntry(ctx, u.ID, store.UpstreamEntry{Name: "*"}); err != nil {
			return err
		}
		cur, err := tx.GetUpstreamByID(ctx, u.ID)
		if err != nil {
			return err
		}
		_, _, err = tx.SetUpstreamNames(ctx, cur, []string{"geo", "tresor"}, true, store.MaxDiscoveredNames)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := m.call(t, "GET", U+"/core", ta, ""); r.json(t)["discovered"] != float64(2) {
		t.Fatalf("discovered: %s", r.body)
	}
	if r := m.call(t, "GET", U+"/core/names?prefix=t", ta, ""); r.status != 200 || !strings.Contains(string(r.body), `"names":["tresor"]`) {
		t.Fatalf("names: %d %s", r.status, r.body)
	}
	for _, who := range []string{"channel adm", "tenant admin"} {
		if r := m.call(t, "GET", U+"/core/names", m.toks[who], ""); r.status != 404 {
			t.Errorf("%s reads them: %d", who, r.status)
		}
	}
}

// Spec 0009 phase 2: a miss on a DuckDB route offers the cell to a pull-through upstream only for a
// caller holding install, on the flat path; the answer is the same.
func TestPullThroughOffers(t *testing.T) {
	m := newMgmt(t)
	m.addUp(t, upstream.Spec{Name: "pull", Kind: store.UpstreamCommunity, Mode: store.ModePullThrough, Platforms: []string{"linux_amd64"},
		Entries: []store.UpstreamEntry{{Name: "*"}}}, "prod")
	const flat = "/acme/prod/v2.0.0/linux_amd64/newext.duckdb_extension.gz"
	for who, want := range map[string]int{"anonymous": 401, "no grants": 404, "install": 404, "channel adm": 404,
		"server admin": 401} {
		if r := m.call(t, "GET", flat, m.toks[who], ""); r.status != want {
			t.Errorf("%s: %d", who, r.status)
		}
		offers := m.pulls.take()
		if (who == "install" || who == "channel adm") != (len(offers) == 1) { // admin holds install
			t.Errorf("%s offered %v", who, offers)
		}
		if who == "install" && (offers[0].Name != "newext" || offers[0].DuckDBVersion != "v2.0.0" || offers[0].Platform != "linux_amd64") {
			t.Errorf("the offer: %+v", offers[0])
		}
	}
	// a pull-through upstream is not run
	sa := m.toks["server admin"]
	if r := m.call(t, "POST", "/api/v1/upstreams/pull/sync", sa, ""); r.status != 409 {
		t.Errorf("sync a pull-through upstream: %d", r.status)
	}
	// nor is a bundle-mode one (spec 0014)
	m.addUp(t, upstream.Spec{Name: "air", Kind: store.UpstreamCommunity, Mode: store.ModeBundle, Platforms: []string{"linux_amd64"},
		Entries: []store.UpstreamEntry{{Name: "x"}}}, "prod")
	for _, q := range []string{"", "?dry_run=true"} {
		if r := m.call(t, "POST", "/api/v1/upstreams/air/sync"+q, sa, ""); r.status != 409 {
			t.Errorf("sync%s a bundle-mode upstream: %d", q, r.status)
		}
	}
	if r := m.call(t, "POST", "/api/v1/upstreams/air/credential", sa, `{"credential":"any"}`,
		"If-Match", "*"); r.status != 400 {
		t.Errorf("a credential on a bundle-mode upstream: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", "/api/v1/upstreams", sa, `{"name":"air2","kind":"repository",`+
		`"prefix":"https://air.example.org/a/b","keys":["sha256:`+strings.Repeat("1", 64)+`"],"mode":"bundle",`+
		`"platforms":["linux_amd64"],"extensions":[{"name":"x"}],"credential":"any"}`); r.status != 400 {
		t.Errorf("a bundle-mode upstream created with a credential: %d %s", r.status, r.body)
	}
	// spec 0053 phase 5b-6: an upstream's name is unique on the server (409, the text says so), and
	// never shaped as an id (400)
	add := func(name string) resp {
		return m.call(t, "POST", "/api/v1/upstreams", sa, `{"name":"`+name+`","kind":"duckdb-community",`+
			`"mode":"mirror","platforms":["linux_amd64"],"extensions":[{"name":"x"}]}`)
	}
	if r := add("air"); r.status != 409 || !strings.Contains(string(r.body), "an upstream of the name exists on the server") {
		t.Errorf("an upstream's name taken: %d %s", r.status, r.body)
	}
	if r := add("0f8b2c4e-1a2b-4c3d-8e9f-0a1b2c3d4e5f"); r.status != 400 || !strings.Contains(string(r.body), "shaped as an id") {
		t.Errorf("an id-shaped upstream name: %d %s", r.status, r.body)
	}
	// spec 0052: "*" offers a name DuckDB has as any other
	m.call(t, "GET", "/acme/prod/v2.0.0/linux_amd64/json.duckdb_extension.gz", m.toks["install"], "")
	if offers := m.pulls.take(); len(offers) != 1 || offers[0].Name != "json" {
		t.Errorf("a core name offered %v", offers)
	}
	// an alias, the versioned path, an existing release, a platform it does not fetch: no offer
	for _, path := range []string{"/acme/prod/v2.0.0/linux_amd64/postgres.duckdb_extension.gz",
		"/acme/prod/newext/1.0/v2.0.0/linux_amd64/newext.duckdb_extension.gz",
		"/acme/prod/v2.0.0/linux_amd64/tresor.duckdb_extension.gz",
		"/acme/prod/v2.0.0/osx_arm64/newext.duckdb_extension.gz"} {
		m.call(t, "GET", path, m.toks["install"], "")
		if offers := m.pulls.take(); len(offers) != 0 {
			t.Errorf("%s offered %v", path, offers)
		}
	}
}

// Spec 0009 phase 3: credentials are listed to server administrators by name, never their
// settings; an upstream takes one by name.
func TestUpstreamCredentials(t *testing.T) {
	m := newMgmt(t)
	const secret = "T-sub-secret" // the credential's token: answered nowhere, nor its file
	tokenFile := filepath.Join(t.TempDir(), "run-secrets-token")
	if err := os.WriteFile(tokenFile, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	creds, err := credential.New([]config.Credential{{Name: "sub", Prefixes: []string{"https://repo.example/acme/"},
		Kind: "token_file", TokenFile: tokenFile}}, credential.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	m.ups.Credentials = credential.Configured(creds)
	r := m.call(t, "GET", "/api/v1/credentials", m.toks["server admin"], "")
	if r.status != 200 || !strings.Contains(string(r.body), `"name":"sub"`) || strings.Contains(string(r.body), "run-secrets") ||
		strings.Contains(string(r.body), secret) {
		t.Fatalf("credentials: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", "/api/v1/credentials", m.toks["tenant admin"], ""); r.status != 404 {
		t.Fatalf("a tenant administrator lists credentials: %d", r.status)
	}
	const U = "/api/v1/upstreams"
	ta := m.toks["server admin"]
	if r := m.call(t, "POST", U, ta, `{"name":"core","kind":"duckdb-core","platforms":["linux_amd64"],"credential":"sub"}`); r.status != 400 {
		t.Fatalf("a credential on DuckDB's core: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", U, ta, `{"name":"core","kind":"duckdb-core","platforms":["linux_amd64"]}`); r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.body)
	}
	for body, want := range map[string]int{`{"credential":"sub"}`: 400, `{}`: 400, `{"credential":""}`: 200} {
		if r := m.call(t, "POST", U+"/core/credential", ta, body, "If-Match", "*"); r.status != want {
			t.Errorf("%s: %d %s", body, r.status, r.body)
		}
	}
	// an upstream naming the credential answers its name, never its token or where it is kept (the
	// coordinator's review of 5b-6: the server's upstream routes)
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		u := store.Upstream{Name: "repo", Kind: store.UpstreamRepo, Prefix: "https://repo.example/acme/x", Mode: store.ModeMirror,
			Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t", Credential: "sub",
			Platforms: []string{"linux_amd64"}, Keys: []string{"sha256:" + strings.Repeat("a", 64)}}
		return tx.InsertUpstream(ctx, &u)
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{U + "/repo", U} {
		r := m.call(t, "GET", path, ta, "")
		if r.status != 200 || !strings.Contains(string(r.body), `"credential":"sub"`) || strings.Contains(string(r.body), "run-secrets") ||
			strings.Contains(string(r.body), secret) {
			t.Fatalf("%s: %d %s", path, r.status, r.body)
		}
	}
}

// A pinned key is removed by its fingerprint in the path, the colon as is (spec 0015 phase 2b: the
// console sends sha256:… unescaped, since the API refuses escaped paths).
func TestUpstreamKeyPath(t *testing.T) {
	m := newMgmt(t)
	k1, k2 := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		u := store.Upstream{Name: "repo", Kind: store.UpstreamRepo, Prefix: "https://repo.example/acme/",
			Mode: store.ModeMirror, Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t"}
		if err := tx.InsertUpstream(ctx, &u); err != nil {
			return err
		}
		for _, k := range []string{k1, k2} {
			if err := tx.AddUpstreamKey(ctx, u.ID, k); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const U = "/api/v1/upstreams/repo/keys/"
	ta := m.toks["server admin"]
	if r := m.call(t, "DELETE", U+k2, ta, ""); r.status != 204 {
		t.Fatalf("remove a pinned key: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", U+k1, ta, ""); r.status != 400 {
		t.Errorf("the last pinned key: %d %s", r.status, r.body)
	}
}

// Spec 0032: a mirror's fetch mode, an eager entry, and a lazy upstream's not_asked cells.
func TestUpstreamFetch(t *testing.T) {
	m := newMgmt(t)
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		u := store.Upstream{Name: "repo", Kind: store.UpstreamRepo, Prefix: "https://repo.example/acme/",
			Mode: store.ModeMirror, Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t",
			Platforms: []string{"linux_amd64", "osx_arm64"}, Entries: []store.UpstreamEntry{{Name: "acl"}}}
		return tx.InsertUpstream(ctx, &u)
	}); err != nil {
		t.Fatal(err)
	}
	const U = "/api/v1/upstreams/repo"
	ta := m.toks["server admin"]
	if r := m.call(t, "GET", U, ta, "").json(t); r["fetch"] != "eager" {
		t.Fatalf("fetch defaults to eager: %v", r)
	}
	if r := m.call(t, "POST", U+"/fetch", ta, `{"fetch":"lazy"}`); r.status != 428 {
		t.Fatalf("without If-Match: %d", r.status)
	}
	if r := m.call(t, "POST", U+"/fetch", ta, `{"fetch":"sometimes"}`, "If-Match", "*"); r.status != 400 {
		t.Fatalf("a bad value: %d", r.status)
	}
	if r := m.call(t, "POST", U+"/fetch", ta, `{"fetch":"lazy"}`, "If-Match", "*"); r.status != 200 || r.json(t)["fetch"] != "lazy" {
		t.Fatalf("lazy: %d %s", r.status, r.body)
	}
	// spec 0053 phase 5b-6: the server's event
	evs, _ := m.st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "upstream.change", Limit: 1})
	if len(evs) != 1 || !strings.Contains(evs[0].Data, `"change":"fetch"`) || !strings.Contains(evs[0].Data, `"value":"lazy"`) {
		t.Fatalf("upstream.change: %+v", evs)
	}
	// spec 0053 phase 4b: its own matrix's DuckDB versions, each registered; [] for the server's
	if r := m.call(t, "GET", U, ta, "").json(t); r["duckdb_versions"] != nil {
		t.Fatalf("an upstream without its own list: %v", r)
	}
	if r := m.call(t, "POST", U+"/duckdb-versions", ta, `{"duckdb_versions":["v9.9.9"]}`, "If-Match", "*"); r.status != 400 {
		t.Fatalf("an unregistered version: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", U+"/duckdb-versions", ta, `{}`, "If-Match", "*"); r.status != 400 {
		t.Fatalf("no list: %d", r.status)
	}
	vs, err := m.st.ListDuckDBVersions(ctx)
	if err != nil || len(vs) == 0 {
		t.Fatalf("the server's versions: %v %v", vs, err)
	}
	r := m.call(t, "POST", U+"/duckdb-versions", ta, `{"duckdb_versions":["`+vs[0].Name+`"]}`, "If-Match", "*")
	if got, _ := r.json(t)["duckdb_versions"].([]any); r.status != 200 || len(got) != 1 || got[0] != vs[0].Name {
		t.Fatalf("its own list: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", U+"/duckdb-versions", ta, `{"duckdb_versions":[]}`, "If-Match", "*"); r.status != 200 || r.json(t)["duckdb_versions"] != nil {
		t.Fatalf("back to the server's: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", U+"/extensions", ta, `{"name":"tresor","versions":[],"eager":true}`); r.status != 201 || r.json(t)["eager"] != true {
		t.Fatalf("an eager entry: %d %s", r.status, r.body)
	}
	var got struct {
		Extensions []struct {
			Name  string `json:"name"`
			Eager bool   `json:"eager"`
		} `json:"extensions"`
	}
	if err := json.Unmarshal(m.call(t, "GET", U, ta, "").body, &got); err != nil || len(got.Extensions) != 2 || got.Extensions[0].Eager ||
		!got.Extensions[1].Eager {
		t.Fatalf("entries: %+v %v", got, err)
	}
	// not_asked: acl's cells (tresor is eager), on both platforms and every DuckDB version of its matrix
	// (spec 0053 phase 4b: the server's)
	versions, _ := m.st.ListDuckDBVersions(ctx)
	if len(versions) == 0 {
		t.Fatal("no DuckDB version registered")
	}
	var cells struct {
		Cells []map[string]any `json:"cells"`
	}
	if err := json.Unmarshal(m.call(t, "GET", U+"/cells?outcome=not_asked", ta, "").body, &cells); err != nil || len(cells.Cells) != 2*len(versions) {
		t.Fatalf("not_asked: %+v %v", cells, err)
	}
	for _, c := range cells.Cells {
		if c["name"] != "acl" || c["outcome"] != "not_asked" {
			t.Fatalf("a not_asked cell: %v", c)
		}
	}
	if r := m.call(t, "POST", U+"/fetch", m.toks["install"], `{"fetch":"eager"}`, "If-Match", "*"); r.status != 404 {
		t.Fatalf("an installer: %d", r.status)
	}
	// added lazy; a pull-through takes no fetch mode and shows none
	const L = "/api/v1/upstreams"
	if r := m.call(t, "POST", L, ta, `{"name":"core","kind":"duckdb-core","platforms":["linux_amd64"],
		"extensions":[{"name":"json","eager":true}],"fetch":"lazy"}`); r.status != 201 || r.json(t)["fetch"] != "lazy" {
		t.Fatalf("a lazy mirror: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", L, ta, `{"name":"pt","kind":"duckdb-community","platforms":["linux_amd64"],
		"extensions":[{"name":"h3"}],"mode":"pull-through","fetch":"lazy"}`); r.status != 400 {
		t.Fatalf("a lazy pull-through: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", L, ta, `{"name":"pt","kind":"duckdb-community","platforms":["linux_amd64"],
		"extensions":[{"name":"h3"}],"mode":"pull-through"}`); r.status != 201 || r.json(t)["fetch"] != nil {
		t.Fatalf("a pull-through: %d %s", r.status, r.body)
	}
}

// Spec 0032: a granted caller's miss of a lazy mirror's cell asks for it: on the plain path it is
// answered 503 with Retry-After while the build is coming, and offered; the versioned path asks only;
// callers without the grant ask nothing and get today's answers.
func TestLazyFirstRequest(t *testing.T) {
	m := newMgmt(t)
	m.addUp(t, upstream.Spec{Name: "core", Kind: store.UpstreamCore, FetchMode: store.FetchLazy,
		Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "spatial"}}}, "prod")
	const flat = "/acme/prod/v2.0.0/linux_amd64/spatial.duckdb_extension.gz"
	m.pulls.coming = true
	r := m.call(t, "GET", flat, m.toks["install"], "")
	if r.status != 503 || r.header.Get("Retry-After") != "5" {
		t.Fatalf("a first request: %d %v", r.status, r.header)
	}
	offers := m.pulls.take()
	if len(offers) != 1 || !offers[0].Lazy || offers[0].Name != "spatial" || offers[0].Principal == "" || len(m.pulls.asks) != 1 || m.pulls.n503 != 1 {
		t.Fatalf("offers %+v, asks %+v", offers, m.pulls.asks)
	}
	m.pulls.coming = false
	if r := m.call(t, "GET", flat, m.toks["install"], ""); r.status != 404 {
		t.Fatalf("a cell fetched and not found: %d", r.status)
	}
	m.pulls.take()
	m.pulls.coming = true
	if r := m.call(t, "GET", "/acme/prod/spatial/1.0/v2.0.0/linux_amd64/spatial.duckdb_extension.gz", m.toks["install"], ""); r.status != 404 {
		t.Fatalf("the versioned path: %d", r.status)
	}
	if offers := m.pulls.take(); len(offers) != 0 || len(m.pulls.asks) != 3 {
		t.Fatalf("the versioned path offered %+v, asks %d", offers, len(m.pulls.asks))
	}
	for who, want := range map[string]int{"anonymous": 401, "no grants": 404} {
		if r := m.call(t, "GET", flat, m.toks[who], ""); r.status != want {
			t.Errorf("%s: %d", who, r.status)
		}
	}
	if offers := m.pulls.take(); len(offers) != 0 || len(m.pulls.asks) != 3 {
		t.Fatalf("callers without the grant offered %+v, asks %d", offers, len(m.pulls.asks))
	}
	// a name the lazy mirror does not list: nothing asked
	m.call(t, "GET", "/acme/prod/v2.0.0/linux_amd64/h3.duckdb_extension.gz", m.toks["install"], "")
	if len(m.pulls.asks) != 3 {
		t.Fatal("an unlisted name was asked")
	}
}
