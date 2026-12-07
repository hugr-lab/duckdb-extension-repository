package serve

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/infoindex"
	"github.com/hugr-lab/duckdb-extension-repository/internal/statement"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// The index (spec 0050): what a signed channel says about its builds beyond their binaries.
//
//	<prefix>/-/index.info.json                 the root, signed, in the caller's view
//	<prefix>/-/index/<name>.info.json          a name's part, in the caller's view
//	<dir of the build's file>/<name>.info.json a build's info, answered as the binary at that path
//	<prefix>/-/artifacts/<name>/<sha256>       an icon or a document a part or an info lists
//
// A caller sees the public builds, and the private ones of the names it holds install on. A part
// has two variants, public and whole; a root lists, per name, the hash of the caller's variant.
// The parts and the infos are computed and kept by internal/infoindex; the root is signed here,
// with the channel's serving key.

// indexActor is the actor of the index's own events.
const indexActor = "system:index"

// The cache headers of the index's answers: the public view and what is under a public build as a
// public binary's, a token's view private.
const (
	cachePublic  = "public, no-cache, no-transform"
	cachePrivate = "private, no-cache"
)

// indexRefused tells the tenant's administrators that a file of a channel's index is not served,
// and why (the writer's cut: what it must not leave out does not fit the format's size): the event
// index.refused, under a subject of its own. It is the writer's event, not the caller's whose
// request happened to compute the file, so it carries nothing of that request.
func (h *Handler) indexRefused(_ context.Context, c store.Channel, name, file, reason string) {
	if h.o.Events == nil {
		return
	}
	ext := ""
	if name != "" {
		ext = "/ext:" + name
	}
	h.o.Events.Event(context.Background(), c.TenantID, indexActor, "index.refused", "index:"+c.Name+ext, map[string]any{"file": file, "reason": reason})
}

// errTokenRefused is a token presented and not accepted.
var errTokenRefused = errors.New("serve: the token is not accepted")

// indexCaller is the caller of an index route: the channel, the names it holds install on, and
// whether it presented a token that was accepted.
type indexCaller struct {
	sc        store.ServeChannel
	installs  func(string) bool
	token     bool
	suspended bool
	idx       *infoindex.Index
}

// indexCaller answers who asks for the root or a part, or answers the request itself (ok false):
// a missing or deleting tenant, a missing or passthrough channel and a channel without a serving
// key as a missing path; a token presented and not accepted 401, never the public view (DuckDB
// does not call these routes: whoever does, sent the token on purpose); a failed read of the
// tenant's grants 503. A suspended tenant answers only a token holding install on a name of the
// channel.
func (h *Handler) indexCaller(w http.ResponseWriter, r *http.Request, rt route) (indexCaller, *http.Request, bool) {
	ctx := r.Context()
	var c indexCaller
	var err error
	c.sc, err = h.st.GetServeChannel(ctx, rt.tenant, rt.channel)
	if err != nil || c.sc.Tenant.State != store.TenantActive && c.sc.Tenant.State != store.TenantSuspended {
		h.storeError(w, err)
		return c, r, false
	}
	if c.sc.Channel.Kind != store.ChannelSigned || c.sc.Channel.ServingKeyID == "" {
		notFound(w)
		return c, r, false
	}
	var actor string
	c.installs, actor, r, err = h.identity(r, c.sc, rt.kind.String())
	switch {
	case errors.Is(err, errTokenRefused):
		h.missing(w)
		return c, r, false
	case err != nil:
		plain(w, http.StatusServiceUnavailable, body503) // logged where it failed
		return c, r, false
	}
	c.token, c.suspended = actor != "", c.sc.Tenant.State == store.TenantSuspended
	if c.suspended && !c.token {
		notFound(w)
		return c, r, false
	}
	if c.idx, err = h.idx.Get(ctx, c.sc.Channel); err != nil {
		h.fail(w, err)
		return c, r, false
	}
	if c.suspended && !holdsAny(c.idx.Snap, c.installs) {
		notFound(w)
		return c, r, false
	}
	return c, r, true
}

// indexAnswer writes a file of the index: JSON by its ETag.
func indexAnswer(w http.ResponseWriter, r *http.Request, etag, cache string, body func() ([]byte, bool)) {
	hd := w.Header()
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Cache-Control", cache)
	hd.Set("Vary", "Authorization")
	hd.Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	b, ok := body()
	if !ok {
		hd.Del("ETag")
		plain(w, http.StatusServiceUnavailable, body503)
		return
	}
	hd.Set("Content-Type", "application/json")
	hd.Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(b)
	}
}

func fileETag(sum string) string { return `"` + sum[:32] + `"` }

func viewCache(token bool) string {
	if token {
		return cachePrivate
	}
	return cachePublic
}

// rootEpoch stands for issued_at where a root's content is hashed without it.
const rootEpoch = "1970-01-01T00:00:00Z"

