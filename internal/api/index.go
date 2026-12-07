package api

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/infoindex"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/reserved"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// view is the caller's view of a channel of packageType: public releases, plus those of the
// extensions it may install there (spec 0007).
func (c caller) view(channelID, packageType string) release.Visible {
	if c.admin {
		return release.Everything // a server administrator sees everything
	}
	if c.principals == nil {
		return release.PublicOnly
	}
	all, may := auth.InstallScope(c.held(), channelID, packageType)
	if all {
		return release.Everything
	}
	return func(r *store.Candidate) bool { return r.Visibility == store.Public || may(r.Name) }
}

// --- whoami ---

type grantOut struct {
	Principal      string   `json:"principal"`
	Verbs          []string `json:"verbs"`
	Channel        string   `json:"channel,omitempty"`
	Extension      string   `json:"extension,omitempty"`
	ExtensionGroup string   `json:"extension_group,omitempty"`
	// PackageType is omitted when it is the default for the grant's shape (spec 0034)
	PackageType string `json:"package_type,omitempty"`
}

func grantOutOf(g store.Grant) grantOut {
	return grantOut{Principal: g.Principal(), Verbs: g.Verbs, Channel: g.ChannelName, Extension: g.Package, ExtensionGroup: g.PackageGroupName,
		PackageType: g.TypeShown()}
}

func (h *Handler) whoami(w http.ResponseWriter, r *http.Request, c caller, _ params) {
	switch {
	case c.anonymous():
		unauthorized(w)
	case c.principals == nil:
		notFound(w) // a server token: /api/v1/whoami
	case c.pub != nil:
		answer(w, r, publisherWhoami(c), false)
	default:
		answer(w, r, whoamiOf(c), false)
	}
}

