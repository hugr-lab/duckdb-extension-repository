package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033: a tenant's catalogue, and placing its builds into a channel by hand.

type catalogueEntryJSON struct {
	PackageType string            `json:"package_type,omitempty"` // spec 0034: omitted when it is the default
	Source      string            `json:"source"`
	Name        string            `json:"name"`
	Versions    []string          `json:"versions"` // newest first
	Rules       map[string]string `json:"rules"`    // the channels whose rule takes the source, with its mode
	// Held are the versions with a held build (spec 0033 phase A2), newest first; omitted for none
	Held []string `json:"held,omitempty"`
	// HeldUntil is each held version's end of hold, the moment it leaves held (spec 0041); omitted
	// for none
	HeldUntil map[string]string `json:"held_until,omitempty"`
	// Revoked are the versions with a revoked build (spec 0033 phase A2: kept by a purge, placed
	// automatically nowhere), newest first; omitted for none
	Revoked []string `json:"revoked,omitempty"`
	// Withdrawn are the versions with a withdrawn build (spec 0033 phase B: served nowhere), newest
	// first; omitted for none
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
	es, err := h.o.Releases.Catalogue(r.Context(), a, p["t"], reqType(r), q.Get("source"), q.Get("name"))
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	out := []catalogueEntryJSON{}
	for _, e := range es {
		ej := catalogueEntryJSON{PackageType: shownType(reqType(r)), Source: e.Source, Name: e.Name, Versions: e.Versions, Rules: e.Rules,
			Held: e.Held, Revoked: e.Revoked, Withdrawn: e.Withdrawn,
			Summary: e.Meta.Summary, Icon: iconOf(e.Meta), Docs: e.Meta.Docs, Homepage: e.Meta.Homepage, Repository: e.Meta.Repository,
			License: e.Meta.License}
		for v, at := range e.HeldUntil {
			if ej.HeldUntil == nil {
				ej.HeldUntil = map[string]string{}
			}
			ej.HeldUntil[v] = timeOf(at)
		}
		out = append(out, ej)
	}
	reply(w, r, http.StatusOK, map[string]any{"entries": out}, "", noStore)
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
	// State is held, available or withdrawn (spec 0033 phases A2 and B); AvailableAt, a held build's
	// end of hold
	State       string `json:"state"`
	AvailableAt string `json:"available_at,omitempty"`
	// RevokedAt: when a purge kept it, revoked (spec 0053: its publisher key revoked with purge_held,
	// or its publisher removed, after it was released); omitted for none
	RevokedAt string `json:"revoked_at,omitempty"`
	// WithdrawnAt and WithdrawnReason: when and why it was withdrawn (spec 0033 phase B); omitted for
	// none
	WithdrawnAt     string `json:"withdrawn_at,omitempty"`
	WithdrawnReason string `json:"withdrawn_reason,omitempty"`
	// Placed is where it is released
	Placed []store.Placed `json:"placed"`
	// PublisherID names the publisher that published, in a catalogue-only publication's answer (spec
	// 0037); omitted for a tenant principal's publication
	PublisherID string `json:"publisher_id,omitempty"`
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
			vj.Builds = append(vj.Builds, catalogueBuildOf(b.Build, b.Placed, h.o.Store.Now()))
		}
		out = append(out, vj)
	}
	ans := map[string]any{"source": p["source"], "name": p["ext"], "versions": out}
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
		// Early places a held entry (spec 0033 phase A2): a channel administrator's, audited
		Early bool `json:"early"`
	}
	if !body(w, r, &in, maxBody) {
		return
	}
	if in.PackageType != "" && !pkgtype.Known(in.PackageType) {
		problem(w, http.StatusBadRequest, typeInvalid, "package_type is a package type this server knows")
		return
	}
	o := release.PlaceOptions{Source: in.Source, Version: in.Version, PackageType: in.PackageType, Early: in.Early}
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
	h.answerReleases(w, r, c, p, rels, existed, false)
}

// publishedJSON is a publication into the catalogue's answer (spec 0053 phase 4c): the build, its
// source as answers name it, and where it is released once the channels taking the source placed it.
type publishedJSON struct {
	catalogueBuildJSON
	// Source is publisher:<name>, or tenant for a tenant principal's publication; omitted when it
	// could not be read
	Source string `json:"source,omitempty"`
	// Placed is every channel the build is released in once its placements completed (none: no
	// channel takes it now); omitted when a placement failed or could not be read, which the
	// placement pass finishes
	Placed *[]store.Placed `json:"placed,omitempty"`
}

