// Package api is /api/v1 (spec 0007): the index of what a channel serves to the caller, and
// management over the services kista admin uses. kista serve hands /api/ to it on https requests
// only.
package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// Version is the API version reported by /api/v1/info.
const Version = "1"

// Options configure a Handler.
type Options struct {
	Store     *store.Store
	Snapshots *release.Snapshots
	Auths     *auth.TenantAuths
	Verifier  *auth.Verifier
	PublicURL string // canonical audiences: <public_url>/<tenant>
	Rate      float64
	Burst     int
	Log       *slog.Logger
	// KistaVersion is reported by /api/v1/info.
	KistaVersion string

	// Server verifies server tokens (nil: none are accepted).
	Server *auth.Server
	// Authz, Tenants and Auth are management's authorizer and services (with that authorizer); nil
	// Tenants or Auth: no management routes.
	Authz            authz.Authorizer
	Tenants          *tenants.Service
	Auth             *tenants.AuthAdmin
	Keys             *keys.Service       // phase 3
	Releases         *release.Service    // phase 3
	Upstreams        *upstream.Service   // spec 0009
	Attachments      *attachment.Service // spec 0011; nil: no attachment routes
	Licenses         *licenses.Service   // spec 0012; nil: no licence routes
	Credentials      *credential.Service // spec 0049, spec 0053 phase 5b-4: the server's credential rows; nil: no row routes
	Events           Recorder            // spec 0010: refusals and failures; nil: none recorded
	AdminTokenMaxAge time.Duration       // default 1h
	// EventSettle is how far behind now an ascending events read stops (spec 0040: events.settle);
	// default 30s.
	EventSettle time.Duration
	// MinSuspended is how long a tenant stays suspended before it may be deleted (spec 0019): 0 is
	// the default, 7 days; a negative value is none (tenants.min_suspended: 0 in the dev profile).
	MinSuspended time.Duration
	// Uploads (spec 0008): the largest file, the least read rate, and how many may run at once per
	// principal and per tenant (defaults 2 and 8).
	MaxBody, MinRate int64
	PublishPerActor  int
	PublishPerTenant int
	PublishMax       int // uploads at once on this server: fewer than the blob service's ingest slots
	Now              func() time.Time
	// Console is the administration console's sign-in configuration (spec 0015); nil: its routes
	// answer 404 (ui.enabled false).
	Console *Console
}

// Handler serves /api/v1.
type Handler struct {
	o       Options
	limiter *limiter
	// metaLimiter: an actor's entry metadata writes (spec 0036)
	metaLimiter *limiter
	failures    *auth.FailureLog
	// statsRows bounds a statistics answer's rows (maxStatsRows; a test lowers it)
	statsRows int

	mu      sync.Mutex
	egress  map[string]bool // tenant id -> an issuer add (discovery, JWKS) is running
	uploads map[string]int  // actor and tenant id -> uploads running
}

