package api

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Licences (spec 0012 phase 1a): a tenant's licences, imported by its administrators or a server
// administrator, and the server rows relayed from credentialed upstreams or brought by bundles (spec
// 0053 phase 5b-3), which every tenant whose channel serves their entry serves, a tenant's own row
// winning there; kista issues none.

type licenseJSON struct {
	licenses.View
	ETag string `json:"etag"`
}

func licenseOf(v licenses.View) licenseJSON { return licenseJSON{View: v, ETag: licenseTag(v)} }

// licenseTag is a licence's ETag: a tenant's row's "v<N>", a server row's "s<N>" (spec 0053 phase
// 5b-3, the coordinator's review), so a tag read of one level never matches a write of the other.
func licenseTag(v licenses.View) string {
	if v.Level == store.LevelServer {
		return `"s` + strconv.FormatInt(v.Version, 10) + `"`
	}
	return versionTag(v.Version)
}

// licenseIfMatch reads a licence write's If-Match: a tenant's row's "v<N>" or a server row's "s<N>"
// (server true), "*" any (0); 428 without one, 412 for another tag.
func licenseIfMatch(w http.ResponseWriter, r *http.Request) (expected int64, server, ok bool) {
	tag, ok := ifMatch(w, r)
	if !ok || tag == "" {
		return 0, false, ok
	}
	server = strings.HasPrefix(tag, `"s`)
	n, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(tag, `"s`), `"v`), `"`), 10, 64)
	if err != nil || n <= 0 || server && tag != `"s`+strconv.FormatInt(n, 10)+`"` || !server && versionTag(n) != tag {
		problem(w, http.StatusPreconditionFailed, typePrecondition, "it changed: read it again")
		return 0, false, false
	}
	return n, server, true
}

func licenseRoute(f handler) handler {
	return func(h *Handler, w http.ResponseWriter, r *http.Request, c caller, p params) {
		if h.o.Licenses == nil {
			notFound(w)
			return
		}
		f(h, w, r, c, p)
	}
}

// licenseErr maps the licence service's errors; the rest are serviceErr's.
func (h *Handler) licenseErr(w http.ResponseWriter, err error) {
	var le *license.Error
	switch {
	case errors.Is(err, licenses.ErrOff):
		problem(w, http.StatusConflict, typeConflict, "licensing is off on this server (licenses.enabled: false)")
	case errors.Is(err, licenses.ErrRefused) && errors.As(err, &le):
		problem(w, http.StatusBadRequest, typeInvalid, "the licence is refused ("+le.Rule+"): "+strings.TrimPrefix(le.Error(), "license: "))
	case errors.Is(err, licenses.ErrNotLive):
		problem(w, http.StatusBadRequest, typeInvalid, "the licence is not in force: "+strings.TrimPrefix(err.Error(), licenses.ErrNotLive.Error()+": "))
	case errors.Is(err, licenses.ErrExists):
		problem(w, http.StatusConflict, typeConflict, "a licence is stored for this extension: replace it with If-Match")
	case errors.Is(err, licenses.ErrUpstream):
		problem(w, http.StatusConflict, typeConflict, "the upstream relays no licences: it needs a credential, and not bundle mode")
	case errors.Is(err, licenses.ErrPaused):
		problem(w, http.StatusConflict, typeConflict, "the upstream is paused: resume it to relay its licences")
	case errors.Is(err, licenses.ErrSources):
		problem(w, http.StatusConflict, typeConflict, strings.TrimPrefix(err.Error(), "licenses: ")+"; name one with ?source=")
	case errors.Is(err, licenses.ErrServerRow): // spec 0053 phase 5b-3
		problem(w, http.StatusForbidden, typeForbidden, strings.TrimPrefix(err.Error(), "licenses: "))
	default:
		h.serviceErr(w, err, false)
	}
}

// olderRefused records an import refused by the rule older (spec 0037) as a license.refused event:
// the licence (verified before the rule was checked), its issuer and the entry named. Nothing for any
// other error.
func (h *Handler) olderRefused(r *http.Request, c caller, source, token string, err error) {
	var le *license.Error
	if h.o.Events == nil || !errors.Is(err, licenses.ErrRefused) || !errors.As(err, &le) || le.Rule != licenses.RuleOlder {
		return
	}
	f := map[string]any{"rule": le.Rule, "source": source}
	name := ""
	if t, perr := license.Parse(token); perr == nil {
		name = t.Extension
		f["name"], f["license"], f["issuer"] = t.Extension, t.ID, t.Issuer
	}
	h.o.Events.Refusal(r.Context(), c.tenant.ID, c.eventActor(), "license.refused", audit.Refused, "license:"+name, f)
}

