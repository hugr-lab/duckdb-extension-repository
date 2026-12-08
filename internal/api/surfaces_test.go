package api_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0053 phase 4c: a follow's mode over the API. A PUT without a body, or without a mode, makes
// a new follow auto and keeps an existing one's; a body sets it; the answers show it; follow.set
// says the mode and the one before.
func TestFollowModeRoute(t *testing.T) {
	m := newMgmt(t)
	ta, carl := m.toks["tenant admin"], m.toks["channel adm"]
	const T = "/api/v1/tenants/acme"
	const F = T + "/channels/prod/follows/publisher:ci"
	if r := m.call(t, "POST", T+"/publishers", ta, `{"name":"ci"}`); r.status != 201 {
		t.Fatalf("a publisher: %d %s", r.status, r.body)
	}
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
	if r := m.call(t, "PUT", T+"/channels/staging/follows/publisher:ci", ta, `{"mode":"manual"}`); r.status != 200 || mode(r) != "manual" {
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

// Spec 0053 phase 4c: the developer kit's route. A publisher's signed publication into the
// catalogue is placed at once by the channels whose rules or follows take the publisher, as an
// upstream's arrivals are: an auto follow places it, a manual follow and a channel whose delay has
// not passed do not; the answer says where it is released. The same body again answers the build
// as it is. A grant on a channel alone does not reach the catalogue's route.
func TestCatalogueRoutePlaces(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	if r := m.call(t, "POST", T+"/publishers", ta, `{"name":"ci"}`); r.status != 201 {
		t.Fatalf("a publisher: %d %s", r.status, r.body)
	}
	ci := m.addKey(t, ta, "acme", "ci")
	if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "publisher:ci", []string{"publish"}, tenants.GrantOn{Package: "newext"}); err != nil {
		t.Fatal(err)
	}
	for c, body := range map[string]string{"prod": ``, "staging": `{"mode":"manual"}`} {
		if r := m.call(t, "PUT", T+"/channels/"+c+"/follows/publisher:ci", ta, body); r.status != 200 {
			t.Fatalf("%s follows the publisher: %d %s", c, r.status, r.body)
		}
	}
	q := "?version=1.0&platform=linux_amd64&visibility=public"
	file := built(t, "1.0", "newext_duckdb_cpp_init")
	placedIn := func(r resp) []string {
		t.Helper()
		var b struct {
			Placed []struct{ Channel, State string } `json:"placed"`
		}
		if err := json.Unmarshal(r.body, &b); err != nil {
			t.Fatalf("not a build: %s", r.body)
		}
		var out []string
		for _, p := range b.Placed {
			out = append(out, p.Channel+":"+p.State)
		}
		return out
	}
	r := m.upload(t, T+"/catalogue/extensions/newext/builds"+q, ci, file)
	if r.status != 201 || strings.Join(placedIn(r), ",") != "prod:active" || r.json(t)["publisher_id"] == nil {
		t.Fatalf("into the catalogue, placed by prod's auto follow only: %d %s", r.status, r.body)
	}
	rels := m.call(t, "GET", T+"/channels/prod/extensions/newext/releases", ta, "")
	if rels.status != 200 || !strings.Contains(string(rels.body), `"source":"publisher:ci"`) || !strings.Contains(string(rels.body), `"version":"1.0"`) {
		t.Fatalf("prod's release: %d %s", rels.status, rels.body)
	}
	if r := m.call(t, "GET", T+"/channels/staging/sources/newext", ta, ""); r.status != 200 || r.json(t)["mode"] != "follow" ||
		r.json(t)["current"] != nil {
		t.Fatalf("staging's manual follow takes the name, places no version: %d %s", r.status, r.body)
	}
	// the same body again: the build as it is
	if r := m.upload(t, T+"/catalogue/extensions/newext/builds"+q, ci, file); r.status != 200 || strings.Join(placedIn(r), ",") != "prod:active" {
		t.Fatalf("the same body again: %d %s", r.status, r.body)
	}
	// prod with a delay: 1.1 waits for it
	if r := m.call(t, "PUT", T+"/channels/prod/hold", ta, `{"hold":"1h"}`); r.status != 200 {
		t.Fatalf("prod's hold: %d %s", r.status, r.body)
	}
	r = m.upload(t, T+"/catalogue/extensions/newext/builds?version=1.1&platform=linux_amd64&visibility=public", ci,
		built(t, "1.1", "newext_duckdb_cpp_init"))
	if r.status != 201 || len(placedIn(r)) != 0 {
		t.Fatalf("1.1 within prod's delay: %d %s", r.status, r.body)
	}
	// a publish grant on a channel does not reach the catalogue's route
	if r := m.call(t, "POST", T+"/publishers", ta, `{"name":"chan-ci"}`); r.status != 201 {
		t.Fatalf("a publisher: %d %s", r.status, r.body)
	}
	chanCI := m.addKey(t, ta, "acme", "chan-ci")
	if _, err := m.env.adm.AddGrant(ctx, admin, "acme", "publisher:chan-ci", []string{"publish"}, tenants.GrantOn{Channel: "prod"}); err != nil {
		t.Fatal(err)
	}
	if r := m.upload(t, T+"/catalogue/extensions/other_ext/builds"+q, chanCI, built(t, "1.0", "other_ext_duckdb_cpp_init")); r.status != 404 {
		t.Fatalf("a channel's grant on the catalogue's route: %d %s", r.status, r.body)
	}
}

// Spec 0053 phase 4c: a passthrough channel created following an existing duckdb-core upstream
// (tenants.CreatePassthrough's route): its one follow is the upstream's, auto; the checks of the
// upstream refuse a private one, another kind, an unknown one; upstream is a passthrough channel's.
func TestPassthroughRoute(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	for _, u := range []string{
		`{"name":"core","kind":"duckdb-core","channel":"staging","visibility":"public","platforms":["linux_amd64"],"extensions":[{"name":"json"}]}`,
		`{"name":"shy","kind":"duckdb-core","channel":"staging","visibility":"private","platforms":["linux_amd64"],"extensions":[{"name":"icu"}]}`,
		`{"name":"comm","kind":"duckdb-community","channel":"staging","visibility":"public","platforms":["linux_amd64"],"extensions":[{"name":"h3"}]}`,
	} {
		if r := m.call(t, "POST", T+"/upstreams", ta, u); r.status != 201 {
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
}

// Spec 0053 phase 4c: the cells filter takes the outcomes a cell records (and not_asked); one no
// cell records any more is refused, naming them.
func TestCellsOutcomeFilter(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const U = "/api/v1/tenants/acme/upstreams"
	if r := m.call(t, "POST", U, ta, `{"name":"core","kind":"duckdb-core","channel":"staging","platforms":["linux_amd64"],"extensions":[{"name":"json"}]}`); r.status != 201 {
		t.Fatalf("an upstream: %d %s", r.status, r.body)
	}
	for _, o := range []string{"", "landed", "unchanged", "conflict", "missing", "rejected", "blocked", "failed", "not_asked"} {
		if r := m.call(t, "GET", U+"/core/cells?outcome="+o, ta, ""); r.status != 200 {
			t.Errorf("outcome %q: %d %s", o, r.status, r.body)
		}
	}
	for _, o := range []string{"released", "yanked", "retired", "held", "shadowed", "other_source", "would_land", "LANDED"} {
		r := m.call(t, "GET", U+"/core/cells?outcome="+o, ta, "")
		if r.status != 400 || !strings.Contains(r.json(t)["detail"].(string), "landed, unchanged") {
			t.Errorf("outcome %q: %d %s", o, r.status, r.body)
		}
	}
}