// New returns a handler.
func New(o Options) *Handler {
	if o.Rate == 0 {
		o.Rate, o.Burst = 20, 40
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.AdminTokenMaxAge == 0 {
		o.AdminTokenMaxAge = time.Hour
	}
	if o.EventSettle == 0 {
		o.EventSettle = 30 * time.Second
	}
	switch {
	case o.MinSuspended == 0:
		o.MinSuspended = 7 * 24 * time.Hour
	case o.MinSuspended < 0:
		o.MinSuspended = 0
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.PublishPerActor == 0 {
		o.PublishPerActor = 2
	}
	if o.PublishPerTenant == 0 {
		o.PublishPerTenant = 8
	}
	if o.PublishMax == 0 {
		o.PublishMax = 3
	}
	if o.MinRate == 0 {
		o.MinRate = 16 << 10
	}
	if o.MaxBody == 0 {
		o.MaxBody = 1 << 30
	}
	return &Handler{o: o, limiter: newLimiter(o.Rate, o.Burst), metaLimiter: newLimiter(metaWritesPerActor, metaWritesBurst),
		failures: &auth.FailureLog{Log: o.Log}, egress: map[string]bool{},
		uploads: map[string]int{}, statsRows: maxStatsRows}
}

// WithClient records the request's client address (kista serve computes it, spec 0006; the
// request's facts are audit's, spec 0010).
func WithClient(ctx context.Context, addr string) context.Context {
	rq := audit.FromContext(ctx)
	rq.Client = addr
	return audit.WithRequest(ctx, rq)
}

func client(r *http.Request) string {
	if c := audit.FromContext(r.Context()).Client; c != "" {
		return c
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// --- problems ---

// problem types: a fixed set.
const (
	typeUnauthorized = "unauthorized"
	typeForbidden    = "forbidden" // spec 0053 phase 5b-1: a server administrator's only (publishers.tenant_keys off)
	typeNotFound     = "not-found"
	typeMethod       = "method-not-allowed"
	typeInvalid      = "invalid"
	typeConflict     = "conflict"
	typePrecondition = "precondition-failed"
	typeRequired     = "precondition-required"
	typeTooLarge     = "too-large"
	typeMediaType    = "unsupported-media-type"
	typeUnavailable  = "unavailable"
	// the 429s (spec 0037: one type per cause, so a client acts on the type)
	typeRateLimited   = "rate-limited"   // the per-client rate limiter
	typeUploadSlots   = "upload-slots"   // the upload slots per actor, tenant or server
	typeIngestBusy    = "ingest-busy"    // every ingest slot taken
	typeChunksBusy    = "chunks-busy"    // too many chunks of one bundle upload in flight
	typeCatalogueFull = "catalogue-full" // a source's catalogue full: no Retry-After, it clears as its builds go
	typeIssuerBusy    = "issuer-busy"    // an issuer being added to the tenant
	typeTenantLimit   = "tenant-limit"   // a tenant limit reached (spec 0038): no Retry-After, it clears as room is freed
	// typeSource: another source holds the name in the channel (spec 0031)
	typeSource = "source"
	// typeWithdrawn: a withdrawn entry (spec 0033 phase B): placed nowhere, its release never made
	// active again, its body never arriving again in its source
	typeWithdrawn = "withdrawn"
	// typeRetired: an insert into the slot of a release its channel's retention retired (spec 0042):
	// an administrator restores it instead
	typeRetired = "retired"
	// typeStale: a signed metadata write older than the entry's last one, or of its second with another
	// body (spec 0036): the client reads again
	typeStale = "stale"
	// typeEgressHost: an upstream or issuer on a host the server's egress.hosts leaves out (spec
	// 0044): its operator adds it; the problem names the host
	typeEgressHost = "egress-host"
	// typeTooManyRows: a statistics read past the rows one answer holds (spec 0053 phase 5c-2): the
	// client narrows its range, its sources or its group
	typeTooManyRows = "too-many-rows"
)

var titles = map[string]string{typeUnauthorized: "Unauthorized", typeForbidden: "Forbidden", typeNotFound: "Not Found", typeMethod: "Method Not Allowed",
	typeInvalid: "Invalid", typeConflict: "Conflict", typePrecondition: "Precondition Failed",
	typeRequired: "Precondition Required", typeTooLarge: "Content Too Large", typeMediaType: "Unsupported Media Type",
	typeRateLimited: "Rate Limited", typeUploadSlots: "Upload Slots Taken", typeIngestBusy: "Ingest Busy", typeChunksBusy: "Chunks Busy",
	typeCatalogueFull: "Catalogue Full", typeIssuerBusy: "Issuer Busy", typeUnavailable: "Service Unavailable", typeSource: "Another Source Holds the Name",
	typeWithdrawn: "Withdrawn", typeRetired: "Retired", typeStale: "Stale", typeTenantLimit: "Tenant Limit Reached",
	typeEgressHost: "Host Not Allowed", typeTooManyRows: "Too Many Rows"}

// problem writes application/problem+json. 401 and 404 have constant bytes.
func problem(w http.ResponseWriter, status int, typ, detail string) {
	writeProblem(w, status, typ, detail, status != http.StatusUnauthorized && status != http.StatusNotFound)
}

// writeProblem writes a problem; its detail only when shown is set (a 401 and a 404 carry none,
// except a signed request's 401, which names the key and the clock: spec 0023).
func writeProblem(w http.ResponseWriter, status int, typ, detail string, shown bool) {
	writeProblemWith(w, status, typ, detail, shown, nil)
}

// writeProblemWith is writeProblem with members of the problem's type (spec 0038: tenant-limit's
// limit).
func writeProblemWith(w http.ResponseWriter, status int, typ, detail string, shown bool, members map[string]any) {
	body := map[string]any{"type": "urn:kista:problem:" + typ, "title": titles[typ], "status": status}
	for k, v := range members {
		body[k] = v
	}
	if detail != "" && shown {
		body["detail"] = detail
	}
	b, _ := json.Marshal(body)
	hd := w.Header()
	hd.Del("ETag")
	hd.Set("Content-Type", "application/problem+json")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Cache-Control", "private, no-store")
	hd.Set("Vary", "Authorization")
	hd.Set("Content-Length", strconv.Itoa(len(b)))
	if status == http.StatusUnauthorized {
		hd.Set("WWW-Authenticate", `Bearer realm="kista"`)
	}
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func notFound(w http.ResponseWriter)     { problem(w, http.StatusNotFound, typeNotFound, "") }
func unauthorized(w http.ResponseWriter) { problem(w, http.StatusUnauthorized, typeUnauthorized, "") }

// answer writes an index answer: JSON with an ETag over its bytes (304 on a match).
func answer(w http.ResponseWriter, r *http.Request, v any, anonymous bool) {
	cc := "private, no-cache"
	if anonymous {
		cc = "public, no-cache"
	}
	reply(w, r, http.StatusOK, v, "", cc)
}

// reply writes JSON with an ETag (the given one, "-" for none, or one over the bytes) and 304 on a
// matching If-None-Match for a GET.
func reply(w http.ResponseWriter, r *http.Request, status int, v any, etag, cacheControl string) {
	b, err := json.Marshal(v)
	if err != nil {
		problem(w, http.StatusServiceUnavailable, typeUnavailable, "")
		return
	}
	switch etag {
	case "":
		sum := sha256.Sum256(b)
		etag = `"` + hex.EncodeToString(sum[:16]) + `"`
	case "-":
		etag = ""
	}
	hd := w.Header()
	hd.Set("Content-Type", "application/json")
	hd.Set("X-Content-Type-Options", "nosniff")
	if etag != "" {
		hd.Set("ETag", etag)
	}
	hd.Set("Vary", "Authorization")
	hd.Set("Cache-Control", cacheControl)
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		for _, t := range strings.Split(r.Header.Get("If-None-Match"), ",") {
			if t = strings.TrimSpace(t); etag != "" && (t == "*" || strings.TrimPrefix(t, "W/") == etag) {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
	}
	hd.Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(b)
	}
}

// --- rate limiting ---

// maxClients bounds the limiter's table.
const maxClients = 100000

// limiter is a token bucket per client (IPv6 by /64), bounded.
type limiter struct {
	rate  float64
	burst float64
	mu    sync.Mutex
	b     map[string]*bucket
	swept time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter(rate float64, burst int) *limiter {
	return &limiter{rate: rate, burst: float64(burst), b: map[string]*bucket{}}
}

func clientKeyOf(addr string) string {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	a = a.Unmap()
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}

func (l *limiter) allow(addr string) bool {
	k := clientKeyOf(addr)
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.b[k]
	if b == nil {
		if len(l.b) >= maxClients && !l.sweep(now) {
			return false // the table is full of clients still limited: a new one waits
		}
		b = &bucket{tokens: l.burst, last: now}
		l.b[k] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// sweep drops the buckets that have refilled (the same as no bucket), reporting whether any went; at
// most once a second, so a full table of limited clients does not make every new one a scan.
func (l *limiter) sweep(now time.Time) bool {
	if now.Sub(l.swept) < time.Second {
		return false
	}
	l.swept = now
	n := len(l.b)
	for k, b := range l.b {
		if b.tokens+now.Sub(b.last).Seconds()*l.rate >= l.burst {
			delete(l.b, k)
		}
	}
	return len(l.b) < n
}

// retryAfter is the whole seconds until a token is back.
func (l *limiter) retryAfter() string {
	return strconv.Itoa(max(1, int(math.Ceil(1/l.rate))))
}

// --- callers ---

// caller is who asks: anonymous, a server token (an administrator's or not), or a tenant token's
// principals.
type caller struct {
	tenant     store.Tenant // on tenant routes
	ta         store.TenantAuth
	principals auth.Principals     // a tenant token's
	id         auth.Identity       // a verified token's identity
	verified   bool                // a valid token (server or tenant)
	server     bool                // a valid server token
	admin      bool                // a server administrator's
	pub        *auth.Publication   // a publisher key's credential (spec 0023; spec 0053 phase 5a-3)
	signed     *auth.SignedRequest // a publisher key's signed request (spec 0023)
}

func (c caller) anonymous() bool { return !c.verified }

// held is what the caller's principals hold in the tenant (none for a caller without principals).
func (c caller) held() auth.Held { return auth.HeldBy(c.principals, c.ta) }

// shareName names whose shares a request spends (the upload slots, the metadata write rate): its
// actor's, and a publisher key's own (spec 0053 phase 5a-3: every key acts as publisher:<tenant>,
// one busy key does not hold up another).
func (c caller) shareName(a authz.Actor) string {
	if c.pub != nil && c.pub.KeyID != "" {
		return a.String() + "/" + c.pub.KeyID
	}
	return a.String()
}

// actor is the caller as the services see it; false for a caller with no rights to act on anything
// (anonymous, a server token that is not an administrator's).
func (c caller) actor() (authz.Actor, bool) {
	switch {
	case c.admin:
		return authz.Actor{Kind: authz.ActorServer, ID: c.id.Issuer.Name + "|" + c.id.Who()}, true
	case c.pub != nil: // spec 0053 phase 5a-3: every key of the tenant is one actor, publisher:<tenant>
		return authz.Actor{Kind: authz.ActorPublisher, ID: c.tenant.Name, Tenant: c.tenant.Name}, true
	case c.principals != nil:
		return authz.Actor{Kind: authz.ActorPrincipal, ID: c.tenant.Name + "/" + c.id.Issuer.ID + "|" + c.id.Who(),
			Tenant: c.tenant.Name, Principals: c.principals}, true
	}
	return authz.Actor{}, false
}

// bearer returns the request's token from exactly one Authorization header, and whether one was
// sent at all.
func bearer(r *http.Request) (string, bool) {
	vals := r.Header.Values("Authorization")
	if len(vals) == 0 {
		return "", false
	}
	if len(vals) != 1 {
		return "", true
	}
	sch, tok, ok := strings.Cut(vals[0], " ")
	if !ok || !strings.EqualFold(sch, "Bearer") {
		return "", true
	}
	return strings.TrimSpace(tok), true
}

var errToken = errors.New("api: the token is not valid")

// identifyServer verifies a token carrying a server audience against the server issuers only; it
// reports false for any other token (or none).
func (h *Handler) identifyServer(ctx context.Context, tok string) (caller, bool, error) {
	if tok == "" || !h.o.Server.IsServerToken(tok) {
		return caller{}, false, nil
	}
	id, admin, err := h.o.Server.Verify(ctx, tok)
	if err != nil {
		h.failures.Record(store.Tenant{Name: "(server)"}, "api", err)
		return caller{}, true, errToken
	}
	return caller{id: id, verified: true, server: true, admin: admin}, true, nil
}

// identifyTenant verifies a tenant token against the tenant (spec 0006).
func (h *Handler) identifyTenant(ctx context.Context, t store.Tenant, tok string) (caller, error) {
	c := caller{tenant: t}
	if tok == "" || h.o.Verifier == nil {
		return c, errToken
	}
	ta, err := h.o.Auths.Get(ctx, t)
	if err != nil {
		return c, err
	}
	ta, canonical := auth.ForTenant(ta, h.o.PublicURL, t.Name)
	id, err := h.o.Verifier.VerifyIdentity(ctx, ta, canonical, tok)
	if err != nil {
		h.failures.Record(t, "api", err)
		return c, errors.Join(errToken, err) // the failure's reason, for its event
	}
	c.principals, c.ta, c.id, c.verified = id.Principals, ta, id, true
	return c, nil
}

// --- routing ---

// access says who may call a route; decided from the path before anything else.
type access int

const (
	public          access = iota // anyone; a tenant route identifies a token for the view, others ignore one
	serverToken                   // a valid server token
	serverAdmin                   // a server administrator
	pathAdmin                     // admin on the path's resource (tenant, channel {c}, extension {ext}, extension group {g} to read it), or a server administrator
	pathVerbs                     // any of the rule's verbs on the path's resource (spec 0008: publish, promote), or a server administrator
	tenantPrincipal               // a token's principal of the path's tenant (its handler decides what it reads), or a server administrator
	// tenantCaller: any verified caller of the path's tenant (spec 0036: an entry's metadata), a
	// signed request by any of its publisher keys included on a route that admits them; its service
	// decides, every refusal the same 404
	tenantCaller
)

type handler func(h *Handler, w http.ResponseWriter, r *http.Request, c caller, p params)

type route struct {
	pattern string // segments; {x} matches any one
	methods map[string]rule
}

// rule is one method of a route.
type rule struct {
	access access
	verbs  []authz.Verb // for pathVerbs
	manage bool         // management: a fresh token; for a write, a named writer
	body   bool         // the request has a JSON body; any other request has none
	raw    bool         // the request's body is a file (the publication route, spec 0008)
	// publishers marks the routes a publisher key's signed request may call (spec 0023; spec 0053
	// phase 5a-3: the publication, an entry's metadata and icon, attachments, whoami); on other public
	// routes it is anonymous, on the rest not a token
	publishers bool
	// closed: server administrators reach a tenant whose deletion started (spec 0019: its record,
	// its deletion and its events); to everyone else it is unknown
	closed bool
	// channelAdmins admits a tenant principal without the verbs on a pathVerbs route (spec 0041: the
	// events, which a channel's administrators read for their channel; the handler checks the subject)
	channelAdmins bool
	// tenantWide checks a pathVerbs route's verbs on the tenant, not on the path's channel or
	// extension (spec 0053 phase 5b-1: an upload by hand is a tenant administrator's, never an
	// extension administrator's)
	tenantWide bool
	handle     handler
}

type params map[string]string

func (rt route) match(segs []string) (params, bool) {
	ps := strings.Split(rt.pattern, "/")
	if len(ps) != len(segs) {
		return nil, false
	}
	p := params{}
	for i, s := range ps {
		if strings.HasPrefix(s, "{") {
			p[strings.Trim(s, "{}")] = segs[i]
		} else if s != segs[i] {
			return nil, false
		}
	}
	return p, true
}

var routes []route

// readers may read an extension's releases: its administrators and the principals holding promote on
// it (spec 0008; a publisher key reads none, spec 0053 phase 5a-3; phase 5b-1: publish is no grant's).
var readers = []authz.Verb{authz.VerbAdmin, authz.VerbPromote}

// attachmentReaders may reach the extension's attachment routes (spec 0011; the service decides
// exactly), attachmentWriters may attach (its administrators; a publisher key, publish being a key's
// alone since spec 0053 phase 5b-1, attaches an SBOM or provenance; phase 5b-2: of the tenant's own
// source, never a report).
var (
	attachmentReaders = []authz.Verb{authz.VerbAdmin, authz.VerbAudit}
	attachmentWriters = []authz.Verb{authz.VerbAdmin, authz.VerbPublish}
)

// auditors read a tenant's events (spec 0010) and its structure (spec 0040): audit, which admin on
// the tenant implies.
var auditors = []authz.Verb{authz.VerbAudit}

// groupReaders read an extension group (spec 0017: its administrators; spec 0040: the tenant's
// auditors).
var groupReaders = []authz.Verb{authz.VerbAdmin, authz.VerbAudit}

// decisionReaders read a channel's decisions (spec 0041: its administrators; the tenant's
// administrators and auditors).
var decisionReaders = []authz.Verb{authz.VerbAdmin, authz.VerbAudit}

func init() {
	idx := func(f handler) map[string]rule { return map[string]rule{http.MethodGet: {access: public, handle: f}} }
	m := func(a access, f handler) rule { return rule{access: a, manage: true, handle: f} }
	// spec 0040: a structure read by the tenant's auditors
	audited := func(f handler) rule { return rule{access: pathVerbs, verbs: auditors, manage: true, handle: f} }
	mb := func(a access, f handler) rule { return rule{access: a, manage: true, body: true, handle: f} }
	// spec 0053 phase 5c-3 (P34): a catalogue read, its channels' administrators' too: any principal
	// of the tenant reaches the route, and the service is the only gate (release.Service's
	// mayReadCatalogue: anyone it does not admit gets the same 404)
	catalogueRead := func(f handler) rule { return rule{access: tenantPrincipal, manage: true, handle: f} }
	routes = []route{
		{"info", idx((*Handler).info)},
		// spec 0015: the administration console's sign-in configuration
		{"console", map[string]rule{http.MethodGet: {access: public, handle: (*Handler).serverConsole}}},
		{"tenants/{t}/console", map[string]rule{http.MethodGet: {access: public, handle: (*Handler).tenantConsole}}},
		{"whoami", map[string]rule{http.MethodGet: {access: serverToken, handle: (*Handler).serverWhoami}}},
		{"duckdb-versions", map[string]rule{http.MethodGet: {access: public, handle: (*Handler).duckdbVersions},
			http.MethodPost: mb(serverAdmin, (*Handler).addDuckDBVersion)}},
		{"duckdb-versions/{v}", idx((*Handler).duckdbVersion)},
		{"duckdb-versions/{v}/c-apis", map[string]rule{http.MethodPost: mb(serverAdmin, (*Handler).addCAPI)}},
		{"tenants", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).listTenants),
			http.MethodPost: mb(serverAdmin, (*Handler).createTenant)}},
		{"tenants/{t}", map[string]rule{http.MethodGet: {access: pathAdmin, manage: true, closed: true, handle: (*Handler).getTenant},
			http.MethodDelete: {access: serverAdmin, manage: true, closed: true, handle: (*Handler).deleteTenant}}},
		{"tenants/{t}/suspend", map[string]rule{http.MethodPost: m(serverAdmin, (*Handler).suspend)}},
		// spec 0038: a tenant's limits, which a server administrator sets
		{"tenants/{t}/limits", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).tenantLimits),
			http.MethodPut: mb(serverAdmin, (*Handler).setTenantLimits)}},
		// bundles uploaded over the API (spec 0014 phase 2), and every import's record (spec 0053 phase
		// 5b-6: the server's, filling its bundle-mode upstreams)
		{"bundle-uploads", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).listUploads),
			http.MethodPost: mb(serverAdmin, (*Handler).createUpload)}},
		{"bundle-uploads/{id}", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).getUpload),
			http.MethodDelete: m(serverAdmin, (*Handler).abortUpload)}},
		{"bundle-uploads/{id}/complete", map[string]rule{http.MethodPost: m(serverAdmin, (*Handler).completeUpload)}},
		{"bundle-uploads/{id}/chunks/{n}", map[string]rule{http.MethodPut: {access: serverAdmin, manage: true, raw: true,
			handle: (*Handler).putChunk}}},
		{"bundle-imports", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).listImports)}},
		{"bundle-imports/{id}", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).getImport)}},
		{"tenants/{t}/resume", map[string]rule{http.MethodPost: m(serverAdmin, (*Handler).resume)}},
		{"tenants/{t}/whoami", map[string]rule{http.MethodGet: {access: public, publishers: true, handle: (*Handler).whoami}}},
		{"tenants/{t}/channels/{c}", idx((*Handler).channelInfo)},
		{"tenants/{t}/channels/{c}/extensions", idx((*Handler).extensions)},
		{"tenants/{t}/channels/{c}/extensions/{name}", idx((*Handler).extension)},
		{"tenants/{t}/channels/{c}/extensions/{name}/versions/{v}", idx((*Handler).item)},
		// spec 0011: attachments, read by readers through the index, managed under the extension
		{"tenants/{t}/channels/{c}/extensions/{name}/attachments", idx((*Handler).indexAttachments)},
		{"tenants/{t}/channels/{c}/extensions/{name}/attachments/{id}", idx((*Handler).indexAttachment)},
		{"tenants/{t}/extensions/{ext}/attachments", map[string]rule{
			http.MethodGet: {access: pathVerbs, verbs: attachmentReaders, manage: true, handle: attachmentRoute((*Handler).listAttachments)},
			http.MethodPost: {access: pathVerbs, verbs: attachmentWriters, manage: true, raw: true, publishers: true,
				handle: attachmentRoute((*Handler).addAttachment)}}},
		{"tenants/{t}/extensions/{ext}/attachments/{id}", map[string]rule{
			http.MethodGet:    {access: pathVerbs, verbs: attachmentReaders, manage: true, handle: attachmentRoute((*Handler).getAttachment)},
			http.MethodDelete: {access: pathVerbs, verbs: attachmentReaders, manage: true, handle: attachmentRoute((*Handler).removeAttachment)}}},
		{"tenants/{t}/extensions/{ext}/attachments/{id}/content", map[string]rule{
			http.MethodGet: {access: pathVerbs, verbs: attachmentReaders, manage: true, handle: attachmentRoute((*Handler).attachmentContent)}}},
		{"tenants/{t}/extensions/{ext}/attachments/{id}/{change}", map[string]rule{
			http.MethodPost: m(pathAdmin, attachmentRoute((*Handler).changeAttachment))}},
		// spec 0053 phase 5b-2: a server administrator's documents about any source's entry ({source}:
		// tenant:<name>, upstream:<name> or a removed upstream's upstream-id:<id>, phase 5b-5), any kind,
		// a report included
		{"catalogue/{source}/extensions/{ext}/attachments", map[string]rule{
			http.MethodGet:  m(serverAdmin, attachmentRoute((*Handler).listAttachments)),
			http.MethodPost: {access: serverAdmin, manage: true, raw: true, handle: attachmentRoute((*Handler).addAttachment)}}},
		{"catalogue/{source}/extensions/{ext}/attachments/{id}", map[string]rule{
			http.MethodGet:    m(serverAdmin, attachmentRoute((*Handler).getAttachment)),
			http.MethodDelete: m(serverAdmin, attachmentRoute((*Handler).removeAttachment))}},
		{"catalogue/{source}/extensions/{ext}/attachments/{id}/content", map[string]rule{
			http.MethodGet: m(serverAdmin, attachmentRoute((*Handler).attachmentContent))}},
		{"catalogue/{source}/extensions/{ext}/attachments/{id}/{change}", map[string]rule{
			http.MethodPost: m(serverAdmin, attachmentRoute((*Handler).changeAttachment))}},
		// spec 0053 phase 5b-2: which entries' documents a tenant sees beyond its own source's, a server
		// administrator's to write (the tenant's auditors read them)
		{"tenants/{t}/documents", map[string]rule{http.MethodGet: audited(attachmentRoute((*Handler).tenantDocuments))}},
		// spec 0053 phase 5c-9 (P43): one entry's row, read by whoever reads the list
		{"tenants/{t}/documents/{source}/extensions/{ext}", map[string]rule{
			http.MethodGet:    audited(attachmentRoute((*Handler).getTenantDocuments)),
			http.MethodPut:    m(serverAdmin, attachmentRoute((*Handler).setTenantDocuments)),
			http.MethodDelete: m(serverAdmin, attachmentRoute((*Handler).clearTenantDocuments))}},
		{"tenants/{t}/audiences", map[string]rule{http.MethodGet: audited((*Handler).listAudiences),
			http.MethodPost: mb(serverAdmin, (*Handler).addAudience)}},
		{"tenants/{t}/audiences/remove", map[string]rule{http.MethodPost: mb(serverAdmin, (*Handler).removeAudience)}},
		{"tenants/{t}/issuers", map[string]rule{http.MethodGet: audited((*Handler).listIssuers),
			http.MethodPost: mb(pathAdmin, (*Handler).addIssuer)}},
		{"tenants/{t}/issuers/{name}", map[string]rule{http.MethodGet: audited((*Handler).getIssuer),
			http.MethodDelete: m(pathAdmin, (*Handler).removeIssuer)}},
		{"tenants/{t}/issuers/{name}/console", map[string]rule{http.MethodPost: mb(pathAdmin, (*Handler).setConsoleClient),
			http.MethodDelete: m(pathAdmin, (*Handler).removeConsoleClient)}},
		{"tenants/{t}/grants", map[string]rule{http.MethodGet: audited((*Handler).listGrants),
			http.MethodPost: mb(pathAdmin, (*Handler).addGrant)}},
		{"tenants/{t}/grants/principals", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).grantPrincipals)}}, // before grants/{id}
		{"tenants/{t}/grants/{id}", map[string]rule{http.MethodGet: audited((*Handler).getGrant),
			http.MethodDelete: m(pathAdmin, (*Handler).removeGrant)}},
		// spec 0017: extension groups; the services decide who besides a tenant administrator reads
		{"tenants/{t}/extension-groups", map[string]rule{http.MethodGet: m(tenantPrincipal, (*Handler).listGroups),
			http.MethodPost: mb(pathAdmin, (*Handler).createGroup)}},
		{"tenants/{t}/extension-groups/{g}", map[string]rule{http.MethodGet: {access: pathVerbs, verbs: groupReaders, manage: true, handle: (*Handler).getGroup},
			http.MethodDelete: m(pathAdmin, (*Handler).removeGroup)}},
		{"tenants/{t}/extension-groups/{g}/description", map[string]rule{http.MethodPost: mb(pathAdmin, (*Handler).setGroupDescription)}},
		{"tenants/{t}/extension-groups/{g}/members", map[string]rule{http.MethodGet: {access: pathVerbs, verbs: groupReaders, manage: true,
			handle: (*Handler).groupMembers},
			http.MethodPost: mb(pathAdmin, (*Handler).changeGroupMembers)}},
		// phase 3: channels
		{"tenants/{t}/channels", map[string]rule{http.MethodGet: {access: public, handle: (*Handler).channels},
			http.MethodPost: mb(pathAdmin, (*Handler).createChannel)}},
		{"tenants/{t}/channels/{c}/duckdb-versions", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).channelVersions),
			http.MethodPost: mb(pathAdmin, (*Handler).addChannelVersion)}},
		{"tenants/{t}/channels/{c}/duckdb-versions/{v}", map[string]rule{http.MethodDelete: m(pathAdmin, (*Handler).removeChannelVersion)}},
		// spec 0033: the catalogue, read by the tenant's administrators (spec 0053 phase 5b-5: every
		// source's), and every source (P24); phase 5c-3 (P34): and by its channels' administrators, their
		// channels' rules and placements only (catalogueRead: the service decides)
		{"tenants/{t}/catalogue", map[string]rule{http.MethodGet: catalogueRead((*Handler).catalogue)}},
		{"tenants/{t}/catalogue/sources", map[string]rule{http.MethodGet: catalogueRead((*Handler).catalogueSources)}},
		// publishing into the catalogue only (spec 0053 phase 5b-1): a tenant administrator's upload by
		// hand (admin on the tenant, never on the name), or a publisher key's signed request (publish, a
		// key's alone); before the entry's route, which an extension named "extensions" would match
		{"tenants/{t}/catalogue/extensions/{ext}/builds", map[string]rule{
			http.MethodPost: {access: pathVerbs, verbs: []authz.Verb{authz.VerbAdmin, authz.VerbPublish}, tenantWide: true, manage: true, raw: true,
				publishers: true, handle: (*Handler).publishToCatalogue}}},
		// spec 0053 phase 5b-1: a version of the tenant's own source taken back and its take-backs read
		// (the tenant's administrators: admin on the tenant; never a publisher key); a lift is the
		// server's alone
		{"tenants/{t}/catalogue/extensions/{ext}/versions/{v}/take-back", map[string]rule{http.MethodPost: mb(pathAdmin, (*Handler).takeBack)}},
		{"tenants/{t}/catalogue/take-backs", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).takeBacks)}},
		{"tenants/{t}/catalogue/{source}/extensions/{ext}", map[string]rule{http.MethodGet: catalogueRead((*Handler).catalogueEntry)}},
		// spec 0053 phase 5b-1: a build of its sources purged by the tenant's administrators (a tombstone)
		{"tenants/{t}/catalogue/builds/{id}", map[string]rule{http.MethodDelete: m(pathAdmin, (*Handler).purgeEntry)}},
		// spec 0036: an entry's metadata and its icon, an access rule of their own: any verified caller
		// of the tenant, its publisher keys' signed requests included; the service decides by the
		// entry's source
		{"tenants/{t}/catalogue/{source}/extensions/{ext}/meta", map[string]rule{
			http.MethodGet: {access: tenantCaller, manage: true, publishers: true, handle: (*Handler).entryMeta},
			http.MethodPut: {access: tenantCaller, manage: true, body: true, publishers: true, handle: (*Handler).setEntryMeta}}},
		{"tenants/{t}/catalogue/{source}/extensions/{ext}/icon", map[string]rule{
			http.MethodGet: {access: tenantCaller, manage: true, publishers: true, handle: (*Handler).entryIcon}}},
		// spec 0053 phase 5b-6: a server administrator reads and writes any source's entry's metadata, an
		// upstream's above all, a deleted tenant's too ({source}: tenant:<name>, upstream:<name> or
		// upstream-id:<id>)
		{"catalogue/{source}/extensions/{ext}/meta", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).entryMeta),
			http.MethodPut: mb(serverAdmin, (*Handler).setEntryMeta)}},
		// spec 0053 phase 5b-1: a server administrator takes back a version of any source (tenant:<name>,
		// upstream:<name> or upstream-id:<id>: phase 5b-5), reads every take-back and lifts any
		{"catalogue/{source}/extensions/{ext}/versions/{v}/take-back", map[string]rule{http.MethodPost: mb(serverAdmin, (*Handler).serverTakeBack)}},
		{"catalogue/take-backs", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).serverTakeBacks),
			http.MethodDelete: m(serverAdmin, (*Handler).serverLift)}},
		// spec 0053 phase 5b-1: a server administrator purges a build of any source (?releases=drop: a
		// taken-back build's dead releases first)
		{"catalogue/builds/{id}", map[string]rule{http.MethodDelete: m(serverAdmin, (*Handler).serverPurge)}},
		// spec 0031: a name's source in a channel ({name}, not {ext}: a channel's administrators)
		{"tenants/{t}/channels/{c}/sources", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).channelSources)}},
		// spec 0033: a channel following a whole source (its administrators')
		{"tenants/{t}/channels/{c}/follows", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).channelFollows)}},
		// spec 0053 phase 4c: a follow's mode in the PUT's optional body
		{"tenants/{t}/channels/{c}/follows/{source}", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).channelFollow),
			http.MethodPut: mb(pathAdmin, (*Handler).setChannelFollow), http.MethodDelete: m(pathAdmin, (*Handler).removeChannelFollow)}},
		{"tenants/{t}/channels/{c}/sources/{name}", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).channelSource),
			http.MethodPut: mb(pathAdmin, (*Handler).setChannelSource), http.MethodDelete: m(pathAdmin, (*Handler).clearChannelSource)}},
		// spec 0033 phase A2: a channel's hold (its administrators')
		{"tenants/{t}/channels/{c}/hold", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).channelHold),
			http.MethodPut: mb(pathAdmin, (*Handler).setChannelHold)}},
		// spec 0042: retention: a tenant's default rule (its administrators; auditors read it), a channel's
		// own, its plan and pins (the channel's administrators; the tenant's auditors read them), the line act
		{"tenants/{t}/retention", map[string]rule{http.MethodGet: audited((*Handler).tenantRetention),
			http.MethodPut: mb(pathAdmin, (*Handler).setTenantRetention)}},
		{"tenants/{t}/channels/{c}/retention", map[string]rule{http.MethodGet: {access: pathVerbs, verbs: decisionReaders, manage: true,
			handle: (*Handler).channelRetention}, http.MethodPut: mb(pathAdmin, (*Handler).setChannelRetention)}},
		{"tenants/{t}/channels/{c}/retention/plan", map[string]rule{http.MethodGet: {access: pathVerbs, verbs: decisionReaders, manage: true,
			handle: (*Handler).retentionPlan}}},
		{"tenants/{t}/channels/{c}/retention/pins", map[string]rule{http.MethodGet: {access: pathVerbs, verbs: decisionReaders, manage: true,
			handle: (*Handler).listPins}, http.MethodPost: mb(pathAdmin, (*Handler).addPin)}},
		{"tenants/{t}/channels/{c}/retention/pins/{id}", map[string]rule{http.MethodDelete: m(pathAdmin, (*Handler).removePin)}},
		{"tenants/{t}/channels/{c}/retention/lines", map[string]rule{http.MethodPost: mb(pathAdmin, (*Handler).retireLine)}},
		{"tenants/{t}/channels/{c}/keys", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).keyView),
			http.MethodPost: mb(serverAdmin, (*Handler).addKey)}},
		{"tenants/{t}/channels/{c}/keys/events", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).keyEvents)}},
		{"tenants/{t}/channels/{c}/keys/{id}", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).getKey)}},
		{"tenants/{t}/channels/{c}/keys/{id}/activate", map[string]rule{http.MethodPost: m(pathAdmin, (*Handler).activateKey)}},
		{"tenants/{t}/channels/{c}/keys/{id}/retire", map[string]rule{http.MethodPost: m(pathAdmin, (*Handler).retireKey)}},
		{"tenants/{t}/channels/{c}/releases", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).channelReleases)}},
		// spec 0008: the extension's release reads (spec 0053 phase 5a-3: a publisher key reads none)
		{"tenants/{t}/channels/{c}/extensions/{ext}/releases", map[string]rule{
			http.MethodGet: {access: pathVerbs, verbs: readers, manage: true, handle: (*Handler).extReleases}}},
		// spec 0033: placing a catalogue build by hand (promote on the name; spec 0053: a promote holder
		// places what the previous channel of the order serves; phase 5a-3: never a publisher key)
		{"tenants/{t}/channels/{c}/extensions/{ext}/releases/place", map[string]rule{
			http.MethodPost: {access: pathVerbs, verbs: []authz.Verb{authz.VerbPromote}, manage: true, body: true,
				handle: (*Handler).placeRelease}}},
		{"tenants/{t}/channels/{c}/extensions/{ext}/releases/{id}", map[string]rule{
			http.MethodGet: {access: pathVerbs, verbs: readers, manage: true, handle: (*Handler).getRelease},
			// spec 0016 phase 2: purging a yanked release
			http.MethodDelete: m(pathAdmin, (*Handler).purgeRelease)}},
		// spec 0010: events, read with audit on the tenant (admin implies it) or by server administrators;
		// spec 0041: and a channel's administrators, their channel's
		{"tenants/{t}/events", map[string]rule{http.MethodGet: {access: pathVerbs, verbs: auditors, manage: true, closed: true, channelAdmins: true,
			handle: (*Handler).tenantEvents}}},
		{"tenants/{t}/events/{id}", map[string]rule{http.MethodGet: {access: pathVerbs, verbs: auditors, manage: true, closed: true,
			channelAdmins: true, handle: (*Handler).tenantEvent}}},
		// spec 0041: the decisions on the decision queue, written by the tenant's administrators, read by
		// them and its auditors (a channel's, by its administrators too)
		{"tenants/{t}/decisions", map[string]rule{http.MethodGet: audited((*Handler).tenantDecisions),
			http.MethodPut: mb(pathAdmin, (*Handler).setDecision)}},
		{"tenants/{t}/decisions/{id}", map[string]rule{http.MethodDelete: m(pathAdmin, (*Handler).clearDecision)}},
		{"tenants/{t}/channels/{c}/decisions", map[string]rule{http.MethodGet: {access: pathVerbs, verbs: decisionReaders, manage: true,
			handle: (*Handler).channelDecisions}}},
		// spec 0043: the channels' order, read by the tenant's administrators and auditors and by its
		// channels' administrators (the service checks admin on a channel), written by its administrators
		{"tenants/{t}/channel-order", map[string]rule{http.MethodGet: {access: pathVerbs, verbs: auditors, manage: true, channelAdmins: true,
			handle: (*Handler).channelOrder}, http.MethodPut: mb(pathAdmin, (*Handler).setChannelOrder)}},
		{"events", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).serverEvents)}},
		// spec 0010 phase 2a: download statistics
		{"tenants/{t}/stats/downloads", map[string]rule{http.MethodGet: m(tenantPrincipal, (*Handler).statsDownloads)}},
		{"tenants/{t}/stats/releases", map[string]rule{http.MethodGet: m(tenantPrincipal, (*Handler).statsReleases)}},
		{"tenants/{t}/stats/usage", map[string]rule{http.MethodGet: m(tenantPrincipal, (*Handler).statsUsage)}},
		// spec 0053 phase 5c-2 (P33): downloads by source, across tenants, a server administrator's
		{"stats/downloads", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).serverStatsDownloads)}},
		{"events/{id}", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).serverEvent)}},
		{"event-kinds", idx((*Handler).eventKinds)},
		// spec 0023, spec 0053 phase 5a-3: the tenant's publisher keys (its auditors read them)
		{"tenants/{t}/publisher-keys", map[string]rule{http.MethodGet: audited((*Handler).listPublisherKeys),
			http.MethodPost: mb(pathAdmin, (*Handler).addPublisherKey)}},
		{"tenants/{t}/publisher-keys/{id}", map[string]rule{http.MethodGet: audited((*Handler).getPublisherKey),
			http.MethodDelete: m(pathAdmin, (*Handler).removePublisherKey)}},
		{"tenants/{t}/blocks", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).listBlocks),
			http.MethodPost: mb(pathAdmin, (*Handler).addBlock)}},
		{"tenants/{t}/blocks/{hash}", map[string]rule{http.MethodGet: m(pathAdmin, (*Handler).getBlock),
			http.MethodDelete: m(pathAdmin, (*Handler).removeBlock)}},
		{"tenants/{t}/channels/{c}/extensions/{ext}/releases/{id}/{change}", map[string]rule{
			http.MethodPost: m(pathAdmin, (*Handler).changeRelease)}},
		// spec 0009: upstreams (spec 0053 phase 5b-6: the server's, a server administrator's; {entry},
		// never {ext}: an upstream's allowlist entry is no extension's route)
		{"upstreams", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).listUpstreams),
			http.MethodPost: mb(serverAdmin, (*Handler).addUpstream)}},
		{"upstreams/{name}", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).getUpstream),
			http.MethodDelete: m(serverAdmin, (*Handler).removeUpstream)}},
		{"upstreams/{name}/public", map[string]rule{http.MethodPost: m(serverAdmin, upstreamAction(store.Public, ""))}},
		{"upstreams/{name}/private", map[string]rule{http.MethodPost: m(serverAdmin, upstreamAction(store.Private, ""))}},
		{"upstreams/{name}/pause", map[string]rule{http.MethodPost: m(serverAdmin, upstreamAction("", store.UpstreamPaused))}},
		{"upstreams/{name}/resume", map[string]rule{http.MethodPost: m(serverAdmin, upstreamAction("", store.UpstreamActive))}},
		{"upstreams/{name}/sync", map[string]rule{http.MethodPost: m(serverAdmin, (*Handler).syncUpstream)}},
		{"upstreams/{name}/credential", map[string]rule{http.MethodPost: mb(serverAdmin, (*Handler).setCredential)}},
		{"upstreams/{name}/fetch", map[string]rule{http.MethodPost: mb(serverAdmin, (*Handler).setFetch)}},
		// spec 0053 phase 4b: its own matrix's DuckDB versions
		{"upstreams/{name}/duckdb-versions", map[string]rule{http.MethodPost: mb(serverAdmin, (*Handler).setDuckDBVersions)}},
		// spec 0039 PR 2: the names a mirror's "*" took from its kista remote
		{"upstreams/{name}/names", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).upstreamNames)}},
		{"upstreams/{name}/cells", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).listCells)}},
		// spec 0053 phase 5c-2 (P35): the channels of any tenant that take it; {name} also a removed
		// upstream's upstream-id:<id>
		{"upstreams/{name}/channels", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).upstreamChannels)}},
		{"upstreams/{name}/extensions", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).listEntries),
			http.MethodPost: mb(serverAdmin, (*Handler).putEntry)}},
		{"upstreams/{name}/extensions/{entry}", map[string]rule{http.MethodDelete: m(serverAdmin, (*Handler).removeEntry)}},
		{"upstreams/{name}/platforms", map[string]rule{http.MethodGet: m(serverAdmin, listUpstreamItems("platforms")),
			http.MethodPost: mb(serverAdmin, addUpstreamItem("platforms"))}},
		{"upstreams/{name}/platforms/{item}", map[string]rule{http.MethodDelete: m(serverAdmin, removeUpstreamItem("platforms"))}},
		{"upstreams/{name}/keys", map[string]rule{http.MethodGet: m(serverAdmin, listUpstreamItems("keys")),
			http.MethodPost: mb(serverAdmin, addUpstreamItem("keys"))}},
		{"upstreams/{name}/keys/{item}", map[string]rule{http.MethodDelete: m(serverAdmin, removeUpstreamItem("keys"))}},
		// spec 0012: an upstream's licence relay (spec 0053 phase 5b-6: the server's)
		{"upstreams/{name}/licenses", map[string]rule{http.MethodGet: m(serverAdmin, licenseRoute((*Handler).licenseSync))}},
		{"upstreams/{name}/licenses/sync", map[string]rule{http.MethodPost: m(serverAdmin, licenseRoute((*Handler).syncLicenses))}},
		// spec 0049, simplified by spec 0053 phase 5b-4: the server's credentials, the file's entries and
		// the rows a server administrator writes with no restart; the client key's public key (before
		// {name}: no credential takes the name client-key)
		{"credentials", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).listCredentials),
			http.MethodPost: mb(serverAdmin, credentialRoute((*Handler).addCredential))}},
		{"credentials/client-key", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).clientKey)}},
		{"credentials/{name}", map[string]rule{http.MethodGet: m(serverAdmin, (*Handler).getCredential),
			http.MethodPut:    mb(serverAdmin, credentialRoute((*Handler).putCredential)),
			http.MethodDelete: m(serverAdmin, credentialRoute((*Handler).removeCredential))}},
		{"credentials/{name}/check", map[string]rule{http.MethodPost: m(serverAdmin, credentialRoute((*Handler).checkCredential))}},
		// spec 0012: a tenant's licences (its administrators); spec 0021: the keys
		{"tenants/{t}/license-keys", map[string]rule{http.MethodGet: m(pathAdmin, licenseRoute((*Handler).licenseKeys))}},
		{"tenants/{t}/license-keys/{name}", map[string]rule{http.MethodGet: m(pathAdmin, licenseRoute((*Handler).licenseKeys))}},
		{"tenants/{t}/licenses", map[string]rule{http.MethodGet: m(pathAdmin, licenseRoute((*Handler).listLicenses)),
			http.MethodPost: {access: pathAdmin, manage: true, raw: true, handle: licenseRoute((*Handler).importLicense)}}},
		{"tenants/{t}/licenses/{name}", map[string]rule{http.MethodGet: m(pathAdmin, licenseRoute((*Handler).getLicense)),
			http.MethodDelete: m(pathAdmin, licenseRoute((*Handler).removeLicense))}},
		{"tenants/{t}/licenses/{name}/public", map[string]rule{http.MethodPost: m(pathAdmin, licenseRoute(licenseVisibility(store.Public)))}},
		{"tenants/{t}/licenses/{name}/private", map[string]rule{http.MethodPost: m(pathAdmin, licenseRoute(licenseVisibility(store.Private)))}},
		// spec 0053 phase 5b-3: the server rows (relayed, or brought by a bundle), a server
		// administrator's to read, remove and make public or private
		{"licenses", map[string]rule{http.MethodGet: m(serverAdmin, licenseRoute((*Handler).serverLicenses))}},
		{"licenses/{name}", map[string]rule{http.MethodDelete: m(serverAdmin, licenseRoute((*Handler).removeServerLicense))}},
		{"licenses/{name}/public", map[string]rule{http.MethodPost: m(serverAdmin, licenseRoute(serverLicenseVisibility(store.Public)))}},
		{"licenses/{name}/private", map[string]rule{http.MethodPost: m(serverAdmin, licenseRoute(serverLicenseVisibility(store.Private)))}},
	}
}

