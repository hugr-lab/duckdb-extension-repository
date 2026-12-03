package upstream_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
	"github.com/hugr-lab/duckdb-extension-repository/internal/usage"
)

// tenantIDP is a fake token endpoint behind the tenants' poster: it answers a token, or what fail
// says.
type tenantIDP struct {
	mu    sync.Mutex
	n     int
	token string
	fail  func() (int, string, error)
	date  func() time.Time // the answer's Date; nil: none
}

func (i *tenantIDP) PostFormDate(context.Context, string, url.Values) (int, []byte, time.Time, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.n++
	if i.fail != nil {
		st, body, err := i.fail()
		var date time.Time
		if i.date != nil {
			date = i.date()
		}
		return st, []byte(body), date, err
	}
	return 200, []byte(`{"access_token":"` + i.token + `","expires_in":600}`), time.Time{}, nil
}

func (i *tenantIDP) set(fail func() (int, string, error)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.fail = fail
}

// levelLog records what a run logs, with its level.
type levelLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *levelLog) add(level, msg string, args []any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, level+" "+msg+" "+fmt.Sprint(args...))
}
func (l *levelLog) Info(msg string, args ...any)  { l.add("INFO", msg, args) }
func (l *levelLog) Warn(msg string, args ...any)  { l.add("WARN", msg, args) }
func (l *levelLog) Error(msg string, args ...any) { l.add("ERROR", msg, args) }
func (l *levelLog) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// tenantEnv is privateEnv with the one resolver over the configured credentials and the tenants'
// own: acme holds a client key and the credential "enterest" for the repository's prefix.
type tenantEnv struct {
	*env
	res   *credential.Resolver
	tc    *credential.Tenants
	creds *credential.Service
	idp   *tenantIDP
	log   *levelLog
	mu    sync.Mutex
	clock time.Time
}

func (te *tenantEnv) now() time.Time {
	te.mu.Lock()
	defer te.mu.Unlock()
	return te.clock
}

// later moves the token sources' clock past a back-off and a cached token.
func (te *tenantEnv) later() {
	te.mu.Lock()
	defer te.mu.Unlock()
	te.clock = te.clock.Add(time.Hour)
}

func (te *tenantEnv) advance(d time.Duration) {
	te.mu.Lock()
	defer te.mu.Unlock()
	te.clock = te.clock.Add(d)
}

func newTenantEnv(t *testing.T, e storetest.Engine) *tenantEnv {
	t.Helper()
	en, _ := privateEnv(t, e)
	te := &tenantEnv{env: en, idp: &tenantIDP{token: "T-sub"}, log: &levelLog{}, clock: time.Now()}
	en.repo.token = "T-sub"
	ks := &keys.Service{Store: en.st, Signers: keysource.NewRegistry(signer.Resolver{FileDir: en.dir, AllowFile: true}), Authz: authz.ServerAdmin{}}
	if err := signer.GenerateKeyFile(filepath.Join(en.dir, "client.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := ks.AddClient(ctx, admin, "acme", "file:client.pem"); err != nil {
		t.Fatal(err)
	}
	te.tc = &credential.Tenants{Store: en.st, Post: te.idp, Keys: ks, Now: te.now, Log: slog.New(slog.DiscardHandler)}
	te.res = &credential.Resolver{Configured: en.up.Credentials.Configured, Tenants: te.tc}
	te.creds = &credential.Service{Store: en.st, Authz: authz.ServerAdmin{}, Tenants: te.tc}
	en.up.Credentials, en.rel.MayPublish, en.up.Log = te.res, te.res.MayPublish, te.log
	te.credential(t, "enterest", en.repo.srv.URL)
	return te
}

func (te *tenantEnv) credential(t *testing.T, name, prefix string) {
	t.Helper()
	if _, err := te.creds.Add(ctx, admin, "acme", credential.Spec{Name: name, TokenURL: "https://idp.example/oauth2/token",
		ClientID: "client-1", Prefix: prefix}); err != nil {
		t.Fatal(err)
	}
}

func (te *tenantEnv) version(t *testing.T, n int) {
	t.Helper()
	te.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, te.key, cpp(fmt.Sprintf("1.%d", n), "v2.0.0"), n+1, "tresor_duckdb_cpp_init"))
}

