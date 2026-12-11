package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Documents (spec 0011; spec 0053 phase 5b-2): a tenant's install holders see the readers-visible
// chain heads the tenant sees through the index, of the names their install grant covers in the
// channel (and a server administrator: no other caller, the public view none); its administrators
// and auditors read what the tenant sees under the extension and write its own source's; a server
// administrator writes and reads any source's under the catalogue's routes (and as the server on a
// tenant's), and says which tenants see an entry's documents.

type attachmentJSON struct {
	ID        string          `json:"id"`
	Source    string          `json:"source"`
	BodyHash  string          `json:"body_hash"`
	Kind      string          `json:"kind"`
	MediaType string          `json:"media_type"`
	Title     string          `json:"title"`
	Size      int64           `json:"size"`
	Summary   json.RawMessage `json:"summary"`
	WrittenBy string          `json:"written_by"`
	IssuedAt  string          `json:"issued_at"`
	// management only: who attached it (to its writer), what it supersedes, its visibility and version
	AttachedBy string `json:"attached_by,omitempty"`
	Supersedes string `json:"supersedes,omitempty"`
	Head       *bool  `json:"head,omitempty"`
	Visibility string `json:"visibility,omitempty"`
	ETag       string `json:"etag,omitempty"`
	// the server's routes: a server's document a purged build's tombstone keeps (spec 0053 phase 5b-2)
	BuildPurged bool `json:"build_purged,omitempty"`
}

// docView is how an answer shows documents: their sources' labels, whether it is management, and
// whose writes show who attached them.
type docView struct {
	labels map[string]store.SourceName
	manage bool
	sc     attachment.Scope
	own    string // a tenant's own source (stored form); "" on the server's routes
}

func (h *Handler) attachmentOf(a store.Attachment, v docView, head bool, c caller) attachmentJSON {
	o := attachmentJSON{ID: a.ID, Source: store.Label(v.labels, a.Source), BodyHash: a.BodyHash, Kind: a.Kind, MediaType: a.MediaType,
		Title: a.Title, Size: a.Size, Summary: json.RawMessage(a.Summary), WrittenBy: a.WrittenBy, IssuedAt: timeOf(a.CreatedAt)}
	if v.manage {
		o.Supersedes, o.Visibility, o.ETag, o.BuildPurged = a.Supersedes, a.Visibility, versionTag(a.Version), a.BuildPurged
		o.Head = &head
		// who attached a document: the server's routes see every writer; a tenant sees its own
		// source's, and a server writer masked as "server", as its events show the actor; never
		// another source's principal
		if v.sc.Tenant == "" || a.WrittenBy == store.WriterServer || a.Source == v.own {
			o.AttachedBy = createdBy(a.AttachedBy, c)
		}
	}
	return o
}

// readsDocs says whether a caller reads a name's documents through a channel's index (spec 0053
// phase 5b-2): a server administrator, or a tenant token whose install grant covers the name in the
// channel; not the public view, a server token that is no administrator's, nor a token without such
// a grant.
func (c caller) readsDocs(channelID, packageType, name string) bool {
	if c.admin {
		return true
	}
	if c.principals == nil {
		return false
	}
	all, may := auth.InstallScope(c.held(), channelID, packageType)
	return all || may(name)
}

// view reads the labels of docs' sources (the form that reaches each).
func (h *Handler) view(r *http.Request, c caller, sc attachment.Scope, manage bool, docs []store.Attachment) (docView, error) {
	labels, err := h.o.Attachments.Labels(r.Context(), docs)
	v := docView{labels: labels, manage: manage, sc: sc}
	if sc.Tenant != "" {
		v.own = store.TenantSource(c.tenant.ID)
	}
	return v, err
}

