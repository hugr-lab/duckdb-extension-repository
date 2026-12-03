package credential_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

func (en *tenv) check(t *testing.T, name string) credential.CheckResult {
	t.Helper()
	res, err := en.svc.Check(ctx, tenantAdmin, "acme", name)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func wire(res credential.CheckResult) string {
	b, _ := json.Marshal(res)
	return string(b)
}

// Spec 0049: a check asks the endpoint unless it was asked within 30 seconds; then it answers the
// last request's outcome from memory, and says so: checked_at is when the endpoint was asked,
// retry_after_seconds how long until a check asks again. A check that fails does not drop a cached
// token that is still valid. A failure is not cleared by a new version of the row.
func TestCheckFromMemory(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		v := en.add(t, spec("enterest"))
		at := func(d time.Duration) string { return en.now().Add(d).UTC().Format(time.RFC3339) }
		t0 := at(0)
		// asked now
		if res := en.check(t, "enterest"); wire(res) != `{"outcome":"ok","checked_at":"`+t0+`"}` || en.idp.requests() != 1 {
			t.Fatalf("the first check: %s", wire(res))
		}
		// within 30 seconds: from memory, no request
		en.advance(10 * time.Second)
		if res := en.check(t, "enterest"); wire(res) != `{"outcome":"ok","checked_at":"`+t0+`","retry_after_seconds":20}` || en.idp.requests() != 1 {
			t.Fatalf("a check 10 seconds after a request: %s, %d requests", wire(res), en.idp.requests())
		}
		en.advance(19 * time.Second)
		if res := en.check(t, "enterest"); *res.RetryAfter != 1 || en.idp.requests() != 1 {
			t.Fatalf("a check 29 seconds after: %s", wire(res))
		}
		// past them: the endpoint is asked although the token is still good
		en.advance(2 * time.Second)
		t1 := at(0)
		if res := en.check(t, "enterest"); wire(res) != `{"outcome":"ok","checked_at":"`+t1+`"}` || en.idp.requests() != 2 {
			t.Fatalf("a check 31 seconds after: %s, %d requests", wire(res), en.idp.requests())
		}

		// the endpoint starts to fail: the check says so, and the token in hand (600 seconds) stays in use
		en.idp.answer = func(int) (int, string, time.Time, error) { return 401, `{"error":"invalid_client"}`, time.Time{}, nil }
		en.advance(31 * time.Second)
		t2 := at(0)
		if res := en.check(t, "enterest"); wire(res) != `{"outcome":"client","status":401,"error":"invalid_client","checked_at":"`+t2+`"}` || en.idp.requests() != 3 {
			t.Fatalf("a failing check: %s", wire(res))
		}
		if tok, err := en.resolve(t, "enterest").Token(ctx); err != nil || tok != "tok-2" || en.idp.requests() != 3 {
			t.Fatalf("a failed check dropped a token that is still valid: %q %v, %d requests", tok, err, en.idp.requests())
		}

		// the administrator corrects the credential and checks again: the failure is the old request's,
		// and the answer says so; clock_skew_seconds comes only with the outcome clock
		sp := spec("enterest")
		sp.ClientID = "corrected"
		if v, _ = en.svc.Put(ctx, tenantAdmin, "acme", sp, v.Version); v.Version != 2 {
			t.Fatalf("the change: %+v", v)
		}
		en.advance(12 * time.Second)
		res := en.check(t, "enterest")
		if wire(res) != `{"outcome":"client","status":401,"error":"invalid_client","checked_at":"`+t2+`","retry_after_seconds":18}` || en.idp.requests() != 3 {
			t.Fatalf("a check after a correction, within the back-off: %s, %d requests", wire(res), en.idp.requests())
		}
		// in use the new version has no token of the old settings, and the back-off holds
		if _, err := en.resolve(t, "enterest").Token(ctx); !errors.Is(err, credential.ErrClient) || en.idp.requests() != 3 {
			t.Fatalf("in use within the back-off: %v", err)
		}
		// past the back-off the corrected settings are tried
		en.idp.answer = nil
		en.advance(19 * time.Second)
		if res := en.check(t, "enterest"); res.Outcome != "ok" || res.RetryAfter != nil || en.idp.requests() != 4 {
			t.Fatalf("after the back-off: %s", wire(res))
		}
		if _, form := en.idp.last(); form.Get("client_id") != "corrected" {
			t.Fatalf("asked with %s", form.Get("client_id"))
		}

		// a failed read is no outcome, at a request and from memory alike: nothing of it is said as "ok"
		en.advance(time.Minute)
		broken := *en.ks
		broken.Store = closed(t)
		en.tc.Keys = &broken
		if _, err := en.svc.Check(ctx, tenantAdmin, "acme", "enterest"); err == nil {
			t.Fatal("a failed read of the key answered an outcome")
		} else if re := (*credential.ReadError)(nil); !errors.As(err, &re) || err.Error() != "credential: the credential could not be read" {
			t.Fatalf("a failed read: %v", err)
		}
		en.advance(5 * time.Second)
		if _, err := en.svc.Check(ctx, tenantAdmin, "acme", "enterest"); err == nil {
			t.Fatal("a failed read, from memory, answered an outcome")
		}
		// in use it is itself too, never "no token", and is not given back: the next use reads again
		if _, err := en.resolve(t, "enterest").Token(ctx); err != nil {
			t.Fatalf("the token in hand: %v", err) // still valid
		}
	})
}