// querySource reads a licence route's ?source= (spec 0035: the licence's entry): "" when the query
// names none; one named twice is refused (400), as a repeated ?type= is.
func querySource(w http.ResponseWriter, r *http.Request) (string, bool) {
	vs := r.URL.Query()["source"]
	switch len(vs) {
	case 0:
		return "", true
	case 1:
		return vs[0], true
	}
	problem(w, http.StatusBadRequest, typeInvalid, "?source= names one entry: it is given once")
	return "", false
}

// licenseKeys answers the licence keys of the tenant's live builds, by name (spec 0021), each with
// the entries for which it is live, of one entry with ?source= (spec 0035).
func (h *Handler) licenseKeys(w http.ResponseWriter, r *http.Request, c caller, p params) {
	source, ok := querySource(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	ks, err := h.o.Licenses.LicenseKeys(r.Context(), a, p["t"], reqType(r), p["name"], source)
	if err != nil {
		h.licenseErr(w, err)
		return
	}
	reply(w, r, http.StatusOK, map[string]any{"names": ks}, "", noStore)
}

func (h *Handler) listLicenses(w http.ResponseWriter, r *http.Request, c caller, p params) {
	source, ok := querySource(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	vs, err := h.o.Licenses.List(r.Context(), a, p["t"], reqType(r), source)
	if err != nil {
		h.licenseErr(w, err)
		return
	}
	out := make([]licenseJSON, 0, len(vs))
	for _, v := range vs {
		out = append(out, licenseOf(v))
	}
	reply(w, r, http.StatusOK, map[string]any{"licenses": out}, "", noStore)
}

func (h *Handler) getLicense(w http.ResponseWriter, r *http.Request, c caller, p params) {
	source, ok := querySource(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	v, err := h.o.Licenses.Get(r.Context(), a, p["t"], reqType(r), p["name"], source)
	if err != nil {
		h.licenseErr(w, err)
		return
	}
	reply(w, r, http.StatusOK, licenseOf(v), licenseTag(v), noStore)
}

// importLicense stores a licence posted as the body (the compact JWS), in the entry ?source= names
// (spec 0035: required). Without If-Match only an entry with no licence of the name takes it;
// If-Match replaces the licence stored there.
func (h *Handler) importLicense(w http.ResponseWriter, r *http.Request, c caller, p params) {
	source, ok := querySource(w, r)
	if !ok {
		return
	}
	expected := int64(licenses.Create)
	if r.Header.Get("If-Match") != "" {
		n, server, ok := licenseIfMatch(w, r)
		if !ok {
			return
		}
		if !server { // a server row's tag: the tenant's own row is made (spec 0053 phase 5b-3)
			expected = n
		}
	}
	if r.ContentLength <= 0 || r.ContentLength > license.MaxSize {
		problem(w, http.StatusBadRequest, typeInvalid, "the body is the licence: 1 to 16384 bytes, with a Content-Length")
		return
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, r.ContentLength))
	if err != nil || int64(len(b)) != r.ContentLength {
		problem(w, http.StatusBadRequest, typeInvalid, "the body ended before its Content-Length")
		return
	}
	a, _ := c.actor()
	token := strings.TrimSpace(string(b))
	v, err := h.o.Licenses.Import(r.Context(), a, p["t"], reqType(r), source, token, expected)
	if err != nil {
		h.olderRefused(r, c, source, token, err)
		h.licenseErr(w, err)
		return
	}
	if v.Created {
		created(w, r, "/api/v1/tenants/"+p["t"]+"/licenses/"+v.Name+sourceQuery(r, v.Entry), licenseOf(v), licenseTag(v))
		return
	}
	reply(w, r, http.StatusOK, licenseOf(v), licenseTag(v), noStore)
}

func (h *Handler) removeLicense(w http.ResponseWriter, r *http.Request, c caller, p params) {
	expected, server, ok := licenseIfMatch(w, r)
	if !ok {
		return
	}
	if server { // a server row's tag never removes the tenant's own row (spec 0053 phase 5b-3)
		h.licenseErr(w, licenses.ErrServerRow)
		return
	}
	source, ok := querySource(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	if err := h.o.Licenses.Remove(r.Context(), a, p["t"], reqType(r), p["name"], source, expected); err != nil {
		h.licenseErr(w, err)
		return
	}
	noContent(w)
}

// licenseVisibility is public or private (If-Match).
func licenseVisibility(visibility string) handler {
	return func(h *Handler, w http.ResponseWriter, r *http.Request, c caller, p params) {
		expected, server, ok := licenseIfMatch(w, r)
		if !ok {
			return
		}
		if server { // a server row's tag never changes the tenant's own row (spec 0053 phase 5b-3)
			h.licenseErr(w, licenses.ErrServerRow)
			return
		}
		source, ok := querySource(w, r)
		if !ok {
			return
		}
		a, _ := c.actor()
		v, err := h.o.Licenses.SetVisibility(r.Context(), a, p["t"], reqType(r), p["name"], source, visibility, expected)
		if err != nil {
			h.licenseErr(w, err)
			return
		}
		reply(w, r, http.StatusOK, licenseOf(v), licenseTag(v), noStore)
	}
}

// sourceQuery is a licence's location's query: its entry (spec 0035), and its type when it is not
// the default (spec 0034).
func sourceQuery(r *http.Request, source string) string {
	q := url.Values{"source": {source}}
	if t := reqType(r); t != pkgtype.Default {
		q.Set("type", t)
	}
	return "?" + q.Encode()
}

// serverLicenses lists the server rows (spec 0053 phase 5b-3): GET
// /api/v1/licenses[?type=&source=], a server administrator's; each names its entry as the server's
// routes do (upstream:<name>, a removed upstream's upstream-id:<id>; spec 0053 phase 5b-5).
func (h *Handler) serverLicenses(w http.ResponseWriter, r *http.Request, c caller, p params) {
	source, ok := querySource(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	vs, err := h.o.Licenses.ServerList(r.Context(), a, reqType(r), source)
	if err != nil {
		h.licenseErr(w, err)
		return
	}
	out := make([]licenseJSON, 0, len(vs))
	for _, v := range vs {
		out = append(out, licenseOf(v))
	}
	reply(w, r, http.StatusOK, map[string]any{"licenses": out}, "", noStore)
}

// serverIfMatch reads a server row's write's If-Match: its "s<N>", or "*" (0); 412 for a tenant
// row's tag.
func serverIfMatch(w http.ResponseWriter, r *http.Request) (int64, bool) {
	n, server, ok := licenseIfMatch(w, r)
	if ok && n != 0 && !server {
		problem(w, http.StatusPreconditionFailed, typePrecondition, "it changed: read it again (a server row's ETag is \"s<N>\")")
		return 0, false
	}
	return n, ok
}

// removeServerLicense removes a server row: DELETE /api/v1/licenses/{name}?source=[&type=]
// (If-Match, * for any), a server administrator's.
func (h *Handler) removeServerLicense(w http.ResponseWriter, r *http.Request, c caller, p params) {
	expected, ok := serverIfMatch(w, r)
	if !ok {
		return
	}
	source, ok := querySource(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	if err := h.o.Licenses.ServerRemove(r.Context(), a, reqType(r), p["name"], source, expected); err != nil {
		h.licenseErr(w, err)
		return
	}
	noContent(w)
}

// serverLicenseVisibility makes a server row public or private: POST
// /api/v1/licenses/{name}/public|private?source=[&type=] (If-Match, * for any), a server
// administrator's.
func serverLicenseVisibility(visibility string) handler {
	return func(h *Handler, w http.ResponseWriter, r *http.Request, c caller, p params) {
		expected, ok := serverIfMatch(w, r)
		if !ok {
			return
		}
		source, ok := querySource(w, r)
		if !ok {
			return
		}
		a, _ := c.actor()
		v, err := h.o.Licenses.ServerSetVisibility(r.Context(), a, reqType(r), p["name"], source, visibility, expected)
		if err != nil {
			h.licenseErr(w, err)
			return
		}
		reply(w, r, http.StatusOK, licenseOf(v), licenseTag(v), noStore)
	}
}

// syncLicenses asks for an upstream's licence relay now (202), and answers its last run.
func (h *Handler) syncLicenses(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	if err := h.o.Licenses.Sync(r.Context(), a, p["t"], p["name"]); err != nil {
		h.licenseErr(w, err)
		return
	}
	h.lastLicenseSync(w, r, c, p, http.StatusAccepted)
}

// licenseSync answers an upstream's last licence relay run.
func (h *Handler) licenseSync(w http.ResponseWriter, r *http.Request, c caller, p params) {
	h.lastLicenseSync(w, r, c, p, http.StatusOK)
}

func (h *Handler) lastLicenseSync(w http.ResponseWriter, r *http.Request, c caller, p params, status int) {
	a, _ := c.actor()
	at, res, err := h.o.Licenses.LastSync(r.Context(), a, p["t"], p["name"])
	if err != nil {
		h.licenseErr(w, err)
		return
	}
	reply(w, r, status, map[string]any{"last_run_at": timeOf(at), "result": res}, "", noStore)
}