// indexRoot answers GET <prefix>/-/index.info.json: the root in the caller's view, signed by the
// channel's serving key. This replica signs a view's content on the first request for it and again
// once its copy is older than info.root_age; the ETag is of the payload without issued_at, so
// replicas agree on it and signing again moves nothing a mirror reads.
func (h *Handler) indexRoot(w http.ResponseWriter, r *http.Request, rt route) {
	c, r, ok := h.indexCaller(w, r, rt)
	if !ok {
		return
	}
	ctx, ch := r.Context(), c.sc.Channel
	root := info.Root{V: info.Major, PackageType: ch.PackageType, IssuedAt: rootEpoch}
	root.Names, root.Issuers, root.Partial = c.idx.View(c.installs, c.suspended)
	content, err := root.Payload()
	if err != nil {
		h.fail(w, err)
		return
	}
	sum := sha256.Sum256(content)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	indexAnswer(w, r, etag, viewCache(c.token), func() ([]byte, bool) {
		var key store.Key
		for _, k := range c.idx.Snap.Keys {
			if k.ID == ch.ServingKeyID {
				key = k
			}
		}
		// one signed root per view and serving key: a rotated key signs its own
		id := ch.ID + "|" + key.Fingerprint + "|" + etag
		now := h.st.Now()
		if e, ok := h.roots.get(id); ok && now.Sub(e.at) < h.rootAge {
			if e.file == nil { // refused, and told
				return nil, false
			}
			return e.file, true
		}
		root.IssuedAt = statement.Timestamp(now)
		payload, err := root.Payload()
		if err != nil {
			h.log.Error("serve: writing a root", "tenant", c.sc.Tenant.Name, "channel", ch.Name, "error", err)
			return nil, false
		}
		sg, err := h.keys.OpenSigner(ctx, key)
		if err != nil {
			// a signer that is down delays new roots: nothing is kept, the next request tries again
			h.log.Error("serve: opening the serving key to sign a root", "tenant", c.sc.Tenant.Name, "channel", ch.Name, "error", err)
			return nil, false
		}
		file, err := info.SignRoot(ctx, sg, payload)
		if errors.Is(err, info.ErrSize) {
			// the names do not fit the format's size: the root is not served, and its administrators
			// are told once per content and info.root_age
			h.log.Error("serve: a root is not served", "tenant", c.sc.Tenant.Name, "channel", ch.Name, "error", err)
			h.indexRefused(ctx, ch, "", info.RootPath, err.Error())
			h.roots.put(id, signedRoot{at: now})
			return nil, false
		}
		if err != nil {
			h.log.Error("serve: signing a root", "tenant", c.sc.Tenant.Name, "channel", ch.Name, "error", err)
			return nil, false
		}
		h.roots.put(id, signedRoot{file: file, at: now})
		return file, true
	})
}

// indexPart answers GET <prefix>/-/index/<name>.info.json: the public part, or the whole part to a
// token holding install on the name; a name with nothing in the caller's view is a missing path.
func (h *Handler) indexPart(w http.ResponseWriter, r *http.Request, rt route) {
	c, r, ok := h.indexCaller(w, r, rt)
	if !ok {
		return
	}
	n := c.idx.Name(rt.name)
	if n == nil {
		notFound(w)
		return
	}
	held := c.installs(rt.name)
	f, refused := n.Part(held, c.suspended)
	switch {
	case refused:
		plain(w, http.StatusServiceUnavailable, body503) // the writer told its administrators why
	case f == nil:
		notFound(w)
	default:
		indexAnswer(w, r, fileETag(f.Sum), viewCache(c.token), func() ([]byte, bool) { return f.Data, true })
	}
}

// buildInfo answers GET <dir of the build's file>/<name>.info.json as the binary at that path: the
// same decision from the path and the token, the same build, and the same answer for a miss as the
// binary's, without the fetch a miss of a binary may start. The info is the same bytes at every
// path that serves the build.
func (h *Handler) buildInfo(w http.ResponseWriter, r *http.Request, rt route) {
	ctx := r.Context()
	sc, err := h.st.GetServeChannel(ctx, rt.tenant, rt.channel)
	if err != nil || sc.Tenant.State != store.TenantActive {
		h.storeError(w, err)
		return
	}
	if sc.Channel.Kind != store.ChannelSigned {
		notFound(w) // a passthrough channel has no index: as its missing paths
		return
	}
	v, actor, r, err := h.decide(r, sc, rt.name)
	if err != nil {
		h.fail(w, err)
		return
	}
	miss := func() {
		if actor != "" {
			notFound(w)
		} else {
			h.missing(w)
		}
	}
	file := rt
	file.kind = routeFlat
	if rt.kind == routeInfoVersioned {
		file.kind = routeVersioned
	}
	res, err := h.rv.resolve(ctx, sc, file, v)
	if err != nil {
		h.fail(w, err)
		return
	}
	if !res.found {
		miss()
		return
	}
	idx, err := h.idx.Get(ctx, sc.Channel)
	if err != nil {
		h.fail(w, err)
		return
	}
	var f *infoindex.File
	if n := idx.Name(rt.name); n != nil {
		f = n.Info(&res.cand)
	}
	if f == nil {
		miss() // a build without an info
		return
	}
	cache := cachePrivate
	if res.cand.Visibility == store.Public {
		cache = cachePublic
	}
	indexAnswer(w, r, fileETag(f.Sum), cache, func() ([]byte, bool) { return f.Data, true })
}

