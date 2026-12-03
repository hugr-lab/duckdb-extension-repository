package credential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"sync"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream/upspec"
)

// A tenant's credentials (spec 0049): rows a tenant's administrator writes, each an OAuth 2.0
// client_credentials login with private_key_jwt. An upstream names one as tenant:<name>; a
// configured credential keeps its bare name, which never holds a colon, so the two never collide.
// The Resolver answers both.

// Resolver resolves the credential an upstream names: a configured one from the registry, a
// tenant's from its row. One instance is shared by its users (upstreams, the licence relay, usage
// forwarding), so a tenant credential has one token source per replica. A nil Resolver knows no
// credential.
type Resolver struct {
	// Configured are upstreams.credentials: the server's.
	Configured Registry
	// Bundles are upstreams.bundle_sources (spec 0014).
	Bundles BundleSources
	// TenantPublic is upstreams.tenant_credentials_public: what a tenant's credential brought may be
	// made public.
	TenantPublic bool
	// Tenants reads the tenants' credentials and keeps their token sources; nil: none is known.
	Tenants *Tenants
}

// Configured is a resolver of configured credentials only (tests, and a server without a store).
func Configured(r Registry) *Resolver { return &Resolver{Configured: r} }

var tenantRef = regexp.MustCompile(`^tenant:([a-z][a-z0-9-]{0,31})$`)

// TenantName is the name of the tenant's credential an upstream's credential names: exactly
// "tenant:" and a name of the grammar. Anything else (another case, an empty or longer name, a
// second colon) is not one.
func TenantName(credential string) (string, bool) {
	m := tenantRef.FindStringSubmatch(credential)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// NotConfigured reports an error of For that means "not a credential this upstream may use":
// unknown, another tenant's, another prefix's. Any other error of For is a failed read, and is
// reported as itself.
func NotConfigured(err error) bool {
	return errors.Is(err, ErrUnknown) || errors.Is(err, ErrNotAllowed)
}

// For returns the credential an upstream of the tenant named tenant, at prefix, may use.
func (r *Resolver) For(ctx context.Context, name, tenant, prefix string) (*Credential, error) {
	return r.resolve(name, tenant, prefix, func(n string) (store.TenantCredential, error) {
		return r.Tenants.Store.TenantCredentialOf(ctx, tenant, n)
	})
}

// ForTx is For reading through a transaction: for a caller inside one (an upstream's add or
// change, under the tenant's upstream lock), so the row it reads is the one its write is checked
// against, and no second connection is taken.
func (r *Resolver) ForTx(ctx context.Context, tx *store.Tx, name, tenant, prefix string) (*Credential, error) {
	return r.resolve(name, tenant, prefix, func(n string) (store.TenantCredential, error) {
		return tx.TenantCredentialOf(ctx, tenant, n)
	})
}

func (r *Resolver) resolve(name, tenant, prefix string, read func(string) (store.TenantCredential, error)) (*Credential, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknown, name)
	}
	n, ok := TenantName(name)
	if !ok {
		return r.Configured.For(name, tenant, prefix)
	}
	if r.Tenants == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknown, name)
	}
	row, err := read(n)
	if errors.Is(err, store.ErrNotFound) {
		r.Tenants.gone(tenant, n)
		return nil, fmt.Errorf("%w: %s", ErrUnknown, name)
	}
	if err != nil {
		// the driver's words are the server's log's: the caller's cell, result or answer gets a fixed text
		r.Tenants.log().Error("credential: reading a tenant's credential", "tenant", tenant, "credential", name, "error", err)
		return nil, &ReadError{Cause: err}
	}
	pu, err := url.Parse(row.Prefix)
	if err != nil || !upspec.Covers([]*url.URL{pu}, prefix) {
		return nil, fmt.Errorf("%w: %s", ErrNotAllowed, name)
	}
	return &Credential{Name: name, src: &rowToken{t: r.Tenants, tenant: tenant, row: row}}, nil
}

// MayPublish reports whether what the credential named name brought into the tenant may be public:
// the one rule its three askers share (a release made public, an upstream's write, a run's intake).
// It is decided by the name's form: an authenticated bundle source's by upstreams.bundle_sources, a
// tenant's credential by upstreams.tenant_credentials_public (no row is read, so a release keeps
// the answer after its credential is removed), a configured one by its allow_public.
func (r *Resolver) MayPublish(tenant, name string) bool {
	if r == nil {
		return false
	}
	if prefix, ok := BundlePrefix(name); ok {
		return r.Bundles.AllowPublic(tenant, prefix)
	}
	if _, ok := TenantName(name); ok {
		return r.TenantPublic
	}
	c, ok := r.Configured[name]
	return ok && c.AllowPublic
}

