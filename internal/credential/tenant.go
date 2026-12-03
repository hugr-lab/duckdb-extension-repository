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
		return nil, fmt.Errorf("credential: reading %s: %w", name, err)
	}
	pu, err := url.Parse(row.Prefix)
	if err != nil || !upspec.Covers([]*url.URL{pu}, prefix) {
		return nil, fmt.Errorf("%w: %s", ErrNotAllowed, name)
	}
	return &Credential{Name: name, src: &rowToken{src: r.Tenants.source(tenant, row), row: row}}, nil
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

// Defaults of the bounds on a tenant credential's token endpoint, an untrusted one.
const (
	DefaultTenantTokenMaxSize = 16 << 10
	DefaultTenantTokenMaxLife = time.Hour
)

// maxErrorCode is the longest OAuth error code kept of an answer.
const maxErrorCode = 64

// Tenants reads the tenants' credentials and keeps one token source per row, on this replica.
type Tenants struct {
	Store *store.Store
	// Post is the tenants' egress client: its address rules, egress.hosts when enforced, no redirect,
	// never the deployment's own host. Not the configured credentials' client.
	Post DatePoster
	// Hosts is egress.hosts (spec 0044), checked before a token request; nil: no list.
	Hosts egress.HostChecker
	Keys  AssertionSigner
	// MaxSize is upstreams.tenant_token_max_size: a longer access_token is no token. MaxLife is
	// upstreams.tenant_token_max_life: a token is cached no longer, whatever expires_in says.
	MaxSize int
	MaxLife time.Duration
	Now     func() time.Time // nil: time.Now
	Log     *slog.Logger     // nil: slog.Default()

	mu      sync.Mutex
	sources map[string]*rowSource // by row id, never by a name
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

// sweepEvery is how often resolving looks for sources to drop.
const sweepEvery = time.Minute

// source is the row's token source, made at its first resolve. A row of the name with another id
// (removed and added again) is another source: the old one is dropped.
func (t *Tenants) source(tenant string, row store.TenantCredential) *rowSource {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sources == nil {
		t.sources, t.names = map[string]*rowSource{}, map[string]string{}
	}
	key := tenant + "/" + row.Name
	if old, ok := t.names[key]; ok && old != row.ID {
		delete(t.sources, old)
	}
	t.names[key] = row.ID
	s := t.sources[row.ID]
	if s == nil {
		s = &rowSource{t: t, row: row}
		t.sources[row.ID] = s
	}
	if now.Sub(t.swept) >= sweepEvery {
		t.swept = now
		for id, o := range t.sources {
			if o != s && o.idle(now) {
				delete(t.sources, id)
			}
		}
		for k, id := range t.names {
			if t.sources[id] == nil {
				delete(t.names, k)
			}
		}
	}
	return s
}

// gone drops the source of a row that is no longer there, when a resolve finds none.
func (t *Tenants) gone(tenant, name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	key := tenant + "/" + name
	if id, ok := t.names[key]; ok {
		delete(t.sources, id)
		delete(t.names, key)
	}
}

// Drop forgets a removed row's source (the replica that removed it; the others drop theirs when a
// resolve finds no row, or when it was not used since its token ended).
func (t *Tenants) Drop(id string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sources, id)
}

// Sources is how many token sources the replica keeps (tests).
func (t *Tenants) Sources() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.sources)
}

// rowSource is one row's token source: its token cached until a minute before it ends, one request
// at a time, a failure given back for failFor. The single flight and the failure's back-off belong
// to the row id: they survive a new version of the row, which replaces the settings and the token.
type rowSource struct {
	t *Tenants

	mu       sync.Mutex
	row      store.TenantCredential // the newest version resolved
	tok      string
	until    time.Time
	fetched  time.Time
	failed   *Failure
	failedTo time.Time
	inflight chan struct{}
}

// idle reports a source that holds nothing worth keeping: no request in flight, its token ended (or
// none), its back-off over.
func (s *rowSource) idle(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inflight == nil && !now.Before(s.until) && !now.Before(s.failedTo)
}