func whoamiOf(c caller) map[string]any {
	names := map[string]string{}
	for _, is := range c.ta.Issuers {
		names[is.ID] = is.Name
	}
	var ps []string
	for k := range c.principals {
		g := store.Grant{Kind: k.Kind, Value: k.Value, IssuerName: names[k.IssuerID]}
		ps = append(ps, g.Principal())
	}
	sort.Strings(ps)
	var grants []grantOut
	admin := false
	h := c.held()
	for _, g := range slices.Concat(h.Grants, h.GroupGrants) {
		grants = append(grants, grantOutOf(g))
		// an issuer-wide grant's admin is ignored (spec 0007); a group's counts (spec 0017)
		admin = admin || slices.Contains(g.Verbs, store.VerbAdmin) && g.Kind != store.PrincipalIssuer
	}
	auditor := authz.Covers(h, store.VerbAudit, authz.Resource{Tenant: c.tenant.Name})
	return map[string]any{"tenant": c.tenant.Name, "principals": nonNil(ps), "grants": nonNil(grants), "holds_admin": admin,
		"holds_audit": auditor}
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// --- channels ---

func (h *Handler) channels(w http.ResponseWriter, r *http.Request, c caller, _ params) {
	chs, err := h.o.Store.ListChannels(r.Context(), c.tenant.Name)
	if err != nil {
		h.fail(w, err)
		return
	}
	type out struct {
		Name        string `json:"name"`
		Kind        string `json:"kind"`
		PackageType string `json:"package_type,omitempty"` // spec 0034: omitted when it is the default
	}
	list := []out{}
	for _, ch := range chs {
		if !pkgtype.Known(ch.PackageType) {
			continue // spec 0034: a channel of a type this server does not know serves nothing
		}
		list = append(list, out{ch.Name, ch.Kind, shownType(ch.PackageType)})
	}
	answer(w, r, map[string]any{"channels": list}, c.anonymous())
}

// snapshot reads the path's channel and its snapshot (404 for an unknown channel).
func (h *Handler) snapshot(w http.ResponseWriter, r *http.Request, c caller, p params) (*release.Snapshot, bool) {
	ctx := r.Context()
	sc, err := h.o.Store.GetServeChannel(ctx, c.tenant.Name, p["c"])
	if errors.Is(err, store.ErrNotFound) {
		notFound(w)
		return nil, false
	}
	if err != nil {
		h.fail(w, err)
		return nil, false
	}
	snap, err := h.o.Snapshots.Get(ctx, sc.Channel)
	if err != nil {
		h.fail(w, err)
		return nil, false
	}
	return snap, true
}

type capiOut struct {
	DuckDBVersion string   `json:"duckdb_version"`
	CAPIs         []string `json:"c_api_maxima"`
}

type keyOut struct {
	Fingerprint string `json:"fingerprint"`
	State       string `json:"state"`
}

func (h *Handler) channelInfo(w http.ResponseWriter, r *http.Request, c caller, p params) {
	snap, ok := h.snapshot(w, r, c, p)
	if !ok {
		return
	}
	versions := []capiOut{}
	for _, v := range snap.Versions() {
		cs := slices.Clone(snap.CAPIs[v])
		slices.SortFunc(cs, func(a, b store.CAPI) int {
			return cmp.Or(cmp.Compare(a.Major, b.Major), cmp.Compare(a.Minor, b.Minor), cmp.Compare(a.Patch, b.Patch))
		})
		o := capiOut{DuckDBVersion: v, CAPIs: []string{}}
		for _, x := range cs {
			o.CAPIs = append(o.CAPIs, x.String())
		}
		versions = append(versions, o)
	}
	ks := []keyOut{}
	for _, k := range snap.Keys {
		if k.State == store.KeyActive || k.State == store.KeyTrusted {
			ks = append(ks, keyOut{k.Fingerprint, k.State})
		}
	}
	out := map[string]any{"name": snap.Channel.Name, "kind": snap.Channel.Kind, "duckdb_versions": versions, "keys": ks}
	if t := shownType(snap.Channel.PackageType); t != "" { // spec 0034: omitted when it is the default
		out["package_type"] = t
	}
	answer(w, r, out, c.anonymous())
}

// --- extensions ---

func (h *Handler) extensions(w http.ResponseWriter, r *http.Request, c caller, p params) {
	q := r.URL.Query()
	version, platform, cursor, limitS := q.Get("duckdb_version"), q.Get("platform"), q.Get("cursor"), q.Get("limit")
	limit := 100
	if limitS != "" {
		n, err := strconv.Atoi(limitS)
		if err != nil || n < 1 || n > 500 || limitS[0] < '0' || limitS[0] > '9' {
			problem(w, http.StatusBadRequest, typeInvalid, "limit is 1..500")
			return
		}
		limit = n
	}
	after := ""
	if cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			problem(w, http.StatusBadRequest, typeInvalid, "the cursor is not one this server returned")
			return
		}
		after = string(b)
	}
	if (version == "") != (platform == "") {
		problem(w, http.StatusBadRequest, typeInvalid, "duckdb_version and platform go together")
		return
	}
	prefix, ok := namePrefix(w, r)
	if !ok {
		return
	}
	snap, ok := h.snapshot(w, r, c, p)
	if !ok {
		return
	}
	vis := c.view(snap.Channel.ID, snap.Channel.PackageType)
	type agg struct{ public, private bool }
	names := map[string]*agg{}
	for i := range snap.Releases {
		rel := &snap.Releases[i]
		if !vis(rel) || !strings.HasPrefix(rel.Name, prefix) {
			continue
		}
		a := names[rel.Name]
		if a == nil {
			a = &agg{}
			names[rel.Name] = a
		}
		if rel.Visibility == store.Public {
			a.public = true
		} else {
			a.private = true
		}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		if n > after {
			sorted = append(sorted, n)
		}
	}
	sort.Strings(sorted)
	type row struct {
		Name       string `json:"name"`
		Visibility string `json:"visibility"`
		Current    string `json:"current,omitempty"` // with duckdb_version and platform
	}
	rows := []row{}
	next := ""
	for i, n := range sorted {
		if i == limit {
			next = base64.RawURLEncoding.EncodeToString([]byte(sorted[i-1]))
			break
		}
		a := names[n]
		vis2 := store.Public
		switch {
		case a.public && a.private:
			vis2 = "mixed"
		case a.private:
			vis2 = store.Private
		}
		rw := row{Name: n, Visibility: vis2}
		if version != "" {
			if cur := snap.Flat(version, platform, n, vis); cur != nil {
				rw.Current = cur.PackageVersion
			}
		}
		rows = append(rows, rw)
	}
	out := map[string]any{"extensions": rows}
	if next != "" {
		out["next"] = next
	}
	answer(w, r, out, c.anonymous())
}