// Infos lists the configured credentials by name.
func (r *Resolver) Infos() []Info {
	if r == nil {
		return nil
	}
	return r.Configured.Infos()
}

// The outcomes of a tenant credential's token request (spec 0049, "Check now").
const (
	OutcomeOK          = "ok"
	OutcomeClient      = "client"      // invalid_client or unauthorized_client
	OutcomeClock       = "clock"       // the same, and the answer's Date is far from this server's clock
	OutcomeDenied      = "denied"      // access_denied, or a 403
	OutcomeEgressHost  = "egress-host" // the token endpoint's host is off egress.hosts
	OutcomeUnreachable = "unreachable" // no connection, TLS, a timeout, an address egress refuses
	OutcomeNoToken     = "no-token"    // any other answer, a token over the size
	OutcomeKey         = "key"         // the client key is retired, gone from its source, or not the stored key
)

// Failure is a tenant credential's token request that brought no token. It holds nothing of the
// endpoint's answer but the status and an OAuth error code. It is ErrClient for a refused client
// (client, clock, denied), an egress.HostError for a refused host, ErrToken otherwise; its text is
// what a run, a cell, the licence relay and usage forwarding record.
type Failure struct {
	Outcome string
	Status  int    // the endpoint's answer's, 0 without one
	Code    string // the answer's OAuth error code, when it is one
	Skew    int    // clock: seconds between the answer's Date and this server's clock
	Key     string // key: retired, missing or changed
	Host    string // egress-host
}

func (f *Failure) Error() string {
	switch f.Outcome {
	case OutcomeClient, OutcomeClock, OutcomeDenied:
		return "upstream.auth: the client is refused (" + f.Outcome + ")"
	case OutcomeEgressHost:
		return "egress-host: " + f.Host
	}
	return "upstream.auth: no token (" + f.Outcome + ")"
}

// Is makes a Failure the class its callers branch on.
func (f *Failure) Is(target error) bool {
	switch f.Outcome {
	case OutcomeClient, OutcomeClock, OutcomeDenied:
		return target == ErrClient
	case OutcomeEgressHost:
		return target == egress.ErrHostNotAllowed
	}
	return target == ErrToken
}

// As makes a refused host an *egress.HostError, as a refused upstream host is.
func (f *Failure) As(target any) bool {
	if he, ok := target.(**egress.HostError); ok && f.Outcome == OutcomeEgressHost {
		*he = &egress.HostError{Host: f.Host}
		return true
	}
	return false
}

// DatePoster posts a token request and returns the answer's Date beside its status and body
// (egress.Client.PostFormDate).
type DatePoster interface {
	PostFormDate(ctx context.Context, raw string, form url.Values) (int, []byte, time.Time, error)
}

// AssertionSigner signs a tenant credential's client assertion with the tenant's client key
// (keys.Service.SignAssertion): the claims are built and signed beside the key's open.
type AssertionSigner interface {
	SignAssertion(ctx context.Context, tenantID, keyID, clientID, tokenURL string, now time.Time) (string, error)
}

// maxErrorCode is the longest OAuth error code kept of an answer.
const maxErrorCode = 64

// ReadError is a failed read behind a credential: of its row, or of its client key's. Its text is
// fixed, so no driver's words reach a cell, a result or an answer; the cause is for the server's
// log. It is never "not configured".
type ReadError struct{ Cause error }

func (e *ReadError) Error() string { return "credential: the credential could not be read" }
func (e *ReadError) Unwrap() error { return e.Cause }