// Spec 0049: an upstream names a tenant's credential as tenant:<name>: who may, what the run sends
// and records, and the one rule for public at its three places, with the setting off and on.
func TestTenantCredentialUpstream(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newTenantEnv(t, e)
			te.credential(t, "elsewhere", "https://elsewhere.example/acme")
			te.version(t, 0)
			sp := te.spec(store.UpstreamEntry{Name: "tresor"})
			// no row, a row whose prefix does not cover the upstream's, a name that is no tenant
			// credential: today's answer, alike
			for _, name := range []string{"tenant:nosuch", "tenant:elsewhere", "tenant:Enterest", "tenant:enterest:x", "tenant:", "bundle:" + te.repo.srv.URL} {
				bad := sp
				bad.Credential = name
				if _, err := te.up.Add(ctx, admin, "acme", bad); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "is not one this upstream may use") {
					t.Errorf("%s: %v", name, err)
				}
			}
			// a failed read is itself, never "not one this upstream may use"
			gone, cancel := context.WithCancel(ctx)
			cancel()
			named := sp
			named.Credential = "tenant:enterest"
			if _, err := te.up.CheckSource(gone, "acme", named, store.ChannelSigned); err == nil || errors.Is(err, store.ErrInvalid) {
				t.Fatalf("a failed read at the check: %v", err)
			}
			// public, the setting off: an upstream's write refuses the credential
			pub := named
			pub.Visibility = store.Public
			if _, err := te.up.Add(ctx, admin, "acme", pub); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "does not allow public releases") {
				t.Fatalf("a public upstream with a tenant credential, the setting off: %v", err)
			}
			u, err := te.up.Add(ctx, admin, "acme", named)
			if err != nil {
				t.Fatal(err)
			}
			if u.Credential != "tenant:enterest" || u.Visibility != store.Private {
				t.Fatalf("added: %+v", u)
			}
			if ev, err := te.st.LastEvent(ctx, u.TenantID, "upstream.add"); err != nil || !strings.Contains(ev.Data, `"credential":"tenant:enterest"`) {
				t.Fatalf("upstream.add: %+v %v", ev, err)
			}
			// a run: the token goes under the upstream's prefix; the release is private and its
			// provenance names the credential as the upstream does
			if r := te.sync(t, false); r.Counts[store.CellReleased] != 1 {
				t.Fatalf("a run: %+v\n%s", r, te.log.all())
			}
			if a := te.repo.authorizations(); len(a) == 0 || a[len(a)-1] != "Bearer T-sub" {
				t.Fatalf("Authorization: %q", a)
			}
			rel := te.releases(t, "tresor")[0].Release
			if rel.Visibility != store.Private || release.CredentialOf(rel) != "tenant:enterest" {
				t.Fatalf("the release: %+v", rel)
			}
			// the setting off: "make public" for the upstream and for the release are refused
			if _, err := te.up.Set(ctx, admin, "acme", "acme-repo", store.Public, "", 0); !errors.Is(err, store.ErrInvalid) {
				t.Fatalf("the upstream made public, the setting off: %v", err)
			}
			if _, err := te.rel.Apply(ctx, admin, "acme", "prod", "tresor", rel.ID, release.SetPublic, 0); err == nil {
				t.Fatal("the release made public, the setting off")
			}

			// the setting on (an own kista): all three allow it, as a configured credential with
			// allow_public does
			te.res.TenantPublic = true
			if _, err := te.rel.Apply(ctx, admin, "acme", "prod", "tresor", rel.ID, release.SetPublic, 0); err != nil {
				t.Fatalf("the release made public, the setting on: %v", err)
			}
			if _, err := te.up.Set(ctx, admin, "acme", "acme-repo", store.Public, "", 0); err != nil {
				t.Fatalf("the upstream made public, the setting on: %v", err)
			}
			te.version(t, 1)
			if r := te.sync(t, false); r.Counts[store.CellReleased] != 1 {
				t.Fatalf("a run: %+v", r)
			}
			newest := func() store.Release {
				t.Helper()
				for _, c := range te.releases(t, "tresor") {
					if c.State == store.ReleaseActive {
						return c.Release
					}
				}
				t.Fatal("no active release")
				return store.Release{}
			}
			if r := newest(); r.Visibility != store.Public || release.CredentialOf(r) != "tenant:enterest" {
				t.Fatalf("intake with the setting on: %+v", r)
			}
			// off again, the upstream still stored public: a run stores private whatever the upstream says
			te.res.TenantPublic = false
			te.version(t, 2)
			if r := te.sync(t, false); r.Counts[store.CellReleased] != 1 {
				t.Fatalf("a run: %+v", r)
			}
			if r := newest(); r.Visibility != store.Private {
				t.Fatalf("intake of an upstream stored public, the setting off: %+v", r)
			}
			// a credential change is checked by the same rule: a public upstream does not take a
			// tenant credential while the setting is off, and takes the configured one that allows it
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "open", 0); err != nil {
				t.Fatal(err)
			}
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "tenant:enterest", 0); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "does not allow public") {
				t.Fatalf("a public upstream took a tenant credential, the setting off: %v", err)
			}
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "tenant:nosuch", 0); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "is not one this upstream may use") {
				t.Fatalf("a change to no credential: %v", err)
			}
			te.res.TenantPublic = true
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "tenant:enterest", 0); err != nil {
				t.Fatalf("the setting on: %v", err)
			}
			if ev, err := te.st.LastEvent(ctx, u.TenantID, "upstream.change"); err != nil || !strings.Contains(ev.Data, `"value":"tenant:enterest"`) {
				t.Fatalf("upstream.change: %+v %v", ev, err)
			}

			// a credential an upstream names is not removed; cleared from the upstream, it is
			if err := te.creds.Remove(ctx, admin, "acme", "enterest", 0); !errors.Is(err, credential.ErrInUse) || !strings.Contains(err.Error(), "acme-repo") {
				t.Fatalf("a removal while the upstream names it: %v", err)
			}
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "", 0); err != nil {
				t.Fatal(err)
			}
			if err := te.creds.Remove(ctx, admin, "acme", "enterest", 0); err != nil {
				t.Fatal(err)
			}
			// with the setting on, the releases it brought keep the answer after it is removed
			if !te.rel.MayPublish("acme", "tenant:enterest") {
				t.Fatal("a removed credential's releases lost the setting's answer")
			}
		})
	}
}