// allowHeader lists a route's methods, HEAD with GET.
func (rt route) allowHeader() string {
	var ms []string
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
		if _, ok := rt.methods[m]; ok || m == http.MethodHead && rt.methods[http.MethodGet].handle != nil {
			ms = append(ms, m)
		}
	}
	return strings.Join(ms, ", ")
}

// ServeHTTP implements http.Handler. kista serve calls it for /api/ on https requests.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.limiter.allow(client(r)) {
		w.Header().Set("Retry-After", h.limiter.retryAfter())
		problem(w, http.StatusTooManyRequests, typeRateLimited, "")
		return
	}
	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/api/v1/")
	if !ok || strings.ContainsAny(rest, "%\\") {
		notFound(w)
		return
	}
	segs := strings.Split(rest, "/")
	for _, s := range segs {
		if s == "" || s == "." || s == ".." {
			notFound(w)
			return
		}
	}
	var rt route
	var p params
	found := false
	for _, x := range routes {
		if p, found = x.match(segs); found {
			rt = x
			break
		}
	}
	if !found {
		notFound(w)
		return
	}
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	ru, ok := rt.methods[method]
	if !ok {
		w.Header().Set("Allow", rt.allowHeader())
		problem(w, http.StatusMethodNotAllowed, typeMethod, "")
		return
	}
	sw := &statusWriter{ResponseWriter: w}
	defer h.record(r, rt, p, method, sw) // a refusal or a failure is an event (spec 0010)
	c, ok := h.decide(sw, r, rt, ru, p)
	if !ok {
		return // a refusal noted its actor
	}
	sw.actor = c
	if name := audit.DisplayName(c.id.Claims); name != "" { // for the events the request causes (spec 0010)
		r = r.WithContext(audit.WithActorName(r.Context(), name))
	}
	if !ru.body && !ru.raw && (r.ContentLength != 0 || len(r.TransferEncoding) > 0) {
		problem(sw, http.StatusBadRequest, typeInvalid, "this request has no body")
		return
	}
	ru.handle(h, sw, r, c, p)
	if ru.manage && method != http.MethodGet {
		h.o.Log.Info("api: write", append(logIDs(rt, p), "actor", c.logName(), "method", r.Method,
			"status", sw.status, "location", sw.Header().Get("Location"), "client", client(r))...)
	}
}