// closed is a store that is closed: every read of it fails. A database of its own.
func closed(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.OpenSQLite(ctx, t.TempDir()+"/closed.db")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	return s
}

// Spec 0049: the request budget belongs to the tenant and the credential's name, not only to the
// row: removing a credential and adding it again buys no request, and the names remembered for a
// tenant are bounded by its ceiling of credentials and expire.
func TestBudgetByName(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		en.idp.answer = func(int) (int, string, time.Time, error) { return 404, `not here`, time.Time{}, nil }
		// ten cycles of add, check, remove in ten seconds: one request
		for i := range 10 {
			en.add(t, spec("cycled"))
			res := en.check(t, "cycled")
			if res.Outcome != "no-token" || res.Status != 404 || (res.RetryAfter == nil) != (i == 0) {
				t.Fatalf("cycle %d: %s", i, wire(res))
			}
			if err := en.svc.Remove(ctx, tenantAdmin, "acme", "cycled", 0); err != nil {
				t.Fatal(err)
			}
			en.advance(time.Second)
		}
		if n := en.idp.requests(); n != 1 {
			t.Fatalf("10 cycles of add, check and remove made %d token requests", n)
		}
		// the same with an endpoint that answers tokens: the 30-second rule is the name's too
		en.idp.answer = nil
		en.advance(time.Minute)
		for i := range 10 {
			en.add(t, spec("cycled"))
			if res := en.check(t, "cycled"); res.Outcome != "ok" || (res.RetryAfter == nil) != (i == 0) {
				t.Fatalf("cycle %d: %s", i, wire(res))
			}
			if err := en.svc.Remove(ctx, tenantAdmin, "acme", "cycled", 0); err != nil {
				t.Fatal(err)
			}
			en.advance(time.Second)
		}
		if n := en.idp.requests(); n != 2 {
			t.Fatalf("10 more cycles against a working endpoint made %d token requests", n-1)
		}
		// a second replica that never saw the removals: the name resolves to a new row there, and the
		// old row's source is dropped for it
		second := &credential.Tenants{Store: en.st, Post: en.idp, Keys: en.ks, Now: en.now}
		res2 := &credential.Resolver{Tenants: second}
		for range 3 {
			en.add(t, spec("moved"))
			c, err := res2.For(ctx, "tenant:moved", "acme", prefix)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Token(ctx); err != nil {
				t.Fatal(err)
			}
			if second.Sources() != 1 || second.Paces() != 1 {
				t.Fatalf("the other replica: %d sources, %d names", second.Sources(), second.Paces())
			}
			if err := en.svc.Remove(ctx, tenantAdmin, "acme", "moved", 0); err != nil {
				t.Fatal(err)
			}
		}

		// cycling through names does not widen the budget: a tenant is remembered at most as many
		// names as it may hold credentials, and a name beyond them is not asked for until one is free
		was := store.CurrentCeilings()
		c := was
		c.Credentials = 3
		store.SetCeilings(c)
		t.Cleanup(func() { store.SetCeilings(was) })
		en.advance(time.Hour)
		en.idp.answer = func(int) (int, string, time.Time, error) { return 404, ``, time.Time{}, nil }
		before := en.idp.requests()
		for i := range 12 {
			name := fmt.Sprintf("n%d", i)
			en.add(t, spec(name))
			res := en.check(t, name)
			switch {
			case i < 3 && (res.Status != 404 || res.CheckedAt == "" || res.RetryAfter != nil):
				t.Fatalf("name %d: %s", i, wire(res))
			case i >= 3 && (res.Outcome != "no-token" || res.Status != 0 || res.CheckedAt != "" || res.RetryAfter == nil || *res.RetryAfter < 1 || *res.RetryAfter > 30):
				t.Fatalf("name %d, beyond the names remembered: %s", i, wire(res))
			}
			if err := en.svc.Remove(ctx, tenantAdmin, "acme", name, 0); err != nil {
				t.Fatal(err)
			}
			en.advance(time.Second)
		}
		if n := en.idp.requests() - before; n != 3 {
			t.Fatalf("12 names in 12 seconds, a ceiling of 3: %d token requests", n)
		}
		if en.tc.Paces() > 3 {
			t.Fatalf("%d names remembered for a tenant whose ceiling is 3", en.tc.Paces())
		}
		// another tenant's budget is its own
		if err := en.st.InTx(ctx, "", func(tx *store.Tx) error {
			row := store.TenantCredential{TenantID: en.other.ID, Name: "theirs", TokenURL: tokenURL, ClientID: "c", Prefix: prefix, KeyID: en.otherKey.ID}
			return tx.InsertTenantCredential(ctx, &row, "os:1:t")
		}); err != nil {
			t.Fatal(err)
		}
		if res, err := en.svc.Check(ctx, osAdmin, "other", "theirs"); err != nil || res.Status != 404 || res.RetryAfter != nil {
			t.Fatalf("another tenant: %s %v", wire(res), err)
		}
		// once a name is free it gives its place: the next name is asked for
		en.advance(31 * time.Second)
		en.add(t, spec("later"))
		if res := en.check(t, "later"); res.Status != 404 || res.RetryAfter != nil {
			t.Fatalf("after a name was free: %s", wire(res))
		}
		// and what is remembered expires: nothing of a tenant's past names is kept for good
		en.advance(time.Hour)
		en.add(t, spec("last"))
		en.check(t, "last")
		if en.tc.Paces() > 2 || en.tc.Sources() > 2 {
			t.Fatalf("kept after an hour: %d names, %d sources", en.tc.Paces(), en.tc.Sources())
		}
	})
}