// removingFetch removes the tenant's credential while the add reads the source's .well-known: after
// the add's first check of the credential, before its transaction.
type removingFetch struct {
	upstream.Fetcher
	remove func()
	once   sync.Once
}

func (f *removingFetch) Get(ctx context.Context, raw string) ([]byte, http.Header, error) {
	b, h, err := f.Fetcher.Get(ctx, raw)
	f.once.Do(f.remove)
	return b, h, err
}

// Spec 0049: the lock. An upstream's add checks its credential before its transaction; a removal
// that passes in between is seen by the check made again inside the locked transaction, so the
// upstream is not added, and a later credential of the name is not adopted by it.
func TestUpstreamAddRacesCredentialRemoval(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newTenantEnv(t, e)
			removed := false
			te.up.Fetch = &removingFetch{Fetcher: te.up.Fetch, remove: func() {
				if err := te.creds.Remove(ctx, admin, "acme", "enterest", 0); err != nil {
					t.Errorf("the removal between the check and the insert: %v", err)
				}
				removed = true
			}}
			sp := te.spec(store.UpstreamEntry{Name: "tresor"})
			sp.Credential = "tenant:enterest"
			_, err := te.up.Add(ctx, admin, "acme", sp)
			if !removed {
				t.Fatal("the removal did not run")
			}
			if !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "credential tenant:enterest is not one this upstream may use") {
				t.Fatalf("an add whose credential was removed meanwhile: %v", err)
			}
			if _, err := te.up.Get(ctx, admin, "acme", "acme-repo"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("the upstream was added: %v", err)
			}
			if n, _ := store.CountRaw(ctx, te.st, "events", "kind = 'upstream.add'"); n != 0 {
				t.Fatalf("%d upstream.add events", n)
			}
			// a credential of the same name made later belongs to no upstream
			te.credential(t, "enterest", "https://another.example/acme")
			if v, err := te.creds.Get(ctx, admin, "acme", "enterest"); err != nil || len(v.UsedBy) != 0 {
				t.Fatalf("the later credential: %+v %v", v, err)
			}
			// the bootstrap's check of an add makes the same check in its transaction
			if i, err := te.up.CheckAddAll(ctx, admin, "acme", []upstream.Spec{sp}); i != 0 || !errors.Is(err, store.ErrInvalid) {
				t.Fatalf("CheckAddAll with a credential that does not cover the prefix: %d %v", i, err)
			}
		})
	}
}