// publishToCatalogue publishes into the tenant's catalogue (spec 0033): publish on the name
// tenant-wide, the same request as a channel's publication without "current". It is the developer
// kit's route (spec 0053 phase 4c): a publisher's build is placed at once by the channels whose rules
// or follows take its source, as an upstream's arrivals are (the tenant's own build is placed by hand
// only), after the upload slot is released; the answer says where it is released.
func (h *Handler) publishToCatalogue(w http.ResponseWriter, r *http.Request, c caller, p params) {
	u, ok := h.readUpload(w, r, c, false)
	if !ok {
		return
	}
	defer u.done()
	a, _ := c.actor()
	b, existed, err := h.o.Releases.AddToCatalogue(r.Context(), a, p["t"], u.body, release.AddOptions{
		Name: p["ext"], PackageType: reqType(r), Private: u.private, NoWait: true,
		Publish: &release.Publication{Version: u.version, Platform: u.platform, Provenance: provenance(a, c), KeySources: keySources(c),
			Statement: c.statement(), Signature: c.signature(), KeyID: keyID(c)},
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
	out := publishedJSON{catalogueBuildJSON: catalogueBuildOf(b, nil, h.o.Store.Now())}
	if id, ok := strings.CutPrefix(b.Source, store.SourcePublisherPrefix); ok {
		out.PublisherID = id // spec 0037: the publisher that published
	}
	if label, err := h.o.Store.SourceLabel(r.Context(), b.Source); err != nil {
		h.o.Log.Warn("api: a publication's source", "tenant", b.TenantID, "build", b.ID, "err", err)
	} else {
		out.Source = label
	}
	if placed, err := h.o.Releases.PlaceBuild(r.Context(), b); err != nil {
		// the build landed: the placement pass finishes what failed
		h.o.Log.Warn("api: placing a publication", "tenant", b.TenantID, "build", b.ID, "name", b.Name, "err", err)
	} else {
		out.Placed = &placed
	}
	reply(w, r, code, out, "", noStore)
}

// withdraw withdraws a version of a name from a publisher's source in the tenant (spec 0033 phase
// B): POST …/catalogue/{source}/extensions/{ext}/versions/{v}/withdraw {"reason": …}, a server
// administrator's. The answer names the tenant, the version and the entries withdrawn.
func (h *Handler) withdraw(w http.ResponseWriter, r *http.Request, c caller, p params) {
	var in struct {
		Reason string `json:"reason"`
	}
	if !body(w, r, &in, maxBody) {
		return
	}
	a, _ := c.actor()
	wd, err := h.o.Releases.Withdraw(r.Context(), a, p["t"], reqType(r), p["source"], p["ext"], p["v"], in.Reason)
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	type entryJSON struct {
		Build    string `json:"build"`
		Platform string `json:"platform"`
		Slot     string `json:"slot"`
	}
	out := struct {
		PackageType string      `json:"package_type,omitempty"`
		Tenant      string      `json:"tenant"`
		Source      string      `json:"source"`
		Name        string      `json:"name"`
		Version     string      `json:"version"`
		Reason      string      `json:"reason"`
		Withdrawn   []entryJSON `json:"withdrawn"` // the entries this withdrawal withdrew
		Already     bool        `json:"already"`   // the version was withdrawn already
	}{PackageType: shownType(wd.PackageType), Tenant: wd.Tenant, Source: wd.Source, Name: wd.Name, Version: wd.Version, Reason: wd.Reason,
		Withdrawn: []entryJSON{}, Already: wd.Already}
	for _, b := range wd.Builds {
		out.Withdrawn = append(out.Withdrawn, entryJSON{Build: b.ID, Platform: b.Platform, Slot: b.Slot()})
	}
	reply(w, r, http.StatusOK, out, "", noStore)
}

func (h *Handler) purgeEntry(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	if _, err := h.o.Releases.PurgeEntry(r.Context(), a, p["t"], p["id"]); err != nil {
		h.serviceErr(w, err, false)
		return
	}
	noContent(w)
}

// catalogueBuildOf is a build as the catalogue answers it. Its visibility is the stored one, as its
// arrival gave it (spec 0053: a mirror's build is placed and released as its upstream is now, which
// its upstream's answer says; the catalogue does not compute it).
func catalogueBuildOf(b store.Build, placed []store.Placed, now time.Time) catalogueBuildJSON {
	bj := catalogueBuildJSON{PackageType: shownType(b.PackageType), ID: b.ID, Platform: b.Platform, Slot: b.Slot(), ABI: b.ABI, DuckDBVersion: b.DuckDBVersion,
		BodyHash: b.BodyHash, Visibility: b.Visibility, Origin: b.Origin, Checked: b.Checked, CreatedAt: timeOf(b.CreatedAt), Placed: placed,
		State: "available"}
	if b.Held(now) {
		bj.State, bj.AvailableAt = "held", timeOf(b.AvailableAt)
	}
	if b.Revoked() {
		bj.RevokedAt = timeOf(b.RevokedAt)
	}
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
