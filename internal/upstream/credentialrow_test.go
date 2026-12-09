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
)

// tenantIDP is a fake token endpoint behind the tenants' egress poster, which the credential rows
// post through: it answers a token, or what fail says.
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

// rowEnv is privateEnv with the one resolver over the file's entries and the server's credential
// rows (spec 0053 phase 5b-4): the server's client key opened, the row "enterest" at the
// repository's prefix.
type rowEnv struct {
	*env
	res   *credential.Resolver
	rows  *credential.Rows
	creds *credential.Service
	idp   *tenantIDP
	log   *levelLog
	mu    sync.Mutex
	clock time.Time
}

func (te *rowEnv) now() time.Time {
	te.mu.Lock()
	defer te.mu.Unlock()
	return te.clock
}

// later moves the token sources' clock past a back-off and a cached token.
func (te *rowEnv) later() {
	te.mu.Lock()
	defer te.mu.Unlock()
	te.clock = te.clock.Add(time.Hour)
}

func (te *rowEnv) advance(d time.Duration) {
	te.mu.Lock()
	defer te.mu.Unlock()
	te.clock = te.clock.Add(d)
}

func newRowEnv(t *testing.T, e storetest.Engine) *rowEnv {
	t.Helper()
	en, _ := privateEnv(t, e)
	te := &rowEnv{env: en, idp: &tenantIDP{token: "T-sub"}, log: &levelLog{}, clock: time.Now()}
	en.repo.token = "T-sub"
	ks := &keys.Service{Store: en.st, Signers: keysource.NewRegistry(signer.Resolver{FileDir: en.dir, AllowFile: true}), Authz: authz.ServerAdmin{}}
	if err := signer.GenerateKeyFile(filepath.Join(en.dir, "client.pem")); err != nil {
		t.Fatal(err)
	}
	ks.Client = keys.NewServerClientKey("file:client.pem")
	if _, err := ks.OpenClientKey(ctx); err != nil {
		t.Fatal(err)
	}
	te.rows = &credential.Rows{Store: en.st, Post: te.idp, Keys: ks, Now: te.now, Log: slog.New(slog.DiscardHandler)}
	te.res = &credential.Resolver{Configured: en.up.Credentials.Configured, Rows: te.rows}
	te.creds = &credential.Service{Store: en.st, Authz: authz.ServerAdmin{}, Configured: te.res.Configured,
		ClientKey: ks.ClientKeyConfigured, Rows: te.rows}
	en.up.Credentials, en.rel.MayPublish, en.up.Log = te.res, te.res.MayPublish, te.log
	te.credential(t, "enterest", en.repo.srv.URL, false)
	return te
}

func rowSpec(name, prefix string, public bool) credential.Spec {
	return credential.Spec{Name: name, TokenURL: "https://idp.example/oauth2/token", ClientID: "client-1", Prefix: prefix, AllowPublic: public}
}

func (te *rowEnv) credential(t *testing.T, name, prefix string, public bool) {
	t.Helper()
	if _, err := te.creds.Add(ctx, admin, rowSpec(name, prefix, public)); err != nil {
		t.Fatal(err)
	}
}

// public sets the row enterest's allow_public.
func (te *rowEnv) public(t *testing.T, public bool) {
	t.Helper()
	if _, err := te.creds.Put(ctx, admin, rowSpec("enterest", te.repo.srv.URL, public), 0); err != nil {
		t.Fatal(err)
	}
}

func (te *rowEnv) version(t *testing.T, n int) {
	t.Helper()
	te.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, te.key, cpp(fmt.Sprintf("1.%d", n), "v2.0.0"), n+1, "tresor_duckdb_cpp_init"))
}

