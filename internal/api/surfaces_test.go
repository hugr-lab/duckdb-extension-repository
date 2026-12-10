package api_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/symbols/symtest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0053 phase 4c: a follow's mode over the API. A PUT without a body, or without a mode, makes
// a new follow auto and keeps an existing one's; a body sets it; the answers show it; follow.set
// says the mode and the one before.
func TestFollowModeRoute(t *testing.T) {
	m := newMgmt(t)
	ta, carl := m.toks["tenant admin"], m.toks["channel adm"]
	const T = "/api/v1/tenants/acme"
	const F = T + "/channels/prod/follows/tenant:acme" // spec 0053 phase 5a-3: the tenant's own source is followed
	mode := func(r resp) any { return r.json(t)["mode"] }
	if r := m.call(t, "PUT", F, carl, ""); r.status != 200 || mode(r) != "auto" {
		t.Fatalf("a follow without a body: %d %s", r.status, r.body)
	}
	if r := m.call(t, "PUT", F, carl, `{"mode":"manual"}`); r.status != 200 || mode(r) != "manual" {
		t.Fatalf("made manual: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", F, carl, ""); r.status != 200 || mode(r) != "manual" {
		t.Fatalf("the follow read: %d %s", r.status, r.body)
	}
	if r := m.call(t, "PUT", F, carl, ""); r.status != 200 || mode(r) != "manual" {
		t.Fatalf("a PUT without a body keeps the mode: %d %s", r.status, r.body)
	}
	if r := m.call(t, "PUT", F, carl, `{}`); r.status != 200 || mode(r) != "manual" {
		t.Fatalf("a PUT without a mode keeps it: %d %s", r.status, r.body)
	}
	var list struct {
		Follows []struct{ Source, Mode string } `json:"follows"`
	}
	if r := m.call(t, "GET", T+"/channels/prod/follows", carl, ""); r.status != 200 || json.Unmarshal(r.body, &list) != nil ||
		len(list.Follows) != 1 || list.Follows[0].Mode != "manual" {
		t.Fatalf("the follows: %d %s", r.status, r.body)
	}
	for _, body := range []string{`{"mode":"follow"}`, `{"mode":"none"}`, `{"mode":"Auto"}`, `{"other":1}`, `[]`} {
		if r := m.call(t, "PUT", F, carl, body); r.status != 400 {
			t.Errorf("%s: %d %s", body, r.status, r.body)
		}
	}
	// a new follow made manual at once
	if r := m.call(t, "PUT", T+"/channels/staging/follows/tenant:acme", ta, `{"mode":"manual"}`); r.status != 200 || mode(r) != "manual" {
		t.Fatalf("a new manual follow: %d %s", r.status, r.body)
	}
	// the channel's administrators only
	for who, want := range map[string]int{"install": 404, "ext admin": 404, "anonymous": 401} {
		if r := m.call(t, "PUT", F, m.toks[who], `{"mode":"auto"}`); r.status != want {
			t.Errorf("%s sets a follow's mode: %d", who, r.status)
		}
	}
	r := m.call(t, "GET", T+"/events?kind=follow.set&subject=channel:prod", ta, "")
	var evs struct {
		Events []struct {
			Data map[string]any `json:"data"`
		} `json:"events"`
	}
	if r.status != 200 || json.Unmarshal(r.body, &evs) != nil || len(evs.Events) != 2 ||
		evs.Events[0].Data["mode"] != "manual" || evs.Events[0].Data["before"] != "auto" || evs.Events[1].Data["mode"] != "auto" {
		t.Fatalf("follow.set: %d %s", r.status, r.body)
	}
}

// Spec 0053 phase 4c: the developer kit's route. A key's signed publication into the catalogue is
// placed at once by the channels whose rules or follows take its source (spec 0053 phase 5a-3: the
// tenant's own, tenant:<name>), as an upstream's arrivals are: an auto follow places it (one
// release.place, by the placement pass's actor, and one source.set per channel taking the name), a
// manual follow and a channel whose delay has not passed do not. The answer names the source and
// lists where the build is released; the same body again answers the build as it is and writes no
// event. A channel whose placement fails leaves placed out (the pass finishes it). A grant on a
// channel alone does not reach the route; a tenant principal's publication is the same source, placed
// at its arrival as a key's.
func TestCatalogueRoutePlaces(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	ci := m.addKey(t, ta, "acme")
	for c, body := range map[string]string{"prod": ``, "staging": `{"mode":"manual"}`} {
		if r := m.call(t, "PUT", T+"/channels/"+c+"/follows/tenant:acme", ta, body); r.status != 200 {
			t.Fatalf("%s follows the tenant's own source: %d %s", c, r.status, r.body)
		}
	}
	q := "?version=1.0&platform=linux_amd64&visibility=public"
	file := built(t, "1.0", "newext_duckdb_cpp_init")
	type answer struct {
		Source string                             `json:"source"`
		Placed *[]struct{ Channel, State string } `json:"placed"`
	}
	read := func(r resp) answer {
		t.Helper()
		var a answer
		if err := json.Unmarshal(r.body, &a); err != nil {
			t.Fatalf("not a build: %s", r.body)
		}
		return a
	}
	placedIn := func(a answer) string {
		if a.Placed == nil {
			return "(absent)"
		}
		var out []string
		for _, p := range *a.Placed {
			out = append(out, p.Channel+":"+p.State)
		}
		return strings.Join(out, ",")
	}
	type event struct {
		Actor, Subject string
	}
	events := func(kind string) []event { // of newext, in a channel
		t.Helper()
		var evs struct{ Events []event }
		if r := m.call(t, "GET", T+"/events?kind="+kind+"&subject=channel:", m.toks["server admin"], ""); r.status != 200 ||
			json.Unmarshal(r.body, &evs) != nil {
			t.Fatalf("events: %d %s", r.status, r.body)
		}
		return slices.DeleteFunc(evs.Events, func(e event) bool { return !strings.HasSuffix(e.Subject, "/ext:newext") })
	}
	r := m.upload(t, T+"/catalogue/extensions/newext/builds"+q, ci, file)
	if a := read(r); r.status != 201 || placedIn(a) != "prod:active" || a.Source != "tenant:acme" || r.json(t)["publisher_id"] != nil {
		t.Fatalf("into the catalogue, placed by prod's auto follow only: %d %s", r.status, r.body)
	}
	places, sets := events("release.place"), events("source.set")
	if len(places) != 1 || places[0].Actor != "system:placement" || places[0].Subject != "channel:prod/ext:newext" {
		t.Fatalf("release.place: %+v", places)
	}
	if len(sets) != 2 || !slices.ContainsFunc(sets, func(e event) bool { return e.Subject == "channel:prod/ext:newext" }) ||
		!slices.ContainsFunc(sets, func(e event) bool { return e.Subject == "channel:staging/ext:newext" }) {
		t.Fatalf("source.set, one per channel taking the name: %+v", sets)
	}
	rels := m.call(t, "GET", T+"/channels/prod/extensions/newext/releases", ta, "")
	if rels.status != 200 || !strings.Contains(string(rels.body), `"source":"tenant:acme"`) || !strings.Contains(string(rels.body), `"version":"1.0"`) {
		t.Fatalf("prod's release: %d %s", rels.status, rels.body)
	}
	if r := m.call(t, "GET", T+"/channels/staging/sources/newext", ta, ""); r.status != 200 || r.json(t)["mode"] != "follow" ||
		r.json(t)["current"] != nil {
		t.Fatalf("staging's manual follow takes the name, places no version: %d %s", r.status, r.body)
	}
	// the same body again: the build as it is, no event
	if r := m.upload(t, T+"/catalogue/extensions/newext/builds"+q, ci, file); r.status != 200 || placedIn(read(r)) != "prod:active" {
		t.Fatalf("the same body again: %d %s", r.status, r.body)
	}
	if len(events("release.place")) != 1 || len(events("source.set")) != 2 {
		t.Fatal("the same body again wrote events")
	}
	// prod with a delay: 1.1 waits for it, placed nowhere yet
	if r := m.call(t, "PUT", T+"/channels/prod/hold", ta, `{"hold":"1h"}`); r.status != 200 {
		t.Fatalf("prod's hold: %d %s", r.status, r.body)
	}
	r = m.upload(t, T+"/catalogue/extensions/newext/builds?version=1.1&platform=linux_amd64&visibility=public", ci,
		built(t, "1.1", "newext_duckdb_cpp_init"))
	if r.status != 201 || placedIn(read(r)) != "" {
		t.Fatalf("1.1 within prod's delay: %d %s", r.status, r.body)
	}
	// a channel following the source whose placement fails (no key): placed is left out
	if _, err := m.env.ten.CreateChannel(ctx, admin, "acme", "nokey", store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.env.ten.SetChannelVersions(ctx, admin, "acme", "nokey", []string{"v2.0.0"}, nil); err != nil {
		t.Fatal(err)
	}
	if r := m.call(t, "PUT", T+"/channels/nokey/follows/tenant:acme", ta, ""); r.status != 200 {
		t.Fatalf("nokey follows the tenant's own source: %d %s", r.status, r.body)
	}
	r = m.upload(t, T+"/catalogue/extensions/newext/builds?version=1.2&platform=linux_amd64&visibility=public", ci,
		built(t, "1.2", "newext_duckdb_cpp_init"))
	if a := read(r); r.status != 201 || a.Placed != nil || a.Source != "tenant:acme" {
		t.Fatalf("a failing channel's placement: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", T+"/channels/nokey/follows/tenant:acme", ta, ""); r.status != 204 {
		t.Fatalf("nokey unfollows: %d %s", r.status, r.body)
	}
	// a channel's administrator does not reach the catalogue's route (spec 0053 phase 5b-1: a tenant
	// administrator's)
	if r := m.upload(t, T+"/catalogue/extensions/other_ext/builds"+q, m.toks["channel adm"], built(t, "1.0", "other_ext_duckdb_cpp_init")); r.status != 404 {
		t.Fatalf("a channel's administrator on the catalogue's route: %d %s", r.status, r.body)
	}
	// a tenant principal's publication is the tenant's own source too: prod's auto follow places it at
	// its arrival, and a build of the version for another DuckDB version prod serves is completed at
	// its arrival (prod without a delay, which would hold it back)
	if r := m.call(t, "PUT", T+"/channels/prod/hold", ta, `{"hold":"0s"}`); r.status != 200 {
		t.Fatalf("prod's hold: %d %s", r.status, r.body)
	}
	r = m.upload(t, T+"/catalogue/extensions/own_ext/builds"+q, ta, built(t, "1.0", "own_ext_duckdb_cpp_init"))
	if a := read(r); r.status != 201 || placedIn(a) != "prod:active" || a.Source != "tenant:acme" {
		t.Fatalf("the tenant's own build: %d %s", r.status, r.body)
	}
	if _, err := m.env.ten.AddVersion(ctx, admin, "v2.1.0", "release", []string{"v1.5.6", "v2.0.0"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.env.ten.SetChannelVersions(ctx, admin, "acme", "prod", []string{"v2.1.0"}, nil); err != nil {
		t.Fatal(err)
	}
	r = m.upload(t, T+"/catalogue/extensions/own_ext/builds"+q, ta, builtOn(t, "1.0", "v2.1.0", "own_ext_duckdb_cpp_init"))
	if a := read(r); r.status != 201 || placedIn(a) != "prod:active" || a.Source != "tenant:acme" {
		t.Fatalf("the tenant's own build for v2.1.0, completed at its arrival: %d %s", r.status, r.body)
	}
}

// builtOn is built for another DuckDB version.
func builtOn(t *testing.T, version, duckdb string, exports ...string) []byte {
	t.Helper()
	block, err := extfile.EncodeMetadata(extfile.Metadata{Platform: "linux_amd64", DuckDBVersion: duckdb, ExtensionVersion: version, ABI: extfile.ABICPP})
	if err != nil {
		t.Fatal(err)
	}
	b := append(symtest.ELF(exports...), extfile.MetadataPrefix...)
	b = append(b, block[:]...)
	return append(b, make([]byte, extfile.SignatureSize)...)
}

// Spec 0053 phase 4c: a passthrough channel created following an existing duckdb-core upstream
// (tenants.CreatePassthrough's route): its one follow is the upstream's, auto; the checks of the
// upstream refuse a private one, another kind, an unknown one; upstream is a passthrough channel's.
// Its upstream removed (review), it follows a fit one again, with the same checks. Spec 0053 phase
// 5b-6: the upstreams are the server's; a server administrator's change that leaves the followed
// upstream unfit proceeds (P25), the follow staying, its tenant told (follow.unfit, then follow.fit).
func TestPassthroughRoute(t *testing.T) {
	m := newMgmt(t)
	ta, sa := m.toks["tenant admin"], m.toks["server admin"]
	const T = "/api/v1/tenants/acme"
	const U = "/api/v1/upstreams"
	for _, u := range []string{
		`{"name":"core","kind":"duckdb-core","visibility":"public","platforms":["linux_amd64"],"extensions":[{"name":"json"}]}`,
		`{"name":"shy","kind":"duckdb-core","visibility":"private","platforms":["linux_amd64"],"extensions":[{"name":"icu"}]}`,
		`{"name":"comm","kind":"duckdb-community","visibility":"public","platforms":["linux_amd64"],"extensions":[{"name":"h3"}]}`,
	} {
		if r := m.call(t, "POST", U, sa, u); r.status != 201 {
			t.Fatalf("an upstream: %d %s", r.status, r.body)
		}
	}
	for body, want := range map[string]int{
		`{"name":"auto-a","kind":"signed","upstream":"core"}`:                                        400,
		`{"name":"auto-b","kind":"passthrough","upstream":"nope"}`:                                   400,
		`{"name":"auto-c","kind":"passthrough","upstream":"shy"}`:                                    400,
		`{"name":"auto-d","kind":"passthrough","upstream":"comm"}`:                                   400,
		`{"name":"auto-e","kind":"passthrough","upstream":"core","package_type":"test_package"}`:     400,
		`{"name":"auto-f","kind":"passthrough","upstream":"core","package_type":"duckdb_extension"}`: 201,
	} {
		if r := m.call(t, "POST", T+"/channels", ta, body); r.status != want {
			t.Errorf("%s: %d %s", body, r.status, r.body)
		}
	}
	for who, want := range map[string]int{"channel adm": 404, "ext admin": 404, "install": 404} {
		if r := m.call(t, "POST", T+"/channels", m.toks[who], `{"name":"auto-x","kind":"passthrough","upstream":"core"}`); r.status != want {
			t.Errorf("%s creates a passthrough channel: %d", who, r.status)
		}
	}
	r := m.call(t, "POST", T+"/channels", ta, `{"name":"autoload","kind":"passthrough","upstream":"core"}`)
	if r.status != 201 || r.json(t)["upstream"] != "core" || r.json(t)["kind"] != "passthrough" {
		t.Fatalf("a passthrough channel following core: %d %s", r.status, r.body)
	}
	var list struct {
		Follows []struct{ Source, Mode string } `json:"follows"`
	}
	if r := m.call(t, "GET", T+"/channels/autoload/follows", ta, ""); r.status != 200 || json.Unmarshal(r.body, &list) != nil ||
		len(list.Follows) != 1 || list.Follows[0].Source != "upstream:core" || list.Follows[0].Mode != "auto" {
		t.Fatalf("its one follow: %d %s", r.status, r.body)
	}
	// its follow is the upstream's: neither changed nor removed
	if r := m.call(t, "PUT", T+"/channels/autoload/follows/upstream:core", ta, `{"mode":"manual"}`); r.status != 400 {
		t.Fatalf("a passthrough channel's follow made manual: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", T+"/channels/autoload/follows/upstream:core", ta, ""); r.status != 400 {
		t.Fatalf("a passthrough channel's follow removed: %d %s", r.status, r.body)
	}
	// its upstream removed, it follows none; it may follow a fit upstream again, auto, then it is fixed
	if r := m.call(t, "DELETE", U+"/core", sa, "", "If-Match", "*"); r.status != 204 {
		t.Fatalf("core removed: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", T+"/channels/autoload/follows", ta, ""); r.status != 200 || json.Unmarshal(r.body, &list) != nil || len(list.Follows) != 0 {
		t.Fatalf("no follow left: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", U, sa, `{"name":"core2","kind":"duckdb-core","visibility":"public",`+
		`"platforms":["linux_amd64"],"extensions":[{"name":"json"}]}`); r.status != 201 {
		t.Fatalf("core2: %d %s", r.status, r.body)
	}
	for path, body := range map[string]string{"upstream:shy": "", "upstream:comm": "", "upstream:core2": `{"mode":"manual"}`} {
		if r := m.call(t, "PUT", T+"/channels/autoload/follows/"+path, ta, body); r.status != 400 {
			t.Errorf("following %s %s: %d %s", path, body, r.status, r.body)
		}
	}
	// choosing its upstream is a tenant administrator's, not its channel's administrators'
	if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "subject:corp|pat", []string{"admin"}, tenants.GrantOn{Channel: "autoload"}); err != nil {
		t.Fatal(err)
	}
	pat := m.keys.sign(t, idpURL, map[string]any{"sub": "pat", "aud": publicURL + "/acme"})
	if r := m.call(t, "GET", T+"/channels/autoload/follows", pat, ""); r.status != 200 {
		t.Fatalf("its channel administrator reads its follows: %d %s", r.status, r.body)
	}
	if r := m.call(t, "PUT", T+"/channels/autoload/follows/upstream:core2", pat, ""); r.status != 404 {
		t.Fatalf("its channel administrator chooses its upstream: %d %s", r.status, r.body)
	}
	if r := m.call(t, "PUT", T+"/channels/autoload/follows/upstream:core2", ta, ""); r.status != 200 || r.json(t)["mode"] != "auto" {
		t.Fatalf("following core2: %d %s", r.status, r.body)
	}
	if r := m.call(t, "PUT", T+"/channels/autoload/follows/upstream:core2", ta, ""); r.status != 400 {
		t.Fatalf("its follow set again: %d %s", r.status, r.body)
	}
	// P25: the server administrator makes core2 private, then lazy: both proceed, the follow stays,
	// the channel's tenant is told once it stops fitting and once it fits again
	if r := m.call(t, "POST", U+"/core2/private", sa, "", "If-Match", "*"); r.status != 200 || r.json(t)["visibility"] != "private" {
		t.Fatalf("a passthrough channel's upstream made private: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", U+"/core2/fetch", sa, `{"fetch":"lazy"}`, "If-Match", "*"); r.status != 200 || r.json(t)["fetch"] != "lazy" {
		t.Fatalf("a passthrough channel's upstream made lazy: %d %s", r.status, r.body)
	}
	if r := m.call(t, "GET", T+"/channels/autoload/follows", ta, ""); r.status != 200 || json.Unmarshal(r.body, &list) != nil ||
		len(list.Follows) != 1 || list.Follows[0].Source != "upstream:core2" {
		t.Fatalf("the follow kept: %d %s", r.status, r.body)
	}
	for _, c := range [][2]string{{"/core2/fetch", `{"fetch":"eager"}`}, {"/core2/public", ""}} {
		if r := m.call(t, "POST", U+c[0], sa, c[1], "If-Match", "*"); r.status != 200 {
			t.Fatalf("POST %s: %d %s", c[0], r.status, r.body)
		}
	}
	evs := func(kind string) []store.Event {
		t.Helper()
		es, err := m.st.ListEvents(ctx, m.tenantID(t), store.EventFilter{Kind: kind, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return es
	}
	if unfit, fit := evs("follow.unfit"), evs("follow.fit"); len(unfit) != 1 || len(fit) != 1 ||
		!strings.Contains(unfit[0].Data, `"source":"upstream:core2"`) || !strings.Contains(unfit[0].Data, "serves nothing") ||
		unfit[0].Subject != "channel:autoload" || !strings.Contains(fit[0].Data, `"source":"upstream:core2"`) {
		t.Fatalf("follow.unfit %+v, follow.fit %+v", unfit, fit)
	}
}

// Spec 0053 phase 4c: the cells filter takes the outcomes a cell records (and not_asked); one no
// cell records any more is refused, naming them (phase 5c-1: blocked among them).
func TestCellsOutcomeFilter(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["server admin"]
	const U = "/api/v1/upstreams"
	if r := m.call(t, "POST", U, ta, `{"name":"core","kind":"duckdb-core","platforms":["linux_amd64"],"extensions":[{"name":"json"}]}`); r.status != 201 {
		t.Fatalf("an upstream: %d %s", r.status, r.body)
	}
	for _, o := range []string{"", "landed", "unchanged", "conflict", "missing", "rejected", "failed", "taken_back", "not_asked"} {
		if r := m.call(t, "GET", U+"/core/cells?outcome="+o, ta, ""); r.status != 200 {
			t.Errorf("outcome %q: %d %s", o, r.status, r.body)
		}
	}
	for _, o := range []string{"blocked", "released", "yanked", "retired", "held", "shadowed", "other_source", "would_land", "LANDED"} {
		r := m.call(t, "GET", U+"/core/cells?outcome="+o, ta, "")
		if d := r.json(t)["detail"].(string); r.status != 400 || !strings.Contains(d, "landed, unchanged") || strings.Contains(d, "blocked") {
			t.Errorf("outcome %q: %d %s", o, r.status, r.body)
		}
	}
}