// logIDs are a request's route template and the resource ids from its path.
func logIDs(rt route, p params) []any {
	out := []any{"route", rt.pattern}
	for _, k := range []string{"t", "c", "name", "ext", "g", "v", "id", "change", "hash"} {
		if v, ok := p[k]; ok {
			out = append(out, k, v)
		}
	}
	return out
}

// eventActor is the caller as events name it (spec 0010): its actor, server:<issuer>|<who> for a
// server token that is no administrator's, or anonymous.
func (c caller) eventActor() string {
	if a, ok := c.actor(); ok {
		return a.String()
	}
	if c.server {
		return "server:" + c.id.Issuer.Name + "|" + c.id.Who()
	}
	return "anonymous"
}

// logName is who the caller is in logs: its actor, or the server token it presented.
func (c caller) logName() string {
	if a, ok := c.actor(); ok {
		return a.String()
	}
	if c.server {
		return "server:" + c.id.Issuer.Name + "|" + c.id.Who() + " (not an administrator)"
	}
	return "anonymous"
}

// decide identifies the caller and decides from the path whether it may call the route, before any
// body is read or anything is looked up besides the tenant: 401 for a caller without a valid token,
// 404 for one that may not see or do it.
func (h *Handler) decide(w http.ResponseWriter, r *http.Request, rt route, ru rule, p params) (caller, bool) {
	ctx := r.Context()
	failed := func(reason string) { note(w, func(sw *statusWriter) { sw.authFailure = reason }) }
	// spec 0034: a type this server does not know is refused at every route, before anything else
	typ, typeNamed, typeOK := queryType(r)
	if !typeOK {
		problem(w, http.StatusBadRequest, typeInvalid, "type is a package type this server knows ("+strings.Join(pkgtype.Types(), ", ")+")")
		return caller{}, false
	}
	if typeNamed && !takesType(rt.pattern, r.Method) {
		problem(w, http.StatusBadRequest, typeInvalid, "this route takes no type parameter (a body names its package_type)")
		return caller{}, false
	}
	// a publisher's signed request (spec 0023): malformed, or not naming this request, is 400
	st, sig, signed, bad := signedHeaders(r)
	if bad != "" {
		problem(w, http.StatusBadRequest, typeInvalid, bad)
		return caller{}, false
	}
	var sr auth.SignedRequest
	if signed {
		var err error
		if sr, err = parseSigned(r, st, sig); err != nil {
			problem(w, http.StatusBadRequest, typeInvalid, strings.TrimPrefix(err.Error(), "auth: "))
			return caller{}, false
		}
	}
	tok, sent := bearer(r)
	if sent && tok == "" {
		failed("malformed")
		unauthorized(w)
		return caller{}, false
	}
	if !sent && !signed && ru.access != public {
		unauthorized(w) // without a token, anything not public is 401 before anything is looked up
		return caller{}, false
	}
	c, isServer, err := h.identifyServer(ctx, tok)
	if err != nil {
		failed("invalid")
		unauthorized(w)
		return caller{}, false
	}
	name, onTenant := p["t"]
	switch {
	case onTenant:
		t, err := h.o.Store.GetTenant(ctx, name)
		if (errors.Is(err, store.ErrDeleting) || errors.Is(err, store.ErrDeleted)) && ru.closed && c.admin {
			err = nil // spec 0019: a server administrator's view of a closed tenant
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			h.fail(w, err)
			return caller{}, false
		}
		// unknown and suspended tenants: 404 for everyone but server administrators
		if err != nil || t.State != store.TenantActive && !c.admin {
			notFound(w)
			return caller{}, false
		}
		c.tenant = t
		note(w, func(sw *statusWriter) { sw.tenant = t })
		switch {
		case signed && !ru.publishers:
			if ru.access != public {
				failed("publisher_route")
				unauthorized(w) // a publisher's signed request is not a token for this route
				return caller{}, false
			}
			c = caller{tenant: t} // the public view
		case signed:
			var sf *signedFailure
			if c, err = h.identifySigned(ctx, t, sr); errors.As(err, &sf) {
				sf.write(w)
				return caller{}, false
			} else if err != nil {
				h.fail(w, err)
				return caller{}, false
			}
			// the body must be the signed one: none for a route without a body, and otherwise checked
			// at its end, before anything is written
			if !ru.body && !ru.raw || r.ContentLength == 0 {
				// no body to check as it is read: the statement must name an empty one
				if sr.Statement.SHA256 != auth.EmptySHA256 {
					problem(w, http.StatusBadRequest, typeInvalid, "the body is not the signed one: the statement names a body, the request has none")
					return caller{}, false
				}
			} else {
				r.Body = newHashedBody(r.Body, sr.Statement.SHA256, r.ContentLength)
			}
		case sent && !isServer:
			if c, err = h.identifyTenant(ctx, t, tok); err != nil {
				if errors.Is(err, errToken) {
					failed(auth.EventReason(err))
					unauthorized(w)
				} else {
					h.fail(w, err)
				}
				return caller{}, false
			}
		}
	case signed && ru.access != public:
		failed("publisher_route")
		unauthorized(w) // routes without a tenant take server tokens only
		return caller{}, false
	case signed:
		c = caller{}
	case sent && !isServer && ru.access != public:
		// routes without a tenant take server tokens only
		if rt.pattern == "whoami" {
			problem(w, http.StatusBadRequest, typeInvalid, "not a server token: a tenant token asks /api/v1/tenants/{tenant}/whoami")
		} else {
			notFound(w)
		}
		return caller{}, false
	case !isServer:
		c = caller{} // a tenant token on a public route without a tenant is ignored
	}
	refuse := func() (caller, bool) {
		if !c.verified {
			unauthorized(w)
			return caller{}, false
		}
		h.o.Log.Info("api: refused", append(logIDs(rt, p), "actor", c.logName(), "method", r.Method, "status", http.StatusNotFound,
			"client", client(r))...)
		note(w, func(sw *statusWriter) { sw.refused, sw.actor = true, c })
		notFound(w)
		return caller{}, false
	}
	switch ru.access {
	case serverToken:
		if !c.server {
			return refuse()
		}
	case serverAdmin:
		if !c.admin {
			return refuse()
		}
	case pathAdmin:
		a, ok := c.actor()
		if !ok || h.o.Authz == nil {
			return refuse()
		}
		// a group's administrators read it (spec 0017); its writes are the tenant administrator's
		res := authz.Resource{Tenant: name, Channel: p["c"], Package: p["ext"]}
		if p["c"] == "" {
			res.PackageType = typ // spec 0034: a channel's is the channel's (the authorizer reads it)
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			res.PackageGroup = p["g"]
		}
		if err := h.o.Authz.Allow(ctx, a, authz.VerbAdmin, res); err != nil {
			if !errors.Is(err, authz.ErrDenied) {
				h.fail(w, err)
				return caller{}, false
			}
			return refuse()
		}
	case tenantPrincipal:
		if !c.admin && (c.principals == nil || c.pub != nil) {
			return refuse()
		}
	case tenantCaller:
		if !c.verified {
			return refuse()
		}
	case pathVerbs:
		a, ok := c.actor()
		if !ok || h.o.Authz == nil {
			return refuse()
		}
		res := authz.Resource{Tenant: name, Channel: p["c"], Package: p["ext"]}
		if p["c"] == "" {
			res.PackageType = typ // spec 0034: a channel's is the channel's (the authorizer reads it)
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			res.PackageGroup = p["g"] // a group's administrators read it (spec 0017)
		}
		if ru.tenantWide {
			res = authz.Resource{Tenant: name}
		}
		allowed := false
		for _, v := range ru.verbs {
			err := h.o.Authz.Allow(ctx, a, v, res)
			if err == nil {
				allowed = true
				break
			}
			if !errors.Is(err, authz.ErrDenied) {
				h.fail(w, err)
				return caller{}, false
			}
		}
		if !allowed && ru.channelAdmins && c.principals != nil && c.pub == nil {
			allowed = true // spec 0041: by the path's tenant; the handler checks the caller's channels
		}
		if !allowed {
			return refuse()
		}
	}
	if ru.manage {
		if h.o.Tenants == nil || h.o.Auth == nil || h.o.Keys == nil || h.o.Releases == nil {
			notFound(w)
			return caller{}, false
		}
		// management needs a recently issued token (a node's long-lived install token is not
		// enough), and a write a named writer
		reason := ""
		switch {
		case c.id.IssuedAt.Before(h.o.Now().Add(-h.o.AdminTokenMaxAge)):
			reason = "stale token"
		case r.Method != http.MethodGet && r.Method != http.MethodHead && c.pub == nil && c.id.Who() == "":
			// (a publisher key's request is named by the tenant's publisher, publisher:<tenant>)
			reason = "unnamed writer"
		}
		if reason != "" {
			h.o.Log.Info("api: refused", append(logIDs(rt, p), "actor", c.logName(), "method", r.Method,
				"status", http.StatusUnauthorized, "reason", reason, "client", client(r))...)
			failed(strings.ReplaceAll(reason, " ", "_"))
			unauthorized(w)
			return caller{}, false
		}
	}
	// spec 0034: on a channel's routes the type is the channel's, on an upstream's DuckDB extensions
	// (spec 0053 phase 4d: it has no home channel); a ?type= that differs is refused (once the caller
	// may see the route)
	if typeNamed && h.o.Store != nil {
		var cur string
		var err error
		switch {
		case p["c"] != "" && onTenant:
			cur, err = h.o.Store.ChannelType(ctx, c.tenant.ID, p["c"])
		case p["name"] != "" && strings.HasPrefix(rt.pattern, "upstreams/{name}"):
			cur, err = h.o.Store.UpstreamType(ctx, p["name"])
		}
		switch {
		case errors.Is(err, store.ErrNotFound): // the route answers it
		case err != nil:
			h.fail(w, err)
			return caller{}, false
		case cur != "" && !pkgtype.Known(cur):
			notFound(w) // a channel of a type this server does not know: none (fail closed)
			return caller{}, false
		case cur != "" && cur != typ:
			problem(w, http.StatusBadRequest, typeInvalid, "the type is "+cur+", not "+typ)
			return caller{}, false
		}
	}
	return c, true
}

