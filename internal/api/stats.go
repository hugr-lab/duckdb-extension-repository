package api

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Download statistics (spec 0010 phase 2a): readable with audit on the tenant (everything), or with
// admin or promote on an extension by a token's principal (those names, in the channels the grants
// cover; spec 0053 phase 5b-1: publish is no grant's); server administrators read everything.

// maxStatsDays and maxStatsRows bound one answer (spec 0053 phase 5c-2, P33: the API's bounds, not
// limits on what is stored): the days from..to spans, and the rows it holds (a test lowers the rows:
// Handler.statsRows).
const (
	maxStatsDays = 366
	maxStatsRows = 100000
)

var (
	statsDims  = []string{"day", "channel", "source", "extension", "version", "platform", "duckdb_version"}
	statsVerbs = []string{store.VerbAdmin, store.VerbPromote}
)

// statsScope is what a caller may read: everything, or the (channel, extension) pairs its grants
// cover, its grants on extension groups included (spec 0017).
type statsScope struct {
	all           bool
	c             caller
	held          auth.Held
	plain, groups []store.Grant // the grants giving statistics
	cache         map[[2]string]bool
	// typ is the package type asked about (spec 0034: the extension dimension is (type, name))
	typ string
}

func (s *statsScope) allow(channel, ext string) bool {
	if s.all {
		return true
	}
	k := [2]string{channel, ext}
	if v, ok := s.cache[k]; ok {
		return v
	}
	res := authz.Resource{Tenant: s.c.tenant.Name, Channel: channel, Package: ext, PackageType: s.typ}
	v := slices.ContainsFunc(statsVerbs, func(verb string) bool { return authz.Covers(s.held, verb, res) })
	s.cache[k] = v
	return v
}

// statsGrant reports whether a grant gives statistics: admin, publish or promote (never on an
// issuer-wide grant, which grant validation refuses and authz.Covers ignores).
func statsGrant(g store.Grant) bool {
	return g.Kind != store.PrincipalIssuer && slices.ContainsFunc(statsVerbs, func(v string) bool { return slices.Contains(g.Verbs, v) })
}

// grants are the caller's plain grants that give it statistics, and its grants on groups.
func (s *statsScope) grants() (plain, groups []store.Grant) { return s.plain, s.groups }

// mayAsk reports whether a caller may ask about a channel and an extension ("" for any): some grant
// of its covers them. Anything else answers as missing, so that a query never tells what exists
// beyond the caller's scope.
func (s *statsScope) mayAsk(channel, ext string) bool {
	if s.all {
		return true
	}
	inChannel := func(g store.Grant) bool { return channel == "" || g.ChannelID == "" || g.ChannelName == channel }
	plain, groups := s.grants()
	return slices.ContainsFunc(plain, func(g store.Grant) bool {
		return inChannel(g) && (ext == "" || g.Package == "" || g.Package == ext)
	}) || slices.ContainsFunc(groups, func(g store.Grant) bool {
		return inChannel(g) && (ext == "" && s.hasMembers(g) || g.Members[pkgtype.Key{Type: s.typ, Name: ext}])
	})
}

// hasMembers reports whether a group grant's group holds a package of the scope's type.
func (s *statsScope) hasMembers(g store.Grant) bool {
	for k := range g.Members {
		if k.Type == s.typ {
			return true
		}
	}
	return false
}

// maxStatsNames is the most names a scope gives the store to read (a name IN (…) list stays under
// SQL Server's parameter limit); beyond it the store reads every name and keep filters.
const maxStatsNames = 1000

