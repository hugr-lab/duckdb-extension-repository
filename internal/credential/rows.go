package credential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream/upspec"
)

// The server's credential rows (spec 0049, simplified by spec 0053 phase 5b-4): rows a server
// administrator writes, each an OAuth 2.0 client_credentials login with private_key_jwt, the
// assertion signed by the server's client key. One name space with the configuration file's
// credentials: an upstream names either by its bare name, and the Resolver answers both.

// Resolver resolves the credential an upstream names: a file entry from the registry, else a row.
// One instance is shared by its users (upstreams, the licence relay), so a row has one token source
// per replica. A nil Resolver knows no credential.
type Resolver struct {
	// Configured are upstreams.credentials: the file's entries.
	Configured Registry
	// Bundles are upstreams.bundle_sources (spec 0014).
	Bundles BundleSources
	// Rows reads the credential rows and keeps their token sources; nil: none is known.
	Rows *Rows
}

// Configured is a resolver of configured credentials only (tests, and a server without a store).
func Configured(r Registry) *Resolver { return &Resolver{Configured: r} }

// IsConfigured reports whether a name is a file entry's (else it names a row, or nothing).
func (r *Resolver) IsConfigured(name string) bool {
	if r == nil {
		return false
	}
	_, ok := r.Configured[name]
	return ok
}

// NotConfigured reports an error of For that means "not a credential this upstream may use":
// unknown, a file entry of other tenants, another prefix's. Any other error of For is a failed read,
// and is reported as itself.
func NotConfigured(err error) bool {
	return errors.Is(err, ErrUnknown) || errors.Is(err, ErrNotAllowed)
}

// For returns the credential an upstream of the tenant named tenant, at prefix, may use: a file
// entry that lists the tenant (until spec 0053's phase 5b-6) and covers the prefix, or a row that
// covers it (who may name a row is the upstream service's: spec 0053 phase 5b-4).
func (r *Resolver) For(ctx context.Context, name, tenant, prefix string) (*Credential, error) {
	return r.resolve(name, tenant, prefix, func() (store.Credential, error) { return r.Rows.Store.GetCredential(ctx, name) })
}

// ForTx is For reading through a transaction: for a caller inside one (an upstream's add or
// change, under the credential rows' lock), so the row it reads is the one its write is checked
// against, and no second connection is taken.
func (r *Resolver) ForTx(ctx context.Context, tx *store.Tx, name, tenant, prefix string) (*Credential, error) {
	return r.resolve(name, tenant, prefix, func() (store.Credential, error) { return tx.GetCredential(ctx, name) })
}

func (r *Resolver) resolve(name, tenant, prefix string, read func() (store.Credential, error)) (*Credential, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknown, name)
	}
	if r.IsConfigured(name) {
		return r.Configured.For(name, tenant, prefix)
	}
	if r.Rows == nil || !credentialName.MatchString(name) {
		return nil, fmt.Errorf("%w: %s", ErrUnknown, name)
	}
	row, err := read()
	if errors.Is(err, store.ErrNotFound) {
		r.Rows.gone(name)
		return nil, fmt.Errorf("%w: %s", ErrUnknown, name)
	}
	if err != nil {
		// the driver's words are the server's log's: the caller's cell, result or answer gets a fixed text
		r.Rows.log().Error("credential: reading a credential row", "credential", name, "error", err)
		return nil, &ReadError{Cause: err}
	}
	pu, err := url.Parse(row.Prefix)
	if err != nil || !upspec.Covers([]*url.URL{pu}, prefix) {
		return nil, fmt.Errorf("%w: %s", ErrNotAllowed, name)
	}
	rt := &rowToken{t: r.Rows, row: row}
	rt.fresh.Store(true) // the row was just read: the first token asks with it, no second read
	return &Credential{Name: name, AllowPublic: row.AllowPublic, src: rt}, nil
}

// MayPublish reports whether what the credential named name brought into the tenant may be public:
// the one rule its askers share (a release made public, a placement, an upstream's write, a run's
// intake). An authenticated bundle source's by upstreams.bundle_sources, a file entry by its
// allow_public, a row by its own (spec 0053 phase 5b-4), read through tx when the caller is inside
// one (nil: the store). arrived is when what is published came (a build's arrival; zero: now): a row
// made after it is another credential of the name, which brought nothing of it (coordinator's review:
// no adoption of a former credential's builds). A name that is none of these, a row removed since,
// a later row and a failed read are false: private.
func (r *Resolver) MayPublish(ctx context.Context, tx *store.Tx, tenant, name string, arrived time.Time) bool {
	if r == nil {
		return false
	}
	if prefix, ok := BundlePrefix(name); ok {
		return r.Bundles.AllowPublic(tenant, prefix)
	}
	if c, ok := r.Configured[name]; ok {
		return c.AllowPublic
	}
	if r.Rows == nil || !credentialName.MatchString(name) {
		return false
	}
	var row store.Credential
	var err error
	if tx != nil {
		row, err = tx.GetCredential(ctx, name)
	} else {
		row, err = r.Rows.Store.GetCredential(ctx, name)
	}
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			r.Rows.log().Error("credential: reading a credential row: private, failing closed", "credential", name, "error", err)
		}
		return false
	}
	return row.AllowPublic && (arrived.IsZero() || !row.CreatedAt.After(arrived))
}