type servesOut struct {
	DuckDBVersion string `json:"duckdb_version"`
	Path          string `json:"path"`                // the versioned path, relative to the channel's prefix
	FlatPath      string `json:"flat_path,omitempty"` // when this release is current there
}

type releaseOut struct {
	id             string
	created        time.Time
	Name           string      `json:"name"`
	PackageVersion string      `json:"version"`
	Platform       string      `json:"platform"`
	ABI            string      `json:"abi"`
	DuckDBVersion  string      `json:"build_duckdb_version,omitempty"`
	CAPI           string      `json:"build_c_api,omitempty"`
	State          string      `json:"state"`
	Visibility     string      `json:"visibility"`
	BodyHash       string      `json:"body_hash"`
	ServingKey     string      `json:"serving_key,omitempty"`
	CreatedAt      string      `json:"created_at"`
	Serves         []servesOut `json:"serves"`
	CurrentFor     []string    `json:"current_for"`
	WouldServe     []string    `json:"would_serve,omitempty"` // yanked rows: the DuckDB versions it would serve
	Origin         string      `json:"origin"`
	Upstream       string      `json:"upstream,omitempty"` // an upstream release's upstream (spec 0009)
	Shadows        string      `json:"shadows,omitempty"`  // a reserved name's owner (spec 0008)
	Blocked        bool        `json:"blocked,omitempty"`  // a yanked row whose body is blocked
	// spec 0039: a release of a withdrawn build (spec 0033 phase B), served nowhere, with the
	// distributor's reason; its state kept, would_serve as a yanked row has it
	Withdrawn       bool   `json:"withdrawn,omitempty"`
	WithdrawnReason string `json:"withdrawn_reason,omitempty"`
	Provenance      any    `json:"provenance,omitempty"` // for the extension's administrators and publishers
	// spec 0011: per kind, the readers-visible documents of the body: their count and latest summary
	Attachments map[string]*kindSummary `json:"attachments,omitempty"`
	latestAt    map[string]time.Time
}

func gzName(name string) string { return name + ".duckdb_extension.gz" }

// resolver memoises the snapshot's resolution for one request's view.
type resolver struct {
	snap     *release.Snapshot
	vis      release.Visible
	versions []string
	flat     map[[3]string]*store.Candidate
	vers     map[[5]string]*store.Candidate
	// spec 0008: the tenant's blocked bodies, and whether the caller sees provenance (and who)
	blocked    map[string]bool
	provenance bool
	admin      bool
	c          caller
}

// indexResolver is a resolver for one extension's rows: with the tenant's blocks, and provenance
// for the extension's administrators and publishers (spec 0008).
func (h *Handler) indexResolver(w http.ResponseWriter, r *http.Request, c caller, snap *release.Snapshot, name string) (*resolver, bool) {
	rs := newResolver(snap, c.view(snap.Channel.ID, snap.Channel.PackageType))
	rs.blocked = snap.Blocked
	// spec 0030: DuckDB's names, the tenant's upstreams' (the snapshot holds the last)
	res := authz.Resource{Tenant: c.tenant.Name, Channel: snap.Channel.Name, Package: name, PackageType: snap.Channel.PackageType,
		Reserved: reserved.Kind(snap.Channel.PackageType, name) != "" || snap.Provided[name]}
	held := c.held()
	rs.c, rs.admin = c, c.admin || c.principals != nil && authz.Covers(held, store.VerbAdmin, res)
	rs.provenance = rs.admin
	for _, v := range []string{store.VerbPublish, store.VerbPromote} {
		rs.provenance = rs.provenance || c.principals != nil && authz.Covers(held, v, res)
	}
	return rs, true
}

func newResolver(snap *release.Snapshot, vis release.Visible) *resolver {
	return &resolver{snap: snap, vis: vis, versions: snap.Versions(), flat: map[[3]string]*store.Candidate{},
		vers: map[[5]string]*store.Candidate{}}
}

func (rs *resolver) flatOf(v, platform, name string) *store.Candidate {
	k := [3]string{v, platform, name}
	c, ok := rs.flat[k]
	if !ok {
		c = rs.snap.Flat(v, platform, name, rs.vis)
		rs.flat[k] = c
	}
	return c
}

