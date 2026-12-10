package serve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/infoindex"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/layout"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/stats"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/telemetry"
	"github.com/hugr-lab/duckdb-extension-repository/internal/usage"
)

// Options configure a Handler.
type Options struct {
	MaxDownloads          int
	MaxDownloadsPerClient int
	MinRate               int64 // bytes per second
	WriteIdleTimeout      time.Duration
	TrustedProxies        []netip.Prefix
	Log                   *slog.Logger
	// PublicURL gives each tenant's canonical audience, <public_url>/<tenant> (phase 2).
	PublicURL string
	// Layout reads a request's channel from its path (spec 0051): the zero value is a multi-tenant
	// server's long form; a single-tenant server's also takes its tenant's channels in the short form.
	Layout layout.Server
	// Verifier verifies Bearer tokens; nil: every caller is anonymous.
	Verifier *auth.Verifier
	// Server recognises server tokens (spec 0007), which the DuckDB routes treat as no token.
	Server *auth.Server
	// Auths and Snapshots are shared with the API (created here when nil).
	Auths     *auth.TenantAuths
	Snapshots *release.Snapshots
	// API serves /api/ on https requests (spec 0007); nil: /api/ answers 404.
	API http.Handler
	// Console serves /ui/ on https requests (spec 0015); nil: /ui/ answers 404.
	Console http.Handler
	// CORSOrigins are the shells on other origins that may load the console's micro-frontend and
	// call the API (ui.allowed_origins, spec 0015 phase 1b); none: no CORS.
	CORSOrigins []string
	// Puller takes the misses of callers holding install that a pull-through upstream may fetch
	// (spec 0009 phase 2); nil: no pull-through.
	Puller Puller
	// Events takes install events and the DuckDB routes' refusals (spec 0010); nil: none.
	Events Events
	// Downloads counts downloads (spec 0010 phase 2a); nil: none counted.
	Downloads Counter
	// Metrics takes downloads and request durations (spec 0010 phase 2b); nil: none.
	Metrics Metrics
	// Licenses serves the licences a tenant holds (spec 0012); nil: none, and the licence routes
	// answer as for a missing path.
	Licenses Licenses
	// Usage counts usage reports (spec 0012 phase 1b); nil: reports are answered and nothing is
	// kept (statistics.usage_accept false).
	Usage UsageCounter
	// The index (spec 0050): RootAge is how old a signed root gets before it is signed again
	// (info.root_age), RootCache the bytes of signed roots kept (info.root_cache); 0: the settings'
	// defaults.
	RootAge   time.Duration
	RootCache int64
	// IndexCache is the bytes of channels' parts and infos kept (info.index_cache); 0: its default.
	IndexCache int64
}

// UsageCounter counts usage reports: all of a report's counts, or none (false: over the budget);
// Drop counts a report dropped before.
type UsageCounter interface {
	AddAll(map[store.UsageKey]int64) bool
	Drop()
}

// Licenses reads the licences a tenant holds while their grace lasts: one by name and source (ok
// false for none), and all of them.
type Licenses interface {
	Enabled() bool // licensing is on (licenses.enabled)
	// Serve and List read a channel's type's licences in force (spec 0034: a licence is served only
	// by a channel of its type), its own row of an entry before the server row (spec 0053 phase
	// 5b-3); Serve those of a source (spec 0033 phase B: the channel's for the name).
	Serve(ctx context.Context, tenantID, packageType, name, source string) ([]store.License, error)
	List(ctx context.Context, tenantID, packageType string) ([]store.License, error)
}

// Metrics records downloads and request durations.
type Metrics interface {
	Downloaded(ctx context.Context, d telemetry.Download)
	Request(ctx context.Context, method, route string, status int, d time.Duration)
}

// Events records events outside any change (spec 0010's asynchronous writer).
type Events interface {
	Event(ctx context.Context, tenantID, actor string, kind audit.Kind, subject string, fields map[string]any)
	Refusal(ctx context.Context, tenantID, actor string, kind audit.Kind, outcome, subject string, fields map[string]any)
}

// Counter counts downloads.
type Counter interface {
	Add(store.DownloadKey)
}