// Tenants reads the tenants' credentials and paces their token requests, on this replica. It keeps
// one token source per row, and the request budget per tenant and credential name: one request at a
// time, a failure given back for failFor, a check answered from memory within failFor of the last
// request. The budget belongs to the name, so removing a credential and adding it again, or any
// other sequence of writes, buys no request that one row left alone would not make.
type Tenants struct {
	Store *store.Store
	// Post is the tenants' egress client: its address rules, egress.hosts when enforced, no redirect,
	// never the deployment's own host. Not the configured credentials' client.
	Post DatePoster
	// Hosts is egress.hosts (spec 0044), checked before a token request; nil: no list.
	Hosts egress.HostChecker
	Keys  AssertionSigner
	// MaxSize is upstreams.tenant_token_max_size: a longer access_token is no token. MaxLife is
	// upstreams.tenant_token_max_life: a token is cached no longer, whatever expires_in says. Zero:
	// the settings' defaults.
	MaxSize int
	MaxLife time.Duration
	Now     func() time.Time // nil: time.Now
	Log     *slog.Logger     // nil: slog.Default()

	mu      sync.Mutex
	sources map[string]*rowSource // by row id, never by a name
	paces   map[string]*pace      // by tenant and credential name
	names   map[string]string     // tenant and name to the row id last resolved for them
	swept   time.Time
}

func (t *Tenants) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Tenants) log() *slog.Logger {
	if t.Log != nil {
		return t.Log
	}
	return slog.Default()
}

// sweepEvery is how often resolving looks for sources to drop; a source or a pace used within it
// is never dropped, so a holder between its resolve and its request keeps the one it was given.
const sweepEvery = time.Minute

// pace is the request budget of one credential name of a tenant, and what its last request brought.
// It outlives the row: a row of the name made later inherits it.
type pace struct {
	tenant string

	mu       sync.Mutex
	asked    time.Time // when the endpoint was last asked (a request started); zero: never
	last     *Failure  // what that request brought: nil for a token
	lastErr  error     // or a failed read (no outcome)
	failedTo time.Time // the failure is given back until then
	flight   *flight   // the request in flight
	used     time.Time
}

// flight is one token request, which every caller that arrives during it waits for.
type flight struct {
	done chan struct{}
	tok  string
	err  error
}

// free is when the pace holds nothing a later request must respect.
func (p *pace) free() time.Time {
	at := p.asked.Add(failFor)
	if p.failedTo.After(at) {
		at = p.failedTo
	}
	return at
}

// rowSource is one row's token: cached until a minute before it ends. Its fields are guarded by its
// pace's lock.
type rowSource struct {
	t      *Tenants
	p      *pace
	tenant string // the tenant's name, for the log

	row     store.TenantCredential // the newest version resolved
	tok     string
	until   time.Time
	fetched time.Time
}

// source is the row's token source and its name's pace, made at the first resolve. A row of the
// name with another id (removed and added again) is another source with the same pace. It answers
// no source and a wait when the tenant's remembered names are at the ceiling and none is free: a
// tenant cannot widen its budget by cycling through names.
func (t *Tenants) source(tenant string, row store.TenantCredential) (*rowSource, time.Duration) {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sources == nil {
		t.sources, t.paces, t.names = map[string]*rowSource{}, map[string]*pace{}, map[string]string{}
	}
	if now.Sub(t.swept) >= sweepEvery {
		t.swept = now
		t.sweep(now)
	}
	key := tenant + "/" + row.Name
	p := t.paces[key]
	if p == nil {
		if wait := t.room(tenant, now); wait > 0 {
			return nil, wait
		}
		p = &pace{tenant: tenant}
		t.paces[key] = p
	}
	if old, ok := t.names[key]; ok && old != row.ID {
		delete(t.sources, old)
	}
	t.names[key] = row.ID
	s := t.sources[row.ID]
	if s == nil {
		s = &rowSource{t: t, p: p, tenant: tenant, row: row}
		t.sources[row.ID] = s
	}
	p.mu.Lock()
	p.used = now
	p.mu.Unlock()
	return s, 0
}

// room makes room for one more name of the tenant: the names remembered for a tenant are at most
// its ceiling of credentials. It drops a name that is free; with none free it answers how long
// until one is. The caller holds t.mu.
func (t *Tenants) room(tenant string, now time.Time) time.Duration {
	n, wait := 0, time.Duration(0)
	var spare string
	for k, p := range t.paces {
		if p.tenant != tenant {
			continue
		}
		n++
		p.mu.Lock()
		free, busy := p.free(), p.flight != nil
		p.mu.Unlock()
		switch {
		case busy:
			free = now.Add(failFor)
		case !now.Before(free) && t.unused(k):
			spare = k
		}
		if d := free.Sub(now); wait == 0 || d < wait {
			wait = d
		}
	}
	if n < store.MaxCredentials {
		return 0
	}
	if spare != "" {
		delete(t.paces, spare)
		delete(t.names, spare)
		return 0
	}
	return max(wait, time.Second)
}