// Infos lists the configured credentials by name.
func (r *Resolver) Infos() []Info {
	if r == nil {
		return nil
	}
	return r.Configured.Infos()
}

// The outcomes of a credential row's token request (spec 0049, "Check now").
const (
	OutcomeOK          = "ok"
	OutcomeClient      = "client"      // invalid_client or unauthorized_client
	OutcomeClock       = "clock"       // the same, and the answer's Date is far from this server's clock
	OutcomeDenied      = "denied"      // access_denied, or a 403
	OutcomeEgressHost  = "egress-host" // the token endpoint's host is off egress.hosts
	OutcomeUnreachable = "unreachable" // no connection, TLS, a timeout, an address egress refuses
	OutcomeNoToken     = "no-token"    // any other answer, a token over the size
	OutcomeKey         = "key"         // the client key is not configured, gone from its source, or not the key opened at start
)

// Failure is a credential row's token request that brought no token. It holds nothing of the
// endpoint's answer but the status and an OAuth error code. It is ErrClient for a refused client
// (client, clock, denied), an egress.HostError for a refused host, ErrToken otherwise; its text is
// what a run, a cell and the licence relay record.
type Failure struct {
	Outcome string
	Status  int    // the endpoint's answer's, 0 without one
	Code    string // the answer's OAuth error code, when it is one
	Skew    int    // clock: seconds between the answer's Date and this server's clock
	Key     string // key: missing or changed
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

// Refused reports the identity provider refusing kista's client (client, clock, denied): the
// configuration's matter, logged as an error as a file entry's is (spec 0053 phase 5b-4); any other
// outcome may pass, and is a warning.
func (f *Failure) Refused() bool {
	return f.Outcome == OutcomeClient || f.Outcome == OutcomeClock || f.Outcome == OutcomeDenied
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

// AssertionSigner signs a credential row's client assertion with the server's client key
// (keys.Service.SignAssertion): the claims are built and signed beside the key's open.
type AssertionSigner interface {
	SignAssertion(ctx context.Context, clientID, tokenURL string, now time.Time) (string, error)
}

// maxErrorCode is the longest OAuth error code kept of an answer.
const maxErrorCode = 64

// ReadError is a failed read behind a credential: of its row. Its text is fixed, so no driver's words
// reach a cell, a result or an answer; the cause is for the server's log. It is never "not
// configured".
type ReadError struct{ Cause error }

func (e *ReadError) Error() string { return "credential: the credential could not be read" }
func (e *ReadError) Unwrap() error { return e.Cause }

// Rows reads the credential rows and paces their token requests, on this replica. It keeps one token
// source per row, and the request budget per credential name: one request at a time, a failure given
// back for failFor, a check answered from memory within failFor of the last request. The budget
// belongs to the name, so removing a credential and adding it again, or any other sequence of writes,
// buys no request that one row left alone would not make.
type Rows struct {
	Store *store.Store
	// Post is the tenants' egress client: its address rules, egress.hosts when enforced, no redirect,
	// never the deployment's own host. Not the file entries' client, which carries their own allow.
	Post DatePoster
	// Hosts is egress.hosts (spec 0044), checked before a token request; nil: no list.
	Hosts egress.HostChecker
	Keys  AssertionSigner
	// MaxSize is upstreams.token_max_size: a longer access_token is no token. MaxLife is
	// upstreams.token_max_life: a token is cached no longer, whatever expires_in says. Zero: the
	// settings' defaults.
	MaxSize int
	MaxLife time.Duration
	Now     func() time.Time // nil: time.Now
	Log     *slog.Logger     // nil: slog.Default()

	mu      sync.Mutex
	sources map[string]*rowSource // by row id, never by a name
	paces   map[string]*pace      // by credential name
	names   map[string]string     // a name to the newest row id resolved for it
	held    int                   // the rows the store held at the last reconcile
	swept   time.Time
}

func (t *Rows) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *Rows) log() *slog.Logger {
	if t.Log != nil {
		return t.Log
	}
	return slog.Default()
}

// sweepEvery is how often resolving looks for sources to drop; a source or a pace used within it
// is never dropped, so a holder between its resolve and its request keeps the one it was given.
const sweepEvery = time.Minute

// pace is the request budget of one credential name, and what its last request brought. It outlives
// the row: a row of the name made later inherits it.
type pace struct {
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
	t *Rows
	p *pace

	row     store.Credential // the newest version resolved
	tok     string
	until   time.Time
	fetched time.Time
}

// source is the row's token source and its name's pace, made at the first resolve. A row of the
// name with another id (removed and added again) is another source with the same pace, and replaces
// the source of the id before. Every caller hands it a row just read (a resolve, a check, a holder's
// read again); a holder with a valid token cached takes its own source, not this one. So a holder of
// a row no longer current gets no token by its read, and evicts nothing. It answers no source and a
// wait when the remembered names are at the ceiling and none is free: cycling through names widens no
// budget.
func (t *Rows) source(row store.Credential) (*rowSource, time.Duration) {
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
	key := row.Name
	p := t.paces[key]
	if p == nil {
		if wait := t.room(now); wait > 0 {
			return nil, wait
		}
		p = &pace{}
		t.paces[key] = p
	}
	if old, ok := t.names[key]; ok && old != row.ID {
		delete(t.sources, old)
	}
	t.names[key] = row.ID
	s := t.sources[row.ID]
	if s == nil {
		s = &rowSource{t: t, p: p, row: row}
		t.sources[row.ID] = s
	}
	p.mu.Lock()
	p.used = now
	p.mu.Unlock()
	return s, 0
}

// room makes room for one more name: the names remembered are at most the ceiling of credential
// rows, or the rows the store held at the last reconcile when they are more (a ceiling lowered under
// them). It drops a name that is free; with none free it answers how long until one is. The caller
// holds t.mu.
func (t *Rows) room(now time.Time) time.Duration {
	n, wait := 0, time.Duration(0)
	var spare string
	for k, p := range t.paces {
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
	if n < max(store.MaxCredentials, t.held) {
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
func (t *Rows) unused(key string) bool {
	id, ok := t.names[key]
	return !ok || t.sources[id] == nil
}

// sweep drops the sources that hold no token and the paces that are free, when neither was used
// within sweepEvery. The caller holds t.mu.
func (t *Rows) sweep(now time.Time) {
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
func (t *Rows) gone(name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if id, ok := t.names[name]; ok {
		delete(t.sources, id)
	}
}

// Drop forgets a removed row's source (the replica that removed it; the others drop theirs when a
// resolve finds no row, or when it was not used since its token ended). The name's pace stays.
func (t *Rows) Drop(id string) {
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

// paced is the answer to a caller when as many names are remembered as may be: nothing was asked.
func paced() *Failure { return &Failure{Outcome: OutcomeNoToken} }

// token gives the row's token as of the version row. fresh ("check now") asks the endpoint even
// when a token is cached, unless the endpoint was asked within failFor: the answer is then the last
// request's, from memory. A request runs detached from its caller: a caller that gives up stops
// waiting, and the request's outcome is recorded all the same.
func (s *rowSource) token(ctx context.Context, row store.Credential, fresh bool) (string, asked, error) {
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
func (s *rowSource) fly(ctx context.Context, fl *flight, cur store.Credential) {
	tok, life, err := s.t.fetch(ctx, cur)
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
	t     *Rows
	row   store.Credential
	fresh atomic.Bool // row was just read (a resolve): the first token needs no read again
}

// token gives the row's token. With none valid cached the row is read again first, unless the resolve
// that made the holder read it just now (coordinator's review of 5b-4): a holder whose row id is not
// the current row's, as read, gets no token and evicts nothing (no clock is compared across
// replicas); one whose row changed asks with the newest members.
func (r *rowToken) token(ctx context.Context) (string, error) {
	row := r.row
	if !r.fresh.CompareAndSwap(true, false) {
		if s := r.t.cached(row); s != nil { // its own source, as it is: no other id's replaced
			tok, _, err := s.token(ctx, row, false)
			return tok, err
		}
		cur, err := r.t.Store.GetCredential(ctx, row.Name)
		switch {
		case errors.Is(err, store.ErrNotFound):
			r.t.gone(row.Name)
			return "", fmt.Errorf("%w: %s", ErrUnknown, row.Name)
		case err == nil && cur.ID != row.ID: // removed and added again: the holder's row is no more
			return "", fmt.Errorf("%w: %s", ErrUnknown, row.Name)
		case err != nil:
			r.t.log().Error("credential: reading a credential row", "credential", row.Name, "error", err)
			return "", &ReadError{Cause: err}
		}
		row = cur
	}
	tok, _, err := r.t.ask(ctx, row, false)
	return tok, err
}

// cached is the row's source when it holds a token still valid, else nil.
func (t *Rows) cached(row store.Credential) *rowSource {
	t.mu.Lock()
	s := t.sources[row.ID]
	t.mu.Unlock()
	if s == nil {
		return nil
	}
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	if s.tok != "" && t.now().Before(s.until) {
		return s
	}
	return nil
}

func (r *rowToken) invalidate(tok string) {
	r.t.mu.Lock()
	s := r.t.sources[r.row.ID]
	r.t.mu.Unlock()
	if s != nil {
		s.invalidate(tok)
	}
}

func (t *Rows) ask(ctx context.Context, row store.Credential, fresh bool) (string, asked, error) {
	s, _ := t.source(row)
	if s == nil {
		// the names remembered may be of rows removed on another replica: forget those, and try once more
		t.reconcile(ctx)
		var wait time.Duration
		if s, wait = t.source(row); s == nil {
			return "", asked{memory: true, retry: wait}, paced()
		}
	}
	return s.token(ctx, row, fresh)
}

// reconcile drops the sources whose rows are gone. A failed read drops nothing.
func (t *Rows) reconcile(ctx context.Context) {
	rows, err := t.Store.Credentials(ctx)
	if err != nil {
		return
	}
	live := map[string]bool{}
	for _, r := range rows {
		live[r.ID] = true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.held = len(rows)
	for id := range t.sources {
		if !live[id] {
			delete(t.sources, id)
		}
	}
}

// fetch makes one token request for a row: the assertion signed by the server's client key, posted
// through the tenants' egress client. Nothing of the answer is kept but the token; of a failure,
// the status and the OAuth error code.
func (t *Rows) fetch(ctx context.Context, row store.Credential) (string, time.Duration, error) {
	if err := egress.CheckHost(t.Hosts, row.TokenURL, t.log(), "credential", row.Name); err != nil {
		return "", 0, hostFailure(err)
	}
	now := t.now()
	assertion, err := t.Keys.SignAssertion(ctx, row.ClientID, row.TokenURL, now)
	if err != nil {
		var se *keys.SignerError
		switch {
		case errors.Is(err, keys.ErrMismatch):
			return "", 0, &Failure{Outcome: OutcomeKey, Key: "changed"}
		case errors.As(err, &se):
			// the backend's words may name its key: the server's log only
			t.log().Warn("credential: the server's client key could not sign", "credential", row.Name, "error", se.Cause)
			return "", 0, &Failure{Outcome: OutcomeKey, Key: "missing"}
		case errors.Is(err, keys.ErrNoClientKey), errors.Is(err, keys.ErrPurpose):
			return "", 0, &Failure{Outcome: OutcomeKey, Key: "missing"}
		}
		t.log().Error("credential: signing a credential row's assertion", "credential", row.Name, "error", err)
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
		maxLife = config.DefaultTokenMaxLife
	}
	life := 5 * time.Minute // an answer without expires_in
	if ans.ExpiresIn > 0 {
		life = time.Duration(min(ans.ExpiresIn, int64(maxLife/time.Second))) * time.Second
	}
	return ans.AccessToken, min(life, maxLife), nil
}

func (t *Rows) maxSize() int {
	if t.MaxSize > 0 {
		return t.MaxSize
	}
	return int(config.DefaultTokenMaxSize)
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
	KeyState string `json:"key_state,omitempty"` // key: missing or changed
	Host     string `json:"host,omitempty"`      // egress-host
	// CheckedAt is when the endpoint was asked; absent when it never was (the requests are paced and
	// none was made for this credential yet).
	CheckedAt string `json:"checked_at,omitempty"`
	// RetryAfter is present when no request was made for this check: the answer is the one of
	// CheckedAt, and a check asks the endpoint again after this many seconds.
	RetryAfter *int `json:"retry_after_seconds,omitempty"`
}

// Check answers what a token request for the row brought: one made now through the row's source,
// or, within the name's budget (a failure's back-off, 30 seconds since the last request), the last
// one's, from memory; the answer says which. A token it obtains is cached for use. An error is a
// failed read, never an outcome.
func (t *Rows) Check(ctx context.Context, row store.Credential) (CheckResult, error) {
	_, a, err := t.ask(ctx, row, true)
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