// Spec 0053 phase 5b-4: an upstream names a credential row by its bare name: which names resolve,
// what the run sends and records, and the one rule for public at its places, by the row's own
// allow_public.
func TestCredentialRowUpstream(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newRowEnv(t, e)
			te.credential(t, "faraway", "https://faraway.example/acme", false)
			te.version(t, 0)
			sp := te.spec(store.UpstreamEntry{Name: "tresor"})
			// no row, a row whose prefix does not cover the upstream's, a name no row or entry has (the
			// old tenant:<name> form among them): today's answer, alike
			for _, name := range []string{"nosuch", "faraway", "Enterest", store.SourceTenantPrefix + "enterest", "enterest:x", "bundle:" + te.repo.srv.URL} {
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
			named.Credential = "enterest"
			if _, err := te.up.CheckSource(gone, "acme", named); err == nil || errors.Is(err, store.ErrInvalid) {
				t.Fatalf("a failed read at the check: %v", err)
			}
			// public, the row's allow_public off: an upstream's write refuses the credential
			pub := named
			pub.Visibility = store.Public
			if _, err := te.up.Add(ctx, admin, "acme", pub); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "does not allow public releases") {
				t.Fatalf("a public upstream with a row that does not allow public: %v", err)
			}
			u, err := te.up.Add(ctx, admin, "acme", named)
			if err != nil {
				t.Fatal(err)
			}
			if u.Credential != "enterest" || u.Visibility != store.Private {
				t.Fatalf("added: %+v", u)
			}
			if ev, err := te.st.LastEvent(ctx, u.TenantID, "upstream.add"); err != nil || !strings.Contains(ev.Data, `"credential":"enterest"`) {
				t.Fatalf("upstream.add: %+v %v", ev, err)
			}
			// a run: the token goes under the upstream's prefix; the release is private and its
			// provenance names the credential as the upstream does
			if r := te.sync(t, false); r.Counts[store.CellLanded] != 1 {
				t.Fatalf("a run: %+v\n%s", r, te.log.all())
			}
			if a := te.repo.authorizations(); len(a) == 0 || a[len(a)-1] != "Bearer T-sub" {
				t.Fatalf("Authorization: %q", a)
			}
			rel := te.releases(t, "tresor")[0].Release
			if rel.Visibility != store.Private || release.CredentialOf(rel) != "enterest" {
				t.Fatalf("the release: %+v", rel)
			}
			// allow_public off: "make public" for the upstream and for the release are refused
			if _, err := te.up.Set(ctx, admin, "acme", "acme-repo", store.Public, "", 0); !errors.Is(err, store.ErrInvalid) {
				t.Fatalf("the upstream made public, allow_public off: %v", err)
			}
			if _, err := te.rel.Apply(ctx, admin, "acme", "prod", "tresor", rel.ID, release.SetPublic, 0); err == nil {
				t.Fatal("the release made public, allow_public off")
			}

			// allow_public on, no restart: each place allows it, as a file entry with allow_public does;
			// the release once the upstream is public (spec 0053: a mirror's build is as its upstream is
			// now, the credential's leave a ceiling)
			te.public(t, true)
			if _, err := te.rel.Apply(ctx, admin, "acme", "prod", "tresor", rel.ID, release.SetPublic, 0); !errors.Is(err, release.ErrState) {
				t.Fatalf("the release made public, allow_public on, the upstream private: %v", err)
			}
			if _, err := te.up.Set(ctx, admin, "acme", "acme-repo", store.Public, "", 0); err != nil {
				t.Fatalf("the upstream made public, allow_public on: %v", err)
			}
			if _, err := te.rel.Apply(ctx, admin, "acme", "prod", "tresor", rel.ID, release.SetPublic, 0); err != nil {
				t.Fatalf("the release made public, allow_public on: %v", err)
			}
			te.version(t, 1)
			if r := te.sync(t, false); r.Counts[store.CellLanded] != 1 {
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
			if r := newest(); r.Visibility != store.Public || release.CredentialOf(r) != "enterest" {
				t.Fatalf("intake with allow_public on: %+v", r)
			}
			// off again, the upstream still stored public: a run stores private whatever the upstream says
			te.public(t, false)
			te.version(t, 2)
			if r := te.sync(t, false); r.Counts[store.CellLanded] != 1 {
				t.Fatalf("a run: %+v", r)
			}
			if r := newest(); r.Visibility != store.Private {
				t.Fatalf("intake of an upstream stored public, allow_public off: %+v", r)
			}
			// a credential change is checked by the same rule: a public upstream does not take a row
			// whose allow_public is off, and takes the file entry that allows it
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "open", 0); err != nil {
				t.Fatal(err)
			}
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "enterest", 0); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "does not allow public") {
				t.Fatalf("a public upstream took a row that does not allow public: %v", err)
			}
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "nosuch", 0); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "is not one this upstream may use") {
				t.Fatalf("a change to no credential: %v", err)
			}
			te.public(t, true)
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "enterest", 0); err != nil {
				t.Fatalf("allow_public on: %v", err)
			}
			if ev, err := te.st.LastEvent(ctx, u.TenantID, "upstream.change"); err != nil || !strings.Contains(ev.Data, `"value":"enterest"`) {
				t.Fatalf("upstream.change: %+v %v", ev, err)
			}

			// a row an upstream names is not removed; cleared from the upstream, it is
			if err := te.creds.Remove(ctx, admin, "enterest", 0); !errors.Is(err, credential.ErrInUse) || !strings.Contains(err.Error(), "acme/acme-repo") {
				t.Fatalf("a removal while the upstream names it: %v", err)
			}
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "", 0); err != nil {
				t.Fatal(err)
			}
			if err := te.creds.Remove(ctx, admin, "enterest", 0); err != nil {
				t.Fatal(err)
			}
			// the row's own allow_public decides, read now: a removed row's releases may no longer be
			// made public (fail closed), as a removed file entry's
			if te.rel.MayPublish(ctx, nil, "acme", "enterest", time.Time{}) {
				t.Fatal("a removed row's releases may still be made public")
			}

			// added again, allow_public on (a prefix change is a removal and an add): another credential
			// of the name, which brought nothing of what arrived before it. Making an earlier build's
			// release public is refused, saying so, and a rule places an earlier build private; a build
			// that arrives after it is public (coordinator's post-PR review of 5b-4)
			stranded := newest()
			if stranded.Visibility != store.Private {
				t.Fatalf("the release before the removal: %+v", stranded)
			}
			time.Sleep(10 * time.Millisecond) // the row strictly after the builds, at any engine's precision
			te.credential(t, "enterest", te.repo.srv.URL, true)
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "enterest", 0); err != nil {
				t.Fatalf("the row named again: %v", err)
			}
			_, err = te.rel.Apply(ctx, admin, "acme", "prod", "tresor", stranded.ID, release.SetPublic, 0)
			if !errors.Is(err, release.ErrState) || !strings.Contains(err.Error(), "before its row was made: a row made after the build arrived allows nothing of it") {
				t.Fatalf("an earlier build's release made public through the row added again: %v", err)
			}
			if _, err := te.rel.SetFollow(ctx, admin, "acme", "other", "upstream:acme-repo", store.RuleAuto); err != nil {
				t.Fatal(err)
			}
			(&release.Placer{Service: te.rel, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, true)
			if rs := te.releasesIn(t, "other", "tresor"); len(rs) != 1 || rs[0].BuildID != stranded.BuildID || rs[0].Visibility != store.Private ||
				!strings.Contains(rs[0].Provenance, `"placed":"auto"`) {
				t.Fatalf("an earlier build placed by a rule through the row added again: %+v", rs)
			}
			te.version(t, 3)
			if r := te.sync(t, false); r.Counts[store.CellLanded] != 1 {
				t.Fatalf("a run: %+v", r)
			}
			if r := newest(); r.Visibility != store.Public || r.BuildID == stranded.BuildID {
				t.Fatalf("a build that arrived after the row added again: %+v", r)
			}
		})
	}
}