// artifact answers GET <prefix>/-/artifacts/<name>/<sha256>: an entry's icon or a document's
// content, to whoever is served a part or an info of the name that lists it. It is sent as a file,
// never to be rendered, as the API sends a document.
func (h *Handler) artifact(w http.ResponseWriter, r *http.Request, rt route) {
	ctx := r.Context()
	sc, err := h.st.GetServeChannel(ctx, rt.tenant, rt.channel)
	if err != nil || sc.Tenant.State != store.TenantActive {
		h.storeError(w, err) // a suspended tenant's parts list no artifact
		return
	}
	if sc.Channel.Kind != store.ChannelSigned || sc.Channel.ServingKeyID == "" {
		notFound(w)
		return
	}
	installs, _, r := h.identify(r, sc, rt.kind.String())
	idx, err := h.idx.Get(ctx, sc.Channel)
	if err != nil {
		h.fail(w, err)
		return
	}
	var a *infoindex.Artifact
	if n := idx.Name(rt.name); n != nil {
		a = n.Artifact(rt.sha256)
	}
	if a == nil || !a.Public && !installs(rt.name) {
		notFound(w)
		return
	}
	domain := sc.Tenant.StorageDomain
	if !h.blob.HasDomain(domain) || (*h.publicDomains.Load())[domain] {
		h.log.Error("serve: the tenant's storage domain is not configured or is public", "tenant", sc.Tenant.Name, "domain", domain)
		plain(w, http.StatusServiceUnavailable, body503)
		return
	}
	hd := w.Header()
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Vary", "Authorization")
	hd.Set("ETag", fileETag(a.SHA256))
	hd.Set("Cache-Control", cachePrivate)
	if a.Public {
		hd.Set("Cache-Control", cachePublic)
	}
	if etagMatches(r.Header.Get("If-None-Match"), fileETag(a.SHA256)) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	send := func(b []byte) error {
		mt := a.MediaType
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(mt)), "text/html") {
			mt = "application/octet-stream" // never a page
		}
		hd.Set("Content-Type", mt)
		hd.Set("Content-Disposition", `attachment; filename="`+a.SHA256+`"`)
		hd.Set("Content-Security-Policy", "sandbox")
		hd.Set("Content-Length", strconv.Itoa(len(b)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = h.rateWriter(w).Write(b) // at least the binaries' rate, or the write ends
		}
		return nil
	}
	if a.AttachmentID == "" {
		b, err := h.blob.ReadIcon(ctx, domain, a.SHA256, a.Size)
		if err == nil {
			err = send(b)
		}
		if err != nil {
			hd.Del("ETag")
			h.fail(w, err)
		}
		return
	}
	sent := false
	if err := h.blob.ReadAttachment(ctx, domain, a.AttachmentID, a.SHA256, a.Size, func(b []byte) error { sent = true; return send(b) }); err != nil && !sent {
		hd.Del("ETag")
		h.fail(w, err)
	}
}

// signedRoot is a root this replica signed, and when. A nil file is a root that was refused.
type signedRoot struct {
	file []byte
	at   time.Time
}

// rootCache keeps the roots this replica signed, one per view, in at most max bytes: the least
// recently used go first (info.root_cache).
type rootCache struct {
	mu    sync.Mutex
	max   int64
	size  int64
	order *list.List // of *rootEntry, the most recently used first
	byID  map[string]*list.Element
}

type rootEntry struct {
	id string
	signedRoot
}

func newRootCache(max int64) *rootCache {
	return &rootCache{max: max, order: list.New(), byID: map[string]*list.Element{}}
}

func (c *rootCache) get(id string) (signedRoot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.byID[id]
	if el == nil {
		return signedRoot{}, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*rootEntry).signedRoot, true
}

// cost is what an entry takes of the cache: its file and its key.
func (e *rootEntry) cost() int64 { return int64(len(e.file) + len(e.id)) }

func (c *rootCache) put(id string, r signedRoot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.byID[id]; el != nil {
		c.size -= el.Value.(*rootEntry).cost()
		c.order.Remove(el)
	}
	e := &rootEntry{id, r}
	c.byID[id] = c.order.PushFront(e)
	c.size += e.cost()
	for c.size > c.max && c.order.Len() > 1 { // the one just signed stays
		last := c.order.Back()
		old := last.Value.(*rootEntry)
		c.size -= old.cost()
		delete(c.byID, old.id)
		c.order.Remove(last)
	}
}