// names are the extensions a scope is limited to, when every grant of it names some (the store then
// reads those only); nil: any.
func (s *statsScope) names() []string {
	if s.all {
		return nil
	}
	set := map[string]bool{}
	plain, groups := s.grants()
	for _, g := range plain {
		if g.Package == "" {
			return nil
		}
		set[g.Package] = true
	}
	for _, g := range groups {
		for n := range g.Members {
			if n.Type == s.typ {
				set[n.Name] = true
			}
		}
	}
	if len(set) > maxStatsNames {
		return nil
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// statsScopeOf gives a caller's statistics scope of a package type (tenantPrincipal admits server
// administrators and the tenant's principals); false when it may read none.
func statsScopeOf(c caller, packageType string) (*statsScope, bool) {
	held := c.held()
	if c.admin || authz.Covers(held, store.VerbAudit, authz.Resource{Tenant: c.tenant.Name}) {
		return &statsScope{all: true, typ: packageType}, true
	}
	s := &statsScope{c: c, held: held, cache: map[[2]string]bool{}, typ: packageType}
	for _, g := range held.Grants {
		if statsGrant(g) && g.OfType(packageType) { // spec 0034: a grant of another type gives none of these
			s.plain = append(s.plain, g)
		}
	}
	for _, g := range held.GroupGrants {
		if statsGrant(g) {
			s.groups = append(s.groups, g)
		}
	}
	return s, len(s.plain)+len(s.groups) > 0
}

// statsRequest is a statistics query: its scope, filter and channel names.
type statsRequest struct {
	scope *statsScope
	f     store.StatsFilter
	names map[string]string // channel id → name
}

// statsRequestOf reads a query's channel and extension (a channel unknown, or beyond the caller's
// scope, is 404), and from and to when ranged (days; default the 30 days to `to`, or to today).
func (h *Handler) statsRequestOf(w http.ResponseWriter, r *http.Request, c caller, ranged bool) (statsRequest, bool) {
	typ := reqType(r)
	scope, ok := statsScopeOf(c, typ)
	if !ok {
		h.refused(w, r, c)
		return statsRequest{}, false
	}
	q := r.URL.Query()
	channel, ext := q.Get("channel"), q.Get("extension")
	if !scope.mayAsk(channel, ext) {
		h.refused(w, r, c)
		return statsRequest{}, false
	}
	sr := statsRequest{scope: scope, f: store.StatsFilter{PackageType: typ, Name: ext, Names: scope.names()}, names: map[string]string{}}
	if ranged {
		if sr.f.From, sr.f.To, ok = h.statsRange(w, r); !ok {
			return sr, false
		}
	}
	chs, err := h.o.Store.ListChannels(r.Context(), c.tenant.Name)
	if err != nil {
		h.fail(w, err)
		return sr, false
	}
	chType := ""
	for _, ch := range store.KnownChannels(chs) { // spec 0034: a channel of a type this server does not know is none
		sr.names[ch.ID] = ch.Name
		if ch.Name == channel {
			sr.f.ChannelID, chType = ch.ID, ch.PackageType
		}
	}
	if channel != "" && sr.f.ChannelID == "" {
		notFound(w)
		return sr, false
	}
	// spec 0034: statistics are of one type (?type=, the default when not named), as a channel's
	// routes are of the channel's: a channel of another type is refused, never answered empty
	if channel != "" && chType != typ {
		problem(w, http.StatusBadRequest, typeInvalid, "the type is the channel's ("+chType+"), not "+typ)
		return sr, false
	}
	return sr, true
}

// statsRange reads a query's from and to (days; default the 30 days to `to`, or to today), at most
// maxStatsDays apart, from first.
func (h *Handler) statsRange(w http.ResponseWriter, r *http.Request) (from, to string, ok bool) {
	q := r.URL.Query()
	to = store.DayOf(h.o.Store.Now())
	if v := q.Get("to"); v != "" {
		if _, err := time.Parse(time.DateOnly, v); err != nil {
			problem(w, http.StatusBadRequest, typeInvalid, "to is a day, YYYY-MM-DD")
			return "", "", false
		}
		to = v
	}
	end, _ := time.Parse(time.DateOnly, to)
	from = store.DayOf(end.AddDate(0, 0, -29))
	if v := q.Get("from"); v != "" {
		if _, err := time.Parse(time.DateOnly, v); err != nil {
			problem(w, http.StatusBadRequest, typeInvalid, "from is a day, YYYY-MM-DD")
			return "", "", false
		}
		from = v
	}
	start, _ := time.Parse(time.DateOnly, from)
	if end.Before(start) || end.Sub(start) >= maxStatsDays*24*time.Hour {
		problem(w, http.StatusBadRequest, typeInvalid, fmt.Sprintf("from..to is at most %d days, from first", maxStatsDays))
		return "", "", false
	}
	return from, to, true
}

// statsGroup reads a query's group, dimensions among dims (default day), each once (a repeated one
// is read once: spec 0053 phase 5c-2, the coordinator's review); a version brings its extension.
func statsGroup(w http.ResponseWriter, r *http.Request, dims []string) ([]string, bool) {
	group := []string{"day"}
	if g := r.URL.Query().Get("group"); g != "" {
		group = nil
		for _, d := range strings.Split(g, ",") {
			if !slices.Contains(dims, d) {
				problem(w, http.StatusBadRequest, typeInvalid, "group takes "+strings.Join(dims, ", "))
				return nil, false
			}
			if !slices.Contains(group, d) {
				group = append(group, d)
			}
		}
	}
	if slices.Contains(group, "version") && !slices.Contains(group, "extension") {
		group = append(group, "extension") // a version is an extension's
	}
	return group, true
}

// keep is the store's row filter for the caller's scope.
func (sr statsRequest) keep(channelID, name string) bool {
	return sr.scope.allow(sr.names[channelID], name)
}

type statsKey struct{ day, channel, source, extension, version, platform, duckdb string }

type statsRowJSON struct {
	Day           string `json:"day,omitempty"`
	Tenant        string `json:"tenant,omitempty"` // the server's read (spec 0053 phase 5c-2)
	Channel       string `json:"channel,omitempty"`
	Source        string `json:"source,omitempty"` // spec 0036 phase 2: a label (spec 0053 phase 5c-1: the form that reaches it)
	Extension     string `json:"extension,omitempty"`
	Version       string `json:"version,omitempty"`
	Platform      string `json:"platform,omitempty"`
	DuckDBVersion string `json:"duckdb_version,omitempty"`
	Count         int64  `json:"count"`
	Authenticated int64  `json:"authenticated"`
	// Installers are the daily installers summed over every row the group merges: channels,
	// extensions, versions, platforms, tenants and days; never distinct people. Not by DuckDB
	// version: installs are counted per release
	Installers *int64 `json:"installers,omitempty"`
}

// statsDownloads answers GET …/stats/downloads?from=&to=&channel=&extension=&group=d[,d].
func (h *Handler) statsDownloads(w http.ResponseWriter, r *http.Request, c caller, p params) {
	sr, ok := h.statsRequestOf(w, r, c, true)
	if !ok {
		return
	}
	group, ok := statsGroup(w, r, statsDims)
	if !ok {
		return
	}
	has := func(d string) bool { return slices.Contains(group, d) }
	rows, err := h.o.Store.DownloadRows(r.Context(), c.tenant.ID, sr.f, h.statsRows, sr.keep)
	if errors.Is(err, store.ErrInvalid) {
		h.tooManyRows(w, "narrow the range")
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	byDuckDB := has("duckdb_version")
	pick := func(d, v string) string {
		if has(d) {
			return v
		}
		return ""
	}
	var labels map[string]store.SourceName // spec 0036 phase 2: a source as answers name it
	if has("source") {
		sources := make([]string, 0, len(rows))
		for _, row := range rows {
			sources = append(sources, row.Source)
		}
		if labels, err = h.o.Store.SourceLabelsOf(r.Context(), sources...); err != nil {
			h.fail(w, err)
			return
		}
	}
	out := map[statsKey]*statsRowJSON{}
	for _, row := range rows {
		if row.Installers > 0 && byDuckDB {
			continue // installers have no DuckDB version
		}
		k := statsKey{day: pick("day", row.Day), channel: pick("channel", sr.names[row.ChannelID]), extension: pick("extension", row.Name),
			version: pick("version", row.PackageVersion), platform: pick("platform", row.Platform), duckdb: pick("duckdb_version", row.DuckDBVersion)}
		if has("source") {
			k.source = store.Label(labels, row.Source)
		}
		o := out[k]
		if o == nil {
			o = &statsRowJSON{Day: k.day, Channel: k.channel, Source: k.source, Extension: k.extension, Version: k.version, Platform: k.platform,
				DuckDBVersion: k.duckdb}
			if !byDuckDB {
				o.Installers = new(int64)
			}
			out[k] = o
		}
		o.Count += row.Count
		o.Authenticated += row.Authenticated
		if o.Installers != nil {
			*o.Installers += row.Installers
		}
	}
	list := make([]statsRowJSON, 0, len(out))
	for _, o := range out {
		list = append(list, *o)
	}
	sortStatsRows(list)
	reply(w, r, http.StatusOK, map[string]any{"from": sr.f.From, "to": sr.f.To, "group": group, "rows": list}, "", noStore)
}

// sortStatsRows orders download rows by their dimensions, a source by its label.
func sortStatsRows(list []statsRowJSON) {
	slices.SortFunc(list, func(a, b statsRowJSON) int {
		return cmp.Or(cmp.Compare(a.Day, b.Day), cmp.Compare(a.Tenant, b.Tenant), cmp.Compare(a.Channel, b.Channel),
			cmp.Compare(a.Source, b.Source), cmp.Compare(a.Extension, b.Extension), cmp.Compare(a.Version, b.Version),
			cmp.Compare(a.Platform, b.Platform), cmp.Compare(a.DuckDBVersion, b.DuckDBVersion))
	})
}

// serverStatsParams are the parameters the server's read takes: any other is 400, so a filter is
// never ignored (spec 0053 phase 5c-2, the coordinator's review).
var serverStatsParams = []string{"source", "from", "to", "type", "group"}

// serverStatsDownloads answers GET /api/v1/stats/downloads?source=&from=&to=&type=&group=d[,d] (spec
// 0053 phase 5c-2, P33), a server administrator's: downloads across tenants, of the sources named
// (any form, ResolveAnySource; repeated for several, each once; an empty value is none) or of every
// source, grouped by it, with tenant a dimension (a channel grouped with its tenant). Aggregated by
// the store before the row bound; installers are summed over every row the group merges, never
// distinct people.
func (h *Handler) serverStatsDownloads(w http.ResponseWriter, r *http.Request, c caller, p params) {
	q := r.URL.Query()
	for k := range q {
		if !slices.Contains(serverStatsParams, k) {
			problem(w, http.StatusBadRequest, typeInvalid, "this read takes the parameters "+strings.Join(serverStatsParams, ", "))
			return
		}
	}
	from, to, ok := h.statsRange(w, r)
	if !ok {
		return
	}
	group, ok := statsGroup(w, r, store.SourceStatsDims)
	if !ok {
		return
	}
	has := func(d string) bool { return slices.Contains(group, d) }
	var sources []string
	var named []string // the labels, each once, in the request's order
	for _, label := range q["source"] {
		if label != "" && !slices.Contains(named, label) {
			named = append(named, label)
		}
	}
	for _, label := range named {
		src, err := h.o.Store.ResolveAnySource(r.Context(), label)
		if errors.Is(err, store.ErrNoSource) {
			shown := label
			if len(shown) > 80 { // cut at a rune's start (the coordinator's post-PR review)
				cut := 80
				for cut > 0 && !utf8.RuneStart(shown[cut]) {
					cut--
				}
				shown = shown[:cut] + "…"
			}
			writeProblem(w, http.StatusNotFound, typeNotFound, fmt.Sprintf("no such source %q: a tenant's is tenant:<name>, an upstream's "+
				"upstream:<name>, a removed upstream's upstream-id:<id>", shown), true)
			return
		}
		if err != nil {
			h.fail(w, err)
			return
		}
		sources = append(sources, src)
	}
	if len(sources) == 0 && !has("source") {
		group = append(group, "source") // every source, each apart
	}
	if has("channel") && !has("tenant") {
		group = append(group, "tenant") // a channel is a tenant's
	}
	rows, err := h.o.Store.SourceDownloads(r.Context(), store.SourceStatsQuery{Sources: sources, From: from, To: to,
		PackageType: reqType(r), Group: group, Limit: h.statsRows})
	if errors.Is(err, store.ErrInvalid) {
		h.tooManyRows(w, "narrow the range, the sources or the group")
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	var labels map[string]store.SourceName
	if has("source") {
		srcs := make([]string, 0, len(rows))
		for _, row := range rows {
			srcs = append(srcs, row.Source)
		}
		if labels, err = h.o.Store.SourceLabelsOf(r.Context(), srcs...); err != nil {
			h.fail(w, err)
			return
		}
	}
	list := make([]statsRowJSON, 0, len(rows))
	for _, row := range rows {
		o := statsRowJSON{Day: row.Day, Tenant: row.Tenant, Channel: row.Channel, Source: store.Label(labels, row.Source), Extension: row.Name,
			Version: row.PackageVersion, Platform: row.Platform, DuckDBVersion: row.DuckDBVersion, Count: row.Count,
			Authenticated: row.Authenticated}
		if !has("duckdb_version") {
			o.Installers = &row.Installers
		}
		list = append(list, o)
	}
	sortStatsRows(list)
	reply(w, r, http.StatusOK, map[string]any{"from": from, "to": to, "group": group, "rows": list}, "", noStore)
}

// tooManyRows answers a statistics read past its row bound (spec 0053 phase 5c-2, the coordinator's
// review: a type of its own, too-many-rows, in the tenant's reads and the server's): 400, the bound
// and what to narrow.
func (h *Handler) tooManyRows(w http.ResponseWriter, narrow string) {
	problem(w, http.StatusBadRequest, typeTooManyRows, "more than "+thousands(h.statsRows)+" rows: "+narrow)
}

// thousands writes n with a comma every three digits (100,000).
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

type releaseStatsJSON struct {
	Channel  string `json:"channel"`
	Name     string `json:"extension"`
	Version  string `json:"version"`
	Platform string `json:"platform"`
	Last7    int64  `json:"last_7_days"`
	Last30   int64  `json:"last_30_days"`
	LastDay  string `json:"last_download_day"`
}

// statsReleases answers GET …/stats/releases?channel=&extension=: per release downloaded within the
// statistics' retention, its downloads in the last 7 and 30 days and its last download day.
func (h *Handler) statsReleases(w http.ResponseWriter, r *http.Request, c caller, p params) {
	sr, ok := h.statsRequestOf(w, r, c, false)
	if !ok {
		return
	}
	rows, err := h.o.Store.ReleaseStats(r.Context(), c.tenant.ID, store.DayOf(h.o.Store.Now()), sr.f)
	if err != nil {
		h.fail(w, err)
		return
	}
	out := []releaseStatsJSON{}
	for _, row := range rows {
		if !sr.keep(row.ChannelID, row.Name) {
			continue
		}
		out = append(out, releaseStatsJSON{Channel: sr.names[row.ChannelID], Name: row.Name, Version: row.PackageVersion,
			Platform: row.Platform, Last7: row.Last7, Last30: row.Last30, LastDay: row.LastDay})
	}
	slices.SortFunc(out, func(a, b releaseStatsJSON) int {
		return cmp.Or(cmp.Compare(a.Channel, b.Channel), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Version, b.Version),
			cmp.Compare(a.Platform, b.Platform))
	})
	reply(w, r, http.StatusOK, map[string]any{"releases": out}, "", noStore)
}

// refused answers a caller that may read none of what it asked: 404, logged and recorded as refused
// (spec 0010), as decide's refusals.
func (h *Handler) refused(w http.ResponseWriter, r *http.Request, c caller) {
	h.o.Log.Info("api: refused", "actor", c.logName(), "method", r.Method, "path", r.URL.EscapedPath(), "status", http.StatusNotFound,
		"client", client(r))
	note(w, func(sw *statusWriter) { sw.refused, sw.actor = true, c })
	notFound(w)
}

// usageDims are what usage statistics group by: rows are always per event and counter.
var usageDims = []string{"day", "channel", "extension", "version", "status"}

type usageKey struct{ day, channel, extension, version, status, event, counter string }

type usageRowJSON struct {
	Day           string `json:"day,omitempty"`
	Channel       string `json:"channel,omitempty"`
	Extension     string `json:"extension,omitempty"`
	Version       string `json:"version,omitempty"`
	Status        string `json:"status,omitempty"`
	Event         string `json:"event"`
	Counter       string `json:"counter,omitempty"`
	Value         int64  `json:"value"`
	Authenticated int64  `json:"authenticated"`
}

type usageUsersJSON struct {
	Day       string `json:"day,omitempty"`
	Channel   string `json:"channel,omitempty"`
	Extension string `json:"extension,omitempty"`
	Version   string `json:"version,omitempty"`
	Users     int64  `json:"users"`
}

// statsUsage answers GET …/stats/usage?from=&to=&channel=&extension=&group=d[,d] (spec 0012 phase
// 1b): the usage reports' counts per event and counter, and the days' users (summed over the kept
// rows: a principal on two days counts twice), with download statistics' readers and scopes.
func (h *Handler) statsUsage(w http.ResponseWriter, r *http.Request, c caller, p params) {
	sr, ok := h.statsRequestOf(w, r, c, true)
	if !ok {
		return
	}
	group, ok := statsGroup(w, r, usageDims)
	if !ok {
		return
	}
	has := func(d string) bool { return slices.Contains(group, d) }
	rows, err := h.o.Store.UsageRows(r.Context(), c.tenant.ID, sr.f, h.statsRows, sr.keep)
	if errors.Is(err, store.ErrInvalid) {
		h.tooManyRows(w, "narrow the range")
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	pick := func(d, v string) string {
		if has(d) {
			return v
		}
		return ""
	}
	counts, users := map[usageKey]*usageRowJSON{}, map[usageKey]*usageUsersJSON{}
	for _, row := range rows {
		k := usageKey{day: pick("day", row.Day), channel: pick("channel", sr.names[row.ChannelID]), extension: pick("extension", row.Name),
			version: pick("version", row.PackageVersion)}
		if row.Event == "" { // a day's users, of any status
			o := users[k]
			if o == nil {
				o = &usageUsersJSON{Day: k.day, Channel: k.channel, Extension: k.extension, Version: k.version}
				users[k] = o
			}
			o.Users = addCount(o.Users, row.Users)
			continue
		}
		k.status, k.event, k.counter = pick("status", row.Status), row.Event, row.Counter
		o := counts[k]
		if o == nil {
			o = &usageRowJSON{Day: k.day, Channel: k.channel, Extension: k.extension, Version: k.version, Status: k.status,
				Event: k.event, Counter: k.counter}
			counts[k] = o
		}
		o.Value = addCount(o.Value, row.Value)
		o.Authenticated = addCount(o.Authenticated, row.Authenticated)
	}
	rowList := make([]usageRowJSON, 0, len(counts))
	for _, o := range counts {
		rowList = append(rowList, *o)
	}
	slices.SortFunc(rowList, func(a, b usageRowJSON) int {
		return cmp.Or(cmp.Compare(a.Day, b.Day), cmp.Compare(a.Channel, b.Channel), cmp.Compare(a.Extension, b.Extension),
			cmp.Compare(a.Version, b.Version), cmp.Compare(a.Status, b.Status), cmp.Compare(a.Event, b.Event), cmp.Compare(a.Counter, b.Counter))
	})
	userList := make([]usageUsersJSON, 0, len(users))
	for _, o := range users {
		userList = append(userList, *o)
	}
	slices.SortFunc(userList, func(a, b usageUsersJSON) int {
		return cmp.Or(cmp.Compare(a.Day, b.Day), cmp.Compare(a.Channel, b.Channel), cmp.Compare(a.Extension, b.Extension),
			cmp.Compare(a.Version, b.Version))
	})
	reply(w, r, http.StatusOK, map[string]any{"from": sr.f.From, "to": sr.f.To, "group": group, "rows": rowList, "users": userList}, "", noStore)
}

// addCount adds stored counts (each within 0..store.MaxCount), stopping at store.MaxCount: clients'
// claims summed over many rows never overflow.
func addCount(a, b int64) int64 { return min(a+b, store.MaxCount) }