// pagedAttachments filters by body hash and kind, and pages by (body hash, kind, created, id).
func pagedAttachments(w http.ResponseWriter, r *http.Request, as []store.Attachment) ([]store.Attachment, string, bool) {
	limit, after, ok := page(w, r)
	if !ok {
		return nil, "", false
	}
	q := r.URL.Query()
	body, kind := q.Get("body_hash"), q.Get("kind")
	if kind != "" && !slices.Contains(attachment.Kinds, kind) {
		problem(w, http.StatusBadRequest, typeInvalid, "kind is one of "+strings.Join(attachment.Kinds, ", "))
		return nil, "", false
	}
	as = slices.DeleteFunc(slices.Clone(as), func(a store.Attachment) bool {
		return body != "" && a.BodyHash != body || kind != "" && a.Kind != kind
	})
	key := func(a store.Attachment) string {
		return a.BodyHash + "|" + a.Kind + "|" + a.CreatedAt.UTC().Format("20060102T150405.000000000") + "|" + a.Source + "|" + a.ID
	}
	out, next := paged(as, key, limit, after)
	return out, next, true
}

// readableAttachments are the documents a caller may read through the index: the readers-visible
// heads the tenant sees of the extension's bodies in its view of the channel, each of its release's
// source, when the caller reads the name's documents (readsDocs; none otherwise).
func (h *Handler) readableAttachments(w http.ResponseWriter, r *http.Request, c caller, p params) ([]store.Attachment, bool) {
	if h.o.Attachments == nil {
		notFound(w)
		return nil, false
	}
	snap, ok := h.snapshot(w, r, c, p)
	if !ok {
		return nil, false
	}
	if !c.readsDocs(snap.Channel.ID, snap.Channel.PackageType, p["name"]) {
		return nil, true
	}
	rs, ok := h.indexResolver(w, r, c, snap, p["name"])
	if !ok {
		return nil, false
	}
	bodies := map[attachment.Body]bool{}
	for _, o := range rs.rowsOf(p["name"], "") {
		bodies[attachment.Body{Source: o.source, Hash: o.BodyHash}] = true
	}
	all, err := h.o.Store.Documents(r.Context(), store.DocumentFilter{PackageType: snap.Channel.PackageType, Name: p["name"], Tenant: c.tenant.ID})
	if err != nil {
		h.fail(w, err)
		return nil, false
	}
	return attachment.Readable(all, bodies), true
}

func (h *Handler) indexAttachments(w http.ResponseWriter, r *http.Request, c caller, p params) {
	as, ok := h.readableAttachments(w, r, c, p)
	if !ok {
		return
	}
	as, next, ok := pagedAttachments(w, r, as)
	if !ok {
		return
	}
	v, err := h.view(r, c, attachment.Scope{Tenant: c.tenant.Name}, false, as)
	if err != nil {
		h.fail(w, err)
		return
	}
	out := []attachmentJSON{}
	for _, a := range as {
		out = append(out, h.attachmentOf(a, v, true, c))
	}
	answer(w, r, list("attachments", out, next), c.anonymous())
}

func (h *Handler) indexAttachment(w http.ResponseWriter, r *http.Request, c caller, p params) {
	as, ok := h.readableAttachments(w, r, c, p)
	if !ok {
		return
	}
	for _, a := range as {
		if a.ID == p["id"] {
			if err := h.o.Attachments.ReadContent(r.Context(), a, func(b []byte) error { download(w, a, b); return nil }); err != nil {
				h.fail(w, err)
			}
			return
		}
	}
	notFound(w)
}

// fileExt is a download's file extension by media type.
func fileExt(mt string) string {
	if mt == attachment.Markdown {
		return "md"
	}
	return "json"
}

// download sends a document as a file, never to be rendered (spec 0011): the stored canonical media
// type, a fixed file name, nosniff, a sandbox, and no caching (its visibility can change).
func download(w http.ResponseWriter, a store.Attachment, b []byte) {
	hd := w.Header()
	hd.Set("Content-Type", a.MediaType)
	hd.Set("Content-Disposition", `attachment; filename="`+a.ID+"."+fileExt(a.MediaType)+`"`)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Security-Policy", "sandbox")
	hd.Set("Cache-Control", "private, no-store")
	hd.Set("Content-Length", strconv.Itoa(len(b)))
	// the content holds one of the read slots while it is sent: a slow reader does not keep it long
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(attachment.DownloadDeadline))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

