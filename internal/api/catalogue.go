package api

import (
	"encoding/base64"
	"errors"
	"net/http"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033: the catalogue read through a tenant's sources, and placing their builds into a channel
// by hand.

type catalogueEntryJSON struct {
	PackageType string            `json:"package_type,omitempty"` // spec 0034: omitted when it is the default
	Source      string            `json:"source"`
	Name        string            `json:"name"`
	Versions    []string          `json:"versions"` // newest first
	Rules       map[string]string `json:"rules"`    // the channels whose rule takes the source, with its mode
	// Withdrawn are the versions with a taken-back build (spec 0033 phase B; spec 0053 phase 5b-1:
	// served nowhere), newest first; omitted for none
	Withdrawn []string `json:"withdrawn,omitempty"`
	// Summary and Icon are the entry's metadata (spec 0036), omitted for none
	Summary string    `json:"summary,omitempty"`
	Icon    *iconJSON `json:"icon,omitempty"`
	// Docs, Homepage and Repository are the entry's links, License its licence text (spec 0050),
	// omitted for none
	Docs       string `json:"docs,omitempty"`
	Homepage   string `json:"homepage,omitempty"`
	Repository string `json:"repository,omitempty"`
	License    string `json:"license,omitempty"`
}

func (h *Handler) catalogue(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	q := r.URL.Query()
	es, err := h.o.Releases.Catalogue(r.Context(), a, p["t"], reqType(r), q["source"], q.Get("name"))
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	out := []catalogueEntryJSON{}
	for _, e := range es {
		ej := catalogueEntryJSON{PackageType: shownType(reqType(r)), Source: e.Source, Name: e.Name, Versions: e.Versions, Rules: e.Rules,
			Withdrawn: e.Withdrawn,
			Summary:   e.Meta.Summary, Icon: iconOf(e.Meta), Docs: e.Meta.Docs, Homepage: e.Meta.Homepage, Repository: e.Meta.Repository,
			License: e.Meta.License}
		out = append(out, ej)
	}
	reply(w, r, http.StatusOK, map[string]any{"entries": out}, "", noStore)
}

// catalogueSourceJSON is a source as a tenant reads it (spec 0053 phase 5b-5, P24).
type catalogueSourceJSON struct {
	// Source is how routes name it: upstream:<name>, tenant:<name>, a removed upstream's
	// upstream-id:<id>
	Source  string `json:"source"`
	Kind    string `json:"kind"` // upstream or tenant
	Name    string `json:"name"`
	Removed bool   `json:"removed,omitempty"`
	// Own: the reading tenant's own source (the owner's, 2026-12-10; spec 0053 phase 5b-6: an
	// upstream is the server's, no tenant's own)
	Own bool `json:"own,omitempty"`
	// Upstream is a live upstream's kind, mode, fetch mode and visibility
	Upstream *catalogueUpstreamJSON `json:"upstream,omitempty"`
}

type catalogueUpstreamJSON struct {
	Kind       string `json:"kind"`
	Mode       string `json:"mode"`
	Fetch      string `json:"fetch,omitempty"` // a mirror's: eager | lazy
	Visibility string `json:"visibility"`
}

// catalogueSources lists the sources a tenant reads (spec 0053 phase 5b-5, P24; the owner's,
// 2026-12-10): GET /api/v1/tenants/{t}/catalogue/sources, the catalogue's readers': those with a build,
// removed ones included, and the tenant's own, marked own. A follow's and a passthrough channel's
// choices read it; a source not listed is still named by typing it.
func (h *Handler) catalogueSources(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	srcs, err := h.o.Releases.CatalogueSources(r.Context(), a, p["t"])
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	out := make([]catalogueSourceJSON, 0, len(srcs))
	for _, x := range srcs {
		sj := catalogueSourceJSON{Source: x.Label(), Kind: x.Kind, Name: x.Name, Removed: x.Removed, Own: x.Own}
		if x.UpstreamKind != "" {
			sj.Upstream = &catalogueUpstreamJSON{Kind: x.UpstreamKind, Mode: x.Mode, Visibility: x.Visibility}
			if x.Mode == store.ModeMirror {
				sj.Upstream.Fetch = x.FetchMode
			}
		}
		out = append(out, sj)
	}
	reply(w, r, http.StatusOK, map[string]any{"sources": out}, "", noStore)
}

type catalogueBuildJSON struct {
	PackageType   string `json:"package_type,omitempty"` // spec 0034: omitted when it is the default
	ID            string `json:"id"`
	Platform      string `json:"platform"`
	Slot          string `json:"slot"`
	ABI           string `json:"abi"`
	DuckDBVersion string `json:"duckdb_version,omitempty"`
	CAPI          string `json:"c_api,omitempty"`
	BodyHash      string `json:"body_hash"`
	Visibility    string `json:"visibility"`
	Origin        string `json:"origin"`
	Checked       bool   `json:"checked"`
	CreatedAt     string `json:"created_at"`
	// State is available or withdrawn (spec 0033 phase B)
	State string `json:"state"`
	// WithdrawnAt and WithdrawnReason: when and why it was taken back (spec 0033 phase B; spec 0053
	// phase 5b-1: its take-back row's reason, whatever its source and whoever reads it; never who
	// took it back); omitted for none
	WithdrawnAt     string `json:"withdrawn_at,omitempty"`
	WithdrawnReason string `json:"withdrawn_reason,omitempty"`
	// Placed is where it is released
	Placed []store.Placed `json:"placed"`
}

func (h *Handler) catalogueEntry(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	vs, err := h.o.Releases.CatalogueVersions(r.Context(), a, p["t"], reqType(r), p["source"], p["ext"])
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	type versionJSON struct {
		Version string               `json:"version"`
		Builds  []catalogueBuildJSON `json:"builds"`
	}
	out := []versionJSON{}
	for _, v := range vs {
		vj := versionJSON{Version: v.Version, Builds: []catalogueBuildJSON{}}
		for _, b := range v.Builds {
			vj.Builds = append(vj.Builds, catalogueBuildOf(b.Build, b.Placed))
		}
		out = append(out, vj)
	}
	// the source resolved, by the form that reaches it (spec 0053 phase 5c-1, the coordinator's review:
	// upstream-id:<id> of a live upstream answers upstream:<name>); an entry has a build (else 404)
	label, err := h.o.Store.SourceLabel(r.Context(), vs[0].Builds[0].Source)
	if err != nil {
		h.fail(w, err)
		return
	}
	ans := map[string]any{"source": label, "name": p["ext"], "versions": out}
	if t := shownType(reqType(r)); t != "" {
		ans["package_type"] = t
	}
	// spec 0036: the entry's metadata, when the caller reads it (every catalogue reader does)
	switch m, err := h.o.Releases.EntryMeta(r.Context(), a, p["t"], reqType(r), p["source"], p["ext"]); {
	case err == nil:
		for k, v := range map[string]string{"summary": m.Summary, "docs": m.Docs, "homepage": m.Homepage, "repository": m.Repository,
			"license": m.License} { // spec 0050: the links and the licence text beside the summary
			if v != "" {
				ans[k] = v
			}
		}
		if ic := iconOf(m.EntryMeta); ic != nil {
			ans["icon"] = ic
		}
	case !errors.Is(err, authz.ErrDenied) && !errors.Is(err, store.ErrNotFound):
		h.fail(w, err)
		return
	}
	reply(w, r, http.StatusOK, ans, "", noStore)
}

func (h *Handler) placeRelease(w http.ResponseWriter, r *http.Request, c caller, p params) {
	var in struct {
		Source     string `json:"source"`
		Version    string `json:"version"`
		Visibility string `json:"visibility"`
		Current    *bool  `json:"current"`
		// PackageType is the build's type ("": the channel's); another type than the channel's is
		// refused (spec 0034: 409)
		PackageType string `json:"package_type"`
	}
	if !body(w, r, &in, maxBody) {
		return
	}
	if in.PackageType != "" && !pkgtype.Known(in.PackageType) {
		problem(w, http.StatusBadRequest, typeInvalid, "package_type is a package type this server knows")
		return
	}
	o := release.PlaceOptions{Source: in.Source, Version: in.Version, PackageType: in.PackageType}
	switch in.Visibility {
	case "":
	case store.Private:
		o.Private = true
	default:
		problem(w, http.StatusBadRequest, typeInvalid, "visibility can only be narrowed to private; a placement keeps the build's")
		return
	}
	o.NotCurrent = in.Current != nil && !*in.Current
	a, _ := c.actor()
	rels, existed, err := h.o.Releases.Place(r.Context(), a, p["t"], p["c"], p["ext"], o)
	if err != nil {
		h.publishErr(w, err, false)
		return
	}
	h.answerReleases(w, r, c, p, rels, existed)
}

// publishedJSON is a publication into the catalogue's answer (spec 0053 phase 4c): the build, its
// source as answers name it, and where it is released once the channels taking the source placed it.
type publishedJSON struct {
	catalogueBuildJSON
	// Source is the tenant's own, tenant:<its name> (spec 0053 phase 5a-3: a key's publication and a
	// principal's alike); omitted when it could not be read
	Source string `json:"source,omitempty"`
	// Placed is every channel the build is released in once its placements completed (none: no
	// channel takes it now); omitted when a placement failed or could not be read, which the
	// placement pass finishes
	Placed *[]store.Placed `json:"placed,omitempty"`
}

// publishToCatalogue publishes into the catalogue as the tenant's source (spec 0033): a tenant
// administrator's upload by hand (admin on the tenant; spec 0053 phase 5b-1: with
// publishers.tenant_keys on) or a publisher key's signed request. It is the developer kit's route
// (spec 0053 phase 4c; phase 4d: the one publication route): the build is placed at once by the
// channels whose rules or follows take the tenant's own source, as an upstream's arrivals are (spec
// 0053 phase 5a-3), after the upload slot is released; the answer says where it is released.
func (h *Handler) publishToCatalogue(w http.ResponseWriter, r *http.Request, c caller, p params) {
	u, ok := h.readUpload(w, r, c)
	if !ok {
		return
	}
	defer u.done()
	a, _ := c.actor()
	b, existed, err := h.o.Releases.AddToCatalogue(r.Context(), a, p["t"], u.body, release.AddOptions{
		Name: p["ext"], PackageType: reqType(r), Private: u.private, NoWait: true,
		Publish: &release.Publication{Version: u.version, Platform: u.platform, Provenance: provenance(a, c), KeyID: keyID(c),
			KeyFingerprint: keyFingerprint(c)},
	})
	u.done() // the body is read and landed: placing holds no upload slot
	if err != nil {
		h.publishErr(w, err, false)
		return
	}
	code := http.StatusCreated
	if existed {
		code = http.StatusOK
	}
	out := publishedJSON{catalogueBuildJSON: catalogueBuildOf(b, nil)}
	if label, err := h.o.Store.SourceLabel(r.Context(), b.Source); err != nil {
		h.o.Log.Warn("api: a publication's source", "tenant", c.tenant.ID, "build", b.ID, "err", err)
	} else {
		out.Source = label
	}
	if placed, err := h.o.Releases.PlaceBuild(r.Context(), c.tenant.ID, b); err != nil {
		// the build landed: the placement pass finishes what failed
		h.o.Log.Warn("api: placing a publication", "tenant", c.tenant.ID, "build", b.ID, "name", b.Name, "err", err)
	} else {
		out.Placed = &placed
	}
	reply(w, r, code, out, "", noStore)
}

// takeBackJSON is a take-back's row as answers show it (spec 0053 phase 5b-1): its source as the
// route names it.
type takeBackJSON struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	PackageType string `json:"package_type,omitempty"` // spec 0034: omitted when it is the default
	Name        string `json:"name"`
	Version     string `json:"version"`
	// Platform and BodyHash are the build's; both empty for the version's row (no build of the
	// version arrives again)
	Platform string `json:"platform"`
	BodyHash string `json:"body_hash"`
	By       string `json:"by"`
	Reason   string `json:"reason"`
	TakenAt  string `json:"taken_at"`
}

