package api_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/api"
	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// checkIDP is a fake token endpoint behind the tenants' poster.
type checkIDP struct {
	mu     sync.Mutex
	n      int
	status int
	body   string
}

func (i *checkIDP) PostFormDate(context.Context, string, url.Values) (int, []byte, time.Time, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.n++
	return i.status, []byte(i.body), time.Time{}, nil
}

func (i *checkIDP) answer(status int, body string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.status, i.body = status, body
}

func (i *checkIDP) requests() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.n
}

// listedHosts is egress.hosts: every host but rogue.example.
type listedHosts struct{}

func (listedHosts) HostAllowed(raw string) error {
	if u, err := url.Parse(raw); err != nil || u.Hostname() == "rogue.example" {
		return &egress.HostError{Host: "rogue.example"}
	}
	return nil
}

// withCredentials wires the server's credentials into a management API: the file's entry "src"
// (tenant acme, https://source.example/), the rows' token sources behind idp, and the service with
// egress.hosts (listedHosts) and the client key the API's keys service holds (none until a test sets
// m.keySvc.Client).
func withCredentials(idp *checkIDP, now func() time.Time) func(*api.Options) {
	return func(o *api.Options) {
		reg, err := credential.New([]config.Credential{{Name: "src", Prefixes: []string{"https://source.example/"},
			Kind: "token_file", TokenFile: "/run/secrets/token"}}, credential.Deps{})
		if err != nil {
			panic(err)
		}
		ks := o.Keys
		rows := &credential.Rows{Store: o.Store, Post: idp, Keys: ks, Now: now}
		o.Credentials = &credential.Service{Store: o.Store, Authz: o.Authz, Configured: reg, ClientKey: ks.ClientKeyConfigured,
			Hosts: listedHosts{}, Rows: rows}
		o.Upstreams.Credentials = &credential.Resolver{Configured: reg, Rows: rows}
	}
}

// clientKey makes the server's client key (upstreams.client_key) of the API's keys service, as a
// start opens it.
func (m *mgmt) clientKey(t *testing.T, file string) {
	t.Helper()
	if err := signer.GenerateKeyFile(filepath.Join(m.dir, file)); err != nil {
		t.Fatal(err)
	}
	m.keySvc.Client = keys.NewServerClientKey("file:" + file)
	if _, err := m.keySvc.OpenClientKey(ctx); err != nil {
		t.Fatal(err)
	}
}

