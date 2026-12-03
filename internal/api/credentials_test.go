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
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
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

// listedHosts is egress.hosts: every host but rogue.example.
type listedHosts struct{}

func (listedHosts) HostAllowed(raw string) error {
	if u, err := url.Parse(raw); err != nil || u.Hostname() == "rogue.example" {
		return &egress.HostError{Host: "rogue.example"}
	}
	return nil
}

// A tenant's credentials over HTTP (spec 0049): the six routes by role, with If-Match and unknown
// members refused; what is read back; "check now"; the key that names its credentials and is not
// retired while one does; a removal refused while an upstream names the credential; a host off
// egress.hosts answered 400 egress-host and audited; and the server administrators' list.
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
	m := newMgmt(t, func(o *api.Options) {
		tc := &credential.Tenants{Store: o.Store, Post: idp, Keys: o.Keys, Now: func() time.Time {
			clock.Lock()
			defer clock.Unlock()
			return clock.t
		}}
		o.Credentials = &credential.Service{Store: o.Store, Authz: o.Authz, Tenants: tc, Hosts: listedHosts{}}
		o.Upstreams.Credentials = &credential.Resolver{Tenants: tc}
	})
	const T = "/api/v1/tenants/acme"
	tom, carl, root := m.toks["tenant admin"], m.toks["channel adm"], m.toks["server admin"]
	call := func(want int, method, path, tok, body string, hdr ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body, hdr...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	call(201, "POST", T+"/grants", tom, `{"principal":"subject:corp|aud","verbs":["audit"]}`)
	aud := m.keys.sign(t, idpURL, map[string]any{"sub": "aud", "aud": publicURL + "/acme"})
	for _, f := range []string{"client.pem", "client2.pem"} {
		if err := signer.GenerateKeyFile(filepath.Join(m.dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	body := `{"name":"enterest","token_url":"https://idp.example/oauth2/token","client_id":"client-1","scope":"install","prefix":"https://source.example/acme"}`

	// a tenant without a client key adds nothing, and reads why
	if r := call(400, "POST", T+"/credentials", tom, body); !strings.Contains(string(r.body), "no live client key") {
		t.Fatalf("without a key: %s", r.body)
	}
	key := call(201, "POST", T+"/client-keys", root, `{"signer_ref":"file:client.pem"}`).json(t)
	if cs := call(200, "GET", T+"/credentials", tom, "").json(t)["credentials"].([]any); len(cs) != 0 {
		t.Fatalf("credentials before any: %v", cs)
	}

	// writing: the tenant's administrators and server administrators; a management route
	for who, tok := range map[string]string{"a channel administrator": carl, "an auditor": aud, "an installer": m.toks["install"],
		"a licence manager": m.toks["server licence mgr"], "a server token without a role": m.toks["server user"]} {
		if r := m.call(t, "POST", T+"/credentials", tok, body); r.status != 404 {
			t.Errorf("%s adds a credential: %d %s", who, r.status, r.body)
		}
	}
	call(401, "POST", T+"/credentials", "", body)
	call(401, "POST", T+"/credentials", m.toks["other admin"], body)
	call(401, "POST", T+"/credentials", m.toks["stale admin"], body) // a fresh token
	for name, bad := range map[string]string{
		"an unknown member":      strings.Replace(body, `"scope"`, `"allow_public":true,"scope"`, 1),
		"an assertion audience":  strings.Replace(body, `"scope"`, `"assertion_audience":"x","scope"`, 1),
		"a secret":               strings.Replace(body, `"scope"`, `"client_secret":"x","scope"`, 1),
		"a signer reference":     strings.Replace(body, `"scope"`, `"signer_ref":"file:client.pem","scope"`, 1),
		"a query in token_url":   strings.Replace(body, `/oauth2/token"`, `/oauth2/token?x=1"`, 1),
		"an http token_url":      strings.Replace(body, `https://idp`, `http://idp`, 1),
		"no client id":           strings.Replace(body, `"client-1"`, `""`, 1),
		"a name of another case": strings.Replace(body, `"enterest"`, `"Enterest"`, 1),
		"another tenant's key":   strings.Replace(body, `"scope"`, `"key_id":"00000000-0000-0000-0000-000000000000","scope"`, 1),
		"not JSON":               `{`,
	} {
		if r := m.call(t, "POST", T+"/credentials", tom, bad); r.status != 400 {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	r := call(201, "POST", T+"/credentials", tom, body)
	c := r.json(t)
	pemText, _ := c["public_key"].(string)
	if blk, rest := pem.Decode([]byte(pemText)); blk == nil || blk.Type != "PUBLIC KEY" || len(rest) != 0 || pemText != key["public_key"] {
		t.Fatalf("the credential's public key is its key's PEM block: %q", pemText)
	}
	if c["name"] != "enterest" || c["token_url"] != "https://idp.example/oauth2/token" || c["client_id"] != "client-1" || c["scope"] != "install" ||
		c["audience"] != nil || c["prefix"] != "https://source.example/acme" || c["key_id"] != key["id"] || c["fingerprint"] != key["fingerprint"] ||
		len(c["used_by"].([]any)) != 0 || c["created_at"] == "" || c["etag"] != `"v1"` || r.header.Get("ETag") != `"v1"` ||
		r.header.Get("Location") != T+"/credentials/enterest" {
		t.Fatalf("the added credential: %s (ETag %s, Location %s)", r.body, r.header.Get("ETag"), r.header.Get("Location"))
	}
	for _, secret := range []string{"client.pem", "signer_ref", "secret", "access_token"} {
		if strings.Contains(string(r.body), secret) {
			t.Errorf("a credential's answer holds %q: %s", secret, r.body)
		}
	}
	call(409, "POST", T+"/credentials", tom, body) // the name is taken
	call(201, "POST", "/api/v1/tenants/acme/credentials", root, strings.Replace(body, `"enterest"`, `"second"`, 1))

	// reading: the tenant's administrators and auditors
	one := T + "/credentials/enterest"
	for who, tok := range map[string]string{"a tenant administrator": tom, "an auditor": aud, "a server administrator": root} {
		got := call(200, "GET", one, tok, "")
		if j := got.json(t); j["name"] != "enterest" || j["fingerprint"] != key["fingerprint"] || j["public_key"] != pemText || got.header.Get("ETag") != `"v1"` {
			t.Errorf("%s reads: %s", who, got.body)
		}
		if cs := call(200, "GET", T+"/credentials", tok, "").json(t)["credentials"].([]any); len(cs) != 2 || cs[0].(map[string]any)["name"] != "enterest" {
			t.Errorf("%s lists: %v", who, cs)
		}
	}
	for who, tok := range map[string]string{"a channel administrator": carl, "an installer": m.toks["install"], "a principal without grants": m.toks["no grants"],
		"a licence manager": m.toks["server licence mgr"]} {
		for _, path := range []string{one, T + "/credentials"} {
			if r := m.call(t, "GET", path, tok, ""); r.status != 404 {
				t.Errorf("%s reads %s: %d", who, path, r.status)
			}
		}
	}
	call(401, "GET", one, "", "")
	call(401, "GET", one, m.toks["stale admin"], "")
	call(404, "GET", T+"/credentials/nosuch", tom, "")
	call(404, "GET", "/api/v1/tenants/other/credentials/enterest", root, "") // tenant:<name> carries no tenant: another tenant has none
	if cs := call(200, "GET", "/api/v1/tenants/other/credentials", m.toks["other admin"], "").json(t)["credentials"].([]any); len(cs) != 0 {
		t.Errorf("another tenant sees the credentials: %v", cs)
	}
	p1 := call(200, "GET", T+"/credentials?limit=1", tom, "").json(t)
	if next, _ := p1["next"].(string); next == "" || len(p1["credentials"].([]any)) != 1 {
		t.Fatalf("the first page: %v", p1)
	} else if p2 := call(200, "GET", T+"/credentials?limit=1&cursor="+next, tom, "").json(t); p2["credentials"].([]any)[0].(map[string]any)["name"] != "second" || p2["next"] != nil {
		t.Fatalf("the second page: %v", p2)
	}

	// the key lists the credentials that name it, and is not retired while one does
	ks := call(200, "GET", T+"/client-keys", aud, "").json(t)["client_keys"].([]any)
	if names, _ := json.Marshal(ks[0].(map[string]any)["credentials"]); string(names) != `["enterest","second"]` {
		t.Fatalf("the key's credentials: %s", names)
	}
	retire := T + "/client-keys/" + key["id"].(string) + "/retire"
	if r := call(409, "POST", retire, tom, "", "If-Match", "*"); !strings.Contains(string(r.body), "the credentials enterest, second") {
		t.Fatalf("retiring a named key: %s", r.body)
	}

	// a change: If-Match, every member stated, the name and the prefix fixed
	put := `{"token_url":"https://idp.example/v2/token","client_id":"client-2","audience":"aud","prefix":"https://source.example/acme"}`
	call(428, "PUT", one, tom, put)
	call(412, "PUT", one, tom, put, "If-Match", `"v9"`)
	for who, tok := range map[string]string{"an auditor": aud, "a channel administrator": carl} {
		if r := m.call(t, "PUT", one, tok, put, "If-Match", "*"); r.status != 404 {
			t.Errorf("%s changes a credential: %d", who, r.status)
		}
	}
	for name, bad := range map[string]string{
		"another prefix":    strings.Replace(put, `/acme"`, `/beta"`, 1),
		"no prefix":         strings.Replace(put, `,"prefix":"https://source.example/acme"`, ``, 1),
		"another name":      strings.Replace(put, `{`, `{"name":"renamed",`, 1),
		"an unknown member": strings.Replace(put, `{`, `{"kind":"client_credentials",`, 1),
		"a fragment":        strings.Replace(put, `/v2/token"`, `/v2/token#x"`, 1),
	} {
		if r := m.call(t, "PUT", one, tom, bad, "If-Match", `"v1"`); r.status != 400 {
			t.Errorf("a change with %s: %d %s", name, r.status, r.body)
		}
	}
	call(404, "PUT", T+"/credentials/nosuch", tom, put, "If-Match", "*")
	ch := call(200, "PUT", one, tom, strings.Replace(put, `{`, `{"name":"enterest",`, 1), "If-Match", `"v1"`)
	if j := ch.json(t); j["token_url"] != "https://idp.example/v2/token" || j["client_id"] != "client-2" || j["scope"] != nil || j["audience"] != "aud" ||
		j["etag"] != `"v2"` || ch.header.Get("ETag") != `"v2"` || j["key_id"] != key["id"] {
		t.Fatalf("changed: %s", ch.body)
	}
	call(412, "PUT", one, tom, put, "If-Match", `"v1"`)

	// check now: the tenant's administrators; the outcome is the answer, 200 whatever it is
	check := one + "/check"
	for who, tok := range map[string]string{"an auditor": aud, "a channel administrator": carl} {
		if r := m.call(t, "POST", check, tok, ""); r.status != 404 {
			t.Errorf("%s checks a credential: %d", who, r.status)
		}
	}
	call(401, "POST", check, "", "")
	call(404, "POST", T+"/credentials/nosuch/check", tom, "")
	first := call(200, "POST", check, tom, "").json(t)
	asked, _ := first["checked_at"].(string)
	if _, err := time.Parse(time.RFC3339, asked); err != nil || len(first) != 2 || first["outcome"] != "ok" {
		t.Fatalf("a check that brought a token: %v", first)
	}
	// again at once: the endpoint was asked a moment ago, so the answer is that request's, and says so
	if again := call(200, "POST", check, tom, "").json(t); again["outcome"] != "ok" || again["checked_at"] != asked ||
		again["retry_after_seconds"] != float64(30) || idp.n != 1 {
		t.Fatalf("a second check at once: %v after %d requests", again, idp.n)
	}
	idp.answer(401, `{"error":"invalid_client","error_description":"the endpoint's own words"}`)
	later()
	wasRefused := call(200, "POST", check, tom, "").json(t)
	if wasRefused["outcome"] != "client" || wasRefused["status"] != float64(401) || wasRefused["error"] != "invalid_client" || wasRefused["checked_at"] == asked ||
		len(wasRefused) != 4 {
		t.Fatalf("a wasRefused client: %v", wasRefused)
	}
	if again := call(200, "POST", check, root, "").json(t); again["outcome"] != "client" || again["checked_at"] != wasRefused["checked_at"] ||
		again["retry_after_seconds"] != float64(30) || len(again) != 5 || idp.n != 2 {
		t.Fatalf("a second check within the back-off asks nothing: %v after %d requests", again, idp.n)
	}
	// the save, fail, correct, save of a form: the check after the correction is still the old request's,
	// and says how long until the corrected credential is tried
	fixed := call(200, "PUT", one, tom, strings.Replace(put, "client-2", "client-3", 1), "If-Match", `"v2"`)
	if again := call(200, "POST", check, tom, "").json(t); again["outcome"] != "client" || again["retry_after_seconds"] == nil || idp.n != 2 {
		t.Fatalf("a check after a correction: %v", again)
	}
	call(200, "PUT", one, tom, put, "If-Match", fixed.header.Get("ETag"))

	// a host off egress.hosts: 400 egress-host naming it, at an add and at a change, nothing stored
	for name, bad := range map[string]string{
		"token_url": strings.Replace(strings.Replace(body, "idp.example", "rogue.example", 1), `"enterest"`, `"rogue"`, 1),
		"prefix":    strings.Replace(strings.Replace(body, "source.example", "rogue.example", 1), `"enterest"`, `"rogue"`, 1),
	} {
		r := m.call(t, "POST", T+"/credentials", tom, bad)
		if j := r.json(t); r.status != 400 || j["type"] != "urn:kista:problem:egress-host" || j["host"] != "rogue.example" {
			t.Fatalf("%s off egress.hosts: %d %s", name, r.status, r.body)
		}
	}
	if r := m.call(t, "PUT", one, tom, strings.Replace(put, "idp.example", "rogue.example", 1), "If-Match", "*"); r.status != 400 ||
		r.json(t)["type"] != "urn:kista:problem:egress-host" {
		t.Fatalf("a change to a host off egress.hosts: %d %s", r.status, r.body)
	}
	call(404, "GET", T+"/credentials/rogue", tom, "")

	// an upstream names the credential: read back as used_by, and the removal is refused naming it
	acme, _ := m.st.GetTenant(ctx, "acme")
	chn, _ := m.st.GetChannel(ctx, "acme", "staging")
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		for name, usage := range map[string]string{"mirror": store.UsageForward, "quiet": store.UsageOff} {
			u := store.Upstream{TenantID: acme.ID, Name: name, Kind: store.UpstreamRepo, Prefix: "https://source.example/acme/" + name, ChannelID: chn.ID,
				Mode: store.ModeMirror, Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t", Credential: "tenant:enterest", Usage: usage}
			if err := tx.InsertUpstream(ctx, &u); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if used, _ := json.Marshal(call(200, "GET", one, aud, "").json(t)["used_by"]); string(used) != `["mirror","quiet"]` {
		t.Fatalf("used_by: %s", used)
	}
	if u := call(200, "GET", T+"/upstreams/mirror", tom, "").json(t); u["credential"] != "tenant:enterest" {
		t.Fatalf("the upstream's credential: %v", u["credential"])
	}
	call(428, "DELETE", one, tom, "")
	if r := call(409, "DELETE", one, tom, "", "If-Match", "*"); !strings.Contains(string(r.body), "the upstreams mirror, quiet name the credential") {
		t.Fatalf("a removal while in use: %s", r.body)
	}

	// what the operator sees: every credential of the tenants, on a route of its own, in pages, with the
	// token endpoint's host and whether an upstream, usage forwarding or the licence relay uses it
	const OP = "/api/v1/tenant-credentials"
	for who, tok := range map[string]string{"a tenant administrator": tom, "an auditor": aud, "a licence manager": m.toks["server licence mgr"]} {
		if r := m.call(t, "GET", OP, tok, ""); r.status != 404 && r.status != 401 {
			t.Errorf("%s reads the server's list: %d", who, r.status)
		}
	}
	call(401, "GET", OP, "", "")
	if old := call(200, "GET", "/api/v1/credentials", root, "").json(t); old["tenant_credentials"] != nil {
		t.Fatalf("the configured credentials' list holds the tenants': %v", old)
	}
	type opRow struct {
		Tenant, Name, Credential, Prefix string
		TokenHost                        string `json:"token_host"`
		Used                             bool
		ForwardsUsage                    bool `json:"forwards_usage"`
		RelaysLicenses                   bool `json:"relays_licenses"`
		Upstreams                        []struct {
			Name           string
			ForwardsUsage  bool `json:"forwards_usage"`
			RelaysLicenses bool `json:"relays_licenses"`
		}
	}
	type opList struct {
		Rows []opRow `json:"tenant_credentials"`
		Next string  `json:"next"`
	}
	read := func(query string) opList {
		t.Helper()
		var l opList
		lr := call(200, "GET", OP+query, root, "")
		if err := json.Unmarshal(lr.body, &l); err != nil {
			t.Fatalf("the operator's list: %s %v", lr.body, err)
		}
		if strings.Contains(string(lr.body), "client-2") || strings.Contains(string(lr.body), "/v2/token") {
			t.Errorf("the operator's list holds a credential's settings: %s", lr.body)
		}
		return l
	}
	listed := read("")
	if len(listed.Rows) != 2 || listed.Next != "" {
		t.Fatalf("the operator's list: %+v", listed)
	}
	if got := listed.Rows[0]; got.Tenant != "acme" || got.Name != "enterest" || got.Credential != "tenant:enterest" ||
		got.Prefix != "https://source.example/acme" || got.TokenHost != "idp.example" || !got.Used || !got.ForwardsUsage || !got.RelaysLicenses ||
		len(got.Upstreams) != 2 || got.Upstreams[0].Name != "mirror" || !got.Upstreams[0].ForwardsUsage || !got.Upstreams[0].RelaysLicenses ||
		got.Upstreams[1].Name != "quiet" || got.Upstreams[1].ForwardsUsage || !got.Upstreams[1].RelaysLicenses {
		t.Fatalf("a credential upstreams name: %+v", got)
	}
	// a credential no upstream names is listed too: a check still makes its requests
	if got := listed.Rows[1]; got.Name != "second" || got.Used || got.ForwardsUsage || got.RelaysLicenses || got.Upstreams == nil || len(got.Upstreams) != 0 {
		t.Fatalf("a credential no upstream names: %+v", got)
	}
	// in pages, as every list; one tenant's; a tenant that is none
	p1op := read("?limit=1")
	if len(p1op.Rows) != 1 || p1op.Rows[0].Name != "enterest" || p1op.Next == "" {
		t.Fatalf("the first page: %+v", p1op)
	}
	if p2op := read("?limit=1&cursor=" + p1op.Next); len(p2op.Rows) != 1 || p2op.Rows[0].Name != "second" || p2op.Next != "" {
		t.Fatalf("the second page: %+v", p2op)
	}
	if l := read("?tenant=acme"); len(l.Rows) != 2 {
		t.Fatalf("one tenant's: %+v", l)
	}
	if l := read("?tenant=other"); len(l.Rows) != 0 || l.Rows == nil {
		t.Fatalf("a tenant without credentials: %+v", l)
	}
	call(400, "GET", OP+"?tenant=No+Such", root, "")
	call(400, "GET", OP+"?cursor=bm90LWEtcGFpcg", root, "") // not a pair
	call(400, "GET", OP+"?limit=0", root, "")
	// a paused upstream forwards and relays nothing
	if err := store.ExecRaw(ctx, m.st, "UPDATE upstreams SET state = 'paused' WHERE name = 'mirror'"); err != nil {
		t.Fatal(err)
	}
	if got := read("").Rows[0]; got.ForwardsUsage || !got.RelaysLicenses || got.Upstreams[0].ForwardsUsage || got.Upstreams[0].RelaysLicenses {
		t.Fatalf("with a paused upstream: %+v", got)
	}

	// the ceiling answers 400, as every ceiling does
	was := store.CurrentCeilings()
	ceil := was
	ceil.Credentials = 2
	store.SetCeilings(ceil)
	t.Cleanup(func() { store.SetCeilings(was) })
	if r := call(400, "POST", T+"/credentials", tom, strings.Replace(body, `"enterest"`, `"third"`, 1)); !strings.Contains(string(r.body), "at most 2 credentials") {
		t.Fatalf("over the ceiling: %s", r.body)
	}
	store.SetCeilings(was)

	// removal, once no upstream names it
	if err := store.ExecRaw(ctx, m.st, "UPDATE upstreams SET credential = NULL WHERE credential = 'tenant:enterest'"); err != nil {
		t.Fatal(err)
	}
	for who, tok := range map[string]string{"an auditor": aud, "a channel administrator": carl} {
		if r := m.call(t, "DELETE", one, tok, "", "If-Match", "*"); r.status != 404 {
			t.Errorf("%s removes a credential: %d", who, r.status)
		}
	}
	call(412, "DELETE", one, tom, "", "If-Match", `"v1"`)
	call(204, "DELETE", one, tom, "", "If-Match", `"v4"`)
	call(404, "GET", one, tom, "")
	call(404, "DELETE", one, tom, "", "If-Match", "*")
	if l := read(""); len(l.Rows) != 1 || l.Rows[0].Name != "second" {
		t.Fatalf("the operator's list after the removal: %+v", l)
	}
	// the key is free once nothing names it
	call(204, "DELETE", T+"/credentials/second", root, "", "If-Match", "*")
	call(200, "POST", retire, tom, "", "If-Match", "*")

	// the events and the catalogue of kinds; a check and a token request are none
	m.events.Close(ctx)
	evs := string(call(200, "GET", T+"/events?kind=credential.add,credential.change,credential.remove", aud, "").body)
	if strings.Count(evs, `"kind":"credential.add"`) != 2 || strings.Count(evs, `"kind":"credential.change"`) != 3 ||
		strings.Count(evs, `"kind":"credential.remove"`) != 2 || !strings.Contains(evs, `"subject":"credential:enterest"`) ||
		!strings.Contains(evs, `"changed":["token_url","client_id","scope","audience"]`) {
		t.Errorf("the events: %s", evs)
	}
	kinds := string(call(200, "GET", "/api/v1/event-kinds", "", "").body)
	for _, want := range []string{`"kind":"credential.add"`, `"kind":"credential.change"`, `"kind":"credential.remove"`, `credential:\u003cname\u003e`} {
		if !strings.Contains(kinds, want) {
			t.Errorf("event-kinds without %s", want)
		}
	}
	refused, err := m.st.ListEvents(ctx, acme.ID, store.EventFilter{Kind: "authz.refused", Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	hosts := 0
	for _, e := range refused {
		var d struct {
			Reason, Host string
			Count        int
		}
		_ = json.Unmarshal([]byte(e.Data), &d)
		if d.Reason == "egress-host" && d.Host == "rogue.example" {
			hosts += d.Count
		}
	}
	if hosts != 3 {
		t.Errorf("egress-host refusals audited: %d, want 3: %+v", hosts, refused)
	}
}

// The requests the docs give for the API journey (upstreams.md, "A tenant's credentials", and
// key-rotation.md, "Client keys"), sent as written: the key's public key, the credential, the
// check, and the move to a new key. A write without Content-Type: application/json, which is what
// curl -d alone sends, is 415.
func TestCredentialJourneyAsDocumented(t *testing.T) {
	idp := &checkIDP{status: 200, body: `{"access_token":"tok","expires_in":600}`}
	m := newMgmt(t, func(o *api.Options) {
		tc := &credential.Tenants{Store: o.Store, Post: idp, Keys: o.Keys}
		o.Credentials = &credential.Service{Store: o.Store, Authz: o.Authz, Tenants: tc}
	})
	const T = "/api/v1/tenants/acme"
	tom, root := m.toks["tenant admin"], m.toks["server admin"]
	call := func(want int, method, path, tok, body string, hdr ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body, hdr...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	for _, f := range []string{"client.pem", "client2.pem"} {
		if err := signer.GenerateKeyFile(filepath.Join(m.dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	call(201, "POST", T+"/client-keys", root, `{"signer_ref":"file:client.pem"}`)
	// curl … $T/client-keys | jq -r '.client_keys[0].public_key'
	ks := call(200, "GET", T+"/client-keys", tom, "").json(t)["client_keys"].([]any)
	if pk, _ := ks[0].(map[string]any)["public_key"].(string); !strings.HasPrefix(pk, "-----BEGIN PUBLIC KEY-----\n") {
		t.Fatalf("the public key: %q", pk)
	}
	add := `{
  "name": "enterest",
  "token_url": "https://enterest.example/oauth2/token",
  "client_id": "sa-0b6f...",
  "prefix": "https://enterest.example/acme"
}`
	call(415, "POST", T+"/credentials", tom, add, "Content-Type", "application/x-www-form-urlencoded")
	c := call(201, "POST", T+"/credentials", tom, add)
	if c.header.Get("ETag") != `"v1"` {
		t.Fatalf("the credential's ETag: %s", c.header.Get("ETag"))
	}
	if res := call(200, "POST", T+"/credentials/enterest/check", tom, "").json(t); res["outcome"] != "ok" || res["checked_at"] == nil {
		t.Fatalf("the check: %v", res)
	}
	// the rotation: a second key, the credential moved to it with If-Match: "v1", the old key retired
	k2 := call(201, "POST", T+"/client-keys", root, `{"signer_ref":"file:client2.pem"}`).json(t)
	move := `{
  "token_url": "https://enterest.example/oauth2/token", "client_id": "sa-0b6f...",
  "prefix": "https://enterest.example/acme", "key_id": "` + k2["id"].(string) + `"}`
	call(415, "PUT", T+"/credentials/enterest", tom, move, "If-Match", `"v1"`, "Content-Type", "application/x-www-form-urlencoded")
	if moved := call(200, "PUT", T+"/credentials/enterest", tom, move, "If-Match", `"v1"`).json(t); moved["key_id"] != k2["id"] {
		t.Fatalf("moved: %v", moved)
	}
	old := ks[0].(map[string]any)["id"].(string)
	call(200, "POST", T+"/client-keys/"+old+"/retire", tom, "", "If-Match", "*")
}