// takesType reports whether a route takes ?type= (spec 0034's vocabulary): the tenant-level routes
// keyed or filtered by a name (licences and their keys,
// a package's attachments, the catalogue's routes, the grants and the groups filtered by extension,
// statistics, the server's too), and a channel's and an upstream's routes, where it must be the
// channel's (but the channels taking an upstream: a list filtered by no type). Anywhere else a
// type would be ignored, so it is refused: a creation, a grant or a member change names its type in
// its body.
func takesType(pattern, method string) bool {
	get := method == http.MethodGet || method == http.MethodHead
	switch {
	case pattern == "upstreams/{name}/channels": // spec 0053 phase 5c-2 (P35)
		return false
	case strings.Contains(pattern, "/channels/{c}"), strings.HasPrefix(pattern, "upstreams/{name}"),
		pattern == "stats/downloads", // spec 0053 phase 5c-2 (P33)
		strings.HasPrefix(pattern, "tenants/{t}/extensions/{ext}/attachments"), strings.HasPrefix(pattern, "tenants/{t}/catalogue"),
		strings.HasPrefix(pattern, "catalogue/"),             // spec 0053 phase 5b-1: the server's take-backs; 5b-2: its documents
		strings.HasPrefix(pattern, "tenants/{t}/documents/"), // spec 0053 phase 5b-2: an entry's documents' visibility
		strings.HasPrefix(pattern, "licenses"),               // spec 0053 phase 5b-3: the server rows
		strings.HasPrefix(pattern, "tenants/{t}/stats/"), strings.HasPrefix(pattern, "tenants/{t}/licenses"),
		strings.HasPrefix(pattern, "tenants/{t}/license-keys"), pattern == "tenants/{t}/channel-order": // spec 0043: an order is of one type
		return true
	case pattern == "tenants/{t}/grants", pattern == "tenants/{t}/extension-groups", pattern == "tenants/{t}/decisions":
		return get
	}
	return false
}