// Puller takes a miss without blocking (spec 0009); of a lazy mirror's cell it records the ask
// first and tells whether the build is coming (spec 0032).
type Puller interface {
	Offer(release.Miss)
	Ask(ctx context.Context, plain bool, m release.Miss) (bool, error)
	Answered503()
}

// retryAfter is a first request's wait for a lazy mirror's build (spec 0032): DuckDB 2.0 retries a
// 503 after it, eight times at most, each answer awaited 30 seconds.
const retryAfter = "5"

// Handler serves the DuckDB routes and health.
type Handler struct {
	st   *store.Store
	keys *keys.Service
	blob *blob.Service
	rv   *resolver
	// the index (spec 0050): the channels' parts and infos, and the roots this replica signed
	idx     *infoindex.Builder
	roots   *rootCache
	rootAge time.Duration
	// when the administrators of a channel were last told that a root of it does not fit
	rootMu   sync.Mutex
	rootTold map[string]time.Time
	o        Options
	log      *slog.Logger
	slots    chan struct{}

	mu        sync.Mutex
	perClient map[string]int
	askLogged atomic.Int64 // when a failed ask was last logged (unix seconds)

	failures  *auth.FailureLog
	installs  stats.Installs
	uses      stats.Installs // the first extension.use of a (principal, channel, name, version, day)
	usageKeys usage.Keys     // the distinct keys reports make per (channel, name, version) a day

	ready         atomic.Bool
	stopping      atomic.Bool
	publicDomains atomic.Pointer[map[string]bool]
}

// NewHandler returns a handler; it is not ready until SetReady(true).
func NewHandler(st *store.Store, ks *keys.Service, bs *blob.Service, o Options) *Handler {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Auths == nil {
		o.Auths = &auth.TenantAuths{Store: st}
	}
	if o.Snapshots == nil {
		o.Snapshots = &release.Snapshots{Store: st}
	}
	if o.RootAge == 0 {
		o.RootAge = config.DefaultInfoRootAge
	}
	if o.RootCache == 0 {
		o.RootCache = int64(config.DefaultInfoRootCache)
	}
	h := &Handler{st: st, keys: ks, blob: bs, rv: newResolver(st, o.Snapshots), o: o, log: o.Log,
		slots: make(chan struct{}, o.MaxDownloads), perClient: map[string]int{}, failures: &auth.FailureLog{Log: o.Log},
		roots: newRootCache(o.RootCache), rootAge: o.RootAge, rootTold: map[string]time.Time{}}
	if o.IndexCache == 0 {
		o.IndexCache = int64(config.DefaultInfoIndexCache)
	}
	h.idx = &infoindex.Builder{Store: st, Snapshots: o.Snapshots, MaxBytes: o.IndexCache, Log: o.Log,
		Refused: h.indexRefused}
	empty := map[string]bool{}
	h.publicDomains.Store(&empty)
	return h
}

// SetReady sets what /readyz answers, until SetStopping.
func (h *Handler) SetReady(ok bool) { h.ready.Store(ok) }