// Spec 0049: failures in use, by spec 0009's words with the outcome: a refused client fails the run
// with the class credential and records no cell; no token is the cell's failure. A tenant's mistake
// is a warning that names the tenant, never the operator's configuration error.
func TestTenantCredentialRunOutcomes(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newTenantEnv(t, e)
			te.version(t, 0)
			sp := te.spec(store.UpstreamEntry{Name: "tresor"})
			sp.Credential = "tenant:enterest"
			u, err := te.up.Add(ctx, admin, "acme", sp)
			if err != nil {
				t.Fatal(err)
			}
			if r := te.sync(t, false); r.Counts[store.CellReleased] != 1 {
				t.Fatalf("a run: %+v", r)
			}
			n := 0
			fails := func(fail func() (int, string, error)) upstream.Result {
				t.Helper()
				n++
				te.version(t, n)
				te.idp.set(fail)
				te.later()
				if _, err := te.up.Sync(ctx, admin, "acme", "acme-repo", false); err != nil {
					t.Fatal(err)
				}
				te.run.Once(ctx)
				up, _ := te.up.Get(ctx, admin, "acme", "acme-repo")
				var r upstream.Result
				mustJSON(t, up.LastRun, &r)
				return r
			}
			failsAgain := func() upstream.Result { return fails(te.idp.fail) }
			// client, clock and denied: the run fails, class credential, the outcome its reason, no cell
			for outcome, fail := range map[string]func() (int, string, error){
				"client": func() (int, string, error) { return 401, `{"error":"invalid_client"}`, nil },
				"clock":  func() (int, string, error) { return 401, `{"error":"invalid_client"}`, nil },
				"denied": func() (int, string, error) { return 403, `{"error":"access_denied"}`, nil },
			} {
				te.idp.mu.Lock()
				te.idp.date = nil
				if outcome == "clock" { // the endpoint's clock is two hours from this server's
					te.idp.date = func() time.Time { return te.now().Add(2 * time.Hour) }
				}
				te.idp.mu.Unlock()
				before := te.cell(t, "tresor")
				r := fails(fail)
				if r.Error != "the run failed: upstream.auth: the client is refused ("+outcome+")" {
					t.Fatalf("%s: the run: %+v", outcome, r)
				}
				if strings.Contains(r.Error, "kista's own client") || strings.Contains(r.Error, "configuration") {
					t.Fatalf("%s: a tenant's credential said as the operator's: %s", outcome, r.Error)
				}
				ev, err := te.st.LastEvent(ctx, u.TenantID, "upstream.run")
				if err != nil || !strings.Contains(ev.Data, `"error":"credential"`) {
					t.Fatalf("%s: upstream.run: %+v %v", outcome, ev, err)
				}
				if c := te.cell(t, "tresor"); c.Outcome != before.Outcome || !c.FetchedAt.Equal(before.FetchedAt) {
					t.Fatalf("%s: a cell was recorded: %+v", outcome, c)
				}
			}
			// no-token, unreachable, egress-host: the cell's failure, with the outcome
			for want, fail := range map[string]func() (int, string, error){
				"upstream.auth: no token (no-token)":    func() (int, string, error) { return 500, `oops`, nil },
				"upstream.auth: no token (unreachable)": func() (int, string, error) { return 0, ``, fmt.Errorf("%w: idp.example", egress.ErrConnect) },
				"egress-host: idp.example":              func() (int, string, error) { return 0, ``, &egress.HostError{Host: "idp.example"} },
			} {
				r := fails(fail)
				if r.Error != "" || r.Counts[store.CellFailed] != 1 {
					t.Fatalf("%s: the run: %+v", want, r)
				}
				if c := te.cell(t, "tresor"); c.Outcome != store.CellFailed || c.Detail != want {
					t.Fatalf("the cell: %+v, want %s", c, want)
				}
			}
			// key: the client key is gone from its source: no token, and nothing is posted
			mustRenameFile(t, filepath.Join(te.dir, "client.pem"), filepath.Join(te.dir, "elsewhere.pem"))
			posted := te.idp.n
			te.idp.set(nil)
			if r := failsAgain(); r.Error != "" || r.Counts[store.CellFailed] != 1 || te.idp.n != posted {
				t.Fatalf("a key gone from its source: %+v, %d requests", r, te.idp.n-posted)
			}
			if c := te.cell(t, "tresor"); c.Detail != "upstream.auth: no token (key)" {
				t.Fatalf("the cell: %+v", c)
			}
			mustRenameFile(t, filepath.Join(te.dir, "elsewhere.pem"), filepath.Join(te.dir, "client.pem"))

			// a failed read of the credential is itself: the cell fails with a fixed text, never "not
			// configured" and never the driver's words; the run goes on, as with any store error in a cell
			te.res.Tenants = &credential.Tenants{Store: closedStore(t), Post: te.idp, Keys: te.tc.Keys, Log: slog.New(slog.DiscardHandler)}
			if r := failsAgain(); r.Error != "" || r.Counts[store.CellFailed] != 1 {
				t.Fatalf("a failed read in a run: %+v", r)
			}
			if c := te.cell(t, "tresor"); c.Detail != "credential: the credential could not be read" {
				t.Fatalf("a failed read in a cell: %+v", c)
			}
			te.res.Tenants = te.tc
			// and so is a failed read of its client key's row: never "no token"
			whole := te.tc.Keys
			broken := *whole.(*keys.Service)
			broken.Store = closedStore(t)
			te.tc.Keys = &broken
			if r := failsAgain(); r.Counts[store.CellFailed] != 1 {
				t.Fatalf("a failed read of the key in a run: %+v", r)
			}
			if c := te.cell(t, "tresor"); c.Detail != "credential: the credential could not be read" {
				t.Fatalf("a failed read of the key in a cell: %+v", c)
			}
			te.tc.Keys = whole

			// whose it is: warnings that name the tenant; never an error, never "kista's own client"
			logged := te.log.all()
			if strings.Contains(logged, "ERROR") || strings.Contains(logged, "kista's own client") || strings.Contains(logged, "check the credential's configuration") {
				t.Fatalf("a tenant's mistake logged as the operator's:\n%s", logged)
			}
			if !strings.Contains(logged, "WARN upstream: a tenant's credential brought no token tenantacme") {
				t.Fatalf("no warning naming the tenant:\n%s", logged)
			}

			// a credential removed under the upstream (past the service): not configured, in today's words
			te.idp.set(nil)
			if err := store.ExecRaw(ctx, te.st, "DELETE FROM tenant_credentials WHERE name = 'enterest'"); err != nil {
				t.Fatal(err)
			}
			n++
			te.version(t, n)
			te.sync(t, false)
			if c := te.cell(t, "tresor"); c.Detail != "upstream.auth: the credential is not configured for this upstream" {
				t.Fatalf("a removed credential: %+v", c)
			}
		})
	}
}