// rowRoles is an authorizer with the OS actor and a server administrator allowed everything, and
// acme's administrator ("acme-admin") everything on acme but nothing of the server.
type rowRoles struct{}

func (rowRoles) Allow(_ context.Context, a authz.Actor, _ authz.Verb, r authz.Resource) error {
	switch {
	case a.Kind == authz.ActorOS || a.Kind == authz.ActorServer:
		return nil
	case a.Kind == authz.ActorPrincipal && a.ID == "acme-admin" && r != authz.Server && r.Tenant == "acme":
		return nil
	}
	return authz.ErrDenied
}

// Spec 0053 phase 5b-4, the interim until 5b-6: a tenant administrator's upstream names a file
// entry its tenants allow, as before, and a credential row only on a server administrator's request.
// To the tenant's administrator a row answers as an unknown name does, before any read, so no
// tenant learns the rows' names or their allow_public; every other change of an upstream naming a
// row stays its own.
func TestCredentialRowInterim(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newRowEnv(t, e)
			te.up.Authz = rowRoles{}
			tenantAdmin := authz.Actor{Kind: authz.ActorPrincipal, ID: "acme-admin"}
			serverAdmin := authz.Actor{Kind: authz.ActorServer, ID: "ops"}
			te.version(t, 0)
			sp := te.spec(store.UpstreamEntry{Name: "tresor"})

			// a tenant's administrator: a row is refused as an unknown name is, public or not
			refusal := func(err error) string {
				t.Helper()
				if !errors.Is(err, store.ErrInvalid) {
					t.Fatalf("not refused: %v", err)
				}
				return strings.ReplaceAll(err.Error(), "nosuch", "X")
			}
			unknown := sp
			unknown.Credential = "nosuch"
			_, err := te.up.Add(ctx, tenantAdmin, "acme", unknown)
			want := refusal(err)
			for _, vis := range []string{store.Private, store.Public} {
				row := sp
				row.Credential, row.Visibility = "enterest", vis
				_, err := te.up.Add(ctx, tenantAdmin, "acme", row)
				if got := strings.ReplaceAll(refusal(err), "enterest", "X"); got != want {
					t.Fatalf("a %s upstream naming a row: %q, an unknown name: %q", vis, got, want)
				}
			}
			if i, err := te.up.CheckAddAll(ctx, tenantAdmin, "acme", []upstream.Spec{func() upstream.Spec { r := sp; r.Credential = "enterest"; return r }()}); i != 0 ||
				!errors.Is(err, store.ErrInvalid) {
				t.Fatalf("the bootstrap's check, a tenant's administrator naming a row: %d %v", i, err)
			}
			if _, err := te.up.Get(ctx, admin, "acme", "acme-repo"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("an upstream was added: %v", err)
			}
			// a file entry its tenants allow, as before; one of other tenants is not
			other := sp
			other.Credential = "beta-only"
			if _, err := te.up.Add(ctx, tenantAdmin, "acme", other); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "is not one this upstream may use") {
				t.Fatalf("a file entry of another tenant: %v", err)
			}
			entry := sp
			entry.Credential = "sub"
			u, err := te.up.Add(ctx, tenantAdmin, "acme", entry)
			if err != nil || u.Credential != "sub" {
				t.Fatalf("a file entry that lists the tenant: %+v %v", u, err)
			}
			// a credential change: a row refused to the tenant's administrator, a server
			// administrator's request names it
			if _, err := te.up.SetCredential(ctx, tenantAdmin, "acme", "acme-repo", "enterest", 0); !errors.Is(err, store.ErrInvalid) ||
				!strings.Contains(err.Error(), "credential enterest is not one this upstream may use") {
				t.Fatalf("a tenant's administrator naming a row: %v", err)
			}
			// one who may not administer the tenant learns nothing more
			if _, err := te.up.SetCredential(ctx, authz.Actor{Kind: authz.ActorPrincipal, ID: "stranger"}, "acme", "acme-repo", "enterest", 0); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("a stranger naming a row: %v", err)
			}
			if got, _ := te.up.Get(ctx, admin, "acme", "acme-repo"); got.Credential != "sub" {
				t.Fatalf("the refused change changed the upstream: %+v", got)
			}
			if _, err := te.up.SetCredential(ctx, serverAdmin, "acme", "acme-repo", "enterest", 0); err != nil {
				t.Fatalf("a server administrator naming a row: %v", err)
			}
			// the upstream naming the row stays its tenant's to run, pause and clear
			if r := te.sync(t, false); r.Counts[store.CellLanded] != 1 {
				t.Fatalf("a run with the row a server administrator named: %+v", r)
			}
			if _, err := te.up.Set(ctx, tenantAdmin, "acme", "acme-repo", "", store.UpstreamPaused, 0); err != nil {
				t.Fatalf("the tenant's administrator pauses it: %v", err)
			}
			if _, err := te.up.SetCredential(ctx, tenantAdmin, "acme", "acme-repo", "", 0); err != nil {
				t.Fatalf("the tenant's administrator clears it: %v", err)
			}
			// an add naming a row: the OS actor's (the CLI, the bootstrap) and a server administrator's
			for i, a := range []authz.Actor{admin, serverAdmin} {
				row := sp
				row.Name, row.Credential = fmt.Sprintf("row-%d", i), "enterest"
				if _, err := te.up.Add(ctx, a, "acme", row); err != nil {
					t.Fatalf("%s naming a row: %v", a, err)
				}
			}
			if v, err := te.creds.Get(ctx, admin, "enterest"); err != nil || len(v.UsedBy) != 2 ||
				v.UsedBy[0].Tenant+"/"+v.UsedBy[0].Upstream != "acme/row-0" || v.UsedBy[1].Tenant+"/"+v.UsedBy[1].Upstream != "acme/row-1" {
				t.Fatalf("the upstreams naming the row: %+v %v", v.UsedBy, err)
			}
		})
	}
}