// takeBackOf is a row as the caller reads it: who took it back masked for all but a server
// administrator (createdBy: a server administrator's or the CLI's actor reads "server"; post-PR review
// of 5b-1).
func takeBackOf(label string, r store.TakenBack, c caller) takeBackJSON {
	return takeBackJSON{ID: r.ID, Source: label, PackageType: shownType(r.PackageType), Name: r.Name, Version: r.Version, Platform: r.Platform,
		BodyHash: r.BodyHash, By: createdBy(r.By, c), Reason: r.Reason, TakenAt: timeOf(r.At)}
}

// takeBack takes back a version of the tenant's own source (spec 0053 phase 5b-1): POST
// …/tenants/{t}/catalogue/extensions/{ext}/versions/{v}/take-back[?type=] {"reason": …}, its
// administrators', a version of which the source holds a build (404 otherwise). The answer names the
// rows written (or given the new reason) and whether it was taken back already.
func (h *Handler) takeBack(w http.ResponseWriter, r *http.Request, c caller, p params) {
	h.takeBackOn(w, r, c, p["t"], "", p)
}

// serverTakeBack takes back a version of any source (spec 0053 phase 5b-1): POST
// /api/v1/catalogue/{source}/extensions/{ext}/versions/{v}/take-back[?type=] {"reason": …}, a server
// administrator's; the source is tenant:<name>, upstream:<name> or upstream-id:<id> (spec 0053 phase
// 5b-5), the version one that may not have arrived yet.
func (h *Handler) serverTakeBack(w http.ResponseWriter, r *http.Request, c caller, p params) {
	h.takeBackOn(w, r, c, "", p["source"], p)
}