// The server's credentials over HTTP (spec 0049, simplified by spec 0053 phase 5b-4): every route a
// server administrator's; a row written only with a client key, never with a file entry's name or
// the name client-key; the list of the file's entries and the rows; a row read back with its ETag, a
// file entry by its name; a change (If-Match, the name and the prefix fixed, no write when nothing
// changes); "check now"; a removal refused while an upstream names the row; the client key's public
// key; a host off egress.hosts answered 400 egress-host and audited; the ceiling; the server's
// events; and the tenant routes and the operator's list removed.
func TestCredentialRoutes(t *testing.T) {
	idp := &checkIDP{status: 200, body: `{"access_token":"tok","expires_in":600}`}
	var clock struct {
		sync.Mutex
		t time.Time
	}
	clock.t = time.Now()
	later := func() {
		clock.Lock()
		defer clock.Unlock()
		clock.t = clock.t.Add(time.Hour)
	}
	m := newMgmt(t, withCredentials(idp, func() time.Time {
		clock.Lock()
		defer clock.Unlock()
		return clock.t
	}))
	const C = "/api/v1/credentials"
	tom, root := m.toks["tenant admin"], m.toks["server admin"]
	call := func(want int, method, path, tok, body string, hdr ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body, hdr...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	body := `{"name":"enterest","token_url":"https://idp.example/oauth2/token","client_id":"client-1","scope":"install","prefix":"https://source.example/acme"}`

	// the tenant routes, the client keys' and the operator's list are gone
	for _, c := range [][3]string{{"GET", "/api/v1/tenants/acme/client-keys", tom}, {"POST", "/api/v1/tenants/acme/client-keys", root},
		{"GET", "/api/v1/tenants/acme/credentials", tom}, {"POST", "/api/v1/tenants/acme/credentials", tom},
		{"GET", "/api/v1/tenants/acme/credentials/enterest", root}, {"POST", "/api/v1/tenants/acme/credentials/enterest/check", tom},
		{"GET", "/api/v1/tenant-credentials", root}} {
		b := ""
		if c[0] == "POST" && !strings.HasSuffix(c[1], "/check") {
			b = body
		}
		if r := m.call(t, c[0], c[1], c[2], b); r.status != 404 {
			t.Errorf("%s %s: %d, want 404 (removed)", c[0], c[1], r.status)
		}
	}

	// without a client key no row is written, and the client key's route says why
	if r := call(400, "POST", C, root, body); !strings.Contains(string(r.body), "upstreams.client_key") {
		t.Fatalf("without a client key: %s", r.body)
	}
	if r := call(404, "GET", C+"/client-key", root, ""); !strings.Contains(string(r.body), "upstreams.client_key") {
		t.Fatalf("the client key without one: %s", r.body)
	}
	m.clientKey(t, "client.pem")
	ck := call(200, "GET", C+"/client-key", root, "").json(t)
	pemText, _ := ck["public_key"].(string)
	if blk, rest := pem.Decode([]byte(pemText)); blk == nil || blk.Type != "PUBLIC KEY" || len(rest) != 0 || !strings.HasPrefix(pemText, "-----BEGIN") ||
		ck["fingerprint"] != mustOpened(t, m.keySvc).Fingerprint || ck["protection"] != "file" || len(ck) != 3 {
		t.Fatalf("the client key: %v", ck)
	}
	if strings.Contains(pemText+ck["fingerprint"].(string), "client.pem") {
		t.Fatal("the client key's answer names its reference")
	}
	call(405, "PUT", C+"/client-key", root, body, "If-Match", "*")

	// every route is a server administrator's
	for who, tok := range map[string]string{"a tenant administrator": tom, "a channel administrator": m.toks["channel adm"],
		"an installer": m.toks["install"], "a server token without a role": m.toks["server user"]} {
		for _, c := range [][2]string{{"GET", C}, {"POST", C}, {"GET", C + "/client-key"}, {"GET", C + "/src"}, {"POST", C + "/src/check"}} {
			b := ""
			if c[0] == "POST" && c[1] == C {
				b = body
			}
			if r := m.call(t, c[0], c[1], tok, b); r.status != 404 {
				t.Errorf("%s: %s %s: %d %s", who, c[0], c[1], r.status, r.body)
			}
		}
	}
	call(401, "POST", C, "", body)
	call(401, "POST", C, m.toks["stale server"], body) // a fresh token

	// the grammar and the name space
	for name, bad := range map[string]string{
		"an unknown member":      strings.Replace(body, `"scope"`, `"key_id":"x","scope"`, 1),
		"an assertion audience":  strings.Replace(body, `"scope"`, `"assertion_audience":"x","scope"`, 1),
		"a secret":               strings.Replace(body, `"scope"`, `"client_secret":"x","scope"`, 1),
		"a signer reference":     strings.Replace(body, `"scope"`, `"signer_ref":"file:client.pem","scope"`, 1),
		"tenants":                strings.Replace(body, `"scope"`, `"tenants":["acme"],"scope"`, 1),
		"a query in token_url":   strings.Replace(body, `/oauth2/token"`, `/oauth2/token?x=1"`, 1),
		"an http token_url":      strings.Replace(body, `https://idp`, `http://idp`, 1),
		"no client id":           strings.Replace(body, `"client-1"`, `""`, 1),
		"a name of another case": strings.Replace(body, `"enterest"`, `"Enterest"`, 1),
		"the old tenant: form":   strings.Replace(body, `"enterest"`, `"tenant:enterest"`, 1),
		"the client key's route": strings.Replace(body, `"enterest"`, `"client-key"`, 1),
		"not JSON":               `{`,
	} {
		if r := m.call(t, "POST", C, root, bad); r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	if r := call(409, "POST", C, root, strings.Replace(body, `"enterest"`, `"src"`, 1)); !strings.Contains(string(r.body), "configuration file") {
		t.Fatalf("a file entry's name: %s", r.body)
	}
	r := call(201, "POST", C, root, body)
	c := r.json(t)
	if c["name"] != "enterest" || c["origin"] != "row" || c["kind"] != "client_credentials" || c["token_url"] != "https://idp.example/oauth2/token" ||
		c["client_id"] != "client-1" || c["scope"] != "install" || c["audience"] != nil || c["prefix"] != "https://source.example/acme" ||
		c["allow_public"] != false || len(c["used_by"].([]any)) != 0 || c["created_at"] == "" || c["etag"] != `"v1"` ||
		r.header.Get("ETag") != `"v1"` || r.header.Get("Location") != C+"/enterest" {
		t.Fatalf("the added row: %s (ETag %s, Location %s)", r.body, r.header.Get("ETag"), r.header.Get("Location"))
	}
	for _, secret := range []string{"client.pem", "signer_ref", "secret", "access_token", "public_key", "key_id"} {
		if strings.Contains(string(r.body), secret) {
			t.Errorf("a row's answer holds %q: %s", secret, r.body)
		}
	}
	call(409, "POST", C, root, body) // the name is taken
	call(201, "POST", C, root, strings.Replace(strings.Replace(body, `"enterest"`, `"second"`, 1), `"scope"`, `"allow_public":true,"scope"`, 1))

	// the list: the file's entries and the rows, by name
	cs := call(200, "GET", C, root, "").json(t)["credentials"].([]any)
	if len(cs) != 3 {
		t.Fatalf("the list: %v", cs)
	}
	for i, want := range [][3]any{{"enterest", "row", false}, {"second", "row", true}, {"src", "file", false}} {
		e := cs[i].(map[string]any)
		if e["name"] != want[0] || e["origin"] != want[1] || e["allow_public"] != want[2] {
			t.Errorf("the list's %d: %v", i, e)
		}
	}
	// spec 0053 phase 5b-6: a file entry names no tenants
	if src := cs[2].(map[string]any); src["kind"] != "token_file" || src["etag"] != nil || src["tenants"] != nil || len(src["prefixes"].([]any)) != 1 ||
		strings.Contains(string(call(200, "GET", C, root, "").body), "/run/secrets") {
		t.Errorf("the file's entry: %v", src)
	}

	// read back: a row with its ETag, a file entry by its name
	one := C + "/enterest"
	if got := call(200, "GET", one, root, ""); got.header.Get("ETag") != `"v1"` || got.json(t)["name"] != "enterest" || got.json(t)["origin"] != "row" {
		t.Errorf("a row read: %s", got.body)
	}
	if got := call(200, "GET", C+"/src", root, ""); strings.HasPrefix(got.header.Get("ETag"), `"v`) || got.json(t)["origin"] != "file" ||
		strings.Contains(string(got.body), "/run/secrets") {
		t.Errorf("a file entry read (no version to match): %s %v", got.body, got.header)
	}
	call(404, "GET", C+"/nosuch", root, "")
	call(401, "GET", one, "", "")

	// a change: If-Match, every member stated, the name and the prefix fixed
	put := `{"token_url":"https://idp.example/v2/token","client_id":"client-2","audience":"aud","prefix":"https://source.example/acme"}`
	call(428, "PUT", one, root, put)
	call(412, "PUT", one, root, put, "If-Match", `"v9"`)
	if r := m.call(t, "PUT", one, tom, put, "If-Match", "*"); r.status != 404 {
		t.Errorf("a tenant administrator changes a row: %d", r.status)
	}
	for name, bad := range map[string]string{
		"another prefix":    strings.Replace(put, `/acme"`, `/beta"`, 1),
		"no prefix":         strings.Replace(put, `,"prefix":"https://source.example/acme"`, ``, 1),
		"another name":      strings.Replace(put, `{`, `{"name":"renamed",`, 1),
		"an unknown member": strings.Replace(put, `{`, `{"kind":"client_credentials",`, 1),
		"a fragment":        strings.Replace(put, `/v2/token"`, `/v2/token#x"`, 1),
	} {
		if r := m.call(t, "PUT", one, root, bad, "If-Match", `"v1"`); r.status != 400 {
			t.Errorf("a change with %s: %d %s", name, r.status, r.body)
		}
	}
	call(404, "PUT", C+"/nosuch", root, put, "If-Match", "*")
	call(409, "PUT", C+"/src", root, put, "If-Match", "*")
	ch := call(200, "PUT", one, root, strings.Replace(put, `{`, `{"name":"enterest",`, 1), "If-Match", `"v1"`)
	if j := ch.json(t); j["token_url"] != "https://idp.example/v2/token" || j["client_id"] != "client-2" || j["scope"] != nil || j["audience"] != "aud" ||
		j["allow_public"] != false || j["etag"] != `"v2"` || ch.header.Get("ETag") != `"v2"` {
		t.Fatalf("changed: %s", ch.body)
	}
	call(412, "PUT", one, root, put, "If-Match", `"v1"`)
	// the same members again: nothing is written
	if same := call(200, "PUT", one, root, put, "If-Match", `"v2"`); same.header.Get("ETag") != `"v2"` {
		t.Fatalf("a change of nothing: %s", same.header.Get("ETag"))
	}
	call(200, "PUT", one, root, strings.Replace(put, `{`, `{"allow_public":true,`, 1), "If-Match", `"v2"`)

	// check now: the outcome is the answer, 200 whatever it is
	check := one + "/check"
	call(401, "POST", check, "", "")
	call(404, "POST", C+"/nosuch/check", root, "")
	call(409, "POST", C+"/src/check", root, "")
	first := call(200, "POST", check, root, "").json(t)
	asked, _ := first["checked_at"].(string)
	if _, err := time.Parse(time.RFC3339, asked); err != nil || len(first) != 2 || first["outcome"] != "ok" || idp.requests() != 1 {
		t.Fatalf("a check that brought a token: %v", first)
	}
	// again at once: the endpoint was asked a moment ago, so the answer is that request's, and says so
	if again := call(200, "POST", check, root, "").json(t); again["outcome"] != "ok" || again["checked_at"] != asked ||
		again["retry_after_seconds"] != float64(30) || idp.requests() != 1 {
		t.Fatalf("a second check at once: %v after %d requests", again, idp.requests())
	}
	idp.answer(401, `{"error":"invalid_client","error_description":"the endpoint's own words"}`)
	later()
	refused := call(200, "POST", check, root, "").json(t)
	if refused["outcome"] != "client" || refused["status"] != float64(401) || refused["error"] != "invalid_client" || refused["checked_at"] == asked ||
		len(refused) != 4 || strings.Contains(string(call(200, "POST", check, root, "").body), "own words") {
		t.Fatalf("a refused client: %v", refused)
	}
	// the client key gone from the configuration: the outcome key, missing
	was := m.keySvc.Client
	m.keySvc.Client = nil
	later()
	if nokey := call(200, "POST", check, root, "").json(t); nokey["outcome"] != "key" || nokey["key_state"] != "missing" {
		t.Fatalf("a check without the client key: %v", nokey)
	}
	m.keySvc.Client = was

	// a host off egress.hosts: 400 egress-host naming it, at an add and at a change, nothing stored
	for name, bad := range map[string]string{
		"token_url": strings.Replace(strings.Replace(body, "idp.example", "rogue.example", 1), `"enterest"`, `"rogue"`, 1),
		"prefix":    strings.Replace(strings.Replace(body, "source.example", "rogue.example", 1), `"enterest"`, `"rogue"`, 1),
	} {
		r := m.call(t, "POST", C, root, bad)
		if j := r.json(t); r.status != 400 || j["type"] != "urn:kista:problem:egress-host" || j["host"] != "rogue.example" {
			t.Fatalf("%s off egress.hosts: %d %s", name, r.status, r.body)
		}
	}
	if r := m.call(t, "PUT", one, root, strings.Replace(put, "idp.example", "rogue.example", 1), "If-Match", "*"); r.status != 400 ||
		r.json(t)["type"] != "urn:kista:problem:egress-host" {
		t.Fatalf("a change to a host off egress.hosts: %d %s", r.status, r.body)
	}
	call(404, "GET", C+"/rogue", root, "")

	// upstreams name the row: read back as used_by (spec 0053 phase 5b-6: the server's upstreams, by
	// name), and the removal is refused naming them
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		for _, u := range []store.Upstream{{Name: "quiet"}, {Name: "mirror"}, {Name: "theirs"}} {
			u.Kind, u.Prefix, u.Mode, u.Visibility, u.State, u.CreatedBy, u.Credential = store.UpstreamRepo, "https://source.example/acme/"+u.Name,
				store.ModeMirror, store.Private, store.UpstreamActive, "os:1:t", "enterest"
			if err := tx.InsertUpstream(ctx, &u); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if used, _ := json.Marshal(call(200, "GET", one, root, "").json(t)["used_by"]); string(used) !=
		`[{"upstream":"mirror"},{"upstream":"quiet"},{"upstream":"theirs"}]` {
		t.Fatalf("used_by: %s", used)
	}
	if listed, _ := json.Marshal(call(200, "GET", C, root, "").json(t)["credentials"].([]any)[0].(map[string]any)["used_by"]); !strings.Contains(string(listed), "theirs") {
		t.Fatalf("the list's used_by: %s", listed)
	}
	call(428, "DELETE", one, root, "")
	if r := call(409, "DELETE", one, root, "", "If-Match", "*"); !strings.Contains(string(r.body), "the upstreams mirror, quiet, theirs name the credential") {
		t.Fatalf("a removal while in use: %s", r.body)
	}

	// the ceiling, the server's: 400, as every ceiling's
	ceilings := store.CurrentCeilings()
	ceil := ceilings
	ceil.Credentials = 2
	store.SetCeilings(ceil)
	t.Cleanup(func() { store.SetCeilings(ceilings) })
	if r := call(400, "POST", C, root, strings.Replace(body, `"enterest"`, `"third"`, 1)); !strings.Contains(string(r.body), "at most 2 credential rows") {
		t.Fatalf("over the ceiling: %s", r.body)
	}
	store.SetCeilings(ceilings)

	// removal, once no upstream names it; a file entry is the file's
	if err := store.ExecRaw(ctx, m.st, "UPDATE upstreams SET credential = NULL WHERE credential = 'enterest'"); err != nil {
		t.Fatal(err)
	}
	if r := m.call(t, "DELETE", one, tom, "", "If-Match", "*"); r.status != 404 {
		t.Errorf("a tenant administrator removes a row: %d", r.status)
	}
	call(409, "DELETE", C+"/src", root, "", "If-Match", "*")
	call(412, "DELETE", one, root, "", "If-Match", `"v1"`)
	call(204, "DELETE", one, root, "", "If-Match", `"v3"`)
	call(404, "GET", one, root, "")
	call(404, "DELETE", one, root, "", "If-Match", "*")
	call(204, "DELETE", C+"/second", root, "", "If-Match", "*")
	if cs := call(200, "GET", C, root, "").json(t)["credentials"].([]any); len(cs) != 1 || cs[0].(map[string]any)["name"] != "src" {
		t.Fatalf("the list after the removals: %v", cs)
	}

	// the events: the server's, with their members; a check and a token request are none; no tenant's
	m.events.Close(ctx)
	evs := string(call(200, "GET", "/api/v1/events?kind=credential.add,credential.change,credential.remove", root, "").body)
	if strings.Count(evs, `"kind":"credential.add"`) != 2 || strings.Count(evs, `"kind":"credential.change"`) != 2 ||
		strings.Count(evs, `"kind":"credential.remove"`) != 2 || !strings.Contains(evs, `"subject":"credential:enterest"`) ||
		!strings.Contains(evs, `"changed":["token_url","client_id","scope","audience"]`) || !strings.Contains(evs, `"changed":["allow_public"]`) ||
		strings.Contains(evs, `"key"`) || strings.Contains(evs, `"fingerprint"`) {
		t.Errorf("the server's events: %s", evs)
	}
	if tenantEvs := call(200, "GET", "/api/v1/tenants/acme/events?kind=credential.add", tom, "").json(t)["events"].([]any); len(tenantEvs) != 0 {
		t.Errorf("a tenant's events hold a row's: %v", tenantEvs)
	}
	kinds := string(call(200, "GET", "/api/v1/event-kinds", "", "").body)
	for _, want := range []string{`"kind":"credential.add"`, `"kind":"credential.change"`, `"kind":"credential.remove"`, `credential:\u003cname\u003e`} {
		if !strings.Contains(kinds, want) {
			t.Errorf("event-kinds without %s", want)
		}
	}
	if strings.Contains(kinds, `"kind":"client_key.`) || !strings.Contains(kinds, `"client_key"`) { // server.start's member names the key
		t.Error("event-kinds still names client_key.*, or server.start has no client_key")
	}
	call(400, "GET", "/api/v1/events?kind=client_key.add", root, "")
	refusals, err := m.st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "authz.refused", Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	hosts := 0
	for _, e := range refusals {
		var d struct {
			Reason, Host string
			Count        int
		}
		_ = json.Unmarshal([]byte(e.Data), &d)
		if d.Reason == "egress-host" && d.Host == "rogue.example" {
			hosts += max(d.Count, 1)
		}
	}
	if hosts != 3 {
		t.Errorf("egress-host refusals audited at the server: %d, want 3: %+v", hosts, refusals)
	}
}

// Spec 0053 phase 5b-6: an upstream is the server's, so a credential row is named by a server
// administrator's upstream write, an add or a change, as a file entry is (the interim of 5b-4, P20,
// is gone: no tenant names one); the tenant's routes are 404 whoever asks, and a row an upstream names
// is not removed.
func TestCredentialRowNamedByServer(t *testing.T) {
	idp := &checkIDP{status: 200, body: `{"access_token":"tok","expires_in":600}`}
	m := newMgmt(t, withCredentials(idp, nil))
	m.clientKey(t, "client.pem")
	tom, root := m.toks["tenant admin"], m.toks["server admin"]
	const U = "/api/v1/upstreams"
	if r := m.call(t, "POST", "/api/v1/credentials", root,
		`{"name":"enterest","token_url":"https://idp.example/oauth2/token","client_id":"c","prefix":"https://source.example/acme"}`); r.status != 201 {
		t.Fatalf("the row: %d %s", r.status, r.body)
	}
	u := store.Upstream{Name: "mirror", Kind: store.UpstreamRepo, Prefix: "https://source.example/acme/mirror",
		Mode: store.ModeMirror, Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t"}
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) }); err != nil {
		t.Fatal(err)
	}
	set := func(path, tok, cred string) resp {
		t.Helper()
		return m.call(t, "POST", path+"/mirror/credential", tok, `{"credential":"`+cred+`"}`, "If-Match", "*")
	}
	// a tenant's administrator reaches no upstream: the server's routes refuse it, its tenant's are gone
	if r := set(U, tom, "enterest"); r.status != 404 {
		t.Fatalf("a tenant administrator names a row: %d %s", r.status, r.body)
	}
	if r := set("/api/v1/tenants/acme/upstreams", tom, "enterest"); r.status != 404 {
		t.Fatalf("the tenant's route: %d %s", r.status, r.body)
	}
	// a server administrator names the row and the file's entry; an unknown name is not one it may use
	if r := set(U, root, "nosuch"); r.status != 400 || !strings.Contains(string(r.body), "credential nosuch is not one this upstream may use") {
		t.Fatalf("an unknown name: %d %s", r.status, r.body)
	}
	if r := set(U, root, "src"); r.status != 200 || r.json(t)["credential"] != "src" {
		t.Fatalf("the file's entry: %d %s", r.status, r.body)
	}
	if r := set(U, root, "enterest"); r.status != 200 || r.json(t)["credential"] != "enterest" {
		t.Fatalf("the row: %d %s", r.status, r.body)
	}
	// an add naming the row passes the credential's check (its source is not reachable here: refused
	// at its .well-known read)
	if r := m.call(t, "POST", U, root, `{"name":"new","kind":"repository","prefix":"https://source.example/acme/new","keys":["sha256:`+
		strings.Repeat("a", 64)+`"],"platforms":["linux_amd64"],"credential":"enterest"}`); r.status != 400 ||
		strings.Contains(string(r.body), "not one this upstream may use") {
		t.Fatalf("an upstream added naming the row: %d %s", r.status, r.body)
	}
	if r := m.call(t, "DELETE", "/api/v1/credentials/enterest", root, "", "If-Match", "*"); r.status != 409 {
		t.Fatalf("a row an upstream names removed: %d %s", r.status, r.body)
	}
	if r := set(U, root, ""); r.status != 200 {
		t.Fatalf("cleared: %d %s", r.status, r.body)
	}
}

// The requests the docs give for the API journey (upstreams.md, "Credential rows"), sent as written:
// the client key's public key, the row, the check, a change with If-Match. A write without
// Content-Type: application/json, which is what curl -d alone sends, is 415.
func TestCredentialJourneyAsDocumented(t *testing.T) {
	idp := &checkIDP{status: 200, body: `{"access_token":"tok","expires_in":600}`}
	m := newMgmt(t, withCredentials(idp, nil))
	m.clientKey(t, "client.pem")
	root := m.toks["server admin"]
	call := func(want int, method, path, tok, body string, hdr ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body, hdr...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	const C = "/api/v1/credentials"
	// curl … $API/credentials/client-key | jq -r .public_key
	if pk, _ := call(200, "GET", C+"/client-key", root, "").json(t)["public_key"].(string); !strings.HasPrefix(pk, "-----BEGIN PUBLIC KEY-----\n") {
		t.Fatalf("the public key: %q", pk)
	}
	add := `{
  "name": "enterest",
  "token_url": "https://enterest.example/oauth2/token",
  "client_id": "sa-0b6f...",
  "prefix": "https://enterest.example/acme"
}`
	call(415, "POST", C, root, add, "Content-Type", "application/x-www-form-urlencoded")
	c := call(201, "POST", C, root, add)
	if c.header.Get("ETag") != `"v1"` {
		t.Fatalf("the row's ETag: %s", c.header.Get("ETag"))
	}
	if res := call(200, "POST", C+"/enterest/check", root, "").json(t); res["outcome"] != "ok" || res["checked_at"] == nil {
		t.Fatalf("the check: %v", res)
	}
	change := `{
  "token_url": "https://enterest.example/oauth2/token", "client_id": "sa-0b6f...",
  "prefix": "https://enterest.example/acme", "allow_public": true}`
	call(415, "PUT", C+"/enterest", root, change, "If-Match", `"v1"`, "Content-Type", "application/x-www-form-urlencoded")
	if changed := call(200, "PUT", C+"/enterest", root, change, "If-Match", `"v1"`).json(t); changed["allow_public"] != true {
		t.Fatalf("changed: %v", changed)
	}
}

// mustOpened is the keys service's client key, opened.
func mustOpened(t *testing.T, ks *keys.Service) keys.ClientKey {
	t.Helper()
	k, ok := ks.Client.Opened()
	if !ok {
		t.Fatal("the client key is not opened")
	}
	return k
}