// token gives the row's token as of the version row. fresh asks the endpoint even when a token is
// cached ("check now"), unless that token is younger than failFor: no caller makes the endpoint
// answer more than once in that while.
func (s *rowSource) token(ctx context.Context, row store.TenantCredential, fresh bool) (string, error) {
	for {
		s.mu.Lock()
		if row.Version > s.row.Version { // a new version: its settings, and no token of the old ones
			s.row, s.tok = row, ""
		}
		now := s.t.now()
		switch {
		case s.tok != "" && now.Before(s.until) && (!fresh || now.Sub(s.fetched) < failFor):
			tok := s.tok
			s.mu.Unlock()
			return tok, nil
		case s.failed != nil && now.Before(s.failedTo):
			err := s.failed
			s.mu.Unlock()
			return "", err
		case s.inflight != nil:
			ch := s.inflight
			s.mu.Unlock()
			select {
			case <-ch:
				fresh = false // the request waited for was one
				continue
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		ch := make(chan struct{})
		s.inflight = ch
		cur := s.row
		s.mu.Unlock()
		tok, life, err := s.t.fetch(ctx, cur)
		s.mu.Lock()
		s.inflight = nil
		close(ch)
		now = s.t.now()
		if err != nil {
			// a caller giving up is no failure of the endpoint, and a failed read of the key's row is
			// not the credential's: neither is given back to the next caller
			var f *Failure
			if ctx.Err() == nil && errors.As(err, &f) {
				s.failed, s.failedTo = f, now.Add(failFor)
			}
			s.mu.Unlock()
			return "", err
		}
		s.failed = nil
		if s.row.Version == cur.Version { // else the row moved meanwhile: its next token is asked for with the new settings
			s.tok, s.until, s.fetched = tok, now.Add(life-min(time.Minute, life/2)), now
		}
		s.mu.Unlock()
		return tok, nil
	}
}

func (s *rowSource) invalidate(tok string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tok == tok && s.t.now().Sub(s.fetched) >= refreshAfter401 {
		s.tok = ""
	}
}

// rowToken is a row's source as of the version one resolve read.
type rowToken struct {
	src *rowSource
	row store.TenantCredential
}

func (r *rowToken) token(ctx context.Context) (string, error) { return r.src.token(ctx, r.row, false) }
func (r *rowToken) invalidate(tok string)                     { r.src.invalidate(tok) }

// fetch makes one token request for a row: the assertion signed by the row's client key, posted
// through the tenants' egress client. Nothing of the answer is kept but the token; of a failure,
// the status and the OAuth error code.
func (t *Tenants) fetch(ctx context.Context, row store.TenantCredential) (string, time.Duration, error) {
	if err := egress.CheckHost(t.Hosts, row.TokenURL, t.log(), "credential", store.TenantCredentialRef(row.Name), "tenant_id", row.TenantID); err != nil {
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
			t.log().Warn("credential: a tenant's client key could not sign", "tenant_id", row.TenantID, "key", row.KeyID, "error", se.Cause)
			return "", 0, &Failure{Outcome: OutcomeKey, Key: "missing"}
		case errors.Is(err, store.ErrNotFound), errors.Is(err, keys.ErrPurpose):
			return "", 0, &Failure{Outcome: OutcomeKey, Key: "missing"}
		}
		return "", 0, fmt.Errorf("credential: the client key of %s: %w", store.TenantCredentialRef(row.Name), err)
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
		maxLife = DefaultTenantTokenMaxLife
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
	return DefaultTenantTokenMaxSize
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

// CheckResult is what one token request brought ("check now").
type CheckResult struct {
	Outcome string `json:"outcome"`
	Status  int    `json:"status,omitempty"`
	Error   string `json:"error,omitempty"`
	Skew    *int   `json:"clock_skew_seconds,omitempty"`
	Key     string `json:"key,omitempty"`  // key: retired, missing or changed
	Host    string `json:"host,omitempty"` // egress-host
}

// Check makes one token request through the row's source and answers what happened: the source's
// single flight and back-off hold for it, and a token it obtains is cached for use. An error is a
// failed read, never an outcome.
func (t *Tenants) Check(ctx context.Context, tenant string, row store.TenantCredential) (CheckResult, error) {
	_, err := t.source(tenant, row).token(ctx, row, true)
	var f *Failure
	switch {
	case err == nil:
		return CheckResult{Outcome: OutcomeOK}, nil
	case errors.As(err, &f):
		res := CheckResult{Outcome: f.Outcome, Status: f.Status, Error: f.Code, Key: f.Key, Host: f.Host}
		if f.Outcome == OutcomeClock {
			res.Skew = &f.Skew
		}
		return res, nil
	}
	return CheckResult{}, err
}