// removingFetch removes the credential row while the add reads the source's .well-known: after the
// add's first check of the credential, before its transaction.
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

// Spec 0049 and spec 0053 phase 5b-4: the lock. An upstream's add checks its credential row before
// its transaction; a removal that passes in between is seen by the check made again inside the
// transaction, under the rows' lock a removal takes, so the upstream is not added, and a later row
// of the name is not adopted by it.
func TestUpstreamAddRacesCredentialRemoval(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newRowEnv(t, e)
			removed := false
			te.up.Fetch = &removingFetch{Fetcher: te.up.Fetch, remove: func() {
				if err := te.creds.Remove(ctx, admin, "enterest", 0); err != nil {
					t.Errorf("the removal between the check and the insert: %v", err)
				}
				removed = true
			}}
			sp := te.spec(store.UpstreamEntry{Name: "tresor"})
			sp.Credential = "enterest"
			_, err := te.up.Add(ctx, admin, "acme", sp)
			if !removed {
				t.Fatal("the removal did not run")
			}
			if !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "credential enterest is not one this upstream may use") {
				t.Fatalf("an add whose credential was removed meanwhile: %v", err)
			}
			if _, err := te.up.Get(ctx, admin, "acme", "acme-repo"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("the upstream was added: %v", err)
			}
			if n, _ := store.CountRaw(ctx, te.st, "events", "kind = 'upstream.add'"); n != 0 {
				t.Fatalf("%d upstream.add events", n)
			}
			// a row of the same name made later belongs to no upstream
			te.credential(t, "enterest", "https://another.example/acme", false)
			if v, err := te.creds.Get(ctx, admin, "enterest"); err != nil || len(v.UsedBy) != 0 {
				t.Fatalf("the later credential: %+v %v", v, err)
			}
			// the bootstrap's check of an add makes the same check in its transaction
			if i, err := te.up.CheckAddAll(ctx, admin, "acme", []upstream.Spec{sp}); i != 0 || !errors.Is(err, store.ErrInvalid) {
				t.Fatalf("CheckAddAll with a credential that does not cover the prefix: %d %v", i, err)
			}
		})
	}
}