// --- management ---

// extOf is a route's package: {ext} of the route's type (spec 0034: ?type=, the default when none).
func extOf(r *http.Request, p params) pkgtype.Key {
	return pkgtype.Key{Type: reqType(r), Name: p["ext"]}
}

// typeQuery is "?type=<t>" for a request of a type that is not the default, else "": a Location
// keeps the request's type.
func typeQuery(r *http.Request) string {
	if t := reqType(r); t != pkgtype.Default {
		return "?type=" + url.QueryEscape(t)
	}
	return ""
}

func (h *Handler) attachmentErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, attachment.ErrDocument):
		problem(w, http.StatusBadRequest, typeInvalid, publicMessage(err))
	case errors.Is(err, attachment.ErrNotWriter), errors.Is(err, attachment.ErrReport): // spec 0053 phase 5b-2
		note(w, func(sw *statusWriter) { sw.refused = true })
		problem(w, http.StatusForbidden, typeForbidden, strings.TrimPrefix(err.Error(), "attachment: "))
	default:
		h.serviceErr(w, err, false)
	}
}

// docScope is a management route's scope: a tenant's ({t}), or the server's ({source}).
func docScope(p params) attachment.Scope {
	if t, ok := p["t"]; ok {
		return attachment.Scope{Tenant: t}
	}
	return attachment.Scope{Source: p["source"]}
}

// docBase is a management route's path to ext's documents.
func docBase(p params) string {
	if t, ok := p["t"]; ok {
		return "/api/v1/tenants/" + esc(t) + "/extensions/" + esc(p["ext"]) + "/attachments"
	}
	return "/api/v1/catalogue/" + esc(p["source"]) + "/extensions/" + esc(p["ext"]) + "/attachments"
}

func (h *Handler) listAttachments(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	q := r.URL.Query()
	// spec 0045: ?source= (a tenant's routes) and ?version= narrow the list to the documents about one
	// source's version (the row of a version that waits for a decision), ?head=true to the chain heads;
	// spec 0053 phase 5b-2: ?written_by= to one writer's
	head, by := q.Get("head"), q.Get("written_by")
	if q.Has("origin") { // spec 0053 phase 5b-2: written_by in its place, so a filter is never ignored
		problem(w, http.StatusBadRequest, typeInvalid, "written_by (source or server) names a document's writer")
		return
	}
	if head != "" && head != "true" && head != "false" || by != "" && by != store.WriterSource && by != store.WriterServer ||
		len(q.Get("version")) > 200 || len(q.Get("source")) > 200 {
		problem(w, http.StatusBadRequest, typeInvalid, "head is true or false; written_by is source or server; source and version are at most 200 bytes")
		return
	}
	sc := docScope(p)
	if sc.Tenant != "" {
		sc.Source = q.Get("source")
	} else if q.Has("source") {
		problem(w, http.StatusBadRequest, typeInvalid, "the path names the source")
		return
	}
	all, err := h.o.Attachments.List(r.Context(), a, sc, extOf(r, p), q.Get("version"))
	if errors.Is(err, store.ErrNoSource) {
		// a source the caller reads none of names no document: an empty list, as the catalogue's
		// ?source= answers (spec 0053 phase 5c-1, the coordinator's review: no oracle of a name)
		all, err = nil, nil
	}
	if err != nil {
		h.attachmentErr(w, err)
		return
	}
	heads := map[string]bool{}
	for _, x := range attachment.Heads(all) {
		heads[x.ID] = true
	}
	all = slices.DeleteFunc(all, func(x store.Attachment) bool { return head == "true" && !heads[x.ID] || by != "" && x.WrittenBy != by })
	as, next, ok := pagedAttachments(w, r, all)
	if !ok {
		return
	}
	v, err := h.view(r, c, sc, true, as)
	if err != nil {
		h.fail(w, err)
		return
	}
	out := []attachmentJSON{}
	for _, x := range as {
		out = append(out, h.attachmentOf(x, v, heads[x.ID], c))
	}
	reply(w, r, http.StatusOK, list("attachments", out, next), "", noStore)
}