// versionedOf resolves among active and deprecated releases, or (withYanked) as if nothing were
// yanked or retired (spec 0042).
func (rs *resolver) versionedOf(v, platform, name, extVersion string, withYanked bool) *store.Candidate {
	k := [5]string{v, platform, name, extVersion, strconv.FormatBool(withYanked)}
	c, ok := rs.vers[k]
	if !ok {
		if withYanked {
			c = rs.snap.Versioned(v, platform, name, extVersion, rs.vis, store.ReleaseActive, store.ReleaseDeprecated, store.ReleaseYanked,
				store.ReleaseRetired)
		} else {
			c = rs.snap.Versioned(v, platform, name, extVersion, rs.vis)
		}
		rs.vers[k] = c
	}
	return c
}

// row describes one release: the DuckDB versions whose versioned path resolves to it, and those
// whose flat path does; a yanked release is served nowhere and lists instead the versions whose
// versioned path it would serve, so a node that installed it learns it was yanked; and so does a
// retired one (spec 0042), so a node learns it is gone from the channel.
func (rs *resolver) row(rel *store.Candidate) releaseOut {
	o := releaseOut{id: rel.ID, created: rel.CreatedAt, Name: rel.Name, PackageVersion: rel.PackageVersion, Platform: rel.Platform,
		ABI: rel.ABI, DuckDBVersion: rel.DuckDBVersion, State: rel.State, Visibility: rel.Visibility, BodyHash: rel.BodyHash,
		ServingKey: rs.snap.ServingKey, CreatedAt: rel.CreatedAt.UTC().Format(time.RFC3339),
		Serves: []servesOut{}, CurrentFor: []string{}}
	o.Origin, o.Shadows = rel.Origin, release.Shadows(rs.snap.Channel.PackageType, *rel, rs.snap.Provided)
	if rel.Origin == store.OriginUpstream {
		var p struct {
			Upstream string `json:"upstream"`
		}
		if json.Unmarshal([]byte(rel.Provenance), &p) == nil {
			o.Upstream = p.Upstream
		}
	}
	o.Blocked = rel.State == store.ReleaseYanked && rs.blocked[rel.BodyHash]
	if rs.provenance {
		o.Provenance = provenanceView(rel.Provenance, rs.c, rs.admin)
	}
	if rel.CAPI != nil {
		o.CAPI = rel.CAPI.String()
	}
	for _, v := range rs.versions {
		if rel.State == store.ReleaseYanked || rel.State == store.ReleaseRetired {
			if best := rs.versionedOf(v, rel.Platform, rel.Name, rel.PackageVersion, true); best != nil && best.ID == rel.ID {
				o.WouldServe = append(o.WouldServe, v)
			}
			continue
		}
		if best := rs.versionedOf(v, rel.Platform, rel.Name, rel.PackageVersion, false); best == nil || best.ID != rel.ID {
			continue
		}
		s := servesOut{DuckDBVersion: v, Path: rel.Name + "/" + rel.PackageVersion + "/" + v + "/" + rel.Platform + "/" + gzName(rel.Name)}
		if cur := rs.flatOf(v, rel.Platform, rel.Name); cur != nil && cur.ID == rel.ID {
			s.FlatPath = v + "/" + rel.Platform + "/" + gzName(rel.Name)
			o.CurrentFor = append(o.CurrentFor, v)
		}
		o.Serves = append(o.Serves, s)
	}
	return o
}

// withdrawnRow describes a release of a withdrawn build (spec 0039): served nowhere, the DuckDB
// versions it would serve listed as a yanked row's are.
func (rs *resolver) withdrawnRow(rel *store.Candidate) releaseOut {
	o := rs.row(rel) // not in the snapshot's releases: it serves and is current nowhere
	o.Withdrawn, o.WithdrawnReason, o.WouldServe = true, rel.WithdrawnReason, nil
	for _, v := range rs.versions {
		if release.Serves(rel, v, rs.snap.CAPIs) {
			o.WouldServe = append(o.WouldServe, v)
		}
	}
	return o
}

