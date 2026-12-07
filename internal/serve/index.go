package serve

import (
	"container/list"
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/infoindex"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/statement"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// The index (spec 0050): what a signed channel says about its builds beyond their binaries.
//
//	<prefix>/-/index.info.json                 the root, signed, in the caller's view
//	<prefix>/-/index/<name>.info.json          a name's part, in the caller's view
//	<dir of the build's file>/<name>.info.json a build's info, answered as the binary at that path
//	<prefix>/-/artifacts/<name>/<sha256>       the icon a part lists
//
// A caller sees the public builds, and the private ones of the names it holds install on. A part
// has two variants, public and whole; a root lists, per name, the hash of the caller's variant.
// The parts and the infos are computed and kept by internal/infoindex; the root is signed here,
// with the channel's serving key. An info names its build and lists nothing yet: documents are left
// to the model that follows (spec 0053, a draft).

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

// indexCaller is the caller of the root or a part: the channel, the names it holds install on, and
// whether it presented a token that was accepted.
type indexCaller struct {
	sc        store.ServeChannel
	installs  func(string) bool
	token     bool
	suspended bool
	idx       *infoindex.Index
}

// indexCaller answers who asks for the root or a part, or answers the request itself (ok false):
//
//   - a missing or deleting tenant, a missing or passthrough channel and a channel without a serving
//     key: a missing path;
//   - a suspended tenant: a missing path to anyone but a token holding install on a name of the
//     channel, whatever else is wrong with the request (as -/revocations);
//   - an Authorization header that does not give an accepted token: 401, never the public view.
//     DuckDB does not call these routes: whoever sends a credential here means it, and must not
//     read the public view as its own. That is two headers, another scheme, an empty token, a token
//     over plain http (never read), a server that verifies none, and a token the tenant refuses. A
//     server token and a retired API key are no token, as on the binaries;
//   - a failed read of the tenant's grants: 503.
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
	c.suspended = c.sc.Tenant.State == store.TenantSuspended
	c.installs = func(string) bool { return false }
	switch {
	case c.suspended:
		var actor string
		if c.installs, actor, r = h.identify(r, c.sc, rt.kind.String()); actor == "" {
			notFound(w)
			return c, r, false
		}
		c.token = true
	case len(r.Header.Values("Authorization")) > 0:
		tok := bearer(r)
		if tok != "" && (h.o.Server.IsServerToken(tok) || auth.IsRetiredAPIKey(tok)) {
			break // no token
		}
		if tok == "" || h.o.Verifier == nil {
			h.missing(w)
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
		c.token = actor != ""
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

// indexRoot answers GET <prefix>/-/index.info.json: the root in the caller's view, signed by the
// channel's serving key. This replica signs a view's content on the first request for it and again
// once its copy is older than info.root_age. The ETag is of the payload without issued_at and of
// the serving key, so replicas agree on it, signing again moves nothing a mirror reads, and a key
// rotation makes a mirror read the root its new key signed. The public view's content is computed
// with the index and its signed root kept with it; a token's view is computed for the request and
// its signed root kept in info.root_cache bytes.
func (h *Handler) indexRoot(w http.ResponseWriter, r *http.Request, rt route) {
	c, r, ok := h.indexCaller(w, r, rt)
	if !ok {
		return
	}
	v, slot, id := c.idx.Public(), c.idx.PublicRoot, ""
	if c.token {
		// a token that holds nothing of the channel sees the public content: one signature for both
		if tv := c.idx.View(c.installs, c.suspended); tv.ETag != v.ETag {
			id = c.sc.Channel.ID + "|" + tv.ETag
			v, slot = tv, h.roots.get(id)
		}
	}
	indexAnswer(w, r, v.ETag, viewCache(c.token), func() ([]byte, bool) {
		file := h.signedRoot(r.Context(), c.sc, c.idx, v, slot)
		if id != "" {
			h.roots.account(id, len(file))
		}
		return file, file != nil
	})
}

// signedRoot answers a view's signed root, or nil when it cannot be served: this replica's copy
// while it is younger than info.root_age, else a new signature, made once however many requests
// ask at the same time. The signing does not end with the request that started it (the others wait
// for it), so it has a time of its own.
func (h *Handler) signedRoot(ctx context.Context, sc store.ServeChannel, idx *infoindex.Index, v *infoindex.View, slot *infoindex.Signed) []byte {
	slot.Mu.Lock()
	now := h.st.Now()
	if !slot.At.IsZero() && now.Sub(slot.At) < h.rootAge {
		defer slot.Mu.Unlock()
		return slot.File // nil: refused then, and told
	}
	if f := slot.Flight; f != nil {
		slot.Mu.Unlock()
		select {
		case <-f.Done:
			return f.File
		case <-ctx.Done():
			return nil
		}
	}
	f := &infoindex.Flight{Done: make(chan struct{})}
	slot.Flight = f
	slot.Mu.Unlock()
	refused := false
	// whatever happens, a panic too, the requests waiting for this signature are answered
	defer func() {
		slot.Mu.Lock()
		slot.Flight = nil
		if f.File != nil || refused {
			// a signer that is down changes nothing: the next request tries again
			slot.File, slot.At = f.File, now
		}
		slot.Mu.Unlock()
		close(f.Done)
	}()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), release.BuildTimeout)
	defer cancel()
	f.File, refused = h.signRoot(sctx, sc, idx, v, now)
	return f.File
}

// signRoot signs a view's root, with the serving key of the index the view is of: the key its ETag
// names, whatever the channel's row says by now. A root that does not fit the format's size is
// refused before any key is opened: it is not served (the caller keeps the refusal for
// info.root_age), and the tenant's administrators are told, once per channel and info.root_age
// however many views do not fit.
func (h *Handler) signRoot(ctx context.Context, sc store.ServeChannel, idx *infoindex.Index, v *infoindex.View, now time.Time) (file []byte, refused bool) {
	ch := sc.Channel
	refuse := func(err error) ([]byte, bool) {
		h.rootMu.Lock()
		told := h.rootTold[ch.ID]
		tell := told.IsZero() || now.Sub(told) >= h.rootAge
		if tell {
			h.rootTold[ch.ID] = now
		}
		h.rootMu.Unlock()
		if tell {
			h.log.Error("serve: a root is not served", "tenant", sc.Tenant.Name, "channel", ch.Name, "error", err)
			h.indexRefused(ctx, ch, "", info.RootPath, err.Error())
		}
		return nil, true
	}
	if v.Err != nil {
		return refuse(v.Err)
	}
	root := v.Root
	root.IssuedAt = statement.Timestamp(now)
	payload, err := root.Payload()
	if err != nil {
		h.log.Error("serve: writing a root", "tenant", sc.Tenant.Name, "channel", ch.Name, "error", err)
		return nil, false
	}
	var key store.Key
	for _, k := range idx.Snap.Keys {
		if k.ID == idx.Snap.Channel.ServingKeyID {
			key = k
		}
	}
	sg, err := h.keys.OpenSigner(ctx, key)
	if err != nil {
		h.log.Error("serve: opening the serving key to sign a root", "tenant", sc.Tenant.Name, "channel", ch.Name, "error", err)
		return nil, false
	}
	file, err = info.SignRoot(ctx, sg, payload)
	if errors.Is(err, info.ErrSize) {
		return refuse(err)
	}
	if err != nil {
		h.log.Error("serve: signing a root", "tenant", sc.Tenant.Name, "channel", ch.Name, "error", err)
		return nil, false
	}
	return file, false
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
	f, refused := n.Part(c.installs(rt.name), c.suspended)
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
		if actor == "" {
			h.missing(w)
			return
		}
		notFound(w)                            // a valid token without the grant, or a path that does not exist: the same
		if v != viewAll && h.o.Events != nil { // without install on the name: refused, as on the binary
			h.o.Events.Refusal(r.Context(), sc.Tenant.ID, actor, "authz.refused", audit.Refused, "route:info",
				map[string]any{"route": r.Method + " info", "status": http.StatusNotFound})
		}
	}
	if sc.Channel.ServingKeyID == "" {
		miss() // a channel without a serving key serves no binary, and no index
		return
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

// artifact answers GET <prefix>/-/artifacts/<name>/<sha256>: an entry's icon, to whoever is served
// a part of the name that lists it. It is sent as a file, never to be rendered, as the API sends a
// document, and as a download: within the replica's and the client's download slots, and the time
// the API gives a document.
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
	// a token that is not accepted is no token, as on the binary; grants that cannot be read are
	// 503, as on the root and the parts (a private name's icon would answer as missing)
	installs, _, r, err := h.identity(r, sc, rt.kind.String())
	if err != nil && !errors.Is(err, errTokenRefused) {
		plain(w, http.StatusServiceUnavailable, body503)
		return
	}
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
	var body []byte
	if r.Method == http.MethodGet {
		release, ok := h.acquire(h.clientAddr(r))
		if !ok {
			hd.Del("ETag")
			hd.Set("Retry-After", "5")
			plain(w, http.StatusServiceUnavailable, body503)
			return
		}
		defer release()
		// the icon is taken out of the store whole (it is at most metadata.icon_max_size) before
		// anything is sent: a slow reader holds a download slot, and nothing of the store
		if body, err = h.blob.ReadIcon(ctx, domain, a.SHA256, a.Size); err != nil {
			hd.Del("ETag")
			h.fail(w, err)
			return
		}
	}
	hd.Set("Content-Type", infoindex.IconMediaType)
	hd.Set("Content-Disposition", `attachment; filename="`+a.SHA256+`"`)
	hd.Set("Content-Security-Policy", "sandbox")
	hd.Set("Content-Length", strconv.FormatInt(a.Size, 10))
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(attachment.DownloadDeadline))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// rootCache keeps the roots this replica signed for tokens' views, one per view, in at most max
// bytes: the least recently used go first (info.root_cache). The public view's root is kept with
// the channel's index.
type rootCache struct {
	mu    sync.Mutex
	max   int64
	size  int64
	order *list.List // of *rootEntry, the most recently used first
	byID  map[string]*list.Element
}

type rootEntry struct {
	id   string
	slot *infoindex.Signed
	cost int64 // its key, and its file once signed
}

func newRootCache(max int64) *rootCache {
	return &rootCache{max: max, order: list.New(), byID: map[string]*list.Element{}}
}

// get answers a view's place in the cache, the most recently used now, making it when it has none.
func (c *rootCache) get(id string) *infoindex.Signed {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.byID[id]; el != nil {
		c.order.MoveToFront(el)
		return el.Value.(*rootEntry).slot
	}
	e := &rootEntry{id: id, slot: &infoindex.Signed{}, cost: int64(len(id))}
	c.byID[id] = c.order.PushFront(e)
	c.size += e.cost
	c.evict()
	return e.slot
}

// account counts a view's file, as it is now, and drops the least recently used others over the
// bound. A view dropped meanwhile is not put back: its requests in flight hold what they need.
func (c *rootCache) account(id string, file int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.byID[id]
	if el == nil {
		return
	}
	e := el.Value.(*rootEntry)
	c.size -= e.cost
	e.cost = int64(len(id) + file)
	c.size += e.cost
	c.evict()
}

// evict drops the least recently used views while the cache is over its bound, but for the last.
func (c *rootCache) evict() {
	for c.size > c.max && c.order.Len() > 1 {
		last := c.order.Back()
		old := last.Value.(*rootEntry)
		c.size -= old.cost
		delete(c.byID, old.id)
		c.order.Remove(last)
	}
}