// Health is a health listener's handler (spec 0013): GET and HEAD on /healthz and /readyz, the
// same answers as on the other listeners, and 404 for anything else. It writes no access log, no
// event and no metric: the kubelet calls it every few seconds.
func (h *Handler) Health() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch rt := parseRoute(r, h.o.Layout); {
		case r.ContentLength > 0 || len(r.TransferEncoding) > 0:
			plain(w, http.StatusBadRequest, body400)
		case rt.kind == routeHealthz:
			plain(w, http.StatusOK, []byte("ok\n"))
		case rt.kind == routeReadyz:
			if h.ready.Load() && !h.stopping.Load() {
				plain(w, http.StatusOK, []byte("ready\n"))
			} else {
				plain(w, http.StatusServiceUnavailable, body503)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// SetStopping makes /readyz fail for good: the server is draining.
func (h *Handler) SetStopping() { h.stopping.Store(true) }

// SetPublicDomains records the storage domains found public: while the one domain (default) is,
// every tenant is refused.
func (h *Handler) SetPublicDomains(names []string) {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	h.publicDomains.Store(&m)
}

type ctxKey int

const (
	schemeKey ctxKey = iota
	listenerKey
)

// scheme is the request's scheme as the listener decided it ("https" or "http").
func scheme(r *http.Request) string {
	if s, ok := r.Context().Value(schemeKey).(string); ok {
		return s
	}
	return "http"
}

// Fixed answers: identical bytes for every path they stand for.
var (
	body401 = []byte("unauthorized\n")
	body404 = []byte("not found\n")
	body400 = []byte("bad request\n")
	body405 = []byte("method not allowed\n")
	body503 = []byte("unavailable\n")
)

func plain(w http.ResponseWriter, status int, body []byte) {
	hd := w.Header()
	hd.Set("Content-Type", "text/plain; charset=utf-8")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Cache-Control", "private, no-store")
	hd.Set("Vary", "Authorization")
	hd.Set("Content-Length", strconv.Itoa(len(body)))
	switch status {
	case http.StatusUnauthorized:
		hd.Set("WWW-Authenticate", `Bearer realm="kista"`)
	case http.StatusMethodNotAllowed:
		if hd.Get("Allow") == "" {
			hd.Set("Allow", "GET, HEAD")
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (h *Handler) missing(w http.ResponseWriter) { plain(w, http.StatusUnauthorized, body401) }
func notFound(w http.ResponseWriter)             { plain(w, http.StatusNotFound, body404) }

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	lw := &logWriter{ResponseWriter: w, status: http.StatusOK}
	aborted := true
	// the request's facts for its events and logs (spec 0010): the client, and a request id, a
	// trusted proxy's or a new one
	rq := audit.Request{Client: h.clientAddr(r), ID: h.requestID(r)}
	r = r.WithContext(audit.WithRequest(r.Context(), rq))
	route := "other" // a route's pattern for metrics, never a path
	defer func() {
		if h.o.Metrics != nil {
			h.o.Metrics.Request(r.Context(), r.Method, route, lw.status, time.Since(start))
		}
	}()
	defer func() {
		h.log.Info("request", "method", r.Method, "path", r.URL.EscapedPath(), "status", lw.status, "bytes", lw.bytes,
			"duration", time.Since(start).Round(time.Millisecond), "client", rq.Client, "scheme", scheme(r), "listener", listenerOf(r),
			"aborted", aborted, "request_id", rq.ID)
	}()
	defer func() { aborted = false }() // skipped by a panic: an aborted response
	cw, done := h.cors(lw, r)
	if done {
		route = "cors"
		return
	}
	if strings.HasPrefix(r.URL.EscapedPath(), "/api/") {
		// the API (spec 0007): https only, its own rules for methods, queries and bodies
		if scheme(r) != "https" || h.o.API == nil {
			notFound(lw)
			return
		}
		route = "api"
		h.o.API.ServeHTTP(cw, r)
		return
	}
	if p := r.URL.EscapedPath(); p == "/ui" || strings.HasPrefix(p, "/ui/") {
		// the administration console (spec 0015): https only, like the API
		if scheme(r) != "https" || h.o.Console == nil {
			notFound(lw)
			return
		}
		route = "ui"
		h.o.Console.ServeHTTP(cw, r)
		return
	}
	rt := parseRoute(r, h.o.Layout)
	route = rt.kind.String()
	if rt.kind == routeNone {
		notFound(lw)
		return
	}
	if rt.kind == routeUsage {
		// spec 0012: a POST with a JSON body, the route that takes one
		if r.Method != http.MethodPost {
			lw.Header().Set("Allow", http.MethodPost)
			plain(lw, http.StatusMethodNotAllowed, body405)
			return
		}
		h.usage(lw, r, rt)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		plain(lw, http.StatusMethodNotAllowed, body405)
		return
	}
	if r.ContentLength > 0 || len(r.TransferEncoding) > 0 {
		plain(lw, http.StatusBadRequest, body400)
		return
	}
	switch rt.kind {
	case routeHealthz:
		plain(lw, http.StatusOK, []byte("ok\n"))
	case routeReadyz:
		if h.ready.Load() && !h.stopping.Load() {
			plain(lw, http.StatusOK, []byte("ready\n"))
		} else {
			plain(lw, http.StatusServiceUnavailable, body503)
		}
	case routeWellKnown:
		h.wellKnown(lw, r, rt)
	case routeLicense, routeLicenses:
		h.licenses(lw, r, rt)
	case routeRevocations:
		h.revocations(lw, r, rt)
	case routeNames:
		h.names(lw, r, rt)
	case routeIndexRoot:
		h.indexRoot(lw, r, rt)
	case routeIndexPart:
		h.indexPart(lw, r, rt)
	case routeArtifact:
		h.artifact(lw, r, rt)
	case routeInfo, routeInfoVersioned:
		h.buildInfo(lw, r, rt)
	default:
		h.binary(lw, r, rt)
	}
}

func (h *Handler) wellKnown(w http.ResponseWriter, r *http.Request, rt route) {
	sc, err := h.st.GetServeChannel(r.Context(), rt.tenant, rt.channel)
	if err != nil || sc.Tenant.State != store.TenantActive {
		h.storeError(w, err)
		return
	}
	doc, _, err := h.keys.WellKnownOf(r.Context(), sc.Channel)
	if errors.Is(err, keys.ErrNoKeys) {
		notFound(w)
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	sum := sha256.Sum256(doc)
	hd := w.Header()
	hd.Set("Content-Type", "application/json")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Cache-Control", "public, no-cache")
	hd.Set("ETag", `"`+hex.EncodeToString(sum[:16])+`"`)
	http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(doc)))
}

// storeError answers a failed channel lookup: a missing tenant or channel is 404, anything else 503.
func (h *Handler) storeError(w http.ResponseWriter, err error) {
	if err == nil || errors.Is(err, store.ErrNotFound) {
		notFound(w)
		return
	}
	h.fail(w, err)
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	h.log.Error("serve: request failed", "error", err)
	plain(w, http.StatusServiceUnavailable, body503)
}

func (h *Handler) binary(w http.ResponseWriter, r *http.Request, rt route) {
	ctx := r.Context()
	sc, err := h.st.GetServeChannel(ctx, rt.tenant, rt.channel)
	if err != nil || sc.Tenant.State != store.TenantActive {
		h.storeError(w, err)
		return
	}
	// the decision comes from the path: a grant names the tenant, channel or extension, all known
	// before anything is resolved; a caller without install resolves public releases only. A
	// passthrough channel is public by nature (spec 0009): no token is looked at, and a miss is 404.
	v, actor := viewPublic, ""
	tokenValid := sc.Channel.Kind == store.ChannelPassthrough
	if sc.Channel.Kind == store.ChannelSigned {
		if v, actor, r, err = h.decide(r, sc, rt.name); err != nil {
			h.fail(w, err)
			return
		}
		tokenValid = actor != ""
	}
	res, err := h.rv.resolve(ctx, sc, rt, v)
	if err != nil {
		h.fail(w, err)
		return
	}
	if !res.found {
		// spec 0009: a caller holding install offers the cell to a pull-through upstream, after the
		// answer, from the snapshot the resolution used (no database work). Spec 0032: of a lazy
		// mirror it asks for the cell, on either path, and a first request on the plain path is
		// answered 503 while the build is coming (DuckDB retries it after Retry-After).
		var pt *store.PullThrough
		if v == viewAll && h.o.Puller != nil && sc.Channel.Kind == store.ChannelSigned {
			if snap, err := h.rv.snaps.Get(ctx, sc.Channel); err == nil {
				pt = snap.PullThroughFor(rt.duckdbVersion, rt.platform, rt.name)
			}
		}
		var m release.Miss
		coming := false
		if pt != nil {
			m = release.Miss{TenantID: sc.Tenant.ID, UpstreamID: pt.UpstreamID, DuckDBVersion: rt.duckdbVersion, Platform: rt.platform,
				Name: rt.name, ChannelID: sc.Channel.ID, Principal: actor, Lazy: pt.Lazy}
			if pt.Lazy {
				c, err := h.o.Puller.Ask(ctx, rt.kind == routeFlat, m)
				// answered as without the ask; the next request asks again (logged at most once a minute)
				if last, now := h.askLogged.Load(), time.Now().Unix(); err != nil && now-last >= 60 && h.askLogged.CompareAndSwap(last, now) {
					h.log.Warn("serve: recording an ask", "tenant", sc.Tenant.Name, "channel", sc.Channel.Name, "error", err)
				}
				coming = c && rt.kind == routeFlat
			}
		}
		switch {
		case coming:
			h.o.Puller.Answered503()
			w.Header().Set("Retry-After", retryAfter)
			plain(w, http.StatusServiceUnavailable, body503)
		case tokenValid:
			notFound(w) // a valid token without the grant, or a path that does not exist: the same
			// without install on the name: refused
			if actor != "" && v != viewAll && h.o.Events != nil {
				h.o.Events.Refusal(r.Context(), sc.Tenant.ID, actor, "authz.refused", audit.Refused, "route:extension",
					map[string]any{"route": r.Method + " extension", "status": http.StatusNotFound})
			}
		default:
			h.missing(w)
		}
		if pt != nil && rt.kind == routeFlat { // the versioned path fetches nothing: a repository serves its current build
			h.o.Puller.Offer(m)
		}
		return
	}
	// after the decision: conditions of the tenant or the body
	if (*h.publicDomains.Load())[store.DefaultDomain] {
		h.log.Error("serve: the storage domain is public", "tenant", sc.Tenant.Name, "domain", store.DefaultDomain)
		plain(w, http.StatusServiceUnavailable, body503)
		return
	}
	bh, err := hashOf(res.cand.BodyHash)
	if err != nil {
		h.fail(w, err)
		return
	}
	rec, err := h.blob.Record(ctx, store.DefaultDomain, bh)
	if err != nil {
		h.fail(w, err)
		return
	}
	if !rec.CorruptAt.IsZero() {
		h.log.Error("serve: the release's stored stream is marked corrupt", "tenant", sc.Tenant.Name, "release", res.cand.ID)
		plain(w, http.StatusServiceUnavailable, body503)
		return
	}
	var f *blob.File
	if rt.gz {
		f, err = h.blob.OpenGzip(ctx, rec, res.sig)
	} else {
		f, err = h.blob.OpenPlain(ctx, rec, res.sig)
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", f.ContentType)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("ETag", f.ETag)
	if res.cand.Visibility == store.Public {
		hd.Set("Cache-Control", "public, no-cache, no-transform")
	} else {
		hd.Set("Cache-Control", "private, no-store, no-transform")
	}
	if scheme(r) == "https" && sc.Channel.Kind == store.ChannelSigned { // a passthrough channel looks at no token
		hd.Set("Vary", "Authorization")
	}
	notModified := etagMatches(r.Header.Get("If-None-Match"), f.ETag)
	if r.Method == http.MethodGet && !notModified {
		release, ok := h.acquire(h.clientAddr(r))
		if !ok {
			for _, k := range []string{"ETag", "Content-Type"} {
				hd.Del(k)
			}
			hd.Set("Retry-After", "5")
			plain(w, http.StatusServiceUnavailable, body503)
			return
		}
		defer release()
	}
	rd := &trackReader{Reader: f.NewReader(ctx)}
	defer func() { _ = rd.Close() }()
	if r.Method == http.MethodGet {
		installer := ""
		if v == viewAll {
			installer = actor // an install event is a principal holding install's
		}
		w = &countWriter{ResponseWriter: w, counted: func() { h.downloaded(r, sc, rt, res.cand, res.label, actor != "", installer) }}
	}
	out := h.rateWriter(&errHeaders{ResponseWriter: w})
	if rt.gz {
		if strings.Contains(r.Header.Get("Range"), ",") {
			r.Header.Del("Range") // one range at most: several get the whole file (RFC 9110)
		}
		// no write preconditions on a read-only resource: an If-Match never yields a 412 here
		r.Header.Del("If-Match")
		r.Header.Del("If-Unmodified-Since")
		http.ServeContent(out, r, "", time.Time{}, rd)
	} else {
		h.servePlain(out, r, f, rd, notModified)
	}
	if rd.err != nil {
		if errors.Is(rd.err, blob.ErrCorrupt) {
			h.log.Error("serve: a stored stream failed verification mid-response; aborting", "release", res.cand.ID)
		}
		panic(http.ErrAbortHandler) // in the handler goroutine: never a clean short body
	}
}

// downloaded counts a download whose headers were sent (spec 0010 phase 2a), and records the first
// install of its (principal, release, client network, day) on this replica as an event, for a
// principal holding install (actor; "" for none), its source by label (the snapshot's; spec 0053
// phase 5c-1), omitted when the snapshot knows none.
func (h *Handler) downloaded(r *http.Request, sc store.ServeChannel, rt route, c store.Candidate, label string, authenticated bool, actor string) {
	day := store.DayOf(h.st.Now())
	if h.o.Downloads != nil {
		h.o.Downloads.Add(store.DownloadKey{TenantID: sc.Tenant.ID, ChannelID: sc.Channel.ID, Source: c.Source, Name: c.Name,
			PackageVersion: c.PackageVersion, Platform: c.Platform, DuckDBVersion: rt.duckdbVersion, Day: day, Authenticated: authenticated})
	}
	if h.o.Metrics != nil {
		h.o.Metrics.Downloaded(r.Context(), telemetry.Download{TenantID: sc.Tenant.ID, TenantName: sc.Tenant.Name, Channel: sc.Channel.Name,
			Extension: c.Name, Version: c.PackageVersion, Platform: c.Platform, DuckDBVersion: rt.duckdbVersion, Authenticated: authenticated})
	}
	if actor == "" || h.o.Events == nil {
		return
	}
	rq := audit.FromContext(r.Context())
	if !h.installs.First(actor, c.ID, audit.ReduceClient(rq.Client, audit.ClientTruncated), day) {
		return
	}
	ua := r.Header.Get("User-Agent")
	if len(ua) > 200 {
		ua = ua[:200]
	}
	ua = strings.ToValidUTF8(ua, "")
	f := map[string]any{"release": c.ID, "name": c.Name, "version": c.PackageVersion, "platform": c.Platform,
		"duckdb_version": rt.duckdbVersion, "body_hash": c.BodyHash, "user_agent": ua}
	if label != "" { // the source as answers name it (spec 0053 phase 5c-1), never the stored form
		f["source"] = label
	}
	h.o.Events.Event(r.Context(), sc.Tenant.ID, actor, "install", "channel:"+sc.Channel.Name+"/ext:"+c.Name+"/release:"+c.ID, f)
}

// countWriter calls counted once when a download's headers are sent: 200, or 206 for a range
// from byte 0 (HEAD, 304, later ranges are no download).
type countWriter struct {
	http.ResponseWriter
	counted func()
	done    bool
}

func (c *countWriter) WriteHeader(code int) {
	if !c.done {
		c.done = true
		if code == http.StatusOK || code == http.StatusPartialContent && strings.HasPrefix(c.Header().Get("Content-Range"), "bytes 0-") {
			c.counted()
		}
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *countWriter) Write(p []byte) (int, error) {
	if !c.done {
		c.WriteHeader(http.StatusOK)
	}
	return c.ResponseWriter.Write(p)
}

func (c *countWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// bearer returns the request's Bearer token: only on https, only from exactly one Authorization
// header.
func bearer(r *http.Request) string {
	if scheme(r) != "https" {
		return "" // a token over plain http is never used
	}
	vals := r.Header.Values("Authorization")
	if len(vals) != 1 {
		return ""
	}
	sch, tok, ok := strings.Cut(vals[0], " ")
	if !ok || !strings.EqualFold(sch, "Bearer") {
		return ""
	}
	return strings.TrimSpace(tok)
}

// decide returns what the caller may see in the channel and the actor of a valid token ("" for
// none: no token, or one not accepted, which is recorded as auth.failure), with the request's
// context carrying the token's display name for its events.
func (h *Handler) decide(r *http.Request, sc store.ServeChannel, name string) (view, string, *http.Request, error) {
	installs, actor, r := h.identify(r, sc, "extension")
	if installs(name) {
		return viewAll, actor, r, nil
	}
	return viewPublic, actor, r, nil
}

// identify verifies the request's token once: whether it holds install on a name in the channel,
// and its actor ("" for none). A token that is not accepted is no token here, and neither is one
// whose tenant's grants could not be read: public releases are still served.
func (h *Handler) identify(r *http.Request, sc store.ServeChannel, label string) (func(name string) bool, string, *http.Request) {
	installs, actor, r, _ := h.identity(r, sc, label)
	return installs, actor, r
}

// identity is identify with what went wrong: errTokenRefused for a token presented and not
// accepted (recorded as auth.failure on the route labelled), any other error for a failed read of
// the tenant's issuers and grants (logged). A server token and a retired API key are no token and
// no error.
func (h *Handler) identity(r *http.Request, sc store.ServeChannel, label string) (func(name string) bool, string, *http.Request, error) {
	none := func(string) bool { return false }
	tok := bearer(r)
	// a retired API key (spec 0008, 0023) is no token, so a stale configuration still installs public releases
	if tok == "" || h.o.Verifier == nil || h.o.Server.IsServerToken(tok) || auth.IsRetiredAPIKey(tok) {
		return none, "", r, nil
	}
	ta, err := h.tenantAuth(r.Context(), sc.Tenant)
	if err != nil {
		h.log.Error("serve: reading a tenant's issuers and grants", "tenant", sc.Tenant.Name, "error", err)
		return none, "", r, err
	}
	ta, canonical := auth.ForTenant(ta, h.o.PublicURL, sc.Tenant.Name)
	id, err := h.o.Verifier.VerifyIdentity(r.Context(), ta, canonical, tok)
	if err != nil {
		h.failures.Record(sc.Tenant, "serve", err)
		if h.o.Events != nil {
			h.o.Events.Refusal(r.Context(), sc.Tenant.ID, "anonymous", "auth.failure", audit.Refused, "route:"+label,
				map[string]any{"reason": auth.EventReason(err), "route": r.Method + " " + label})
		}
		return none, "", r, errTokenRefused
	}
	actor := authz.Actor{Kind: authz.ActorPrincipal, ID: sc.Tenant.Name + "/" + id.Issuer.ID + "|" + id.Who()}.String()
	if n := audit.DisplayName(id.Claims); n != "" {
		r = r.WithContext(audit.WithActorName(r.Context(), n))
	}
	held := auth.HeldBy(id.Principals, ta)
	return func(name string) bool {
		return auth.Allows(held, sc.Channel.ID, sc.Channel.PackageType, name, store.VerbInstall)
	}, actor, r, nil
}

func (h *Handler) tenantAuth(ctx context.Context, t store.Tenant) (store.TenantAuth, error) {
	return h.o.Auths.Get(ctx, t)
}

// servePlain sends the plain name whole: no ranges, 304 on a matching If-None-Match.
func (h *Handler) servePlain(w http.ResponseWriter, r *http.Request, f *blob.File, rd io.Reader, notModified bool) {
	if notModified {
		w.Header().Del("Content-Type")
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.FormatInt(f.Size, 10))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, rd)
}

func etagMatches(inm, etag string) bool {
	if inm == "" {
		return false
	}
	for _, t := range strings.Split(inm, ",") {
		t = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t), "W/"))
		if t == etag || t == "*" {
			return true
		}
	}
	return false
}

func hashOf(s string) (extfile.BodyHash, error) {
	var h extfile.BodyHash
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(h) {
		return h, errors.New("serve: a stored body hash is malformed")
	}
	copy(h[:], b)
	return h, nil
}

// trackReader keeps the first error other than EOF, so the handler can abort after ServeContent
// (which ignores copy errors) returns.
type trackReader struct {
	blob.Reader
	err error
}

func (t *trackReader) Read(p []byte) (int, error) {
	n, err := t.Reader.Read(p)
	if err != nil && err != io.EOF && t.err == nil {
		t.err = err
	}
	return n, err
}

// acquire takes a download slot for a client; ok is false when the replica or the client is at its
// limit.
func (h *Handler) acquire(client string) (func(), bool) {
	h.mu.Lock()
	if h.perClient[client] >= h.o.MaxDownloadsPerClient {
		h.mu.Unlock()
		return nil, false
	}
	select {
	case h.slots <- struct{}{}:
	default:
		h.mu.Unlock()
		return nil, false
	}
	h.perClient[client]++
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		if h.perClient[client]--; h.perClient[client] <= 0 {
			delete(h.perClient, client)
		}
		<-h.slots
		h.mu.Unlock()
	}, true
}

// rateWriter moves the write deadline forward only after every MinRate × WriteIdleTimeout bytes,
// so a client must read at least MinRate on average.
type rateWriter struct {
	http.ResponseWriter
	rc      *http.ResponseController
	idle    time.Duration
	chunk   int64
	written int64
	next    int64
}

func (h *Handler) rateWriter(w http.ResponseWriter) http.ResponseWriter {
	rw := &rateWriter{ResponseWriter: w, rc: http.NewResponseController(w), idle: h.o.WriteIdleTimeout,
		chunk: h.o.MinRate * int64(h.o.WriteIdleTimeout/time.Second)}
	if rw.chunk <= 0 {
		rw.chunk = 1 << 20
	}
	rw.next = rw.chunk
	_ = rw.rc.SetWriteDeadline(time.Now().Add(rw.idle))
	return rw
}

func (rw *rateWriter) Write(p []byte) (int, error) {
	n, err := rw.ResponseWriter.Write(p)
	rw.written += int64(n)
	if rw.written >= rw.next {
		rw.next = rw.written + rw.chunk
		_ = rw.rc.SetWriteDeadline(time.Now().Add(rw.idle))
	}
	return n, err
}

func (rw *rateWriter) Unwrap() http.ResponseWriter { return rw.ResponseWriter }

// errHeaders restores the headers of a non-success answer that ServeContent writes itself (412,
// 416): Go removes Cache-Control and ETag on those.
type errHeaders struct{ http.ResponseWriter }

func (e *errHeaders) WriteHeader(code int) {
	if code >= 400 {
		e.Header().Set("Cache-Control", "private, no-store")
		e.Header().Set("Vary", "Authorization")
		e.Header().Del("ETag")
	}
	e.ResponseWriter.WriteHeader(code)
}

func (e *errHeaders) Unwrap() http.ResponseWriter { return e.ResponseWriter }

// logWriter records the status and bytes for the access log.
type logWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
	wrote  bool
}