// Spec 0049: a credential row's failures in use, by spec 0009's words with the outcome: a refused
// client fails the run with the class credential and records no cell; no token is the cell's
// failure. Each is a warning, once a run, that names the tenant whose upstream ran, in the row's own
// words, never the file entries' "kista's own client".
func TestCredentialRowRunOutcomes(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newRowEnv(t, e)
			te.version(t, 0)
			sp := te.specOne(store.UpstreamEntry{Name: "tresor"})
			sp.Credential = "enterest"
			u, err := te.up.Add(ctx, admin, "acme", sp)
			if err != nil {
				t.Fatal(err)
			}
			if r := te.sync(t, false); r.Counts[store.CellLanded] != 1 {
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
					t.Fatalf("%s: a row's failure said as a file entry's: %s", outcome, r.Error)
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
			// key: the server's client key is gone from its source: no token, and nothing is posted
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
			te.res.Rows = &credential.Rows{Store: closedStore(t), Post: te.idp, Keys: te.rows.Keys, Log: slog.New(slog.DiscardHandler)}
			if r := failsAgain(); r.Error != "" || r.Counts[store.CellFailed] != 1 {
				t.Fatalf("a failed read in a run: %+v", r)
			}
			if c := te.cell(t, "tresor"); c.Detail != "credential: the credential could not be read" {
				t.Fatalf("a failed read in a cell: %+v", c)
			}
			te.res.Rows = te.rows

			// the server has no client key (upstreams.client_key left out since the row was written):
			// no token, the outcome key, and nothing is posted
			ks := te.rows.Keys.(*keys.Service)
			opened := ks.Client
			ks.Client = nil
			posted = te.idp.n
			if r := failsAgain(); r.Error != "" || r.Counts[store.CellFailed] != 1 || te.idp.n != posted {
				t.Fatalf("no client key: %+v, %d requests", r, te.idp.n-posted)
			}
			if c := te.cell(t, "tresor"); c.Detail != "upstream.auth: no token (key)" {
				t.Fatalf("no client key, the cell: %+v", c)
			}
			ks.Client = opened

			// the words, with the tenant and the outcome (coordinator's review of 5b-4): a refused client
			// (client, clock, denied) is the configuration's, an error as a file entry's is; any other
			// outcome a warning; never the file entries' own words
			logged := te.log.all()
			for _, line := range strings.Split(logged, "\n") {
				refused := strings.Contains(line, "outcomeclient") || strings.Contains(line, "outcomeclock") || strings.Contains(line, "outcomedenied")
				if strings.Contains(line, "credentialenterest") && strings.Contains(line, "outcome") &&
					refused != strings.HasPrefix(line, "ERROR upstream: the identity provider refuses kista's own client; check the credential row") {
					t.Errorf("a row's outcome at the wrong level or in the wrong words: %s", line)
				}
			}
			if strings.Contains(logged, "check the credential's configuration") {
				t.Fatalf("a row's failure logged in a file entry's words:\n%s", logged)
			}
			if !strings.Contains(logged, "WARN upstream: a credential row brought no token tenantacme") ||
				!strings.Contains(logged, "ERROR upstream: the identity provider refuses kista's own client; check the credential row tenantacme") {
				t.Fatalf("no warning and no error naming the tenant:\n%s", logged)
			}

			// a credential removed under the upstream (past the service): not configured, in today's words
			te.idp.set(nil)
			if err := store.ExecRaw(ctx, te.st, "DELETE FROM credentials WHERE name = 'enterest'"); err != nil {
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

// Spec 0049: a credential row's outcomes on a lazy mirror's cell and the licence relay.
func TestCredentialRowLazyRelay(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newRowEnv(t, e)
			te.version(t, 0)
			sp := te.spec(store.UpstreamEntry{Name: "tresor"})
			sp.Credential, sp.FetchMode = "enterest", store.FetchLazy
			u, err := te.up.Add(ctx, admin, "acme", sp)
			if err != nil {
				t.Fatal(err)
			}
			var relayLog strings.Builder
			lic := &licenses.Service{Store: te.st, Authz: authz.ServerAdmin{}, Enabled: true, Fetch: te.up.Fetch, Credentials: te.res,
				Interval: time.Hour, Log: slog.New(slog.NewTextHandler(&relayLog, nil))}
			miss := release.Miss{TenantID: u.TenantID, UpstreamID: u.ID, ChannelID: te.chID(t, "prod"), DuckDBVersion: "v2.0.0", Platform: "linux_amd64", Name: "tresor",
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
			}
			// a token the upstream refuses with a 401, old enough to be forgotten, and no new one: the
			// cell says the row's own words, with the outcome (a fetch at a request has no pass before it
			// that would meet the refusal first)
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
			// a refused client after a 401 is said as one before a download is (coordinator's post-PR
			// review of 5b-4): the run's ERROR line, the cell in the row's words
			te.advance(31 * time.Second)
			te.idp.set(nil)
			if c := fetchCell(); c.Detail != "upstream.auth: the upstream answered 401" {
				t.Fatalf("a token the upstream refuses: %+v", c)
			}
			te.advance(31 * time.Second)
			te.idp.set(func() (int, string, error) { return 401, `{"error":"invalid_client"}`, nil })
			before := len(te.log.all())
			if c := fetchCell(); c.Outcome != store.CellFailed || c.Detail != "upstream.auth: the client is refused (client)" {
				t.Fatalf("a refused client after a 401: %+v", c)
			}
			if logged := te.log.all()[before:]; !strings.Contains(logged,
				"ERROR upstream: the identity provider refuses kista's own client; check the credential row tenantacme") {
				t.Fatalf("no ERROR line for a client refused after a 401:\n%s", logged)
			}
			te.idp.token = "T-sub"

			for name, logged := range map[string]string{"the relay": relayLog.String(), "the run": te.log.all()} {
				if strings.Contains(logged, "check the credential's configuration") {
					t.Errorf("%s logged a row's failure in a file entry's words:\n%s", name, logged)
				}
			}
			if !strings.Contains(relayLog.String(), "level=WARN") || !strings.Contains(relayLog.String(), "tenant=acme") {
				t.Fatalf("no warning: the relay\n%s", relayLog.String())
			}

			// a failed read is itself: the relay's run fails with it
			te.res.Rows = &credential.Rows{Store: closedStore(t), Post: te.idp, Keys: te.rows.Keys, Log: slog.New(slog.DiscardHandler)}
			res, err := lic.RunUpstream(ctx, u.ID)
			if err != nil || res.Error != "credential: the credential could not be read" {
				t.Fatalf("the relay with a failed read: %+v %v", res, err)
			}
			te.res.Rows = te.rows
			// and the row read again for a new token after a 401, the resolve's read not failed: the same
			// words, not "no token" (coordinator's post-PR review of 5b-4)
			te.later()
			te.idp.set(nil)
			te.idp.token = "stale-3"
			if res, err = lic.RunUpstream(ctx, u.ID); err != nil || !strings.Contains(res.Error, "401") { // the token kept: too young
				t.Fatalf("the relay with a token refused: %+v %v", res, err)
			}
			te.advance(31 * time.Second) // old enough now to be forgotten at the 401
			real := te.rows.Store
			lic.Fetch = closeOn401{lic.Fetch, func() { te.rows.Store = closedStore(t) }} // and its row cannot be read again
			res, err = lic.RunUpstream(ctx, u.ID)
			te.rows.Store, lic.Fetch = real, te.up.Fetch
			if err != nil || res.Error != "credential: the credential could not be read" {
				t.Fatalf("the relay with a failed read again: %+v %v", res, err)
			}
			te.idp.token = "T-sub"

			// and with the endpoint answering: the relay asks the source with the token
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

// closeOn401 is a relay's fetcher that calls then at a 401, before it answers it.
type closeOn401 struct {
	licenses.Fetcher
	then func()
}

func (c closeOn401) Download(ctx context.Context, raw string, o egress.DownloadOptions, w io.Writer) (egress.Download, error) {
	d, err := c.Fetcher.Download(ctx, raw, o, w)
	if ae := (*egress.AuthError)(nil); errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
		c.then()
	}
	return d, err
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

// removingDownload removes the credential row when the first cell's file is downloaded:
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
func TestCredentialRowResolvedOncePerRun(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newRowEnv(t, e)
			te.up.Config.Concurrency, te.up.Config.PerHost = 1, 1
			names := []string{"aaa", "bbb", "ccc", "ddd", "eee", "fff"}
			var entries []store.UpstreamEntry
			for i, n := range names {
				te.repo.put("v2.0.0", "linux_amd64", n, signed(t, te.key, cpp("1.0", "v2.0.0"), 10+i, n+"_duckdb_cpp_init"))
				entries = append(entries, store.UpstreamEntry{Name: n})
			}
			sp := te.specOne(entries...)
			sp.Credential = "enterest"
			if _, err := te.up.Add(ctx, admin, "acme", sp); err != nil {
				t.Fatal(err)
			}
			inner := te.up.Fetch
			te.up.Fetch = &removingDownload{Fetcher: inner, remove: func() {
				if err := store.ExecRaw(ctx, te.st, "DELETE FROM credentials WHERE name = 'enterest'"); err != nil {
					t.Error(err)
				}
			}}
			if r := te.sync(t, false); r.Counts[store.CellLanded] != len(names) {
				t.Fatalf("a run whose credential's row went after its first cell: %+v", r)
			}
			// the next run resolves anew, and finds none
			te.repo.put("v2.0.0", "linux_amd64", "aaa", signed(t, te.key, cpp("1.1", "v2.0.0"), 30, "aaa_duckdb_cpp_init"))
			te.sync(t, false)
			if c := te.cell(t, "aaa"); c.Detail != "upstream.auth: the credential is not configured for this upstream" {
				t.Fatalf("the next run: %+v", c)
			}

			// every cell given back one failure: one warning for the run (the row made again once no upstream
			// names its name: no adoption)
			te.up.Fetch = inner
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "", 0); err != nil {
				t.Fatal(err)
			}
			te.credential(t, "enterest", te.repo.srv.URL, false)
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "enterest", 0); err != nil {
				t.Fatal(err)
			}
			te.later()
			te.idp.set(func() (int, string, error) { return 500, `oops`, nil })
			for i, n := range names {
				te.repo.put("v2.0.0", "linux_amd64", n, signed(t, te.key, cpp("1.2", "v2.0.0"), 40+i, n+"_duckdb_cpp_init"))
			}
			before := strings.Count(te.log.all(), "a credential row brought no token")
			if r := te.sync(t, false); r.Counts[store.CellFailed] != len(names) {
				t.Fatalf("a run without a token: %+v", r)
			}
			if n := strings.Count(te.log.all(), "a credential row brought no token") - before; n < 1 || n > 2 { // the cells', and at most a pass's
				t.Fatalf("%d warnings for %d cells of one run:\n%s", n, len(names), te.log.all())
			}
			if te.idp.n < 1 {
				t.Fatal("no token request")
			}
		})
	}
}

