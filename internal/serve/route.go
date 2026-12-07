// Package serve is the HTTP server DuckDB installs from (spec 0006): .well-known and the extension
// paths of every channel, health, listeners and shutdown.
package serve

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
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
	// the index (spec 0050)
	routeIndexRoot     // <prefix>/-/index.info.json
	routeIndexPart     // <prefix>/-/index/<name>.info.json
	routeArtifact      // <prefix>/-/artifacts/<name>/<sha256>
	routeInfo          // <name>.info.json beside a build's file on the flat path
	routeInfoVersioned // and on the versioned path
)

// String is a route kind's name for metrics.
func (k routeKind) String() string {
	return [...]string{"none", "healthz", "readyz", "well-known", "extension", "extension-versioned", "license", "licenses", "usage", "usage-daily",
		"revocations", "names", "index-root", "index-part", "artifact", "info", "info-versioned"}[k]
}

// route is a parsed request path.
type route struct {
	kind                                      routeKind
	tenant, channel                           string
	name, extVersion, duckdbVersion, platform string
	gz                                        bool
	cursor                                    string // a paged route's cursor ("" for its first page)
	sha256                                    string // an artifact's hash
}

// cursorRe is a page cursor: base64url without padding.
var cursorRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,512}$`)

// sha256Re is an artifact's hash as its path names it: lowercase hex.
var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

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
	return matchRest(routeTable, tenant, channel, rest)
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
	take func(rt route, s []string) (route, bool)
}

// routeTable is every route under a channel's prefix, <prefix>/<rest>: a route is added here once,
// for every form of the prefix.
//
// A rule answers when the rest has its shape and its take accepts the segments; a rule whose shape
// fits and whose take refuses is passed over and the next one is tried. Today no rest is accepted by
// two rules, so the order of the rows decides nothing (a test holds both). The literal first
// segments, "-" and ".well-known", are no DuckDB version and no extension name, so a rule of
// captured segments never answers under them (spec 0012). The order would start to matter with two
// rules of one shape whose takes both accept some rest: spec 0050's <name>.info.json beside a build
// has the flat and the versioned shapes and stays apart from the build's file only by its suffix
// (a name holds no dot, so no file name ends in both).
//
// The rest never holds "%", "\", an empty or a dot segment: parseRoute refuses those before the
// table. Every grammar below refuses them too, so those guards protect a later row with a looser one.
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
	// the index (spec 0050): its root, a name's part, an icon or a document
	{kind: routeIndexRoot, pat: []string{"-", "index.info.json"}},
	{kind: routeIndexPart, pat: []string{"-", "index", ""}, take: func(rt route, s []string) (route, bool) {
		return rt, rt.infoFile(s[2]) && release.ValidName(rt.name) == nil
	}},
	{kind: routeArtifact, pat: []string{"-", "artifacts", "", ""}, take: func(rt route, s []string) (route, bool) {
		rt.name, rt.sha256 = s[2], s[3]
		return rt, release.ValidName(rt.name) == nil && sha256Re.MatchString(rt.sha256)
	}},
	// <duckdb version>/<platform>/<name>.duckdb_extension[.gz]
	{kind: routeFlat, pat: []string{"", "", ""}, take: func(rt route, s []string) (route, bool) {
		rt.duckdbVersion, rt.platform = s[0], s[1]
		return rt, rt.file(s[2]) && rt.validBuild()
	}},
	// <name>/<extension version>/<duckdb version>/<platform>/<name>.duckdb_extension[.gz]
	{kind: routeVersioned, pat: []string{"", "", "", "", ""}, take: func(rt route, s []string) (route, bool) {
		rt.extVersion, rt.duckdbVersion, rt.platform = s[1], s[2], s[3]
		return rt, rt.file(s[4]) && rt.name == s[0] && release.ValidExtVersion(rt.extVersion) == nil && rt.validBuild()
	}},
	// a build's info (spec 0050): the build's path in either layout, with <name>.info.json for the
	// file's name
	{kind: routeInfo, pat: []string{"", "", ""}, take: func(rt route, s []string) (route, bool) {
		rt.duckdbVersion, rt.platform = s[0], s[1]
		return rt, rt.infoFile(s[2]) && rt.validBuild()
	}},
	{kind: routeInfoVersioned, pat: []string{"", "", "", "", ""}, take: func(rt route, s []string) (route, bool) {
		rt.extVersion, rt.duckdbVersion, rt.platform = s[1], s[2], s[3]
		return rt, rt.infoFile(s[4]) && rt.name == s[0] && release.ValidExtVersion(rt.extVersion) == nil && rt.validBuild()
	}},
}

// matchRest finds the route of the rest of a path under a channel's prefix in a table of rules.
func matchRest(table []routeRule, tenant, channel string, rest []string) route {
	for i := range table {
		ru := &table[i]
		if !ru.shape(rest) {
			continue
		}
		rt := route{kind: ru.kind, tenant: tenant, channel: channel}
		if ru.take == nil {
			return rt
		}
		if rt, ok := ru.take(rt, rest); ok {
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
func takeName(rt route, s []string) (route, bool) {
	rt.name = s[len(s)-1]
	return rt, release.ValidName(rt.name) == nil
}

// takeCursor reads the last segment as a page cursor.
func takeCursor(rt route, s []string) (route, bool) {
	rt.cursor = s[len(s)-1]
	return rt, cursorRe.MatchString(rt.cursor)
}

// validBuild checks the segments both layouts of a build's file share.
func (rt *route) validBuild() bool {
	return release.ValidName(rt.name) == nil && release.ValidPlatform(rt.platform) == nil &&
		store.ValidDuckDBVersion(rt.duckdbVersion) == nil
}

// infoFile parses "<name>.info.json" into rt.name.
func (rt *route) infoFile(f string) bool {
	rt.name = strings.TrimSuffix(f, info.Suffix)
	return rt.name != "" && rt.name != f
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