// oneAttachment answers one document as management shows it, with whether it heads its chain (a new
// one does: nothing supersedes it yet; a publisher key, which reads none, learns no more).
func (h *Handler) oneAttachment(w http.ResponseWriter, r *http.Request, c caller, p params, status int, x store.Attachment) {
	a, _ := c.actor()
	sc := docScope(p)
	head := true
	if status != http.StatusCreated {
		heads, err := h.o.Attachments.Heads(r.Context(), a, sc, extOf(r, p))
		if err != nil {
			h.attachmentErr(w, err)
			return
		}
		head = heads[x.ID]
	}
	v, err := h.view(r, c, sc, true, []store.Attachment{x})
	if err != nil {
		h.fail(w, err)
		return
	}
	o := h.attachmentOf(x, v, head, c)
	if status == http.StatusCreated {
		created(w, r, docBase(p)+"/"+esc(x.ID)+typeQuery(r), o, versionTag(x.Version))
		return
	}
	reply(w, r, status, o, versionTag(x.Version), noStore)
}

func (h *Handler) getAttachment(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	x, err := h.o.Attachments.Get(r.Context(), a, docScope(p), extOf(r, p), p["id"])
	if err != nil {
		h.attachmentErr(w, err)
		return
	}
	h.oneAttachment(w, r, c, p, http.StatusOK, x)
}

func (h *Handler) attachmentContent(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	err := h.o.Attachments.Content(r.Context(), a, docScope(p), extOf(r, p), p["id"], func(x store.Attachment, b []byte) error {
		download(w, x, b)
		return nil
	})
	if err != nil {
		h.attachmentErr(w, err)
	}
}

var attachParams = map[string]bool{"body_hash": true, "kind": true, "supersedes": true, "type": true}

func (h *Handler) addAttachment(w http.ResponseWriter, r *http.Request, c caller, p params) {
	q := r.URL.Query()
	for k, vs := range q {
		if !attachParams[k] || len(vs) != 1 {
			problem(w, http.StatusBadRequest, typeInvalid, "the parameters are body_hash, kind, supersedes and type, once each")
			return
		}
	}
	if r.ContentLength < 0 || len(r.TransferEncoding) > 0 {
		problem(w, http.StatusLengthRequired, typeInvalid, "Content-Length is required")
		return
	}
	max := h.o.Attachments.MaxSize
	if max <= 0 {
		max = attachment.DefaultMaxSize
	}
	if r.ContentLength > max {
		problem(w, http.StatusRequestEntityTooLarge, typeTooLarge, "the document is larger than this server accepts")
		return
	}
	// the title: percent-encoded UTF-8 (a header carries no other)
	title, err := url.PathUnescape(r.Header.Get("Kista-Title"))
	if err != nil {
		problem(w, http.StatusBadRequest, typeInvalid, "Kista-Title is percent-encoded UTF-8")
		return
	}
	a, _ := c.actor()
	// a document is held in memory and parsed: attaching takes an upload slot, as publishing does
	bucket := c.tenant.ID
	if _, onTenant := p["t"]; !onTenant {
		bucket = "server" // spec 0053 phase 5b-2: the server's routes' uploads share one bucket
	}
	done, ok := h.slot(w, c.shareName(a), bucket) // the caller's slots, shared with its publications
	if !ok {
		return
	}
	defer done()
	b, err := io.ReadAll(io.LimitReader(r.Body, r.ContentLength))
	if errors.Is(err, errBodyNotSigned) {
		problem(w, http.StatusBadRequest, typeInvalid, "the body is not the signed one: its SHA-256 is not the statement's")
		return
	}
	if err != nil || int64(len(b)) != r.ContentLength {
		problem(w, http.StatusBadRequest, typeInvalid, "the body ended before its Content-Length")
		return
	}
	in := attachment.AttachInput{BodyHash: q.Get("body_hash"), Kind: q.Get("kind"), MediaType: r.Header.Get("Content-Type"),
		Title: title, Supersedes: q.Get("supersedes"), Content: b}
	if c.pub != nil {
		in.KeyID, in.KeyFingerprint = c.pub.KeyID, c.pub.Fingerprint
	}
	x, err := h.o.Attachments.Attach(r.Context(), a, docScope(p), extOf(r, p), in)
	if errors.Is(err, store.ErrSourceGone) {
		// the key that signed the request was removed while the document was in flight: it fails as a
		// revoked key's request does (spec 0053 phase 5a-3)
		unauthorized(w)
		return
	}
	if err != nil {
		if errors.Is(err, attachment.ErrNoBody) {
			problem(w, http.StatusBadRequest, typeInvalid, "the body is not one of this extension's builds of the source")
			return
		}
		h.attachmentErr(w, err)
		return
	}
	h.oneAttachment(w, r, c, p, http.StatusCreated, x)
}

