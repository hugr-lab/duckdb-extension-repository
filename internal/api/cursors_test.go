package api_test

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
)

// Spec 0053 phase 5c-2 (the coordinator's review): a cursor this server returns is valid UTF-8
// without NUL, so every paged route refuses one that is not (400) before any store compares it; the
// lists whose cursors joined their parts with NUL (an upstream's cells, a group's members of several
// types, a channel's pins and retention plan) page as before.
func TestCursorsHoldNoNUL(t *testing.T) {
	defer pkgtype.RegisterForTest("test_package")()
	m := newMgmt(t)
	sa, ta := m.toks["server admin"], m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	call := func(want int, method, path, tok, body string) resp {
		t.Helper()
		r := m.call(t, method, path, tok, body)
		if r.status != want {
			t.Fatalf("%s %s: %d, want %d: %s", method, path, r.status, want, r.body)
		}
		return r
	}
	call(201, "POST", "/api/v1/upstreams", sa, `{"name":"core","kind":"duckdb-core","platforms":["linux_amd64","osx_arm64"],`+
		`"extensions":[{"name":"json"},{"name":"parquet"}],"fetch":"lazy"}`)
	for _, p := range []string{"/api/v1/upstreams", "/api/v1/tenants", "/api/v1/upstreams/core/cells", "/api/v1/upstreams/core/channels",
		T + "/extension-groups", T + "/grants"} {
		tok := sa
		if strings.HasPrefix(p, T) {
			tok = ta
		}
		for _, raw := range []string{"core\x00x", "\xff\xfe", "a\x00"} {
			r := call(400, "GET", p+"?cursor="+base64.RawURLEncoding.EncodeToString([]byte(raw)), tok, "")
			if !strings.Contains(string(r.body), "the cursor is not one this server returned") {
				t.Errorf("%s with %q: %s", p, raw, r.body)
			}
		}
	}

	// pages through a list, limit a page, at most twenty pages
	pages := func(path, tok, key, field string, limit int) []string {
		t.Helper()
		var out []string
		cursor := ""
		for n := 0; ; n++ {
			if n == 20 {
				t.Fatalf("%s: the pages do not end", path)
			}
			sep := "?"
			if strings.Contains(path, "?") {
				sep = "&"
			}
			q := path + sep + "limit=" + fmt.Sprint(limit)
			if cursor != "" {
				q += "&cursor=" + cursor
			}
			pg := call(200, "GET", q, tok, "").json(t)
			for _, x := range pg[key].([]any) {
				row := x.(map[string]any)
				var parts []string
				for _, f := range strings.Split(field, ",") {
					parts = append(parts, fmt.Sprint(row[f]))
				}
				out = append(out, strings.Join(parts, "/"))
			}
			next, _ := pg["next"].(string)
			if cursor = next; cursor == "" {
				return out
			}
		}
	}
	// a lazy upstream's cells not asked for: two DuckDB versions, two platforms, two names, by three
	cells := pages("/api/v1/upstreams/core/cells?outcome=not_asked", sa, "cells", "duckdb_version,platform,name", 3)
	all := pages("/api/v1/upstreams/core/cells?outcome=not_asked", sa, "cells", "duckdb_version,platform,name", 500)
	if len(cells) != 8 || !slices.Equal(cells, all) {
		t.Fatalf("the cells by three: %q, at once: %q", cells, all)
	}
	// a group's members, a name of two types: the default's first, by one
	call(201, "POST", T+"/extension-groups", ta, `{"name":"platform"}`)
	call(200, "POST", T+"/extension-groups/platform/members", ta, `{"add":["acl","geo"]}`)
	call(200, "POST", T+"/extension-groups/platform/members", ta, `{"add":["acl"],"package_type":"test_package"}`)
	if got := pages(T+"/extension-groups/platform/members", ta, "members", "name,package_type", 1); !slices.Equal(got,
		[]string{"acl/<nil>", "acl/test_package", "geo/<nil>"}) {
		t.Fatalf("the members by one: %q", got)
	}
}