// Spec 0049: the same outcomes on a lazy mirror's cell, the licence relay and usage forwarding.
func TestTenantCredentialLazyRelayUsage(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newTenantEnv(t, e)
			te.version(t, 0)
			sp := te.spec(store.UpstreamEntry{Name: "tresor"})
			sp.Credential, sp.FetchMode = "tenant:enterest", store.FetchLazy
			u, err := te.up.Add(ctx, admin, "acme", sp)
			if err != nil {
				t.Fatal(err)
			}
			var relayLog, usageLog strings.Builder
			lic := &licenses.Service{Store: te.st, Authz: authz.ServerAdmin{}, Enabled: true, Fetch: te.up.Fetch, Credentials: te.res,
				Interval: time.Hour, Log: slog.New(slog.NewTextHandler(&relayLog, nil))}
			fw := &usage.Forwarder{Store: te.st, Post: te.up.Fetch.(usage.Poster), Credentials: te.res, Holder: "test",
				Log: slog.New(slog.NewTextHandler(&usageLog, nil))}
			miss := release.Miss{TenantID: u.TenantID, UpstreamID: u.ID, DuckDBVersion: "v2.0.0", Platform: "linux_amd64", Name: "tresor",
				Principal: "user:alice", Lazy: true}
			for want, fail := range map[string]func() (int, string, error){
				"upstream.auth: the client is refused (client)": func() (int, string, error) { return 401, `{"error":"invalid_client"}`, nil },
				"upstream.auth: the client is refused (denied)": func() (int, string, error) { return 403, ``, nil },
				"upstream.auth: no token (no-token)":            func() (int, string, error) { return 200, `{}`, nil },
				"upstream.auth: no token (unreachable)":         func() (int, string, error) { return 0, ``, fmt.Errorf("%w: idp.example", egress.ErrConnect) },
				"egress-host: idp.example":                      func() (int, string, error) { return 0, ``, &egress.HostError{Host: "idp.example"} },
			} {
				te.idp.set(fail)
				// a lazy mirror's cell, at a first request
				te.later()
				if err := store.ExecRaw(ctx, te.st, "DELETE FROM upstream_cells WHERE upstream_id = ?", u.ID); err != nil {
					t.Fatal(err)
				}
				p := te.puller()
				p.Offer(miss)
				p.Drain(ctx)
				if c := te.cell(t, "tresor"); c.Outcome != store.CellFailed || c.Detail != want {
					t.Errorf("a lazy cell: %+v, want %s", c, want)
				}
				// the licence relay's result
				te.later()
				res, err := lic.RunUpstream(ctx, u.ID)
				if err != nil || res.Error != want {
					t.Errorf("the relay: %+v %v, want %s", res, err, want)
				}
				// usage forwarding: each day's reason
				te.later()
				fr, err := fw.Forward(ctx, u.ID)
				if err != nil || len(fr.Failed) != usage.ForwardDays || len(fr.Sent) != 0 {
					t.Fatalf("the forwarder: %+v %v", fr, err)
				}
				for _, f := range fr.Failed {
					if f.Reason != want {
						t.Errorf("a day's reason: %+v, want %s", f, want)
					}
				}
			}
			// a token the upstream refuses with a 401, old enough to be forgotten, and no new one: the
			// cell says the tenant credential's own words, with the outcome (a fetch at a request has
			// no pass before it that would meet the refusal first)
			fetchCell := func() store.UpstreamCell {
				t.Helper()
				if err := store.ExecRaw(ctx, te.st, "DELETE FROM upstream_cells WHERE upstream_id = ?", u.ID); err != nil {
					t.Fatal(err)
				}
				p := te.puller()
				p.Offer(miss)
				p.Drain(ctx)
				return te.cell(t, "tresor")
			}
			te.later()
			te.idp.set(nil)
			te.idp.token = "stale-1"
			if c := fetchCell(); c.Detail != "upstream.auth: the upstream answered 401" {
				t.Fatalf("a token the upstream refuses: %+v", c)
			}
			te.advance(31 * time.Second)
			te.idp.set(func() (int, string, error) { return 500, `oops`, nil })
			if c := fetchCell(); c.Outcome != store.CellFailed || c.Detail != "upstream.auth: no token (no-token)" {
				t.Fatalf("no token after a 401: %+v", c)
			}
			te.idp.token = "T-sub"

			for name, logged := range map[string]string{"the relay": relayLog.String(), "usage": usageLog.String(), "the run": te.log.all()} {
				if strings.Contains(logged, "ERROR") || strings.Contains(logged, "kista's own client") {
					t.Errorf("%s logged a tenant's mistake as the operator's:\n%s", name, logged)
				}
			}
			if !strings.Contains(relayLog.String(), "level=WARN") || !strings.Contains(relayLog.String(), "tenant=acme") ||
				!strings.Contains(usageLog.String(), "level=WARN") || !strings.Contains(usageLog.String(), "tenant=acme") {
				t.Fatalf("no warning: the relay\n%s\nusage\n%s", relayLog.String(), usageLog.String())
			}

			// a failed read is itself: the relay's run fails with it, the forwarder sends and records no day
			te.res.Tenants = &credential.Tenants{Store: closedStore(t), Post: te.idp, Keys: te.tc.Keys}
			res, err := lic.RunUpstream(ctx, u.ID)
			if err != nil || res.Error != "credential: the credential could not be read" {
				t.Fatalf("the relay with a failed read: %+v %v", res, err)
			}
			if fr, err := fw.Forward(ctx, u.ID); err == nil || len(fr.Failed) != 0 {
				t.Fatalf("the forwarder with a failed read: %+v %v", fr, err)
			}
			te.res.Tenants = te.tc

			// and with the endpoint answering: the relay asks the source with the token, usage is sent
			te.idp.set(nil)
			te.later()
			if res, err := lic.RunUpstream(ctx, u.ID); err != nil || strings.Contains(res.Error, "upstream.auth") {
				t.Fatalf("the relay with a token: %+v %v", res, err)
			}
			if a := te.repo.authorizations(); len(a) == 0 || a[len(a)-1] != "Bearer T-sub" {
				t.Fatalf("the relay's Authorization: %q", a)
			}
		})
	}
}