func (l *logWriter) WriteHeader(code int) {
	if !l.wrote {
		l.status, l.wrote = code, true
	}
	l.ResponseWriter.WriteHeader(code)
}

func (l *logWriter) Write(p []byte) (int, error) {
	l.wrote = true
	n, err := l.ResponseWriter.Write(p)
	l.bytes += int64(n)
	return n, err
}

func (l *logWriter) Unwrap() http.ResponseWriter { return l.ResponseWriter }

var requestIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// requestID is the request's id: X-Request-Id from a trusted proxy (spec 0006), else a new one.
func (h *Handler) requestID(r *http.Request) string {
	if v := r.Header.Get("X-Request-Id"); v != "" && requestIDRe.MatchString(v) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		if peer, err := netip.ParseAddr(host); err == nil && h.trusted(peer) {
			return v
		}
	}
	return store.NewID()
}

// clientAddr is the connection's address, or, behind a trusted proxy, the rightmost X-Forwarded-For
// entry that is not a trusted proxy.
func (h *Handler) clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || !h.trusted(peer) {
		return host
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := parseHop(strings.TrimSpace(hops[i]))
		if err != nil {
			return host
		}
		if !h.trusted(a) {
			return a.String()
		}
	}
	return host
}

// parseHop parses an X-Forwarded-For entry: an address, or an address with a port (some proxies,
// such as Azure Application Gateway, append it).
func parseHop(s string) (netip.Addr, error) {
	if a, err := netip.ParseAddr(s); err == nil {
		return a, nil
	}
	ap, err := netip.ParseAddrPort(s)
	return ap.Addr(), err
}

func (h *Handler) trusted(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range h.o.TrustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// withScheme marks a request's scheme for the handler.
func withScheme(ctx context.Context, s string) context.Context {
	return context.WithValue(ctx, schemeKey, s)
}

// withConn marks a request's scheme and the listener it came through.
func withConn(ctx context.Context, scheme, listener string) context.Context {
	return context.WithValue(withScheme(ctx, scheme), listenerKey, listener)
}

func listenerOf(r *http.Request) string {
	l, _ := r.Context().Value(listenerKey).(string)
	return l
}

// WithHTTPS marks a request as having come through an https listener (for callers that embed the
// handler without kista's listeners, and tests).
func WithHTTPS(r *http.Request) *http.Request { return r.WithContext(withScheme(r.Context(), "https")) }

// DownloadsActive is how many downloads hold a slot (metrics).
func (h *Handler) DownloadsActive() int64 { return int64(len(h.slots)) }