// queryType reads a request's ?type= (spec 0034): the default when the query names none; named says
// it named one; ok is false for a type this server does not know, or one named twice.
func queryType(r *http.Request) (t string, named, ok bool) {
	vs, named := r.URL.Query()["type"]
	if !named {
		return pkgtype.Default, false, true
	}
	if len(vs) != 1 {
		return "", true, false
	}
	t, err := pkgtype.Parse(vs[0])
	return t, true, err == nil
}

// reqType is a request's package type: its ?type= (decide refused one it does not know), else the
// default.
func reqType(r *http.Request) string {
	t, _, ok := queryType(r)
	if !ok {
		return pkgtype.Default
	}
	return t
}

// shownType is a package type as an answer shows it (spec 0034): omitted ("") when it is the
// default, so what an existing caller reads does not change.
func shownType(t string) string {
	if t == pkgtype.Default {
		return ""
	}
	return t
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	h.o.Log.Error("api: request failed", "error", err)
	problem(w, http.StatusServiceUnavailable, typeUnavailable, "")
}

// statusWriter records the status for the write log, and what an answer means for the events
// (spec 0010).
type statusWriter struct {
	http.ResponseWriter
	status int
	tenant store.Tenant // the path's tenant, once known
	actor  caller
	// authFailure is why a sent token was not accepted (a 401); refused, that a known caller was
	// refused (a 404 that stands for forbidden), with what the refused act was when its service says
	// (refusal: spec 0044, a host off egress.hosts).
	authFailure string
	refused     bool
	refusal     map[string]any
}