// closedStore is a store that is closed: every read of it fails. It is a database of its own, so
// the engine's is left as it is.
func closedStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	return s
}

func mustRenameFile(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// removingDownload removes the tenant's credential row when the first cell's file is downloaded:
// after the run resolved its credential, before its next cell.
type removingDownload struct {
	upstream.Fetcher
	remove func()
	once   sync.Once
}

func (f *removingDownload) Download(ctx context.Context, raw string, o egress.DownloadOptions, w io.Writer) (egress.Download, error) {
	if strings.HasSuffix(raw, ".duckdb_extension.gz") {
		f.once.Do(f.remove)
	}
	return f.Fetcher.Download(ctx, raw, o, w)
}

// Spec 0049: a run resolves its credential once for its cells: a row that goes while the run is at
// its first cell does not fail the cells after it. And a failure that every cell of a run is given
// back is logged once for the run, not once a cell.
func TestTenantCredentialResolvedOncePerRun(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newTenantEnv(t, e)
			te.up.Config.Concurrency, te.up.Config.PerHost = 1, 1
			names := []string{"aaa", "bbb", "ccc", "ddd", "eee", "fff"}
			var entries []store.UpstreamEntry
			for i, n := range names {
				te.repo.put("v2.0.0", "linux_amd64", n, signed(t, te.key, cpp("1.0", "v2.0.0"), 10+i, n+"_duckdb_cpp_init"))
				entries = append(entries, store.UpstreamEntry{Name: n})
			}
			sp := te.spec(entries...)
			sp.Credential = "tenant:enterest"
			if _, err := te.up.Add(ctx, admin, "acme", sp); err != nil {
				t.Fatal(err)
			}
			inner := te.up.Fetch
			te.up.Fetch = &removingDownload{Fetcher: inner, remove: func() {
				if err := store.ExecRaw(ctx, te.st, "DELETE FROM tenant_credentials WHERE name = 'enterest'"); err != nil {
					t.Error(err)
				}
			}}
			if r := te.sync(t, false); r.Counts[store.CellReleased] != len(names) {
				t.Fatalf("a run whose credential's row went after its first cell: %+v", r)
			}
			// the next run resolves anew, and finds none
			te.repo.put("v2.0.0", "linux_amd64", "aaa", signed(t, te.key, cpp("1.1", "v2.0.0"), 30, "aaa_duckdb_cpp_init"))
			te.sync(t, false)
			if c := te.cell(t, "aaa"); c.Detail != "upstream.auth: the credential is not configured for this upstream" {
				t.Fatalf("the next run: %+v", c)
			}

			// every cell given back one failure: one warning for the run
			te.up.Fetch = inner
			te.credential(t, "enterest", te.repo.srv.URL)
			te.later()
			te.idp.set(func() (int, string, error) { return 500, `oops`, nil })
			for i, n := range names {
				te.repo.put("v2.0.0", "linux_amd64", n, signed(t, te.key, cpp("1.2", "v2.0.0"), 40+i, n+"_duckdb_cpp_init"))
			}
			before := strings.Count(te.log.all(), "a tenant's credential brought no token")
			if r := te.sync(t, false); r.Counts[store.CellFailed] != len(names) {
				t.Fatalf("a run without a token: %+v", r)
			}
			if n := strings.Count(te.log.all(), "a tenant's credential brought no token") - before; n < 1 || n > 2 { // the cells', and at most a pass's
				t.Fatalf("%d warnings for %d cells of one run:\n%s", n, len(names), te.log.all())
			}
			if te.idp.n < 1 {
				t.Fatal("no token request")
			}
		})
	}
}

