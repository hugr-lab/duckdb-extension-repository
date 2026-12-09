package licenses

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Fetcher is the egress client the relay reads through.
type Fetcher interface {
	Download(ctx context.Context, raw string, o egress.DownloadOptions, w io.Writer) (egress.Download, error)
}

// The relay's bounds (spec 0012): an answer over either is a failure, and changes nothing.
const (
	MaxRelayed     = 1000
	MaxRelayAnswer = 8 << 20
	maxRefusals    = 20
	relayTimeout   = 2 * time.Minute
	relayLeaseTTL  = 15 * time.Minute // above a run's worst case: a token, two downloads, the apply
	expiryLease    = "kista/licenses/expiry"
	expiryLeaseTTL = 5 * time.Minute
	relayParallel  = 2 // relay runs at once on a replica
)

// Result is a relay run's outcome, kept as the upstream's last sync and recorded as license.sync.
type Result struct {
	Counts  map[string]int `json:"counts"` // received, stored, replaced, unchanged, removed, refused
	Refused []Refusal      `json:"refused,omitempty"`
	// Targets are a bundle's counts per target upstream (spec 0035: a licence goes into each), by
	// the upstream's name; a relay's are its upstream's (Counts)
	Targets map[string]map[string]int `json:"targets,omitempty"`
	Error   string                    `json:"error,omitempty"`
}

// Refusal is a licence the relay did not store, and why.
type Refusal struct {
	Name   string `json:"name,omitempty"`
	ID     string `json:"id,omitempty"`
	Rule   string `json:"rule"`
	Reason string `json:"reason"`
}

func (r *Result) refuse(name, id, rule, reason string) {
	r.Counts["refused"]++
	if len(r.Refused) < maxRefusals {
		r.Refused = append(r.Refused, Refusal{Name: name, ID: id, Rule: rule, Reason: reason})
	}
}

// Sync asks for an upstream's relay run now (POST …/upstreams/{u}/licenses/sync).
func (s *Service) Sync(ctx context.Context, a authz.Actor, tenant, name string) error {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return err
	}
	if !s.Enabled {
		return ErrOff
	}
	var u store.Upstream
	if err := s.Store.InTxLocks(ctx, nil, func(tx *store.Tx) error { u, err = tx.GetUpstream(ctx, t.ID, name); return err }); err != nil {
		return err
	}
	return s.Store.InTenantTx(ctx, t.ID, []string{store.LicenseSyncLock(u.ID)}, func(tx *store.Tx) error {
		u, err := tx.GetUpstreamByID(ctx, u.ID)
		if err != nil {
			return err
		}
		if !relays(u) {
			return ErrUpstream
		}
		if u.State != store.UpstreamActive {
			return ErrPaused
		}
		return tx.RequestLicenseSync(ctx, t.ID, u.ID)
	})
}

// LastSync is an upstream's last relay run (zero when it never ran).
func (s *Service) LastSync(ctx context.Context, a authz.Actor, tenant, name string) (time.Time, *Result, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return time.Time{}, nil, err
	}
	var u store.Upstream
	if err := s.Store.InTxLocks(ctx, nil, func(tx *store.Tx) error { u, err = tx.GetUpstream(ctx, t.ID, name); return err }); err != nil {
		return time.Time{}, nil, err
	}
	ls, err := s.Store.GetLicenseSync(ctx, u.ID)
	if err != nil || ls.LastResult == "" {
		return ls.LastRunAt, nil, err
	}
	var res Result
	if err := json.Unmarshal([]byte(ls.LastResult), &res); err != nil {
		return ls.LastRunAt, nil, err
	}
	return ls.LastRunAt, &res, nil
}

// relays reports whether an upstream relays licences: a repository with a credential, online.
func relays(u store.Upstream) bool {
	return u.Kind == store.UpstreamRepo && u.Mode != store.ModeBundle && u.Credential != ""
}