// gate is a poster whose requests wait until released, and that counts those in flight per URL.
type gate struct {
	idp     *idp
	mu      sync.Mutex
	flying  map[string]int
	most    int
	entered chan struct{}
	release chan struct{}
}

func newGate(i *idp) *gate {
	return &gate{idp: i, flying: map[string]int{}, entered: make(chan struct{}, 64), release: make(chan struct{})}
}

func (g *gate) PostFormDate(ctx context.Context, raw string, form url.Values) (int, []byte, time.Time, error) {
	g.mu.Lock()
	g.flying[raw]++
	g.most = max(g.most, g.flying[raw])
	g.mu.Unlock()
	g.entered <- struct{}{}
	select {
	case <-g.release:
	case <-ctx.Done():
		return 0, nil, time.Time{}, ctx.Err()
	}
	g.mu.Lock()
	g.flying[raw]--
	g.mu.Unlock()
	return g.idp.PostFormDate(ctx, raw, form)
}

// Spec 0049: a caller that goes away does not erase the record. The request runs detached from its
// caller: it ends by itself, its outcome is kept, and the next check within 30 seconds asks nothing.
func TestAbandonedCheck(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		en.add(t, spec("enterest"))
		en.idp.answer = func(int) (int, string, time.Time, error) { return 401, `{"error":"invalid_client"}`, time.Time{}, nil }
		g := newGate(en.idp)
		en.tc.Post = g
		for i := range 10 {
			gone, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			go func() {
				_, err := en.svc.Check(gone, tenantAdmin, "acme", "enterest")
				done <- err
			}()
			if i == 0 {
				<-g.entered // the request has left
			} else {
				time.Sleep(5 * time.Millisecond)
			}
			cancel()
			if err := <-done; i == 0 && !errors.Is(err, context.Canceled) {
				t.Fatalf("the abandoned check: %v", err)
			}
			en.advance(time.Second)
		}
		close(g.release)
		// the abandoned request ended by itself, and its outcome is the record
		deadline := time.Now().Add(10 * time.Second)
		for en.idp.requests() == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		var res credential.CheckResult
		for time.Now().Before(deadline) {
			if res = en.check(t, "enterest"); res.RetryAfter != nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if res.Outcome != "client" || res.RetryAfter == nil || res.CheckedAt == "" {
			t.Fatalf("after an abandoned check: %s", wire(res))
		}
		if n := en.idp.requests(); n != 1 {
			t.Fatalf("10 abandoned checks in 10 seconds made %d token requests", n)
		}
	})
}