// unused reports a name no source in the map stands for. The caller holds t.mu.
func (t *Tenants) unused(key string) bool {
	id, ok := t.names[key]
	return !ok || t.sources[id] == nil
}

// sweep drops the sources that hold no token and the paces that are free, when neither was used
// within sweepEvery. The caller holds t.mu.
func (t *Tenants) sweep(now time.Time) {
	for id, s := range t.sources {
		s.p.mu.Lock()
		idle := s.p.flight == nil && !now.Before(s.until) && now.Sub(s.p.used) >= sweepEvery
		s.p.mu.Unlock()
		if idle {
			delete(t.sources, id)
		}
	}
	for k, p := range t.paces {
		p.mu.Lock()
		idle := p.flight == nil && !now.Before(p.free()) && now.Sub(p.used) >= sweepEvery
		p.mu.Unlock()
		if idle && t.unused(k) {
			delete(t.paces, k)
			delete(t.names, k)
		}
	}
}

// gone drops the source of a row that is no longer there, when a resolve finds none. The name's
// pace stays until it is free.
func (t *Tenants) gone(tenant, name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if id, ok := t.names[tenant+"/"+name]; ok {
		delete(t.sources, id)
	}
}

// Drop forgets a removed row's source (the replica that removed it; the others drop theirs when a
// resolve finds no row, or when it was not used since its token ended). The name's pace stays.
func (t *Tenants) Drop(id string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sources, id)
}

// asked is what a caller learns of the request behind its answer.
type asked struct {
	at     time.Time     // when the endpoint was asked; zero: it was not
	memory bool          // the answer was given back from memory: no request was made for this call
	retry  time.Duration // with memory: how long until a request may be made
}

// paced is the answer to a caller whose tenant remembers as many names as it may: nothing was
// asked.
func paced() *Failure { return &Failure{Outcome: OutcomeNoToken} }

// token gives the row's token as of the version row. fresh ("check now") asks the endpoint even
// when a token is cached, unless the endpoint was asked within failFor: the answer is then the last
// request's, from memory. A request runs detached from its caller: a caller that gives up stops
// waiting, and the request's outcome is recorded all the same.
func (s *rowSource) token(ctx context.Context, row store.TenantCredential, fresh bool) (string, asked, error) {
	p := s.p
	p.mu.Lock()
	if row.Version > s.row.Version { // a new version: its settings, and no token of the old ones; the pace stays
		s.row, s.tok = row, ""
	}
	now := s.t.now()
	valid := s.tok != "" && now.Before(s.until)
	fl := p.flight
	switch {
	case fl != nil: // one request at a time: wait for it
	case !fresh && valid:
		tok := s.tok
		p.mu.Unlock()
		return tok, asked{at: s.fetched, memory: true}, nil
	case p.last != nil && now.Before(p.failedTo):
		a, err := asked{at: p.asked, memory: true, retry: p.free().Sub(now)}, p.last
		p.mu.Unlock()
		return "", a, err
	case fresh && !p.asked.IsZero() && now.Sub(p.asked) < failFor:
		// asked a moment ago: what it brought, whatever was written since
		a, tok := asked{at: p.asked, memory: true, retry: p.free().Sub(now)}, ""
		var err error
		switch {
		case p.lastErr != nil:
			err = p.lastErr
		case p.last != nil:
			err = p.last
		case valid:
			tok = s.tok
		}
		p.mu.Unlock()
		return tok, a, err
	default:
		fl = &flight{done: make(chan struct{})}
		p.flight, p.asked = fl, now
		cur := s.row
		go s.fly(context.WithoutCancel(ctx), fl, cur)
	}
	at := p.asked
	p.mu.Unlock()
	select {
	case <-fl.done:
		return fl.tok, asked{at: at}, fl.err
	case <-ctx.Done():
		return "", asked{}, ctx.Err()
	}
}

// fly makes the flight's request and records what it brought.
func (s *rowSource) fly(ctx context.Context, fl *flight, cur store.TenantCredential) {
	tok, life, err := s.t.fetch(ctx, s.tenant, cur)
	p := s.p
	p.mu.Lock()
	now := s.t.now()
	p.last, p.lastErr = nil, nil
	var f *Failure
	switch {
	case errors.As(err, &f):
		p.last, p.failedTo = f, now.Add(failFor)
	case err != nil: // a failed read is not the credential's failure: it is not given back as one
		p.lastErr = err
	case s.row.Version == cur.Version: // else the row moved meanwhile: its next token is asked for with the new settings
		s.tok, s.until, s.fetched = tok, now.Add(life-min(time.Minute, life/2)), now
	}
	fl.tok, fl.err = tok, err
	p.flight = nil
	p.mu.Unlock()
	close(fl.done)
}