// RunUpstream runs one upstream's relay (the caller holds its lease) and records the result.
func (s *Service) RunUpstream(ctx context.Context, upstreamID string) (Result, error) {
	started := s.Store.Now()
	res := Result{Counts: map[string]int{}}
	var u store.Upstream
	var t store.Tenant
	err := s.Store.InTxLocks(ctx, nil, func(tx *store.Tx) error {
		var err error
		if u, err = tx.GetUpstreamByID(ctx, upstreamID); err != nil {
			return err
		}
		t, err = tx.GetTenantByID(ctx, u.TenantID)
		return err
	})
	if err != nil {
		return res, err
	}
	if t.State != store.TenantActive {
		return res, nil
	}
	if !s.Enabled {
		res.Error = ErrOff.Error()
	} else if !relays(u) || u.State != store.UpstreamActive {
		res.Error = ErrUpstream.Error()
	} else if tokens, found, err := s.fetch(ctx, t.Name, u); err != nil {
		res.Error = err.Error()
	} else if found {
		err = s.apply(ctx, t, u, tokens, &res)
		if err != nil {
			res.Error = err.Error()
		}
	}
	actor := authz.Actor{Kind: authz.ActorSystem, ID: "licenses"}.String()
	b, _ := json.Marshal(res)
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.LicenseSyncLock(u.ID)}, func(tx *store.Tx) error {
		if err := tx.FinishLicenseSync(ctx, t.ID, u.ID, string(b), started); err != nil {
			return err
		}
		fields := map[string]any{"upstream": u.Name, "counts": res.Counts}
		if res.Error != "" {
			fields["error"] = res.Error
		}
		if len(res.Refused) > 0 {
			fields["refused"] = res.Refused
		}
		return tx.Event(ctx, t.ID, actor, "license.sync", "upstream:"+u.Name, fields)
	})
	return res, err
}

// fetch reads the upstream's licences for this kista's credential: found false for a 404 (the
// upstream serves none). A 401 forgets the token and tries once more.
func (s *Service) fetch(ctx context.Context, tenant string, u store.Upstream) ([]string, bool, error) {
	// spec 0044: a host off egress.hosts is asked for no token
	if err := egress.CheckHost(s.Hosts, u.Prefix, s.Log, "tenant", tenant, "upstream", u.Name); err != nil {
		return nil, false, err
	}
	cred, err := s.Credentials.For(ctx, u.Credential, tenant, u.Prefix)
	switch {
	case credential.NotConfigured(err):
		return nil, false, errors.New("upstream.auth: the credential is not configured for this upstream")
	case err != nil: // a failed read is itself: the run fails, the stored licences stay
		return nil, false, err
	}
	var buf bytes.Buffer
	for attempt := 0; ; attempt++ {
		tok, err := cred.Token(ctx)
		var f *credential.Failure
		if errors.As(err, &f) {
			// a credential row (spec 0049): its own words with the outcome in the result; a refused
			// client is the configuration's, an error, any other outcome a warning (spec 0053 phase 5b-4)
			args := []any{"tenant", tenant, "upstream", u.Name, "credential", u.Credential, "outcome", f.Outcome, "status", f.Status, "code", f.Code}
			if f.Refused() {
				s.Log.Error("licenses: the identity provider refuses kista's own client; check the credential row", args...)
			} else {
				s.Log.Warn("licenses: a credential row brought no token", args...)
			}
			return nil, false, f
		} else if errors.Is(err, credential.ErrClient) {
			return nil, false, err
		} else if re := (*credential.ReadError)(nil); errors.As(err, &re) {
			return nil, false, re // "credential: the credential could not be read", as a cell says it
		} else if credential.NotConfigured(err) { // the row removed (or made again) since it was resolved
			return nil, false, errors.New("upstream.auth: the credential is not configured for this upstream")
		} else if err != nil {
			return nil, false, errors.New("upstream.auth: no token")
		}
		buf.Reset()
		_, err = s.Fetch.Download(ctx, u.Prefix+"/-/licenses", egress.DownloadOptions{MaxBytes: MaxRelayAnswer, Timeout: relayTimeout,
			MinRate: 1 << 10, Header: http.Header{"Authorization": {"Bearer " + tok}}}, &buf)
		var ae *egress.AuthError
		if attempt == 0 && errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
			cred.Invalidate(tok)
			continue
		}
		switch {
		case errors.Is(err, egress.ErrNotFound):
			return nil, false, nil
		case err != nil:
			return nil, false, err
		}
		break
	}
	var ans struct {
		Licenses []string `json:"licenses"`
	}
	if err := json.Unmarshal(buf.Bytes(), &ans); err != nil {
		return nil, false, fmt.Errorf("licenses: the upstream's answer is not a licence list: %w", err)
	}
	if ans.Licenses == nil {
		return nil, false, errors.New("licenses: the upstream's answer has no licences member")
	}
	if len(ans.Licenses) > MaxRelayed {
		return nil, false, fmt.Errorf("licenses: the upstream answered more than %d licences", MaxRelayed)
	}
	return ans.Licenses, true, nil
}