func (h *Handler) takeBackOn(w http.ResponseWriter, r *http.Request, c caller, tenant, source string, p params) {
	var in struct {
		Reason string `json:"reason"`
	}
	if !body(w, r, &in, maxBody) {
		return
	}
	a, _ := c.actor()
	tb, err := h.o.Releases.TakeBack(r.Context(), a, tenant, source, reqType(r), p["ext"], p["v"], in.Reason)
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	rows := []takeBackJSON{}
	for _, row := range tb.Rows {
		rows = append(rows, takeBackOf(tb.Source, row, c))
	}
	builds := []string{}
	for _, b := range tb.Builds {
		builds = append(builds, b.ID)
	}
	reply(w, r, http.StatusOK, typedAnswer(map[string]any{"source": tb.Source, "name": tb.Name, "version": tb.Version,
		"reason": tb.Reason, "rows": rows, "builds": builds, "already": tb.Already}, tb.PackageType), "", noStore)
}

// takeBacks lists the tenant's own source's take-backs (spec 0053 phase 5b-1): GET
// …/tenants/{t}/catalogue/take-backs[?name=&version=&type=&cursor=&limit=], its administrators'.
func (h *Handler) takeBacks(w http.ResponseWriter, r *http.Request, c caller, p params) {
	h.takeBacksOn(w, r, c, p["t"], "")
}

