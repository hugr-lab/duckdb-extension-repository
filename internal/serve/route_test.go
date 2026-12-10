package serve

import (
	"bufio"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/layout"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// oldParseRoute is the parser as it was before spec 0051's PR 0 made it a prefix step and a route
// table, kept verbatim as the oracle of a multi-tenant server's layout, the long form alone: that
// pull request changed no answer for any path, and a multi-tenant server's answers are still its.
// A single-tenant server's short form is held against the long form (TestRouteShortSameAsLong).
func oldParseRoute(r *http.Request) route {
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.Fragment != "" || !strings.HasPrefix(r.RequestURI, "/") {
		return route{}
	}
	p := r.URL.EscapedPath()
	if strings.ContainsAny(p, "%\\") {
		return route{}
	}
	switch p {
	case "/healthz":
		return route{kind: routeHealthz}
	case "/readyz":
		return route{kind: routeReadyz}
	}
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for _, s := range segs {
		if s == "" || s == "." || s == ".." {
			return route{}
		}
	}
	if len(segs) < 4 || store.ValidName(segs[0]) != nil || store.ValidName(segs[1]) != nil {
		return route{}
	}
	rt := route{tenant: segs[0], channel: segs[1]}
	if segs[2] == "-" {
		switch {
		case len(segs) == 4 && segs[3] == "licenses":
			rt.kind = routeLicenses
			return rt
		case len(segs) == 4 && segs[3] == "revocations":
			rt.kind = routeRevocations
			return rt
		case len(segs) == 5 && segs[3] == "revocations" && cursorRe.MatchString(segs[4]):
			rt.kind, rt.cursor = routeRevocations, segs[4]
			return rt
		case len(segs) == 4 && segs[3] == "names":
			rt.kind = routeNames
			return rt
		case len(segs) == 5 && segs[3] == "names" && cursorRe.MatchString(segs[4]):
			rt.kind, rt.cursor = routeNames, segs[4]
			return rt
		case len(segs) == 5 && segs[3] == "licenses" && release.ValidName(segs[4]) == nil:
			rt.kind, rt.name = routeLicense, segs[4]
			return rt
		case len(segs) == 5 && segs[3] == "usage" && release.ValidName(segs[4]) == nil:
			rt.kind, rt.name = routeUsage, segs[4]
			return rt
		}
		return route{}
	}
	switch len(segs) {
	case 4:
		if segs[2] == ".well-known" && segs[3] == wellKnownFn {
			rt.kind = routeWellKnown
			return rt
		}
	case 5:
		rt.kind, rt.duckdbVersion, rt.platform = routeFlat, segs[2], segs[3]
		if !oldFile(&rt, segs[4]) {
			return route{}
		}
	case 7:
		rt.kind, rt.name, rt.extVersion, rt.duckdbVersion, rt.platform = routeVersioned, segs[2], segs[3], segs[4], segs[5]
		name := rt.name
		if !oldFile(&rt, segs[6]) || rt.name != name || release.ValidExtVersion(rt.extVersion) != nil {
			return route{}
		}
	default:
		return route{}
	}
	if release.ValidName(rt.name) != nil || release.ValidPlatform(rt.platform) != nil ||
		store.ValidDuckDBVersion(rt.duckdbVersion) != nil {
		return route{}
	}
	return rt
}

func oldFile(rt *route, f string) bool {
	switch {
	case strings.HasSuffix(f, gzSuffix):
		rt.name, rt.gz = strings.TrimSuffix(f, gzSuffix), true
	case strings.HasSuffix(f, extSuffix):
		rt.name = strings.TrimSuffix(f, extSuffix)
	default:
		return false
	}
	return rt.name != ""
}

// indexRoute is spec 0050's routes, written out the way the old parser was: the paths that were no
// route before and are one now. It shares nothing with the table but the grammars of a name, a
// version and a platform. The two oracles never both answer a path (sameAsOld holds that), so the
// index took no path that had an answer.
func indexRoute(r *http.Request) route {
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.Fragment != "" || !strings.HasPrefix(r.RequestURI, "/") {
		return route{}
	}
	p := r.URL.EscapedPath()
	if strings.ContainsAny(p, "%\\") {
		return route{}
	}
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for _, s := range segs {
		if s == "" || s == "." || s == ".." {
			return route{}
		}
	}
	if len(segs) < 4 || store.ValidName(segs[0]) != nil || store.ValidName(segs[1]) != nil {
		return route{}
	}
	rt := route{tenant: segs[0], channel: segs[1]}
	infoName := func(f string) (string, bool) {
		name, ok := strings.CutSuffix(f, ".info.json")
		return name, ok && release.ValidName(name) == nil
	}
	hex64 := func(s string) bool {
		for _, c := range s {
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
		return len(s) == 64
	}
	build := func(version, platform string) bool {
		return store.ValidDuckDBVersion(version) == nil && release.ValidPlatform(platform) == nil
	}
	ok := false
	switch rest := segs[2:]; {
	case len(rest) == 2 && rest[0] == "-" && rest[1] == "index.info.json":
		rt.kind, ok = routeIndexRoot, true
	case len(rest) == 3 && rest[0] == "-" && rest[1] == "index":
		rt.kind = routeIndexPart
		rt.name, ok = infoName(rest[2])
	case len(rest) == 4 && rest[0] == "-" && rest[1] == "artifacts":
		rt.kind, rt.name, rt.sha256 = routeArtifact, rest[2], rest[3]
		ok = release.ValidName(rt.name) == nil && hex64(rt.sha256)
	case len(rest) == 3:
		rt.kind, rt.duckdbVersion, rt.platform = routeInfo, rest[0], rest[1]
		rt.name, ok = infoName(rest[2])
		ok = ok && build(rt.duckdbVersion, rt.platform)
	case len(rest) == 5:
		rt.kind, rt.extVersion, rt.duckdbVersion, rt.platform = routeInfoVersioned, rest[1], rest[2], rest[3]
		rt.name, ok = infoName(rest[4])
		ok = ok && rt.name == rest[0] && release.ValidExtVersion(rt.extVersion) == nil && build(rt.duckdbVersion, rt.platform)
	}
	if !ok {
		return route{}
	}
	return rt
}

// requestsOf is a request target as the parser can meet it: read off the wire by net/http, which is
// what a listener hands the handler, and built from url.Parse, which reaches the fields the wire
// form never sets (a fragment). A target net/http refuses gives only the second.
func requestsOf(target string) []*http.Request {
	var out []*http.Request
	if !strings.ContainsAny(target, " \r\n") {
		if r, err := http.ReadRequest(bufio.NewReader(strings.NewReader("GET " + target + " HTTP/1.1\r\nHost: kista.example\r\n\r\n"))); err == nil {
			out = append(out, r)
		}
	}
	if u, err := url.Parse(target); err == nil {
		out = append(out, &http.Request{Method: http.MethodGet, URL: u, RequestURI: target, Host: "kista.example"})
	}
	return out
}

// sameAsOld fails when the parser and the oracles differ on a target, and returns the answer. The
// parser answers what the old one did, with one difference, written out and not hidden: the paths
// of spec 0050's index, which were no route (indexRoute), are routes of the new kinds.
func sameAsOld(t testing.TB, target string) (route, bool) {
	t.Helper()
	var got route
	rs := requestsOf(target)
	for _, r := range rs {
		got = parseRoute(r, layout.Server{})
		want, added := oldParseRoute(r), indexRoute(r)
		if added.kind != routeNone {
			if want.kind != routeNone {
				t.Fatalf("%q: a route of spec 0050 (%+v) took a path that had an answer (%+v)", target, added, want)
			}
			want = added
		}
		if got != want {
			t.Fatalf("%q: parseRoute %+v, want %+v (before spec 0051, with spec 0050's routes)", target, got, want)
		}
	}
	return got, len(rs) > 0
}

const (
	hex64a  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	long64  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	long512 = long64 + long64 + long64 + long64 + long64 + long64 + long64 + long64
)

// TestRouteGolden is the route grammar written out on a multi-tenant server: every kind of route in
// both layouts, and the refusals. Each answer is also the old parser's.
func TestRouteGolden(t *testing.T) {
	at := func(kind routeKind) route { return route{kind: kind, tenant: "main", channel: "prod"} }
	flat := func(name string, gz bool) route {
		rt := at(routeFlat)
		rt.duckdbVersion, rt.platform, rt.name, rt.gz = "v2.0.0", "linux_amd64", name, gz
		return rt
	}
	versioned := func(version string, gz bool) route {
		rt := flat("acl", gz)
		rt.kind, rt.extVersion = routeVersioned, version
		return rt
	}
	with := func(rt route, set func(*route)) route { set(&rt); return rt }
	if info.RootPath != "-/index.info.json" || info.PartPath("acl") != "-/index/acl.info.json" ||
		info.ArtifactPath("acl", hex64a) != "-/artifacts/acl/"+hex64a {
		t.Fatal("the index's paths are not internal/info's")
	}
	for target, want := range map[string]route{
		"/healthz": {kind: routeHealthz},
		"/readyz":  {kind: routeReadyz},
		"/main/prod/.well-known/duckdb-extension-repo.json": at(routeWellKnown),
		"/main/prod/-/licenses":                             at(routeLicenses),
		"/main/prod/-/licenses/acl":                         with(at(routeLicense), func(rt *route) { rt.name = "acl" }),
		"/main/prod/-/usage/acl":                            with(at(routeUsage), func(rt *route) { rt.name = "acl" }),
		"/main/prod/-/revocations":                          at(routeRevocations),
		"/main/prod/-/revocations/abc_-123":                 with(at(routeRevocations), func(rt *route) { rt.cursor = "abc_-123" }),
		"/main/prod/-/revocations/" + long512:               with(at(routeRevocations), func(rt *route) { rt.cursor = long512 }),
		"/main/prod/-/names":                                at(routeNames),
		"/main/prod/-/names/abc_-123":                       with(at(routeNames), func(rt *route) { rt.cursor = "abc_-123" }),
		"/main/prod/-/names/-":                              with(at(routeNames), func(rt *route) { rt.cursor = "-" }),
		// the index (spec 0050)
		"/main/prod/-/index.info.json":                at(routeIndexRoot),
		"/main/prod/-/index/acl.info.json":            with(at(routeIndexPart), func(rt *route) { rt.name = "acl" }),
		"/main/prod/-/index/" + long64 + ".info.json": with(at(routeIndexPart), func(rt *route) { rt.name = long64 }),
		"/main/prod/-/artifacts/acl/" + hex64a:        with(at(routeArtifact), func(rt *route) { rt.name, rt.sha256 = "acl", hex64a }),
		"/main/prod/v2.0.0/linux_amd64/acl.info.json": with(flat("acl", false), func(rt *route) { rt.kind = routeInfo }),
		"/main/prod/acl/1.4.2/v2.0.0/linux_amd64/acl.info.json": with(versioned("1.4.2", false), func(rt *route) {
			rt.kind = routeInfoVersioned
		}),
		"/main/prod/acl/-/v2.0.0/linux_amd64/acl.info.json": with(versioned("-", false), func(rt *route) { rt.kind = routeInfoVersioned }),
		// the flat layout
		"/main/prod/v2.0.0/linux_amd64/acl.duckdb_extension":    flat("acl", false),
		"/main/prod/v2.0.0/linux_amd64/acl.duckdb_extension.gz": flat("acl", true),
		"/main/prod/0123456789/linux_amd64/acl.duckdb_extension": with(flat("acl", false), func(rt *route) {
			rt.duckdbVersion = "0123456789"
		}),
		"/main/prod/v2.0.0/linux_amd64/" + long64 + ".duckdb_extension": flat(long64, false),
		// the versioned layout
		"/main/prod/acl/1.4.2/v2.0.0/linux_amd64/acl.duckdb_extension":    versioned("1.4.2", false),
		"/main/prod/acl/1.4.2/v2.0.0/linux_amd64/acl.duckdb_extension.gz": versioned("1.4.2", true),
		"/main/prod/acl/-/v2.0.0/linux_amd64/acl.duckdb_extension":        versioned("-", false), // "-" is a version
		"/main/prod/acl/licenses/v2.0.0/linux_amd64/acl.duckdb_extension": versioned("licenses", false),
		// names of the prefix
		"/a/b/-/licenses":                      {kind: routeLicenses, tenant: "a", channel: "b"},
		"/0-x/" + long64[:63] + "/-/usage/acl": with(at(routeUsage), func(rt *route) { rt.tenant, rt.channel, rt.name = "0-x", long64[:63], "acl" }),

		// the refusals (spec 0053 phase 2: <prefix>/-/usage, a downstream's daily aggregate, too)
		"/main/prod/-/usage":        {},
		"/":                         {},
		"/main":                     {},
		"/main/prod":                {},
		"/main/prod/":               {},
		"/main/prod/-":              {},
		"/main/prod/.well-known":    {},
		"/healthz/":                 {},
		"/readyz/x":                 {},
		"/main/prod/healthz":        {},
		"/healthz?x":                {},
		"/main/prod/-/licenses/":    {},
		"/main/prod/-/licenses?":    {},
		"/main/prod/-/licenses?a=b": {},
		"/main/prod/-/licenses#f":   {},
		"//main/prod/-/licenses":    {},
		"/main//prod/-/licenses":    {},
		"/main/prod//-/licenses":    {},
		"/main/prod/-//licenses":    {},
		"/main/./prod/-/licenses":   {},
		"/main/prod/../-/licenses":  {},
		"/main/prod/-/licenses/..":  {},
		"/main/prod/-/licenses/.":   {},
		"/main/prod/%2D/licenses":   {},
		"/main/prod/-/licen%73es":   {},
		"/ma%69n/prod/-/licenses":   {},
		"/main/prod/-/licenses%2F":  {},
		"/main/prod\\-/licenses":    {},
		"/main/prod/-/licenses\\":   {},
		"main/prod/-/licenses":      {},
		"*":                         {},
		"http://kista.example/main/prod/-/licenses": {},
		// names the prefix refuses
		"/Main/prod/-/licenses":                         {},
		"/main/Prod/-/licenses":                         {},
		"/-/prod/-/licenses":                            {},
		"/main/-/-/licenses":                            {},
		"/-main/prod/-/licenses":                        {},
		"/main/pr_od/-/licenses":                        {},
		"/" + long64 + "/prod/-/licenses":               {},
		"/main/" + long64 + "/-/licenses":               {},
		"/api/prod/-/licenses":                          {},
		"/main/api/-/licenses":                          {},
		"/ui/prod/-/licenses":                           {},
		"/admin/prod/-/licenses":                        {},
		"/healthz/prod/-/licenses":                      {},
		"/main/readyz/-/licenses":                       {},
		"/metrics/prod/-/licenses":                      {},
		"/static/prod/-/licenses":                       {},
		"/.well-known/prod/-/licenses":                  {},
		"/.well-known/duckdb-extension-repo.json":       {},
		"/prod/.well-known/duckdb-extension-repo.json":  {}, // a multi-tenant server has no short form
		"/prod/-/licenses":                              {},
		"/prod/v2.0.0/linux_amd64/acl.duckdb_extension": {},
		// under "-"
		"/main/prod/-/licences":                                    {},
		"/main/prod/-/Licenses":                                    {},
		"/main/prod/-/licenses/acl/x":                              {},
		"/main/prod/-/licenses/ACL":                                {},
		"/main/prod/-/licenses/http":                               {}, // an alias DuckDB never requests
		"/main/prod/-/licenses/" + long64 + "a":                    {},
		"/main/prod/-/usage/a-b":                                   {},
		"/main/prod/-/revocations/a.b":                             {},
		"/main/prod/-/revocations/a=":                              {},
		"/main/prod/-/revocations/" + long512 + "a":                {},
		"/main/prod/-/revocations/abc/def":                         {},
		"/main/prod/-/names/a+b":                                   {},
		"/main/prod/-/v2.0.0/acl.duckdb_extension":                 {},
		"/main/prod/-/1.0.0/v2.0.0/linux_amd64/-.duckdb_extension": {},
		// the index
		"/main/prod/-/index":                                           {},
		"/main/prod/-/index.info.json/":                                {},
		"/main/prod/-/index.info.json/acl":                             {},
		"/main/prod/-/index.info.json.gz":                              {},
		"/main/prod/-/Index.info.json":                                 {},
		"/main/prod/index.info.json":                                   {},
		"/main/prod/-/index/acl":                                       {},
		"/main/prod/-/index/acl.json":                                  {},
		"/main/prod/-/index/.info.json":                                {},
		"/main/prod/-/index/ACL.info.json":                             {},
		"/main/prod/-/index/http.info.json":                            {},
		"/main/prod/-/index/" + long64 + "a.info.json":                 {},
		"/main/prod/-/index/acl.info.json/x":                           {},
		"/main/prod/-/index/acl.info.json.gz":                          {},
		"/main/prod/-/artifacts":                                       {},
		"/main/prod/-/artifacts/acl":                                   {},
		"/main/prod/-/artifacts/" + hex64a:                             {},
		"/main/prod/-/artifacts/acl/" + hex64a[:63]:                    {},
		"/main/prod/-/artifacts/acl/" + hex64a + "0":                   {},
		"/main/prod/-/artifacts/acl/" + strings.ToUpper(hex64a):        {},
		"/main/prod/-/artifacts/acl/" + hex64a[:63] + "g":              {},
		"/main/prod/-/artifacts/ACL/" + hex64a:                         {},
		"/main/prod/-/artifacts/acl/" + hex64a + "/x":                  {},
		"/main/prod/-/artifact/acl/" + hex64a:                          {},
		"/main/prod/artifacts/acl/" + hex64a:                           {},
		"/main/prod/v2.0.0/linux_amd64/acl.info.json.gz":               {},
		"/main/prod/v2.0.0/linux_amd64/.info.json":                     {},
		"/main/prod/v2.0.0/linux_amd64/http.info.json":                 {},
		"/main/prod/v2.0.0/wasm_mvp/acl.info.json":                     {},
		"/main/prod/latest/linux_amd64/acl.info.json":                  {},
		"/main/prod/v2.0.0/linux_amd64/acl.info":                       {},
		"/main/prod/v2.0.0/linux_amd64/acl.duckdb_extension.info.json": {},
		"/main/prod/acl/1.4.2/v2.0.0/linux_amd64/other.info.json":      {},
		"/main/prod/acl/1~4/v2.0.0/linux_amd64/acl.info.json":          {},
		"/main/prod/-/1.4.2/v2.0.0/linux_amd64/-.info.json":            {},
		"/main/prod/-/v2.0.0/acl.info.json":                            {},
		"/prod/-/index.info.json":                                      {}, // a multi-tenant server has no short form
		// .well-known
		"/main/prod/.well-known/duckdb-extension-repo.json/":      {},
		"/main/prod/.well-known/duckdb-extension-repo.json/x":     {},
		"/main/prod/.well-known/other.json":                       {},
		"/main/prod/well-known/duckdb-extension-repo.json":        {},
		"/main/prod/.well-known/linux_amd64/acl.duckdb_extension": {},
		// a build's file
		"/main/prod/v2.0.0/linux_amd64/acl":                                          {},
		"/main/prod/v2.0.0/linux_amd64/acl.duckdb_extension/":                        {},
		"/main/prod/v2.0.0/linux_amd64/acl.duckdb_extension.gz.gz":                   {},
		"/main/prod/v2.0.0/linux_amd64/acl.duckdb_extension.zip":                     {},
		"/main/prod/v2.0.0/linux_amd64/.duckdb_extension":                            {},
		"/main/prod/v2.0.0/linux_amd64/.duckdb_extension.gz":                         {},
		"/main/prod/v2.0.0/linux_amd64/ACL.duckdb_extension":                         {},
		"/main/prod/v2.0.0/linux_amd64/a-b.duckdb_extension":                         {},
		"/main/prod/v2.0.0/linux_amd64/http.duckdb_extension":                        {},
		"/main/prod/v2.0.0/linux_amd64/" + long64 + "a.duckdb_extension":             {},
		"/main/prod/v2.0.0/wasm_mvp/acl.duckdb_extension":                            {},
		"/main/prod/v2.0.0/Linux/acl.duckdb_extension":                               {},
		"/main/prod/2.0.0/linux_amd64/acl.duckdb_extension":                          {},
		"/main/prod/latest/linux_amd64/acl.duckdb_extension":                         {},
		"/main/prod/012345678/linux_amd64/acl.duckdb_extension":                      {},
		"/main/prod/v2.0.0/acl.duckdb_extension":                                     {},
		"/main/prod/x/v2.0.0/linux_amd64/acl.duckdb_extension":                       {},
		"/main/prod/acl/1.4.2/v2.0.0/linux_amd64/other.duckdb_extension":             {},
		"/main/prod/acl/1.4.2/v2.0.0/linux_amd64/acl.duckdb_extension/x":             {},
		"/main/prod/acl/1.4.2/x/v2.0.0/linux_amd64/acl.duckdb_extension":             {},
		"/main/prod/acl/1~4/v2.0.0/linux_amd64/acl.duckdb_extension":                 {},
		"/main/prod/acl/" + long64 + "a/v2.0.0/linux_amd64/acl.duckdb_extension":     {},
		"/main/prod/acl/1.4.2/v2.0.0/wasm_eh/acl.duckdb_extension":                   {},
		"/main/prod/acl/1.4.2/latest/linux_amd64/acl.duckdb_extension":               {},
		"/main/prod/http/1.4.2/v2.0.0/linux_amd64/http.duckdb_extension":             {},
		"/main/prod/.well-known/1.0/v2.0.0/linux_amd64/.well-known.duckdb_extension": {},
		"/main/prod/" + strings.Repeat("a/", 4000) + "acl.duckdb_extension":          {},
	} {
		got, ok := sameAsOld(t, target)
		if !ok {
			t.Errorf("%q: no request can carry it", target)
		}
		if got != want {
			t.Errorf("%q: %+v, want %+v", target, got, want)
		}
	}
}

// routeSegments is what the generated paths are made of: every literal of the grammar, valid and
// invalid values of every captured segment, and the hostile ones.
var routeSegments = []string{
	"main", "prod", "a", "0", "acme-1", "api", "ui", "admin", "healthz", "readyz", "metrics", "static", "Main", "-main", "a_b",
	"-", ".well-known", wellKnownFn, "licenses", "usage", "revocations", "names", "index", "artifacts", "index.info.json",
	"v2.0.0", "v2.0.1-rc1", "0123456789", "012345678", "2.0.0", "latest",
	"linux_amd64", "osx_arm64", "wasm_mvp", "wasm", "Linux",
	"acl", "tresor", "http", "nul", "ACL", "a-b",
	"1.4.2", "1.0+b_1", "v1", "1~4",
	"acl.duckdb_extension", "acl.duckdb_extension.gz", "tresor.duckdb_extension", "http.duckdb_extension", "-.duckdb_extension",
	".duckdb_extension", ".duckdb_extension.gz", "acl.duckdb_extension.gz.gz", "acl.info.json", "v2.0.0.duckdb_extension",
	"http.info.json", ".info.json", "acl.info.json.gz", hex64a, hex64a[:63], hex64a + "0",
	"abc_-123", "a=", "a.b",
	"", "", ".", "..", "...", "%2e", "%2F", "a%2Fb", "%", "a\\b", "\\", "~", "a;b", "a:b", "@", "a,b", "a'b", "a\"b", "é", "\x00", "\x7f",
	long64, long64[:63], long64 + "a", long512, long512 + "a", long64 + ".duckdb_extension", long64 + "a.duckdb_extension",
}

// restSegments are the segments the exhaustive rests under a prefix are made of: the literals of the
// table, and values each captured segment takes and refuses.
var restSegments = []string{
	"-", ".well-known", wellKnownFn, "licenses", "usage", "revocations", "names", "index", "artifacts", "index.info.json", "main", "prod",
	"v2.0.0", "0123456789", "012345678", "latest", "linux_amd64", "wasm_mvp", "Linux", "acl", "http", "ACL", "a-b", "1.4.2",
	"acl.duckdb_extension", "acl.duckdb_extension.gz", "http.duckdb_extension", ".duckdb_extension", "acl.duckdb_extension.gz.gz", "acl.info.json",
	"http.info.json", ".info.json", hex64a, hex64a[:63],
	"abc_-123", "a=", "a.b", "...", "~", long64, long64 + "a", long512, long512 + "a", long64 + ".duckdb_extension",
}

// routeBases are valid paths of every route: mutated one segment at a time below.
var routeBases = []string{
	"/healthz", "/readyz",
	"/main/prod/.well-known/duckdb-extension-repo.json",
	"/main/prod/-/licenses", "/main/prod/-/licenses/acl", "/main/prod/-/usage", "/main/prod/-/usage/acl",
	"/main/prod/-/revocations", "/main/prod/-/revocations/abc_-123", "/main/prod/-/names", "/main/prod/-/names/abc_-123",
	"/main/prod/v2.0.0/linux_amd64/acl.duckdb_extension", "/main/prod/0123456789/osx_arm64/tresor.duckdb_extension.gz",
	"/main/prod/acl/1.4.2/v2.0.0/linux_amd64/acl.duckdb_extension", "/main/prod/acl/-/v2.0.0/linux_amd64/acl.duckdb_extension.gz",
	// the index (spec 0050)
	"/main/prod/-/index.info.json", "/main/prod/-/index/acl.info.json", "/main/prod/-/artifacts/acl/" + hex64a,
	"/main/prod/v2.0.0/linux_amd64/acl.info.json", "/main/prod/acl/1.4.2/v2.0.0/linux_amd64/acl.info.json",
}

// routeCorpus is a large set of request targets around the grammar: every path of one and two
// segments at the root (the prefix step); every rest of two and three segments of restSegments under
// a valid prefix (the table: each row of those lengths exhaustively); every valid path with each
// segment replaced or dropped and a segment inserted at each place and appended, with the endings a
// client or an attacker adds (all of them on the valid and the shortened paths, one in turn on the
// others); and seeded random paths of up to nine segments. The fuzz target takes the search further;
// this set is sized to cost a few seconds under the race detector, which every CI job runs with.
var routeCorpus = sync.OnceValue(func() []string {
	seen := map[string]bool{}
	var out []string
	add := func(target string) {
		if !seen[target] {
			seen[target] = true
			out = append(out, target)
		}
	}
	for _, t := range []string{"", "*", "/", "//", "///", "?", "/?", "#", "main/prod/-/licenses", "http://kista.example/main/prod/-/licenses",
		"https://kista.example", "//kista.example/main/prod/-/licenses", "/\t", "/ ", "/main/prod/-/licenses ", "/%zz", "/main/prod/-/licenses/%"} {
		add(t)
	}
	for _, a := range routeSegments {
		add("/" + a)
		for _, b := range routeSegments {
			add("/" + a + "/" + b)
		}
	}
	for _, a := range restSegments {
		for _, b := range restSegments {
			add("/main/prod/" + a + "/" + b)
			for _, c := range restSegments {
				add("/main/prod/" + a + "/" + b + "/" + c)
			}
		}
	}
	endings := []string{"/", "//", "/.", "/..", "?", "?a=b", "#", "#f", "%20", "%2F", "\\", ".gz", ";a", "/-", "/-/licenses"}
	n := 0
	mutant := func(segs []string, every bool) {
		p := "/" + strings.Join(segs, "/")
		add(p)
		if !every { // one ending, each in its turn
			n++
			add(p + endings[n%len(endings)])
			return
		}
		add("/" + p)
		add(p[1:])
		for _, e := range endings {
			add(p + e)
		}
	}
	for _, base := range routeBases {
		segs := strings.Split(base[1:], "/")
		mutant(segs, true)
		for i := range segs {
			mutant(append(append([]string{}, segs[:i]...), segs[i+1:]...), true)
			for _, s := range routeSegments {
				repl := append([]string{}, segs...)
				repl[i] = s
				mutant(repl, false)
				mutant(append(append(append([]string{}, segs[:i]...), s), segs[i:]...), false)
			}
		}
		for _, s := range routeSegments {
			mutant(append(append([]string{}, segs...), s), false)
		}
	}
	// random paths: half of the segments from a small set that often makes a route
	likely := []string{"main", "prod", "-", ".well-known", wellKnownFn, "licenses", "usage", "revocations", "names", "v2.0.0", "linux_amd64",
		"acl", "1.4.2", "acl.duckdb_extension", "acl.duckdb_extension.gz", "abc_-123", "index", "artifacts", "index.info.json", "acl.info.json", hex64a}
	rng := rand.New(rand.NewPCG(51, 0))
	for range 30000 {
		var b strings.Builder
		for n := 1 + rng.IntN(9); n > 0; n-- {
			b.WriteByte('/')
			if rng.IntN(2) == 0 {
				b.WriteString(likely[rng.IntN(len(likely))])
			} else {
				b.WriteString(routeSegments[rng.IntN(len(routeSegments))])
			}
		}
		add(b.String())
	}
	return out
})

// TestRouteSameAsBefore holds spec 0051's PR 0 to "no behaviour change": over the corpus the parser
// answers what the old one did, field by field, but for the paths of spec 0050's index, which were
// no route and are now the new kinds (sameAsOld names that difference). The corpus must reach every
// kind of route, both file forms, a cursor and the refusals, or the comparison proves little.
func TestRouteSameAsBefore(t *testing.T) {
	corpus := routeCorpus()
	kinds := map[routeKind]int{}
	var gz, cursors, carried int
	for _, target := range corpus {
		rt, ok := sameAsOld(t, target)
		if !ok {
			continue
		}
		carried++
		kinds[rt.kind]++
		if rt.gz {
			gz++
		}
		if rt.cursor != "" {
			cursors++
		}
	}
	for k := routeNone; k <= routeInfoVersioned; k++ {
		if kinds[k] < 2 {
			t.Errorf("the corpus reaches route %s %d times", k, kinds[k])
		}
	}
	if gz == 0 || cursors == 0 || kinds[routeNone] < 50000 || carried < 80000 {
		t.Errorf("the corpus: %d targets, %d carried, %d refused, %d gz, %d cursors", len(corpus), carried, kinds[routeNone], gz, cursors)
	}
	t.Logf("%d targets, %d carried by a request; by kind: %v", len(corpus), carried, kinds)
}

// TestRouteTable holds what the table's order rests on: a rule's literals are no value a captured
// segment takes, so a rule of captured segments never answers a path under "-" or ".well-known", and
// every kind of route under a prefix is in the table.
func TestRouteTable(t *testing.T) {
	kinds := map[routeKind]bool{}
	for _, ru := range routeTable {
		kinds[ru.kind] = true
		if len(ru.pat) == 0 {
			t.Errorf("route %s has an empty pattern", ru.kind)
			continue
		}
		captures := false
		for _, lit := range ru.pat {
			captures = captures || lit == ""
		}
		if captures != (ru.take != nil) {
			t.Errorf("route %s %q: a rule reads its captured segments, and only those", ru.kind, ru.pat)
		}
		lit := ru.pat[0]
		if lit == "" {
			continue
		}
		// the first segment of the flat layout is a DuckDB version, of the versioned one a name
		if store.ValidDuckDBVersion(lit) == nil || release.ValidName(lit) == nil {
			t.Errorf("route %s: its first segment %q is also a DuckDB version or an extension's name", ru.kind, lit)
		}
	}
	for k := routeWellKnown; k <= routeInfoVersioned; k++ {
		if !kinds[k] {
			t.Errorf("route %s is not in the table", k)
		}
	}
	if kinds[routeNone] || kinds[routeHealthz] || kinds[routeReadyz] {
		t.Error("a top-level route is in the table of routes under a prefix")
	}
}

// TestRouteOneRule holds what makes the order of the table's rows free: over the corpus no rest is
// accepted by two rules. A row added later that another shadows, or that shadows another, fails here.
func TestRouteOneRule(t *testing.T) {
	rests, accepted := 0, 0
	for _, target := range routeCorpus() {
		if strings.ContainsAny(target, "?#%\\ \t\r\n") || !strings.HasPrefix(target, "/main/prod/") {
			continue
		}
		rest := strings.Split(strings.TrimPrefix(target, "/main/prod/"), "/")
		if slices.ContainsFunc(rest, func(s string) bool { return s == "" || s == "." || s == ".." }) {
			continue
		}
		rests++
		var by []string
		for i := range routeTable {
			if rt := matchRest(routeTable[i:i+1], "main", "prod", rest); rt.kind != routeNone {
				by = append(by, strings.Join(routeTable[i].pat, "/"))
			}
		}
		if len(by) > 1 {
			t.Fatalf("%q is accepted by %d rules: %q", target, len(by), by)
		}
		accepted += len(by)
	}
	if rests < 50000 || accepted < 300 {
		t.Errorf("%d rests, %d accepted", rests, accepted)
	}
}

// TestRouteFallThrough holds the one property of matching the next rows depend on (spec 0050's
// <name>.info.json has the shapes of the flat and the versioned rows): a rule whose shape fits and
// whose take refuses does not end the search, in either order of the two rules.
func TestRouteFallThrough(t *testing.T) {
	suffix := func(kind routeKind, suffix string) routeRule {
		return routeRule{kind: kind, pat: []string{"", "", ""}, take: func(rt route, s []string) (route, bool) {
			rt.name = strings.TrimSuffix(s[2], suffix)
			return rt, rt.name != s[2]
		}}
	}
	// two test kinds, named by existing ones: a build's file and a file beside it
	build, info := suffix(routeFlat, ".duckdb_extension"), suffix(routeLicense, ".info.json")
	rest := func(file string) []string { return []string{"v2.0.0", "linux_amd64", file} }
	for _, table := range [][]routeRule{{build, info}, {info, build}} {
		for file, want := range map[string]route{
			"acl.duckdb_extension": {kind: routeFlat, tenant: "main", channel: "prod", name: "acl"},
			"acl.info.json":        {kind: routeLicense, tenant: "main", channel: "prod", name: "acl"},
			"acl.txt":              {},
		} {
			if got := matchRest(table, "main", "prod", rest(file)); got != want {
				t.Errorf("%s in a table that starts with %s: %+v, want %+v", file, table[0].kind, got, want)
			}
		}
	}
	// a refusing rule leaves nothing of what it read in the next rule's route
	leaky := routeRule{kind: routeUsage, pat: []string{"", "", ""}, take: func(rt route, s []string) (route, bool) {
		rt.cursor, rt.gz = s[0], true
		return rt, false
	}}
	if got, want := matchRest([]routeRule{leaky, build}, "main", "prod", rest("acl.duckdb_extension")),
		(route{kind: routeFlat, tenant: "main", channel: "prod", name: "acl"}); got != want {
		t.Errorf("after a rule that refuses: %+v, want %+v", got, want)
	}
	// and the real table: a rest of the flat shape that is no build's file falls through that row
	// to the info's, and one that is neither to none
	if got, want := matchRest(routeTable, "main", "prod", rest("acl.info.json")), (route{kind: routeInfo, tenant: "main", channel: "prod",
		duckdbVersion: "v2.0.0", platform: "linux_amd64", name: "acl"}); got != want {
		t.Errorf("acl.info.json beside a build: %+v, want %+v", got, want)
	}
	if got := matchRest(routeTable, "main", "prod", rest("acl.txt")); got != (route{}) {
		t.Errorf("acl.txt beside a build is no route: %+v", got)
	}
}

// FuzzParseRoute compares the parser with the one before spec 0051, and spec 0050's routes written
// out beside it, on any request target.
func FuzzParseRoute(f *testing.F) {
	for _, base := range routeBases {
		f.Add(base)
		f.Add(base + "/")
		f.Add(base + "?a=b")
	}
	for _, s := range []string{"", "*", "/", "/main/prod", "/main/prod/-", "/main/prod/-/licenses/%41", "/main/./prod/-/usage", "/a/b/../-/names",
		"/main/prod//-/names", "/main/prod/-/names#x", "http://kista.example/main/prod/-/licenses", "/prod/-/licenses", "/main\\prod/-/licenses",
		"/main/prod/acl/1.4.2/v2.0.0/linux_amd64/other.duckdb_extension", "/.well-known/duckdb-extension-repo.json"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, target string) {
		sameAsOld(t, target)
	})
}

// singleLayout is a single-tenant server's layout (spec 0051): its tenant main, and acme, a deleted
// tenant whose tombstone the store keeps.
var singleLayout = layout.New("https://kista.example").SingleTenant("main", []string{"acme"})

// TestRouteShortForm is the short form written out on a single-tenant server (spec 0051): a first
// segment that is a tenant's name is the long form, any other a channel of the default tenant; the
// top-level routes and words are what they are on any server.
func TestRouteShortForm(t *testing.T) {
	at := func(kind routeKind, tenant, channel string) route {
		return route{kind: kind, tenant: tenant, channel: channel}
	}
	lic := func(tenant, channel string) route { return at(routeLicenses, tenant, channel) }
	flat := route{kind: routeFlat, tenant: "main", channel: "prod", duckdbVersion: "v2.0.0", platform: "linux_amd64", name: "acl"}
	for target, want := range map[string]route{
		"/healthz": {kind: routeHealthz},
		"/readyz":  {kind: routeReadyz},
		// the short form and the long one: one route
		"/prod/-/licenses":                                   at(routeLicenses, "main", "prod"),
		"/main/prod/-/licenses":                              at(routeLicenses, "main", "prod"),
		"/prod/.well-known/duckdb-extension-repo.json":       at(routeWellKnown, "main", "prod"),
		"/prod/v2.0.0/linux_amd64/acl.duckdb_extension":      flat,
		"/main/prod/v2.0.0/linux_amd64/acl.duckdb_extension": flat,
		"/prod/-/index.info.json":                            at(routeIndexRoot, "main", "prod"),
		// a tombstone's name is the long form of a tenant that is gone: its channels answer 404
		"/acme/prod/-/licenses": lic("acme", "prod"),
		"/acme/-/licenses":      {},
		// an unknown first segment is a channel of main: no route under it
		"/other/prod/-/licenses": {},
		"/other/-/licenses":      lic("main", "other"),
		// the words a later release may take at the root are no names a channel is made with, but a
		// channel made before is served (spec 0051: creation rules only)
		"/livez/-/licenses":  lic("main", "livez"),
		"/v2/-/licenses":     lic("main", "v2"),
		"/auth/-/licenses":   lic("main", "auth"),
		"/oauth/-/licenses":  lic("main", "oauth"),
		"/login/-/licenses":  lic("main", "login"),
		"/assets/-/licenses": lic("main", "assets"),
		// the reserved words and the root's other segments are never a channel
		"/api/-/licenses":                         {},
		"/ui/-/licenses":                          {},
		"/admin/-/licenses":                       {},
		"/healthz/-/licenses":                     {},
		"/readyz/-/licenses":                      {},
		"/metrics/-/licenses":                     {},
		"/static/-/licenses":                      {},
		"/-/licenses":                             {},
		"/-/prod/-/licenses":                      {},
		"/.well-known/duckdb-extension-repo.json": {}, // the host's file: spec 0051's PR 5
		"/Prod/-/licenses":                        {},
		"/prod":                                   {},
		"/prod/":                                  {},
		"/":                                       {},
		"/main":                                   {},
		"/main/prod":                              {},
		"/main/-/licenses":                        {}, // main is a tenant's name: the long form, channel "-"
	} {
		rs := requestsOf(target)
		if len(rs) == 0 {
			t.Fatalf("%q: no request can carry it", target)
		}
		for _, r := range rs {
			if got := parseRoute(r, singleLayout); got != want {
				t.Errorf("%q: %+v, want %+v", target, got, want)
			}
		}
	}
	// a multi-tenant server has no short form, and its layout's zero value reads the long one alone
	if got := parseRoute(requestsOf("/prod/-/licenses")[0], layout.New("https://kista.example").SingleTenant("", []string{"acme"})); got != (route{}) {
		t.Errorf("a multi-tenant server reads a short path: %+v", got)
	}
}

// TestRouteShortSameAsLong holds the short form to the long one over the corpus (spec 0051: both
// become one parsed route before any decision): on a single-tenant server a request whose path's
// first segment is no tenant's name is read as the same request with the default tenant inserted
// before its path on a multi-tenant server, and any other request as a multi-tenant server reads
// it, which the old parser is the oracle of.
func TestRouteShortSameAsLong(t *testing.T) {
	names := map[string]bool{"main": true, "acme": true}
	kinds := map[routeKind]int{}
	for _, target := range routeCorpus() {
		for _, r := range requestsOf(target) {
			long := r
			p := r.URL.EscapedPath()
			first, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
			if strings.HasPrefix(p, "/") && p != "/healthz" && p != "/readyz" && !names[first] {
				u := *r.URL
				u.Path, u.RawPath = "/main"+u.Path, ""
				if r.URL.RawPath != "" {
					u.RawPath = "/main" + r.URL.RawPath
				}
				long = &http.Request{Method: r.Method, URL: &u, RequestURI: "/main" + r.RequestURI, Host: r.Host}
			}
			got, want := parseRoute(r, singleLayout), parseRoute(long, layout.Server{})
			if got != want {
				t.Fatalf("%q on a single-tenant server: %+v; %q on a multi-tenant one: %+v", target, got, long.URL.EscapedPath(), want)
			}
			if long != r {
				kinds[got.kind]++
			}
		}
	}
	// the short paths reach every kind of route under a prefix
	for k := routeWellKnown; k <= routeInfoVersioned; k++ {
		if kinds[k] < 2 {
			t.Errorf("the corpus's short paths reach route %s %d times", k, kinds[k])
		}
	}
}
