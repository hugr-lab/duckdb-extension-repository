// Package serve is the HTTP server DuckDB installs from (spec 0006): .well-known and the extension
// paths of every channel, health, listeners and shutdown.
package serve

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/layout"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

type routeKind int

const (
	routeNone routeKind = iota
	routeHealthz
	routeReadyz
	routeWellKnown
	routeFlat
	routeVersioned
	routeLicense  // <prefix>/-/licenses/<name> (spec 0012)
	routeLicenses // <prefix>/-/licenses
	routeUsage    // <prefix>/-/usage/<name> (spec 0012 phase 1b)
	routeDaily    // <prefix>/-/usage (spec 0012 phase 1c)
	// <prefix>/-/revocations[/<cursor>] (spec 0039): paged by path, as no route takes a query
	routeRevocations
	routeNames // <prefix>/-/names[/<cursor>] (spec 0039 PR 2)
)

// String is a route kind's name for metrics.
func (k routeKind) String() string {
	return [...]string{"none", "healthz", "readyz", "well-known", "extension", "extension-versioned", "license", "licenses", "usage", "usage-daily",
		"revocations", "names"}[k]
}

// route is a parsed request path.
type route struct {
	kind                                      routeKind
	tenant, channel                           string
	name, extVersion, duckdbVersion, platform string
	gz                                        bool
	cursor                                    string // a paged route's cursor ("" for its first page)
}

// cursorRe is a page cursor: base64url without padding.
var cursorRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,512}$`)

const (
	extSuffix   = ".duckdb_extension"
	gzSuffix    = ".duckdb_extension.gz"
	wellKnownFn = "duckdb-extension-repo.json"
)

// parseRoute matches the request target exactly as sent: no unescaping, no cleaning. Anything that
// does not match a grammar is routeNone. It works in two steps (spec 0051): the top-level routes and
// the channel's prefix, then the rest of the path against routeTable, which never learns what form
// the prefix had.
func parseRoute(r *http.Request) route {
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
	// the prefix: the one place that knows where a channel is in a path
	tenant, channel, rest, ok := layout.Server{}.Split(segs)
	if !ok {
		return route{}
	}
	return matchRest(tenant, channel, rest)
}

// routeRule is one route under a channel's prefix: the shape of the rest of the path, and what it
// takes from it.
type routeRule struct {
	kind routeKind
	// pat is the rest, segment by segment: a literal, or "" for a segment take reads. No request
	// segment is empty, so "" is never a literal.
	pat []string
	// take fills the route from the rest and reports whether its segments are valid; nil for a rule
	// of literals alone.
	take func(rt *route, s []string) bool
}

// routeTable is every route under a channel's prefix, <prefix>/<rest>: a route is added here once,
// for every form of the prefix. The first rule whose shape and take both accept the rest is the
// route. The literal first segments, "-" and ".well-known", are no DuckDB version and no extension
// name, so a rule of captured segments never answers under them (spec 0012; a test holds it).
var routeTable = []routeRule{
	{kind: routeWellKnown, pat: []string{".well-known", wellKnownFn}},
	{kind: routeLicenses, pat: []string{"-", "licenses"}},
	{kind: routeLicense, pat: []string{"-", "licenses", ""}, take: takeName},
	{kind: routeDaily, pat: []string{"-", "usage"}},
	{kind: routeUsage, pat: []string{"-", "usage", ""}, take: takeName},
	{kind: routeRevocations, pat: []string{"-", "revocations"}},
	{kind: routeRevocations, pat: []string{"-", "revocations", ""}, take: takeCursor},
	{kind: routeNames, pat: []string{"-", "names"}},
	{kind: routeNames, pat: []string{"-", "names", ""}, take: takeCursor},
	// <duckdb version>/<platform>/<name>.duckdb_extension[.gz]
	{kind: routeFlat, pat: []string{"", "", ""}, take: func(rt *route, s []string) bool {
		rt.duckdbVersion, rt.platform = s[0], s[1]
		return rt.file(s[2]) && rt.validBuild()
	}},
	// <name>/<extension version>/<duckdb version>/<platform>/<name>.duckdb_extension[.gz]
	{kind: routeVersioned, pat: []string{"", "", "", "", ""}, take: func(rt *route, s []string) bool {
		rt.extVersion, rt.duckdbVersion, rt.platform = s[1], s[2], s[3]
		return rt.file(s[4]) && rt.name == s[0] && release.ValidExtVersion(rt.extVersion) == nil && rt.validBuild()
	}},
}

// matchRest finds the route of the rest of a path under a channel's prefix.
func matchRest(tenant, channel string, rest []string) route {
	for i := range routeTable {
		ru := &routeTable[i]
		if !ru.shape(rest) {
			continue
		}
		rt := route{kind: ru.kind, tenant: tenant, channel: channel}
		if ru.take == nil || ru.take(&rt, rest) {
			return rt
		}
	}
	return route{}
}

// shape reports whether the rest has the rule's length and literals.
func (ru *routeRule) shape(rest []string) bool {
	if len(rest) != len(ru.pat) {
		return false
	}
	for i, lit := range ru.pat {
		if lit != "" && lit != rest[i] {
			return false
		}
	}
	return true
}

// takeName reads the last segment as an extension's name.
func takeName(rt *route, s []string) bool {
	rt.name = s[len(s)-1]
	return release.ValidName(rt.name) == nil
}

// takeCursor reads the last segment as a page cursor.
func takeCursor(rt *route, s []string) bool {
	rt.cursor = s[len(s)-1]
	return cursorRe.MatchString(rt.cursor)
}

// validBuild checks the segments both layouts of a build's file share.
func (rt *route) validBuild() bool {
	return release.ValidName(rt.name) == nil && release.ValidPlatform(rt.platform) == nil &&
		store.ValidDuckDBVersion(rt.duckdbVersion) == nil
}

// file parses "<name>.duckdb_extension[.gz]" into rt.name and rt.gz.
func (rt *route) file(f string) bool {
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