func (h *Handler) changeAttachment(w http.ResponseWriter, r *http.Request, c caller, p params) {
	if p["change"] != store.VisibleReaders && p["change"] != store.VisibleAdministrators {
		notFound(w)
		return
	}
	expected, ok := expectedVersion(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	x, err := h.o.Attachments.SetVisibility(r.Context(), a, docScope(p), extOf(r, p), p["id"], p["change"], expected)
	if err != nil {
		h.attachmentErr(w, err)
		return
	}
	h.oneAttachment(w, r, c, p, http.StatusOK, x)
}

func (h *Handler) removeAttachment(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	if err := h.o.Attachments.Remove(r.Context(), a, docScope(p), extOf(r, p), p["id"]); err != nil {
		h.attachmentErr(w, err)
		return
	}
	noContent(w)
}

// --- a tenant's visibility of an entry's documents (spec 0053 phase 5b-2) ---

type tenantDocumentsJSON struct {
	Source      string `json:"source"`
	Name        string `json:"name"`
	PackageType string `json:"package_type,omitempty"` // omitted for the default type
	SetBy       string `json:"set_by"`
	SetAt       string `json:"set_at"`
}

func tenantDocumentsOf(v attachment.Visibility, c caller) tenantDocumentsJSON {
	o := tenantDocumentsJSON{Source: v.Label, Name: v.Name, SetBy: createdBy(v.SetBy, c), SetAt: timeOf(v.SetAt)}
	if v.PackageType != pkgtype.Default {
		o.PackageType = v.PackageType
	}
	return o
}

// tenantDocuments lists a tenant's visibility rows: GET /api/v1/tenants/{t}/documents (server
// administrators and the tenant's auditors, P14), paged by type, source and name.
func (h *Handler) tenantDocuments(w http.ResponseWriter, r *http.Request, c caller, p params) {
	limit, cursor, ok := page(w, r)
	if !ok {
		return
	}
	// the cursor names the last row's stored source (its id): it grants nothing, the rows read being
	// the caller's tenant's (spec 0053 phase 5b-2)
	var after store.TenantDocumentsAfter
	if cursor != "" {
		parts := strings.Split(cursor, "\n")
		if len(parts) != 3 {
			problem(w, http.StatusBadRequest, typeInvalid, "the cursor is not one this server returned")
			return
		}
		after = store.TenantDocumentsAfter{PackageType: parts[0], Source: parts[1], Name: parts[2]}
	}
	a, _ := c.actor()
	rows, err := h.o.Attachments.TenantDocuments(r.Context(), a, p["t"], after, limit+1)
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	next := ""
	if len(rows) > limit { // a full page: the store read one more
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(last.PackageType + "\n" + last.Source + "\n" + last.Name))
	}
	items := []tenantDocumentsJSON{}
	for _, v := range rows {
		items = append(items, tenantDocumentsOf(v, c))
	}
	reply(w, r, http.StatusOK, list("documents", items, next), "", noStore)
}