// note marks a statusWriter (w is one when the request came through ServeHTTP).
func note(w http.ResponseWriter, f func(*statusWriter)) {
	if sw, ok := w.(*statusWriter); ok {
		f(sw)
	}
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (h *Handler) info(w http.ResponseWriter, r *http.Request, _ caller, _ params) {
	answer(w, r, map[string]string{"kista": h.o.KistaVersion, "api": Version}, true)
}

// Recorder takes the events of refusals and failures (spec 0010's asynchronous writer).
type Recorder interface {
	Refusal(ctx context.Context, tenantID, actor string, kind audit.Kind, outcome, subject string, fields map[string]any)
}

// record writes a request's refusal or failure as an event, once, from its final answer: a sent
// token not accepted (401), a known caller refused (404 for forbidden), a 5xx.
func (h *Handler) record(r *http.Request, rt route, p params, method string, sw *statusWriter) {
	if h.o.Events == nil {
		return
	}
	route := method + " " + rt.pattern
	subject := "route:" + rt.pattern
	actor := sw.actor.eventActor()
	if sw.tenant.ID == "" && p["t"] != "" && (sw.authFailure != "" || sw.refused || sw.status >= 500) {
		// a failure noted before the tenant was looked up is still the tenant's, if it is one
		t, err := h.o.Store.GetTenant(context.WithoutCancel(r.Context()), p["t"]) // the client may be gone
		if err != nil || t.State != store.TenantActive {
			return // an unknown or suspended tenant: nobody's
		}
		sw.tenant = t
	}
	// a publisher key's request names the key (spec 0053 phase 5a-3: every key acts as
	// publisher:<tenant>; the writer coalesces by the key too)
	keyed := func(f map[string]any) map[string]any {
		if sw.actor.pub != nil && sw.actor.pub.KeyID != "" {
			f["key"] = sw.actor.pub.KeyID
		}
		return f
	}
	switch {
	case sw.authFailure != "":
		h.o.Events.Refusal(r.Context(), sw.tenant.ID, "anonymous", "auth.failure", audit.Refused, subject,
			map[string]any{"reason": sw.authFailure, "route": route})
	case sw.refused:
		f := map[string]any{"route": route, "status": sw.status}
		for k, v := range sw.refusal {
			f[k] = v
		}
		h.o.Events.Refusal(r.Context(), sw.tenant.ID, actor, "authz.refused", audit.Refused, subject, keyed(f))
	case sw.status >= 500:
		h.o.Events.Refusal(r.Context(), sw.tenant.ID, actor, "request.failed", audit.Failed, subject,
			keyed(map[string]any{"route": route, "status": sw.status}))
	}
}