// Spec 0049: never two token requests at once for one row, whoever holds what: a run that kept its
// credential across a sweep and a later resolve ask through the one source, and a caller that waits
// for a request is given its answer.
func TestOneRequestAtATime(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		en.add(t, spec("enterest"))
		en.add(t, credential.Spec{Name: "other", TokenURL: "https://idp.example/other", ClientID: "c", Prefix: prefix})
		held := en.resolve(t, "enterest") // a run's credential, resolved once
		if _, err := held.Token(ctx); err != nil {
			t.Fatal(err)
		}
		// its token ends, and another row's resolve sweeps what is idle
		en.advance(2 * time.Hour)
		if _, err := en.resolve(t, "other").Token(ctx); err != nil {
			t.Fatal(err)
		}
		en.advance(2 * time.Minute)
		if _, err := en.resolve(t, "other").Token(ctx); err != nil {
			t.Fatal(err)
		}
		before := en.idp.requests()
		g := newGate(en.idp)
		en.tc.Post = g
		var wg sync.WaitGroup
		toks := make([]string, 12)
		errs := make([]error, 12)
		for i := range toks {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c := held
				switch i % 3 {
				case 1: // a later resolve
					var err error
					if c, err = en.res.For(ctx, "tenant:enterest", "acme", prefix); err != nil {
						errs[i] = err
						return
					}
				case 2: // a check: it waits for the request in flight and is given its answer (or, later, the memory of it)
					res, err := en.svc.Check(ctx, tenantAdmin, "acme", "enterest")
					if err == nil && res.Outcome != "ok" {
						err = fmt.Errorf("a check that waited: %s", wire(res))
					}
					errs[i] = err
					return
				}
				toks[i], errs[i] = c.Token(ctx)
			}()
		}
		<-g.entered
		time.Sleep(20 * time.Millisecond) // the others arrive while it is in flight
		close(g.release)
		wg.Wait()
		for i := range toks {
			if errs[i] != nil || i%3 != 2 && toks[i] == "" {
				t.Errorf("caller %d: %q %v", i, toks[i], errs[i])
			}
		}
		if g.most != 1 {
			t.Fatalf("%d token requests at once for one row", g.most)
		}
		if n := en.idp.requests() - before; n != 1 { // one flight; whoever came after it ended has its token, or the memory of it
			t.Fatalf("12 callers made %d token requests", n)
		}
		if en.tc.Sources() != 2 {
			t.Fatalf("%d sources for two rows", en.tc.Sources())
		}

		// a row that moves while its request is in flight: the token asked for with the old settings is
		// given to its caller and not kept; the next use asks with the new ones
		en.advance(time.Hour)
		moved := en.idp.requests()
		g2 := newGate(en.idp)
		en.tc.Post = g2
		old := en.resolve(t, "enterest")
		got := make(chan string, 1)
		go func() {
			tok, _ := old.Token(ctx)
			got <- tok
		}()
		<-g2.entered
		sp := spec("enterest")
		sp.ClientID = "moved"
		if _, err := en.svc.Put(ctx, tenantAdmin, "acme", sp, 0); err != nil {
			t.Fatal(err)
		}
		cur := en.resolve(t, "enterest")
		done := make(chan string, 1)
		go func() {
			tok, _ := cur.Token(ctx) // waits for the flight, then is given its token
			done <- tok
		}()
		time.Sleep(20 * time.Millisecond)
		close(g2.release)
		first, second := <-got, <-done
		if first == "" || second == "" {
			t.Fatalf("the flight's token: %q, its waiter's: %q", first, second)
		}
		if tok, err := en.resolve(t, "enterest").Token(ctx); err != nil || tok == first {
			t.Fatalf("a token of the old settings was kept for the new version: %q %v", tok, err)
		}
		if n := en.idp.requests() - moved; n != 2 { // one with the old settings, one with the new
			t.Fatalf("%d token requests for two versions", n)
		}
		if _, form := en.idp.last(); form.Get("client_id") != "moved" {
			t.Fatalf("asked with %s", form.Get("client_id"))
		}
	})
}