// Spec 0049: the names pass of a run (a mirror of a kista) says a credential row's failure in its own
// words, never as "kista's own client"; with a token it reads the source with it (spec 0053 phase
// 5b-1: a run has no revocations pass).
func TestCredentialRowRunPasses(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newRowEnv(t, e)
			te.kista()
			te.repo.mu.Lock()
			te.repo.names = []string{"tresor"}
			te.repo.mu.Unlock()
			te.version(t, 0)
			sp := te.specOne(store.UpstreamEntry{Name: "*"})
			sp.Credential = "enterest"
			u, err := te.up.Add(ctx, admin, "acme", sp)
			if err != nil || !u.RemoteKista {
				t.Fatalf("a mirror of a kista with a credential row: %+v %v", u, err)
			}
			if r := te.sync(t, false); r.Counts[store.CellLanded] != 1 || len(r.Problems) != 0 {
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
					t.Fatalf("a row's failure said as a file entry's: %s", up.LastRun)
				}
				return out
			}
			got := problems(func() (int, string, error) { return 401, `{"error":"invalid_client"}`, nil })
			if got["names"] != "upstream.auth: the client is refused (client)" || got["revocations"] != "" {
				t.Errorf("the names pass with a refused client: %v", got)
			}
			got = problems(func() (int, string, error) { return 500, ``, nil })
			if got["names"] != "upstream.auth: no token (no-token)" || got["revocations"] != "" {
				t.Errorf("the names pass without a token: %v", got)
			}
		})
	}
}