// getTenantDocuments reads a tenant's row of an entry: GET
// /api/v1/tenants/{t}/documents/{source}/extensions/{ext}[?type=] (spec 0053 phase 5c-9, P43: server
// administrators and the tenant's administrators and auditors, as the list); 200 with the row, 404
// without one.
func (h *Handler) getTenantDocuments(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	v, err := h.o.Attachments.TenantDocumentsOf(r.Context(), a, p["t"], p["source"], extOf(r, p))
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	reply(w, r, http.StatusOK, tenantDocumentsOf(v, c), "", noStore)
}

// setTenantDocuments makes an entry's documents visible to a tenant: PUT
// /api/v1/tenants/{t}/documents/{source}/extensions/{ext}[?type=], a server administrator's; 201
// when the row is new, 200 when it was there.
func (h *Handler) setTenantDocuments(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	v, isNew, err := h.o.Attachments.SetTenantDocuments(r.Context(), a, p["t"], p["source"], extOf(r, p))
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	status := http.StatusOK
	if isNew {
		status = http.StatusCreated
	}
	reply(w, r, status, tenantDocumentsOf(v, c), "", noStore)
}

// clearTenantDocuments removes a tenant's visibility of an entry's documents: DELETE
// /api/v1/tenants/{t}/documents/{source}/extensions/{ext}[?type=], a server administrator's.
func (h *Handler) clearTenantDocuments(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	if err := h.o.Attachments.ClearTenantDocuments(r.Context(), a, p["t"], p["source"], extOf(r, p)); err != nil {
		h.serviceErr(w, err, false)
		return
	}
	noContent(w)
}

// --- the index rows' attachments ---

// kindSummary is, per kind, what a caller may read of a row's body: the count and the latest
// summary.
type kindSummary struct {
	Count  int             `json:"count"`
	Latest json.RawMessage `json:"latest"`
}

// withAttachments fills rows' attachments: the readers-visible heads the tenant sees of each row's
// source's body, for a caller who reads the name's documents (readsDocs; spec 0053 phase 5b-2).
func (h *Handler) withAttachments(r *http.Request, c caller, channelID, packageType, name string, rows ...*releaseOut) error {
	if h.o.Attachments == nil || len(rows) == 0 || !c.readsDocs(channelID, packageType, name) {
		return nil
	}
	all, err := h.o.Store.Documents(r.Context(), store.DocumentFilter{PackageType: packageType, Name: name, Tenant: c.tenant.ID})
	if err != nil || len(all) == 0 {
		return err
	}
	bodies := map[attachment.Body]bool{}
	for _, o := range rows {
		bodies[attachment.Body{Source: o.source, Hash: o.BodyHash}] = true
	}
	readable := attachment.Readable(all, bodies)
	for _, o := range rows {
		for _, a := range readable {
			if a.BodyHash != o.BodyHash || a.Source != o.source {
				continue
			}
			if o.Attachments == nil {
				o.Attachments = map[string]*kindSummary{}
			}
			k := o.Attachments[a.Kind]
			if k == nil {
				k = &kindSummary{}
				o.Attachments[a.Kind] = k
			}
			k.Count++
			if k.Latest == nil || a.CreatedAt.After(o.latestAt[a.Kind]) {
				k.Latest = json.RawMessage(a.Summary)
				if o.latestAt == nil {
					o.latestAt = map[string]time.Time{}
				}
				o.latestAt[a.Kind] = a.CreatedAt
			}
		}
	}
	return nil
}

// attachmentRoute answers 404 on a server without attachments (Options.Attachments nil).
func attachmentRoute(f handler) handler {
	return func(h *Handler, w http.ResponseWriter, r *http.Request, c caller, p params) {
		if h.o.Attachments == nil {
			notFound(w)
			return
		}
		f(h, w, r, c, p)
	}
}