// apply stores an upstream's answer by spec 0012's rules, in one transaction: each licence checked
// and bound to a name the upstream supplies, into the upstream's own entry (spec 0035) as a server
// row (spec 0053 phase 5b-3: every tenant whose channel serves the entry serves it, a tenant's own row
// winning there; until 5b-6 only the upstream's tenant's channels take its builds); the server rows of
// its entry that the answer leaves out removed. The rows take the entry's server licence lock, and a
// revocation is told at the server and in the tenant whose sources hold the entry (tellServerRow);
// the run (license.sync) stays the upstream's tenant's until 5b-6.
func (s *Service) apply(ctx context.Context, t store.Tenant, u store.Upstream, tokens []string, res *Result) error {
	actor := authz.Actor{Kind: authz.ActorSystem, ID: "licenses"}.String()
	res.Counts["received"] = len(tokens)
	type item struct {
		tok   *license.Token
		token string
	}
	var ok []item
	// spec 0046: a token in a format above the one this kista reads is refused, and its name is
	// kept: the licence stored for that name stays until its own expiry and grace, since a token
	// this kista cannot read is not a name left out
	newer := map[string]bool{}
	for _, token := range tokens {
		tok, err := s.parse(token)
		if err != nil {
			rule := "not_in_force"
			var le *license.Error
			if errors.As(err, &le) {
				rule = le.Rule
			}
			name, id := "", ""
			if p, perr := license.Parse(token); perr == nil {
				name, id = p.Extension, p.ID
			} else if ext, is := license.Newer(token); is {
				name, newer[ext] = ext, true
				res.Counts["newer"]++
			}
			res.refuse(name, id, rule, err.Error())
			continue
		}
		ok = append(ok, item{tok, token})
	}
	lb, err := s.labels(ctx, t.ID)
	if err != nil {
		return err
	}
	src := store.UpstreamSource(u.ID)
	// the transaction may run again: its counts reach res only once it holds
	var counts map[string]int
	var refused []Refusal
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.ServerLicenseLock(src)}, func(tx *store.Tx) error {
		// removing the upstream takes its entry's server licence lock too: one removed meanwhile is
		// gone here; one paused or pointed elsewhere meanwhile does not take this answer
		cur, err := tx.GetUpstreamByID(ctx, u.ID)
		if err != nil {
			return err
		}
		if !relays(cur) || cur.State != u.State || cur.Prefix != u.Prefix || cur.Credential != u.Credential {
			return ErrChanged
		}
		// spec 0034: a relay takes its upstream's type: DuckDB extensions (spec 0053 phase 4d: an upstream
		// has no home channel)
		typ := pkgtype.DuckDBExtension
		counts, refused = map[string]int{}, nil
		keep := maps.Clone(newer)
		for _, it := range ok {
			name := it.tok.Extension
			supplied, err := tx.SuppliedBy(ctx, cur, typ, name)
			if err != nil {
				return err
			}
			if !supplied {
				refused = append(refused, Refusal{Name: name, ID: it.tok.ID, Rule: "not_supplied",
					Reason: "the upstream supplies no build of " + name + " here"})
				continue
			}
			// spec 0035: the licence verifies against the live keys of the upstream's own entry (spec
			// 0021: the keys it brought), in the upstream's tenant until 5b-6. A refusal keeps a
			// licence stored from this upstream (not a revocation): no live build of its entry
			// declares its key now (its builds still held, an upgrade before the builds are fetched
			// again, a rotation under way), so it is tried again at the next run, and ends with its
			// grace meanwhile unless served again
			keep[name] = true
			if err := s.verifyIn(ctx, tx, t.ID, typ, src, it.tok, lb.of(src)); err != nil {
				if r := refusal(err, it.tok); r != nil {
					refused = append(refused, *r)
					continue
				}
				return err
			}
			l := record(it.tok, "", typ, it.token, actor)
			l.Entry = src
			old, err := tx.GetLicense(ctx, "", typ, name, src)
			switch {
			case errors.Is(err, store.ErrNotFound):
				old = store.License{}
			case err != nil:
				return err
			case old.Token == it.token:
				counts["unchanged"]++
				continue
			}
			// spec 0037: never older than the server row its entry holds (a remote restored from a
			// backup, a stale token): refused, the stored licence stays
			if err := s.older(ctx, tx, lb, l); err != nil {
				if r := refusal(err, it.tok); r != nil {
					refused = append(refused, *r)
					continue
				}
				return err
			}
			switch {
			case old.Version == 0:
			case replaces(old, l, s.Store.Now().Unix(), s.deadKey(ctx, tx, t.ID, old)):
				l.Visibility = old.Visibility
			default:
				refused = append(refused, Refusal{Name: name, ID: it.tok.ID, Rule: "superseded",
					Reason: "the licence stored for " + name + " stays: it is newer or lasts longer"})
				continue
			}
			if err := tx.PutLicense(ctx, &l, old.Version); err != nil {
				return err
			}
			if old.Version == 0 {
				counts["stored"]++
			} else {
				counts["replaced"]++
			}
		}
		stored, err := tx.UpstreamLicenses(ctx, u.ID)
		if err != nil {
			return err
		}
		for _, l := range stored {
			if keep[l.Name] {
				continue
			}
			if err := tx.DeleteLicense(ctx, l, 0); err != nil {
				return err
			}
			counts["removed"]++
			if err := tellServerRow(ctx, tx, actor, "license.remove", l, map[string]any{"name": l.Name, "license": l.LicenseID,
				"reason": "revoked"}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for k, v := range counts {
		res.Counts[k] += v
	}
	for _, r := range refused {
		res.refuse(r.Name, r.ID, r.Rule, r.Reason)
	}
	return nil
}

// refusal is a licence's refusal by its rule (a key the entry does not take: no live build of it
// declares the key, the server refuses it); nil for another error.
func refusal(err error, tok *license.Token) *Refusal {
	if !errors.Is(err, ErrRefused) {
		return nil
	}
	rule := license.RuleKeyUntrusted
	var le *license.Error
	if errors.As(err, &le) {
		rule = le.Rule
	}
	return &Refusal{Name: tok.Extension, ID: tok.ID, Rule: rule, Reason: err.Error()}
}

// replaces reports whether a licence l an upstream brings (its relay, or a bundle imported through
// it) replaces the server row stored in its entry (spec 0012's rules, with spec 0021's condition),
// which only that upstream writes (spec 0053 phase 5b-3: a tenant's import is a row of its own): once
// the stored one's grace has ended or its key counts nowhere (dead); otherwise when l is later or
// lasts longer. The caller has refused l first when it is older than the server row its entry holds
// from its issuer for its holder (spec 0037: rule older), so a licence that lasts longer no longer
// replaces a later one of the same issuer and holder.
func replaces(old, l store.License, now int64, dead bool) bool {
	return old.GraceUntil <= now || dead || l.IssuedAt > old.IssuedAt || l.ExpiresAt > old.ExpiresAt
}

// deadKey reports whether a stored licence's key counts nowhere: refused by the server, or not a live
// key of its name in its entry (spec 0035), in the tenant tenantID (a server row's: its upstream's
// tenant until 5b-6). Such a licence is served nowhere, so it holds the entry for nobody.
func (s *Service) deadKey(ctx context.Context, tx *store.Tx, tenantID string, l store.License) bool {
	if s.Refuse[l.Key] {
		return true
	}
	keys, err := tx.LiveLicenseKeys(ctx, tenantID, l.PackageType, l.Name, l.Entry)
	if err != nil {
		return false // as alive: the stored licence stays
	}
	for _, k := range keys {
		if k.Kid == l.Key {
			return false
		}
	}
	return true
}

// ExpireOnce removes, in every tenant and at the server (spec 0053 phase 5b-3: the server rows), the
// licences whose grace has ended (license.remove, reason expired, told where the row was). A licence
// that cannot be removed now (its tenant being deleted, a change in between) is skipped, and the rest
// go on.
func (s *Service) ExpireOnce(ctx context.Context) error {
	ls, err := s.Store.ExpiredLicenses(ctx, s.Store.Now().Unix())
	if err != nil {
		return err
	}
	actor := authz.Actor{Kind: authz.ActorSystem, ID: "licenses"}.String()
	for _, l := range ls {
		f := map[string]any{"name": l.Name, "license": l.LicenseID, "reason": "expired"}
		var err error
		if l.TenantID == "" { // a server row: told at the server and in the tenant whose sources hold it
			err = s.Store.InTxLocks(ctx, []string{store.ServerLicenseLock(l.Entry)}, func(tx *store.Tx) error {
				if err := tx.DeleteLicense(ctx, l, 0); err != nil {
					return err
				}
				return tellServerRow(ctx, tx, actor, "license.remove", l, f)
			})
		} else {
			f["source"] = idLabel(l.Entry)
			if lb, err := s.labels(ctx, l.TenantID); err == nil {
				f["source"] = lb.of(l.Entry)
			}
			err = s.Store.InTenantTx(ctx, l.TenantID, []string{store.LicenseLock(l.TenantID)}, func(tx *store.Tx) error {
				if err := tx.DeleteLicense(ctx, l, 0); err != nil {
					return err
				}
				return tx.Event(ctx, l.TenantID, actor, "license.remove", "license:"+l.Name, typed(f, l.PackageType))
			})
		}
		if err != nil && !errors.Is(err, store.ErrConflict) && !errors.Is(err, store.ErrNotFound) {
			if ctx.Err() != nil {
				return err
			}
			s.Log.Error("licenses: removing an expired licence", "tenant", l.TenantID, "name", l.Name, "error", err)
		}
	}
	return nil
}

// Runner runs the relays that are due, each under its upstream's lease, and the expiry pass.
type Runner struct {
	Service *Service
	Holder  string
	Poll    time.Duration // default 30s
	wg      sync.WaitGroup
	mu      sync.Mutex
	running map[string]bool
	sem     chan struct{}
}

// Run polls until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	if r.Poll == 0 {
		r.Poll = 30 * time.Second
	}
	t := time.NewTicker(r.Poll)
	defer t.Stop()
	defer r.wg.Wait()
	for {
		r.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once runs what is due and waits for it.
func (r *Runner) Once(ctx context.Context) {
	r.poll(ctx)
	r.wg.Wait()
}

func (r *Runner) poll(ctx context.Context) {
	s := r.Service
	if !s.Enabled {
		return
	}
	r.mu.Lock()
	if r.running == nil {
		r.running, r.sem = map[string]bool{}, make(chan struct{}, relayParallel)
	}
	r.mu.Unlock()
	if held, err := s.Store.AcquireLease(ctx, expiryLease, r.Holder, expiryLeaseTTL); err == nil && held {
		if err := s.ExpireOnce(ctx); err != nil {
			s.Log.Error("licenses: removing expired licences", "error", err)
		}
		_ = s.Store.ReleaseLease(context.WithoutCancel(ctx), expiryLease, r.Holder)
	}
	ids, err := s.Store.DueLicenseSyncs(ctx, s.Store.Now(), s.Interval)
	if err != nil {
		s.Log.Error("licenses: listing due relays", "error", err)
		return
	}
	for _, id := range ids {
		r.mu.Lock()
		busy := r.running[id]
		r.mu.Unlock()
		if busy {
			continue
		}
		select {
		case r.sem <- struct{}{}:
		default:
			return // the rest wait for the next poll
		}
		r.mu.Lock()
		r.running[id] = true
		r.mu.Unlock()
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			defer func() { r.mu.Lock(); delete(r.running, id); r.mu.Unlock(); <-r.sem }()
			r.one(ctx, id)
		}()
	}
}

func (r *Runner) one(ctx context.Context, id string) {
	s := r.Service
	lease := store.LicenseRelayLease(id)
	held, err := s.Store.AcquireLease(ctx, lease, r.Holder, relayLeaseTTL)
	if err != nil || !held {
		return
	}
	defer func() { _ = s.Store.ReleaseLease(context.WithoutCancel(ctx), lease, r.Holder) }()
	// another replica may have run it between the listing and the lease
	if due, err := s.Store.LicenseSyncDue(ctx, id, s.Store.Now(), s.Interval); err != nil || !due {
		return
	}
	res, err := s.RunUpstream(ctx, id)
	if err != nil {
		s.Log.Error("licenses: a relay run", "upstream", id, "error", err)
		return
	}
	if res.Error != "" {
		s.Log.Warn("licenses: a relay run failed", "upstream", id, "error", res.Error)
	}
}