// withdrawnOf lists the withdrawn releases of a name the view sees (optionally of one platform).
func (rs *resolver) withdrawnOf(name, platform string) []*store.Candidate {
	var out []*store.Candidate
	for i := range rs.snap.Withdrawn {
		rel := &rs.snap.Withdrawn[i]
		if rel.Name == name && (platform == "" || rel.Platform == platform) && rs.vis(rel) {
			out = append(out, rel)
		}
	}
	return out
}

// reaches reports whether a row is reached on a DuckDB version: served there, or yanked from there.
func (o releaseOut) reaches(v string) bool {
	return slices.ContainsFunc(o.Serves, func(s servesOut) bool { return s.DuckDBVersion == v }) || slices.Contains(o.WouldServe, v)
}

// rowsOf computes the rows of one extension in the caller's view, newest first (optionally only one
// platform's).
func (rs *resolver) rowsOf(name, platform string) []releaseOut {
	var out []releaseOut
	for _, p := range rs.snap.Platforms(name) {
		if platform != "" && p != platform {
			continue
		}
		for _, rel := range rs.snap.Group(name, p) {
			if rs.vis(rel) {
				out = append(out, rs.row(rel))
			}
		}
	}
	for _, rel := range rs.withdrawnOf(name, platform) {
		out = append(out, rs.withdrawnRow(rel))
	}
	slices.SortStableFunc(out, func(a, b releaseOut) int {
		if c := b.created.Compare(a.created); c != 0 {
			return c
		}
		return strings.Compare(b.id, a.id)
	})
	return out
}

func (h *Handler) extension(w http.ResponseWriter, r *http.Request, c caller, p params) {
	name, version, platform := p["name"], r.URL.Query().Get("duckdb_version"), r.URL.Query().Get("platform")
	if (version == "") != (platform == "") {
		problem(w, http.StatusBadRequest, typeInvalid, "duckdb_version and platform go together")
		return
	}
	snap, ok := h.snapshot(w, r, c, p)
	if !ok {
		return
	}
	rs, ok := h.indexResolver(w, r, c, snap, name)
	if !ok {
		return
	}
	rows := rs.rowsOf(name, platform)
	if version != "" {
		rows = slices.DeleteFunc(rows, func(o releaseOut) bool { return !o.reaches(version) })
	}
	ptrs := make([]*releaseOut, len(rows))
	for i := range rows {
		ptrs[i] = &rows[i]
	}
	if err := h.withAttachments(r, c, snap.Channel.PackageType, name, ptrs...); err != nil {
		h.fail(w, err)
		return
	}
	out := map[string]any{"name": name, "releases": nonNil(rows)}
	if len(rows) > 0 && h.o.Store != nil {
		// spec 0050: the entry's effective metadata, as the name's part of the channel's index carries
		// it; only beside rows, so a name outside the caller's view answers as an unknown one
		meta, icon, err := infoindex.EffectiveOf(r.Context(), h.o.Store, snap, name)
		if err != nil {
			h.fail(w, err)
			return
		}
		if meta != nil {
			out["meta"] = meta
		}
		if icon != nil {
			out["icon"] = icon
		}
	}
	if rs.admin {
		// spec 0043: what the channel had of the name and purged, for its administrators (the
		// pipeline counts it as had)
		purged, err := h.purgedOf(r.Context(), snap, name, version, platform)
		if err != nil {
			h.fail(w, err)
			return
		}
		out["purged"] = purged
	}
	// an unknown name, or one outside the view, is no rows: the same answer
	answer(w, r, out, c.anonymous())
}

type purgedOut struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
	Slot     string `json:"slot"`
	// DuckDBVersion is the DuckDB version the slot is ("" for a C API build's, capi:<major>)
	DuckDBVersion string `json:"duckdb_version"`
}