// serverTakeBacks lists every source's take-backs (spec 0053 phase 5b-1): GET
// /api/v1/catalogue/take-backs[?source=&name=&version=&type=&cursor=&limit=], a server
// administrator's.
func (h *Handler) serverTakeBacks(w http.ResponseWriter, r *http.Request, c caller, p params) {
	h.takeBacksOn(w, r, c, "", r.URL.Query().Get("source"))
}

func (h *Handler) takeBacksOn(w http.ResponseWriter, r *http.Request, c caller, tenant, source string) {
	limit, after, ok := page(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := store.TakeBackFilter{Source: source, Name: q.Get("name"), Version: q.Get("version"), After: after, Limit: limit + 1}
	if t, named, _ := queryType(r); named {
		f.PackageType = t
	}
	a, _ := c.actor()
	rows, err := h.o.Releases.TakeBacks(r.Context(), a, tenant, f)
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	out := []takeBackJSON{}
	for _, row := range rows {
		out = append(out, takeBackOf(row.Label, row.TakenBack, c))
	}
	next := ""
	if len(out) > limit { // a full page: the store read one more
		out = out[:limit]
		next = base64.RawURLEncoding.EncodeToString([]byte(out[len(out)-1].ID))
	}
	reply(w, r, http.StatusOK, list("take_backs", out, next), "", noStore)
}

// serverLift lifts every take-back of a version of any source (spec 0053 phase 5b-1): DELETE
// /api/v1/catalogue/take-backs?source=&name=&version=[&type=], a server administrator's (a
// take-back is server-wide: only the server lifts it).
func (h *Handler) serverLift(w http.ResponseWriter, r *http.Request, c caller, p params) {
	q := r.URL.Query()
	if q.Get("source") == "" || q.Get("name") == "" || q.Get("version") == "" {
		problem(w, http.StatusBadRequest, typeInvalid, "source, name and version name the version to lift")
		return
	}
	a, _ := c.actor()
	l, err := h.o.Releases.LiftTakeBack(r.Context(), a, q.Get("source"), reqType(r), q.Get("name"), q.Get("version"))
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	rows := []takeBackJSON{}
	for _, row := range l.Rows {
		rows = append(rows, takeBackOf(l.Source, row, c))
	}
	builds := []string{}
	for _, b := range l.Builds {
		builds = append(builds, b.ID)
	}
	reply(w, r, http.StatusOK, typedAnswer(map[string]any{"source": l.Source, "name": l.Name, "version": l.Version,
		"lifted": rows, "builds": builds}, l.PackageType), "", noStore)
}

// typedAnswer adds an answer's package_type when it is not the default (spec 0034).
func typedAnswer(m map[string]any, packageType string) map[string]any {
	if t := shownType(packageType); t != "" {
		m["package_type"] = t
	}
	return m
}

// purgeEntry purges a build of the tenant's own source that no release holds (spec 0033; spec 0053
// phase 5b-1: a tombstone, its slot kept, the same body reviving it): DELETE
// …/tenants/{t}/catalogue/builds/{id}, its administrators'; 409 while a release holds it.
func (h *Handler) purgeEntry(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	if _, err := h.o.Releases.PurgeEntry(r.Context(), a, p["t"], p["id"]); err != nil {
		h.channelErr(w, err, false)
		return
	}
	noContent(w)
}

// serverPurge purges a build of any source that no release holds, a deleted tenant's included (spec
// 0053 phase 5b-1): DELETE /api/v1/catalogue/builds/{id}[?releases=drop], a server administrator's.
// releases=drop purges a taken-back build's dead releases first (their slots kept); without it, or for
// a build not taken back, a release holding it is 409.
func (h *Handler) serverPurge(w http.ResponseWriter, r *http.Request, c caller, p params) {
	drop := false
	switch v, ok := r.URL.Query()["releases"]; {
	case !ok:
	case len(v) == 1 && v[0] == "drop":
		drop = true
	default:
		problem(w, http.StatusBadRequest, typeInvalid, "releases is drop (a taken-back build's dead releases purged first), or absent")
		return
	}
	a, _ := c.actor()
	if _, _, err := h.o.Releases.PurgeBuild(r.Context(), a, p["id"], drop); err != nil {
		h.channelErr(w, err, false)
		return
	}
	noContent(w)
}

// catalogueBuildOf is a build as the catalogue answers it. Its visibility is the stored one, as its
// arrival gave it (spec 0053: a mirror's build is placed and released as its upstream is now, which
// its upstream's answer says; the catalogue does not compute it).
func catalogueBuildOf(b store.Build, placed []store.Placed) catalogueBuildJSON {
	bj := catalogueBuildJSON{PackageType: shownType(b.PackageType), ID: b.ID, Platform: b.Platform, Slot: b.Slot(), ABI: b.ABI, DuckDBVersion: b.DuckDBVersion,
		BodyHash: b.BodyHash, Visibility: b.Visibility, Origin: b.Origin, Checked: b.Checked, CreatedAt: timeOf(b.CreatedAt), Placed: placed,
		State: "available"}
	if b.Withdrawn() {
		bj.State, bj.WithdrawnAt, bj.WithdrawnReason = "withdrawn", timeOf(b.WithdrawnAt), b.WithdrawnReason
	}
	if b.CAPI != nil {
		bj.CAPI = b.CAPI.String()
	}
	if bj.Placed == nil {
		bj.Placed = []store.Placed{}
	}
	return bj
}