// Spec 0049: the names pass and the revocations pass of a run (a mirror of a kista) say a tenant
// credential's failure in its own words, never as "kista's own client"; with a token they read the
// source with it.
func TestTenantCredentialRunPasses(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newTenantEnv(t, e)
			te.kista()
			te.repo.mu.Lock()
			te.repo.names = []string{"tresor"}
			te.repo.mu.Unlock()
			te.version(t, 0)
			sp := te.spec(store.UpstreamEntry{Name: "*"})
			sp.Credential, sp.Revocations = "tenant:enterest", true
			u, err := te.up.Add(ctx, admin, "acme", sp)
			if err != nil || !u.RemoteKista || !u.Revocations {
				t.Fatalf("a mirror of a kista with a tenant credential: %+v %v", u, err)
			}
			if r := te.sync(t, false); r.Counts[store.CellReleased] != 1 || len(r.Problems) != 0 {
				t.Fatalf("a run: %+v", r)
			}
			problems := func(fail func() (int, string, error)) map[string]string {
				t.Helper()
				te.idp.set(fail)
				te.later()
				if _, err := te.up.Sync(ctx, admin, "acme", "acme-repo", false); err != nil {
					t.Fatal(err)
				}
				te.run.Once(ctx)
				up, _ := te.up.Get(ctx, admin, "acme", "acme-repo")
				var r upstream.Result
				mustJSON(t, up.LastRun, &r)
				out := map[string]string{}
				for _, p := range r.Problems {
					out[p.Outcome] = p.Detail
				}
				if strings.Contains(up.LastRun, "kista's own client") || strings.Contains(up.LastRun, "configuration") {
					t.Fatalf("a tenant's credential said as the operator's: %s", up.LastRun)
				}
				return out
			}
			got := problems(func() (int, string, error) { return 401, `{"error":"invalid_client"}`, nil })
			for _, pass := range []string{"names", "revocations"} {
				if got[pass] != "upstream.auth: the client is refused (client)" {
					t.Errorf("the %s pass with a refused client: %q (%v)", pass, got[pass], got)
				}
			}
			got = problems(func() (int, string, error) { return 500, ``, nil })
			if got["names"] != "upstream.auth: no token (no-token)" || !strings.Contains(got["revocations"], "upstream.auth: no token (no-token)") {
				t.Errorf("the passes without a token: %v", got)
			}
		})
	}
}
