package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/api"
	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// googleIDP answers like Google's discovery: the issuer on one host, its JWKS on another; and, for
// wrapped.example, an answer egress refused by its host list (the fetch's own refusal, which the
// services wrap in their generic errors).
type googleIDP struct{ idps }

func (g googleIDP) Get(ctx context.Context, url string) ([]byte, http.Header, error) {
	switch url {
	case "https://accounts.example/.well-known/openid-configuration":
		return []byte(`{"issuer":"https://accounts.example","jwks_uri":"https://keys.example/jwks"}`), http.Header{}, nil
	case "https://wrapped.example/.well-known/openid-configuration":
		return nil, nil, &egress.HostError{Host: "wrapped.example"}
	}
	return g.idps.Get(ctx, url)
}

func hostsClient(t *testing.T, entries ...string) *egress.Client {
	t.Helper()
	h, err := egress.NewHosts(entries)
	if err != nil {
		t.Fatal(err)
	}
	c, err := egress.New(egress.Config{AllowLoopbackHTTP: true, Hosts: h})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Spec 0044: an upstream or issuer on a host egress.hosts leaves out is answered 400 egress-host,
// naming the host, before the generic answers (the fetch's own refusal, wrapped in ErrInvalid or
// ErrIssuerFetch, too); each answer is an audited refusal with the host, an issuer's in its tenant,
// an upstream's at the server (spec 0053 phase 5b-6: the server's routes). A bundle-mode upstream
// contacts nothing and is added.
func TestEgressHostsAPI(t *testing.T) {
	listed := hostsClient(t, "idp.example", "accounts.example", "wrapped.example", "repo-listed.example")
	m := newMgmt(t, func(o *api.Options) {
		o.Auth.Hosts, o.Upstreams.Hosts = listed, listed
		o.Auth.Fetch = googleIDP{o.Auth.Fetch.(idps)}
		// the upstreams' fetches go through a client that lists nothing: a listed prefix passes the
		// pre-check, and its .well-known read is refused by egress itself
		o.Upstreams.Fetch = hostsClient(t)
	})
	const T = "/api/v1/tenants/acme"
	const U = "/api/v1/upstreams"
	tom, sa := m.toks["tenant admin"], m.toks["server admin"]
	key := `"keys":["sha256:` + strings.Repeat("1", 64) + `"]`
	upstream := func(name, kind, prefix, mode string) string {
		b := `{"name":"` + name + `","kind":"` + kind + `","platforms":["linux_amd64"],"extensions":[{"name":"x"}]`
		if prefix != "" {
			b += `,"prefix":"` + prefix + `",` + key
		}
		if mode != "" {
			b += `,"mode":"` + mode + `"`
		}
		return b + "}"
	}
	for name, c := range map[string]struct{ path, body, host string }{
		"a repository prefix":   {U, upstream("r", "repository", "https://repo.example/acme/prod", ""), "repo.example"},
		"a core upstream":       {U, upstream("c", store.UpstreamCore, "", ""), "extensions.duckdb.org"},
		"a community upstream":  {U, upstream("cc", store.UpstreamCommunity, "", ""), "community-extensions.duckdb.org"},
		"the fetch's refusal":   {U, upstream("w", "repository", "https://repo-listed.example/a", ""), "repo-listed.example"},
		"an issuer URL":         {T + "/issuers", `{"name":"x","url":"https://unlisted-idp.example"}`, "unlisted-idp.example"},
		"an explicit jwks_uri":  {T + "/issuers", `{"name":"y","url":"https://idp.example","jwks_uri":"https://keys.example/jwks"}`, "keys.example"},
		"a discovered jwks_uri": {T + "/issuers", `{"name":"g","url":"https://accounts.example"}`, "keys.example"},
		"discovery refused":     {T + "/issuers", `{"name":"z","url":"https://wrapped.example"}`, "wrapped.example"},
	} {
		tok := tom
		if c.path == U {
			tok = sa
		}
		r := m.call(t, "POST", c.path, tok, c.body)
		j := r.json(t)
		if r.status != 400 || j["type"] != "urn:kista:problem:egress-host" || j["host"] != c.host || j["title"] != "Host Not Allowed" ||
			j["detail"] != c.host+" is not among the hosts this server may reach (egress.hosts); the server's operator adds it" {
			t.Errorf("%s: %d %s", name, r.status, r.body)
		}
	}
	// bundle mode contacts nothing: added whatever its host
	if r := m.call(t, "POST", U, sa, upstream("air", "repository", "https://air.example.org/a/b", store.ModeBundle)); r.status != 201 {
		t.Errorf("a bundle-mode upstream: %d %s", r.status, r.body)
	}
	// each refusal is recorded with its host (refusals of one caller and reason are counted together,
	// spec 0010: the first written at once, the rest as a count with the last one's host)
	m.events.Close(ctx)
	acme, err := m.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	for tenant, want := range map[string]int{acme.ID: 4, audit.ServerTenant: 4} {
		evs, err := m.st.ListEvents(ctx, tenant, store.EventFilter{Kind: "authz.refused", Limit: 200})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		var hosts []string
		for _, e := range evs {
			var d struct {
				Reason, Host string
				Count        int
			}
			if err := json.Unmarshal([]byte(e.Data), &d); err != nil {
				t.Fatal(err)
			}
			if d.Reason == "egress-host" {
				n += max(d.Count, 1)
				hosts = append(hosts, d.Host)
			}
		}
		if n != want || len(hosts) == 0 || slices.Contains(hosts, "") {
			t.Errorf("egress-host refusals in %s: %d with hosts %v, want %d: %+v", tenant, n, hosts, want, evs)
		}
	}
}

// listedFetcher fetches as egress narrowed by egress.hosts does: a URL whose host is off the list is
// refused with its *egress.HostError, any other is answered by next.
type listedFetcher struct {
	next  idps
	hosts *egress.Hosts
}

func (f listedFetcher) Get(ctx context.Context, url string) ([]byte, http.Header, error) {
	if err := f.hosts.Check(url); err != nil {
		return nil, nil, err
	}
	return f.next.Get(ctx, url)
}

// Spec 0044: a token from an issuer whose host is off egress.hosts is answered 401, and its
// auth.failure event's reason is issuer_host_not_allowed, not invalid, even among invalid tokens in
// the same second.
func TestEgressHostsAuthFailure(t *testing.T) {
	hosts, err := egress.NewHosts([]string{"other-idp.example"}) // acme's issuer, idp.example, is not listed
	if err != nil {
		t.Fatal(err)
	}
	m := newMgmt(t, func(o *api.Options) {
		o.Verifier = &auth.Verifier{Fetch: listedFetcher{next: o.Verifier.Fetch.(idps), hosts: hosts}}
	})
	const T = "/api/v1/tenants/acme"
	// within a second: an invalid token, one of the unlisted issuer, an invalid one again (keyed
	// together, the second would be lost in the invalid ones' trailing count)
	for _, tok := range []string{"not-a-token", m.toks["tenant admin"], "not-a-token"} {
		if r := m.call(t, "GET", T+"/channels", tok, ""); r.status != 401 {
			t.Fatalf("%.12s…: %d %s", tok, r.status, r.body)
		}
	}
	m.events.Close(ctx)
	acme, err := m.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	evs, err := m.st.ListEvents(ctx, acme.ID, store.EventFilter{Kind: "auth.failure"})
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]int{}
	for _, e := range evs {
		var d struct {
			Reason string
			Count  int
		}
		if err := json.Unmarshal([]byte(e.Data), &d); err != nil {
			t.Fatal(err)
		}
		reasons[d.Reason] += d.Count
	}
	if reasons["issuer_host_not_allowed"] != 1 || reasons["invalid"] != 2 {
		t.Fatalf("auth.failure: %v from %+v", reasons, evs)
	}
}