func (s *rowSource) invalidate(tok string) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	if s.tok == tok && s.t.now().Sub(s.fetched) >= refreshAfter401 {
		s.tok = ""
	}
}

// rowToken is a row as of the version one resolve read. It holds no source: each use takes the
// row's one source from the map, so a holder that outlives a sweep (a run) never asks through a
// second one.
type rowToken struct {
	t      *Tenants
	tenant string
	row    store.TenantCredential
}

func (r *rowToken) token(ctx context.Context) (string, error) {
	tok, _, err := r.t.ask(ctx, r.tenant, r.row, false)
	return tok, err
}

func (r *rowToken) invalidate(tok string) {
	r.t.mu.Lock()
	s := r.t.sources[r.row.ID]
	r.t.mu.Unlock()
	if s != nil {
		s.invalidate(tok)
	}
}

func (t *Tenants) ask(ctx context.Context, tenant string, row store.TenantCredential, fresh bool) (string, asked, error) {
	s, _ := t.source(tenant, row)
	if s == nil {
		// the names remembered may be of rows removed on another replica: forget those, and try once more
		t.reconcile(ctx, tenant, row.TenantID)
		var wait time.Duration
		if s, wait = t.source(tenant, row); s == nil {
			return "", asked{memory: true, retry: wait}, paced()
		}
	}
	return s.token(ctx, row, fresh)
}

// reconcile drops the tenant's sources whose rows are gone. A failed read drops nothing.
func (t *Tenants) reconcile(ctx context.Context, tenant, tenantID string) {
	rows, err := t.Store.TenantCredentials(ctx, tenantID)
	if err != nil {
		return
	}
	live := map[string]bool{}
	for _, r := range rows {
		live[r.ID] = true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, s := range t.sources {
		if s.tenant == tenant && !live[id] {
			delete(t.sources, id)
		}
	}
}

// fetch makes one token request for a row: the assertion signed by the row's client key, posted
// through the tenants' egress client. Nothing of the answer is kept but the token; of a failure,
// the status and the OAuth error code.
func (t *Tenants) fetch(ctx context.Context, tenant string, row store.TenantCredential) (string, time.Duration, error) {
	ref := store.TenantCredentialRef(row.Name)
	if err := egress.CheckHost(t.Hosts, row.TokenURL, t.log(), "tenant", tenant, "credential", ref); err != nil {
		return "", 0, hostFailure(err)
	}
	now := t.now()
	assertion, err := t.Keys.SignAssertion(ctx, row.TenantID, row.KeyID, row.ClientID, row.TokenURL, now)
	if err != nil {
		var se *keys.SignerError
		switch {
		case errors.Is(err, keys.ErrState):
			return "", 0, &Failure{Outcome: OutcomeKey, Key: "retired"}
		case errors.Is(err, keys.ErrMismatch):
			return "", 0, &Failure{Outcome: OutcomeKey, Key: "changed"}
		case errors.As(err, &se):
			// the backend's words may name its key: the server's log only
			t.log().Warn("credential: a tenant's client key could not sign", "tenant", tenant, "tenant_id", row.TenantID, "credential", ref,
				"key", row.KeyID, "error", se.Cause)
			return "", 0, &Failure{Outcome: OutcomeKey, Key: "missing"}
		case errors.Is(err, store.ErrNotFound), errors.Is(err, keys.ErrPurpose):
			return "", 0, &Failure{Outcome: OutcomeKey, Key: "missing"}
		}
		t.log().Error("credential: reading a tenant credential's client key", "tenant", tenant, "credential", ref, "error", err)
		return "", 0, &ReadError{Cause: err}
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {row.ClientID},
		"client_assertion_type": {jwtBearer}, "client_assertion": {assertion}}
	if row.Scope != "" {
		form.Set("scope", row.Scope)
	}
	if row.Audience != "" {
		form.Set("audience", row.Audience)
	}
	status, body, date, err := t.Post.PostFormDate(ctx, row.TokenURL, form)
	switch {
	case errors.Is(err, egress.ErrHostNotAllowed):
		return "", 0, hostFailure(err)
	case errors.Is(err, egress.ErrTooLarge):
		return "", 0, &Failure{Outcome: OutcomeNoToken, Status: status}
	case err != nil:
		return "", 0, &Failure{Outcome: OutcomeUnreachable}
	}
	var ans struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
	}
	_ = json.Unmarshal(body, &ans)
	code := errCode(ans.Error)
	if len(code) > maxErrorCode {
		code = ""
	}
	switch {
	case code == "invalid_client" || code == "unauthorized_client":
		f := &Failure{Outcome: OutcomeClient, Status: status, Code: code}
		// an assertion lives AssertionLife: a clock further off than half of it explains the refusal
		if !date.IsZero() {
			if skew := t.now().Sub(date); skew.Abs() > keys.AssertionLife/2 {
				f.Outcome, f.Skew = OutcomeClock, int(skew/time.Second)
			}
		}
		return "", 0, f
	case code == "access_denied" || status == 403:
		return "", 0, &Failure{Outcome: OutcomeDenied, Status: status, Code: code}
	case status != 200 || !bearer(ans.AccessToken) || len(ans.AccessToken) > t.maxSize():
		return "", 0, &Failure{Outcome: OutcomeNoToken, Status: status, Code: code}
	}
	maxLife := t.MaxLife
	if maxLife <= 0 {
		maxLife = config.DefaultTenantTokenMaxLife
	}
	life := 5 * time.Minute // an answer without expires_in
	if ans.ExpiresIn > 0 {
		life = time.Duration(min(ans.ExpiresIn, int64(maxLife/time.Second))) * time.Second
	}
	return ans.AccessToken, min(life, maxLife), nil
}