// purgedOf is the channel's purged releases of a name from its selected source (spec 0016 phase 2:
// their slots stay taken), each with its slot and, but for a C API build's, the DuckDB version the
// slot is: what the placement pass counts as had (a slot that had the version, any cell that had a
// version); optionally of one DuckDB version (a C API build's whatever it is) and platform.
func (h *Handler) purgedOf(ctx context.Context, snap *release.Snapshot, name, version, platform string) ([]purgedOut, error) {
	out := []purgedOut{}
	source := snap.Selected[name]
	if source == "" || h.o.Store == nil {
		return out, nil
	}
	slots, err := h.o.Store.PurgedSlots(ctx, snap.Channel.ID, source, name)
	if err != nil {
		return nil, err
	}
	for _, p := range slots {
		o := purgedOut{Version: p.PackageVersion, Platform: p.Platform, Slot: p.Slot}
		if p.ABI != store.ABICStruct {
			o.DuckDBVersion = p.Slot
		}
		if version != "" && (p.Platform != platform || o.DuckDBVersion != "" && o.DuckDBVersion != version) {
			continue
		}
		out = append(out, o)
	}
	return out, nil
}

// item answers the node agent's question for name@version on a DuckDB version and platform:
// available, deprecated, yanked, withdrawn, retired (spec 0042: only a retired release would have
// served the path, the version gone from this channel), or missing (which also means "not in your
// view"). With available or deprecated come the yanked rows that would have served the path (a higher
// C API major, say), so a node compares the body hash it installed.
func (h *Handler) item(w http.ResponseWriter, r *http.Request, c caller, p params) {
	name, extVersion := p["name"], p["v"]
	version, platform := r.URL.Query().Get("duckdb_version"), r.URL.Query().Get("platform")
	if version == "" || platform == "" {
		problem(w, http.StatusBadRequest, typeInvalid, "duckdb_version and platform are required")
		return
	}
	snap, ok := h.snapshot(w, r, c, p)
	if !ok {
		return
	}
	rs, ok := h.indexResolver(w, r, c, snap, name)
	if !ok {
		return
	}
	out := map[string]any{"name": name, "version": extVersion, "duckdb_version": version, "platform": platform}
	var yanked []releaseOut
	retired := false // spec 0042: a retired release would have served the path
	for _, rel := range snap.Group(name, platform) {
		if rel.PackageVersion != extVersion || !rs.vis(rel) {
			continue
		}
		switch rel.State {
		case store.ReleaseYanked:
			if o := rs.row(rel); o.reaches(version) {
				yanked = append(yanked, o)
			}
		case store.ReleaseRetired:
			retired = retired || rs.row(rel).reaches(version)
		}
	}
	// spec 0039: the withdrawn releases that would have served the path, beside what does
	var withdrawn []releaseOut
	for _, rel := range rs.withdrawnOf(name, platform) {
		if rel.PackageVersion == extVersion {
			if o := rs.withdrawnRow(rel); o.reaches(version) {
				withdrawn = append(withdrawn, o)
			}
		}
	}
	ptrs := make([]*releaseOut, 0, len(yanked)+len(withdrawn)+1)
	for i := range yanked {
		ptrs = append(ptrs, &yanked[i])
	}
	for i := range withdrawn {
		ptrs = append(ptrs, &withdrawn[i])
	}
	best := rs.versionedOf(version, platform, name, extVersion, false)
	var row releaseOut
	if best != nil {
		row = rs.row(best)
		ptrs = append(ptrs, &row)
	}
	if len(ptrs) == 0 && retired {
		// spec 0042: gone from this channel, not "do not run it"; nothing else would have served it
		out["status"] = store.ReleaseRetired
		out["yanked"], out["withdrawn"], out["current"] = []releaseOut{}, []releaseOut{}, false
		answer(w, r, out, c.anonymous())
		return
	}
	if len(ptrs) == 0 {
		out["status"] = "missing"
		answer(w, r, out, c.anonymous())
		return
	}
	if err := h.withAttachments(r, c, snap.Channel.PackageType, name, ptrs...); err != nil {
		h.fail(w, err)
		return
	}
	out["yanked"], out["withdrawn"], out["current"] = nonNil(yanked), nonNil(withdrawn), false
	switch {
	case best != nil:
		out["status"] = map[string]string{store.ReleaseActive: "available", store.ReleaseDeprecated: "deprecated"}[best.State]
		cur := rs.flatOf(version, platform, name)
		out["current"] = cur != nil && cur.ID == best.ID
		out["release"] = row
	case len(yanked) > 0:
		out["status"] = "yanked"
	default: // only a withdrawn release would have served the path
		out["status"] = "withdrawn"
	}
	answer(w, r, out, c.anonymous())
}
