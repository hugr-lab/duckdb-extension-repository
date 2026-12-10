package api_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5c-2 (P33): a server administrator reads downloads by source across tenants, at GET
// /api/v1/stats/downloads: the sources omitted (every one, grouped by it), named once or repeated, in
// each form (a removed upstream by its id); tenant a dimension, a channel grouped with its tenant;
// aggregated before the row bound, so more stored rows than the bound answer under it; the day
// bound; a deleting tenant's rows left out; nobody else reads it.
func TestDownloadsBySource(t *testing.T) {
	m := newMgmt(t)
	sa, ta := m.toks["server admin"], m.toks["tenant admin"]
	call := func(want int, path, tok string) resp {
		t.Helper()
		r := m.call(t, "GET", path, tok, "")
		if r.status != want {
			t.Fatalf("GET %s: %d, want %d: %s", path, r.status, want, r.body)
		}
		return r
	}
	rows := func(path, tok string) []string {
		t.Helper()
		var out []string
		for _, x := range call(200, path, tok).json(t)["rows"].([]any) {
			row := x.(map[string]any)
			var dims []string
			for _, d := range []string{"day", "tenant", "channel", "source", "extension", "version", "platform", "duckdb_version"} {
				if v, ok := row[d].(string); ok {
					dims = append(dims, d+"="+v)
				}
			}
			ins := "-"
			if v, ok := row["installers"].(float64); ok {
				ins = fmt.Sprint(v)
			}
			out = append(out, fmt.Sprintf("%s %v/%v/%s", strings.Join(dims, ","), row["count"], row["authenticated"], ins))
		}
		return out
	}
	check := func(path string, want ...string) {
		t.Helper()
		if got := rows(path, sa); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", path, got, want)
		}
	}

	up := m.repoUpstream(t, "repo")
	if _, err := m.env.ten.CreateChannel(ctx, admin, "other", "prod", store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	acme, _ := m.st.GetTenant(ctx, "acme")
	other, _ := m.st.GetTenant(ctx, "other")
	channelOf := func(tenant string) string {
		t.Helper()
		chs, err := m.st.ListChannels(ctx, tenant)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range chs {
			if c.Name == "prod" {
				return c.ID
			}
		}
		t.Fatalf("%s/prod", tenant)
		return ""
	}
	prod, oprod := channelOf("acme"), channelOf("other")
	today := store.DayOf(m.st.Now())
	yesterday := store.DayOf(m.st.Now().Add(-24 * time.Hour))
	src, own := store.UpstreamSource(up), store.TenantSource(acme.ID)
	key := func(tenantID, channelID, source, name, day string, authd bool) store.DownloadKey {
		return store.DownloadKey{TenantID: tenantID, ChannelID: channelID, Source: source, Name: name, PackageVersion: "1.0",
			Platform: "linux_amd64", DuckDBVersion: "v2.0.0", Day: day, Authenticated: authd}
	}
	if _, err := m.st.AddDownloadCounts(ctx, map[store.DownloadKey]int64{
		key(acme.ID, prod, src, "geo", today, true):        3,
		key(acme.ID, prod, src, "geo", today, false):       2,
		key(other.ID, oprod, src, "geo", today, true):      7,
		key(other.ID, oprod, own, "tresor", today, false):  11,
		key(acme.ID, prod, own, "tresor", yesterday, true): 13,
		key(acme.ID, prod, "", "geo", today, false):        17,
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.st.PutDaily(ctx, today, store.Daily{Installers: map[store.InstallerKey]int64{
		{TenantID: acme.ID, ChannelID: prod, Source: src, Name: "geo", PackageVersion: "1.0", Platform: "linux_amd64", Day: today}:   2,
		{TenantID: other.ID, ChannelID: oprod, Source: src, Name: "geo", PackageVersion: "1.0", Platform: "linux_amd64", Day: today}: 4,
	}}); err != nil {
		t.Fatal(err)
	}
	const S = "/api/v1/stats/downloads"

	// every source, grouped by it (the answer's group says so)
	if g := call(200, S, sa).json(t)["group"]; fmt.Sprint(g) != "[day source]" {
		t.Errorf("the group of every source: %v", g)
	}
	check(S+"?group=source", "source=tenant:acme 24/13/0", "source=unknown 17/0/0", "source=upstream:repo 12/10/6")
	check(S, "day="+yesterday+",source=tenant:acme 13/13/0", "day="+today+",source=tenant:acme 11/0/0",
		"day="+today+",source=unknown 17/0/0", "day="+today+",source=upstream:repo 12/10/6")
	// one source, in each form, by tenant; the same answer
	byTenant := call(200, S+"?source=upstream:repo&group=tenant", sa)
	check(S+"?source=upstream:repo&group=tenant", "tenant=acme 5/3/2", "tenant=other 7/7/4")
	if again := call(200, S+"?source=upstream-id:"+up+"&group=tenant", sa); !bytes.Equal(again.body, byTenant.body) {
		t.Errorf("by the id form: %s, by the name: %s", again.body, byTenant.body)
	}
	check(S+"?source=tenant:acme&group=tenant", "tenant=acme 13/13/0", "tenant=other 11/0/0")
	// repeated: summed, or apart by source; a channel with its tenant
	check(S+"?source=tenant:acme&source=upstream:repo&group=extension", "extension=geo 12/10/6", "extension=tresor 24/13/0")
	check(S+"?source=tenant:acme&source=upstream:repo&source=tenant:acme&group=source",
		"source=tenant:acme 24/13/0", "source=upstream:repo 12/10/6")
	if g := call(200, S+"?source=upstream:repo&group=channel", sa).json(t)["group"]; fmt.Sprint(g) != "[channel tenant]" {
		t.Errorf("a channel's group: %v", g)
	}
	check(S+"?source=upstream:repo&group=channel", "tenant=acme,channel=prod 5/3/2", "tenant=other,channel=prod 7/7/4")
	check(S+"?source=upstream:repo&group=version,duckdb_version,platform",
		"extension=geo,version=1.0,platform=linux_amd64,duckdb_version=v2.0.0 12/10/-")
	check(S + "?source=upstream:repo&group=tenant&from=" + yesterday + "&to=" + yesterday)
	check(S+"?source=upstream:repo&group=tenant&type=duckdb_extension", "tenant=acme 5/3/2", "tenant=other 7/7/4")

	// the row bound is on the aggregated rows: the upstream's five stored rows answer one under a bound
	// of three; every source by day, four rows, does not fit
	m.apiH.SetStatsRows(3)
	check(S+"?source=upstream:repo&group=source", "source=upstream:repo 12/10/6")
	if r := call(400, S, sa); !strings.Contains(string(r.body), "more than 3 rows") {
		t.Errorf("past the bound: %s", r.body)
	}
	m.apiH.SetStatsRows(100000)

	// a removed upstream by its id, labelled so; its name no longer reaches it; a source no form
	// resolves is 404, naming the forms
	if r := m.call(t, "DELETE", "/api/v1/upstreams/repo", sa, "", "If-Match", "*"); r.status != 204 {
		t.Fatalf("the upstream's removal: %d %s", r.status, r.body)
	}
	check(S+"?source=upstream-id:"+up+"&group=source", "source=upstream-id:"+up+" 12/10/6")
	check(S+"?group=source", "source=tenant:acme 24/13/0", "source=unknown 17/0/0", "source=upstream-id:"+up+" 12/10/6")
	for _, q := range []string{"upstream:repo", "nope", "tenant:nobody", "", "upstream-id:" + store.NewID()} {
		if r := call(404, S+"?source="+q, sa); !strings.Contains(string(r.body), "no such source") {
			t.Errorf("?source=%s: %s", q, r.body)
		}
	}
	// a tenant whose deletion started counts for nothing (spec 0019); its source is still named
	if err := store.ExecRaw(ctx, m.st, "UPDATE tenants SET deleting_at = ? WHERE id = ?", store.TimeArg(m.st, m.st.Now()), other.ID); err != nil {
		t.Fatal(err)
	}
	check(S+"?source=upstream-id:"+up+"&group=tenant", "tenant=acme 5/3/2")
	check(S + "?source=tenant:other&group=tenant")

	// the bounds and the grammar
	for _, q := range []string{"?from=2025-01-01&to=2026-01-02", "?from=2026-02-01&to=2026-01-01", "?from=yesterday", "?to=2026-13-01",
		"?group=nope", "?group=tenant,nope", "?type=nope"} {
		call(400, S+q, sa)
	}
	// a server administrator's, over the API only: nobody else reads it
	for who, want := range map[string]int{"tenant admin": 404, "other admin": 404, "channel adm": 404, "server user": 404, "anonymous": 401,
		"stale server": 401} {
		call(want, S+"?source=tenant:acme", m.toks[who])
	}
	// the tenant's own read is unchanged: its rows only, no tenant dimension
	call(400, "/api/v1/tenants/acme/stats/downloads?group=tenant", ta)
	if got, want := rows("/api/v1/tenants/acme/stats/downloads?group=source", ta),
		[]string{"source=tenant:acme 13/13/0", "source=unknown 17/0/0", "source=upstream-id:" + up + " 5/3/2"}; !slices.Equal(got, want) {
		t.Errorf("the tenant's read:\n got %q\nwant %q", got, want)
	}
}

// Spec 0053 phase 5c-2 (P35): an upstream's followers, the channels of any tenant that take it (a
// follow with its mode, a rule, a release), paged by channel id; {name} a live upstream's name or
// upstream-id:<id>, a removed upstream's by its id only (its follows went with it, its rules and
// releases stay); no ?type=; a deleting tenant's channels left out; nobody but a server administrator
// reads it.
func TestUpstreamFollowers(t *testing.T) {
	m := newMgmt(t)
	sa, ta, oa := m.toks["server admin"], m.toks["tenant admin"], m.toks["other admin"]
	const T, O = "/api/v1/tenants/acme", "/api/v1/tenants/other"
	call := func(want int, method, path, tok, body string, hdr ...string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body, hdr...)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	up := m.repoUpstream(t, "repo")
	m.repoUpstream(t, "else") // another upstream: its takers are not the repo's
	if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
		b := store.Build{Source: store.UpstreamSource(up), Name: "geo", PackageVersion: "1.0", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("5", 64), Origin: store.OriginUpstream, Visibility: store.Public, Checked: true,
			CreatedBy: "system:upstream:repo"}
		if err := tx.FindOrInsertBuild(ctx, "", &b); err != nil {
			return err
		}
		return tx.SetLanded(ctx, b.ID)
	}); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []string{"dev", "quiet"} {
		if _, err := m.env.ten.CreateChannel(ctx, admin, "other", ch, store.ChannelSigned, ""); err != nil {
			t.Fatal(err)
		}
	}
	// acme/prod follows it and holds a release of it (the placement's rule); acme/staging rules a name
	// of it; other/dev follows it, manual; other/quiet follows another upstream
	call(200, "PUT", T+"/channels/prod/follows/upstream:repo", ta, "")
	call(201, "POST", T+"/channels/prod/extensions/geo/releases/place", sa, `{"source":"upstream:repo","version":"1.0"}`)
	call(200, "PUT", T+"/channels/staging/sources/json", ta, `{"source":"upstream:repo","mode":"manual"}`)
	call(200, "PUT", O+"/channels/dev/follows/upstream:repo", oa, `{"mode":"manual"}`)
	call(200, "PUT", O+"/channels/quiet/follows/upstream:else", oa, "")

	type follower struct {
		Tenant, Channel, Follow string
		Rules, Releases         int
	}
	read := func(path string) []follower {
		t.Helper()
		var out []follower
		cursor := ""
		for pages := 0; ; pages++ {
			q := path + "?limit=1"
			if cursor != "" {
				q += "&cursor=" + cursor
			}
			var page struct {
				Followers []follower `json:"followers"`
				Next      string     `json:"next"`
			}
			if err := json.Unmarshal(call(200, "GET", q, sa, "").body, &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Followers) > 1 || page.Next != "" && len(page.Followers) != 1 {
				t.Fatalf("a page of one: %+v", page)
			}
			out = append(out, page.Followers...)
			if cursor = page.Next; cursor == "" {
				return out
			}
		}
	}
	line := func(fs []follower) []string {
		var out []string
		for _, f := range fs {
			out = append(out, fmt.Sprintf("%s/%s %s %d %d", f.Tenant, f.Channel, cmp.Or(f.Follow, "-"), f.Rules, f.Releases))
		}
		slices.Sort(out)
		return out
	}
	want := []string{"acme/prod auto 1 1", "acme/staging - 1 0", "other/dev manual 0 0"}
	if got := line(read("/api/v1/upstreams/repo/followers")); !slices.Equal(got, want) {
		t.Fatalf("the followers:\n got %q\nwant %q", got, want)
	}
	byName := call(200, "GET", "/api/v1/upstreams/repo/followers", sa, "")
	if byID := call(200, "GET", "/api/v1/upstreams/upstream-id:"+up+"/followers", sa, ""); !bytes.Equal(byID.body, byName.body) {
		t.Errorf("by its id: %s, by its name: %s", byID.body, byName.body)
	}
	if !strings.Contains(string(byName.body), `"tenant":"other","channel":"dev","follow":"manual","rules":0,"releases":0`) ||
		!strings.Contains(string(byName.body), `"tenant":"acme","channel":"staging","rules":1,"releases":0`) {
		t.Errorf("the answer's members: %s", byName.body)
	}
	// no ?type=, the cursor and the limit as every list's; an unknown upstream 404; nobody else reads it
	for _, q := range []string{"?type=duckdb_extension", "?limit=0", "?limit=501", "?cursor=!!!"} {
		call(400, "GET", "/api/v1/upstreams/repo/followers"+q, sa, "")
	}
	for _, name := range []string{"nope", "upstream-id:" + store.NewID(), "upstream:repo", "tenant:acme"} {
		call(404, "GET", "/api/v1/upstreams/"+name+"/followers", sa, "")
	}
	for who, status := range map[string]int{"tenant admin": 404, "other admin": 404, "server user": 404, "anonymous": 401, "stale server": 401} {
		call(status, "GET", "/api/v1/upstreams/repo/followers", m.toks[who], "")
	}

	// a deleting tenant's channels are left out
	other, _ := m.st.GetTenant(ctx, "other")
	if err := store.ExecRaw(ctx, m.st, "UPDATE tenants SET deleting_at = ? WHERE id = ?", store.TimeArg(m.st, m.st.Now()), other.ID); err != nil {
		t.Fatal(err)
	}
	if got := line(read("/api/v1/upstreams/repo/followers")); !slices.Equal(got, want[:2]) {
		t.Fatalf("without the deleting tenant: %q", got)
	}
	// removed: by its id only, its rules and releases staying, its follows gone
	call(204, "DELETE", "/api/v1/upstreams/repo", sa, "", "If-Match", "*")
	call(404, "GET", "/api/v1/upstreams/repo/followers", sa, "")
	if got := line(read("/api/v1/upstreams/upstream-id:" + up + "/followers")); !slices.Equal(got, []string{"acme/prod - 1 1", "acme/staging - 1 0"}) {
		t.Fatalf("a removed upstream's followers: %q", got)
	}
}