func (t *Tenants) maxSize() int {
	if t.MaxSize > 0 {
		return t.MaxSize
	}
	return int(config.DefaultTenantTokenMaxSize)
}

// bearer reports a token that can be sent as a Bearer header: printable ASCII without a space.
func bearer(tok string) bool {
	if tok == "" {
		return false
	}
	for i := 0; i < len(tok); i++ {
		if tok[i] < 0x21 || tok[i] > 0x7e {
			return false
		}
	}
	return true
}

func hostFailure(err error) *Failure {
	f := &Failure{Outcome: OutcomeEgressHost}
	var he *egress.HostError
	if errors.As(err, &he) {
		f.Host = he.Host
	}
	return f
}

// CheckResult is what a check answers ("check now"): the outcome of the last token request, which
// was made for this check unless RetryAfter says otherwise.
type CheckResult struct {
	Outcome string `json:"outcome"`
	Status  int    `json:"status,omitempty"`
	Error   string `json:"error,omitempty"`
	// Skew is answered only with the outcome clock: positive when this server's clock is ahead.
	Skew     *int   `json:"clock_skew_seconds,omitempty"`
	KeyState string `json:"key_state,omitempty"` // key: retired, missing or changed
	Host     string `json:"host,omitempty"`      // egress-host
	// CheckedAt is when the endpoint was asked; absent when it never was (the tenant's requests are
	// paced and none was made for this credential yet).
	CheckedAt string `json:"checked_at,omitempty"`
	// RetryAfter is present when no request was made for this check: the answer is the one of
	// CheckedAt, and a check asks the endpoint again after this many seconds.
	RetryAfter *int `json:"retry_after_seconds,omitempty"`
}

// Check answers what a token request for the row brought: one made now through the row's source,
// or, within the name's budget (a failure's back-off, 30 seconds since the last request), the last
// one's, from memory; the answer says which. A token it obtains is cached for use. An error is a
// failed read, never an outcome.
func (t *Tenants) Check(ctx context.Context, tenant string, row store.TenantCredential) (CheckResult, error) {
	_, a, err := t.ask(ctx, tenant, row, true)
	res := CheckResult{Outcome: OutcomeOK}
	var f *Failure
	switch {
	case err == nil:
	case errors.As(err, &f):
		res = CheckResult{Outcome: f.Outcome, Status: f.Status, Error: f.Code, KeyState: f.Key, Host: f.Host}
		if f.Outcome == OutcomeClock {
			res.Skew = &f.Skew
		}
	default:
		return CheckResult{}, err
	}
	if !a.at.IsZero() {
		res.CheckedAt = a.at.UTC().Format(time.RFC3339)
	}
	if a.memory {
		n := int((max(a.retry, 0) + time.Second - 1) / time.Second)
		res.RetryAfter = &n
	}
	return res, nil
}
