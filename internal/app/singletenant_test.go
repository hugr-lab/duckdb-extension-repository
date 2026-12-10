package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0051: why kista serve does not start single-tenant, for each shape of the store's tenants,
// naming the rows and the ways out.
func TestSingleTenantRefusal(t *testing.T) {
	at := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	tn := func(name, phase string, marked bool) store.Tenant {
		t := store.Tenant{Name: name, State: store.TenantActive}
		switch phase {
		case store.TenantSuspended:
			t.State, t.SuspendedAt = store.TenantSuspended, at
		case store.TenantDeleting:
			t.State, t.DeletingAt = store.TenantSuspended, at
		case store.TenantDeleted:
			t.State, t.DeletingAt, t.DeletedAt = store.TenantSuspended, at, at
		}
		if marked {
			t.ShortPrefixAt = at
		}
		return t
	}
	for name, c := range map[string]struct {
		ts       []store.Tenant
		want     []string
		wantNone []string
	}{
		"a fresh store":           {},
		"the tenant":              {ts: []store.Tenant{tn("main", store.TenantActive, true)}},
		"the tenant suspended":    {ts: []store.Tenant{tn("main", store.TenantSuspended, true)}},
		"a tombstone beside":      {ts: []store.Tenant{tn("main", store.TenantActive, false), tn("gone", store.TenantDeleted, false)}},
		"another being deleted":   {ts: []store.Tenant{tn("main", store.TenantActive, false), tn("acme", store.TenantDeleting, false)}},
		"the tenant not made yet": {ts: []store.Tenant{tn("gone", store.TenantDeleted, false)}},
		"one other tenant": {ts: []store.Tenant{tn("acme", store.TenantActive, false)},
			want: []string{"tenant acme is active or suspended", "serve.multi_tenant: true", "serve.default_tenant: acme"}},
		"the tenant and another": {ts: []store.Tenant{tn("main", store.TenantActive, false), tn("acme", store.TenantSuspended, false)},
			want: []string{"tenant acme is active or suspended", "serve.multi_tenant: true"}, wantNone: []string{"serve.default_tenant: acme"}},
		"two others": {ts: []store.Tenant{tn("acme", store.TenantActive, false), tn("beta", store.TenantActive, false)},
			want: []string{"tenant acme, beta is active or suspended"}, wantNone: []string{"serve.default_tenant:"}},
		"the tenant being deleted": {ts: []store.Tenant{tn("main", store.TenantDeleting, true)},
			want: []string{"tenant main, this single-tenant server's tenant, is deleting"}},
		"the tenant deleted, another live": {ts: []store.Tenant{tn("main", store.TenantDeleted, false), tn("acme", store.TenantActive, false)},
			want: []string{"tenant main, this single-tenant server's tenant, is deleted", "serve.default_tenant: acme"}},
		"another holds the short prefixes": {ts: []store.Tenant{tn("main", store.TenantActive, false), tn("acme", store.TenantDeleted, true)},
			want: []string{"tenant acme holds this host's short prefixes", "serve.multi_tenant: true"}, wantNone: []string{"serve.default_tenant: acme"}},
		"another live holds them": {ts: []store.Tenant{tn("acme", store.TenantActive, true)},
			want: []string{"tenant acme holds this host's short prefixes", "serve.default_tenant: acme"}},
		"the tenant deleted, holding them": {ts: []store.Tenant{tn("main", store.TenantDeleted, true), tn("acme", store.TenantActive, false)},
			want:     []string{"tenant main, this single-tenant server's tenant, is deleted", "serve.multi_tenant: true"},
			wantNone: []string{"serve.default_tenant: acme", "holds this host's short prefixes"}},
	} {
		why := SingleTenantRefusal(c.ts, "main")
		if (why == "") != (len(c.want) == 0) {
			t.Errorf("%s: %q", name, why)
		}
		for _, w := range c.want {
			if !strings.Contains(why, w) {
				t.Errorf("%s: %q does not say %q", name, why, w)
			}
		}
		for _, w := range c.wantNone {
			if strings.Contains(why, w) {
				t.Errorf("%s: %q says %q", name, why, w)
			}
		}
	}
}

// stServer is kista serve under test on SQLite (spec 0051): a directory with a file key, a free
// address, and a configuration written for each start.
type stServer struct{ dir, keyDir, addr string }

func newSTServer(t *testing.T) *stServer {
	t.Helper()
	dir := t.TempDir()
	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(keyDir, "a.pem")); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return &stServer{dir: dir, keyDir: keyDir, addr: addr}
}

// config writes and loads the server's configuration: serve's members beside the listener, and more
// of the file (a bootstrap section).
func (s *stServer) config(t *testing.T, serve, more string) config.Config {
	t.Helper()
	p := filepath.Join(s.dir, "kista.yaml")
	body := "profile: dev\nstore: { kind: sqlite, sqlite: { path: " + filepath.Join(s.dir, "k.db") + " } }\n" +
		"signers: { file_dir: " + s.keyDir + " }\nrotation: { min_trusted: 0s, min_demoted: 0s }\ntenants: { min_suspended: 0s }\n" +
		"serve: { public_url: 'http://" + s.addr + "', drain_timeout: 1ms, shutdown_timeout: 2s, listeners: [ { addr: '" + s.addr +
		"', scheme: http } ]" + serve + " }\n" + more
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// get answers a GET of the server's path: its status and body.
func (s *stServer) get(path string) (int, string) {
	resp, err := http.Get("http://" + s.addr + path)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// run starts kista serve and waits for it to be ready, within a deadline; the stop it returns ends
// it and fails the test when it did not end cleanly.
func (s *stServer) run(t *testing.T, cfg config.Config) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, cfg, slog.New(slog.DiscardHandler)) }()
	for {
		if code, _ := s.get("/readyz"); code == 200 {
			break
		}
		select {
		case err := <-done:
			cancel()
			t.Fatalf("serve stopped: %v", err)
		case <-ctx.Done():
			t.Fatal("serve is not ready")
		case <-time.After(50 * time.Millisecond):
		}
	}
	return func() {
		t.Helper()
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("serve: %v", err)
		}
	}
}

// refused runs kista serve, which must stop before it binds, saying each of want.
func (s *stServer) refused(t *testing.T, cfg config.Config, want ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := Serve(ctx, cfg, slog.New(slog.DiscardHandler))
	for _, w := range want {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Fatalf("serve: %v, want %q", err, w)
		}
	}
	l, lerr := net.Listen("tcp", s.addr)
	if lerr != nil {
		t.Fatalf("a refused start bound its listener: %v", lerr)
	}
	l.Close()
}

// store opens the server's store, closed with the test.
func (s *stServer) store(t *testing.T, cfg config.Config) *store.Store {
	t.Helper()
	st, err := OpenStore(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// sameBothForms holds a channel's .well-known file at its short and long addresses to one answer.
func (s *stServer) sameBothForms(t *testing.T, channel string) {
	t.Helper()
	shortCode, shortBody := s.get("/" + channel + "/.well-known/duckdb-extension-repo.json")
	longCode, longBody := s.get("/main/" + channel + "/.well-known/duckdb-extension-repo.json")
	if shortCode != 200 || longCode != 200 || shortBody != longBody || !strings.Contains(shortBody, "signature_keys") {
		t.Fatalf("the short form %d %q, the long form %d %q", shortCode, shortBody, longCode, longBody)
	}
}

// Spec 0051 end to end in kista serve, on SQLite: told nothing, a server is single-tenant. Its first
// start on a fresh store makes main (tenant.create by system:bootstrap) and marks it; the
// configuration's services make no other tenant; serve answers main's channel at both addresses with
// the same bytes; a second tenant made by a multi-tenant configuration stops the next start, as does
// another default tenant once main holds the host's short prefixes, with nothing bound.
func TestServeSingleTenant(t *testing.T) {
	ctx := context.Background()
	srv := newSTServer(t)
	cfg := srv.config(t, "", "")
	srv.run(t, cfg)()
	st := srv.store(t, cfg)
	if evs, err := st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "tenant.create", Limit: 10}); err != nil || len(evs) != 1 ||
		evs[0].Actor != "system:bootstrap" || evs[0].Subject != "tenant:main" {
		t.Fatalf("tenant.create: %+v %v", evs, err)
	}
	if m, err := st.GetTenant(ctx, "main"); err != nil || m.ShortPrefixAt.IsZero() {
		t.Fatalf("main is not marked: %+v %v", m, err)
	}
	svc, err := NewServices(cfg, st, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	var rf *tenants.Refusal
	if _, err := svc.Tenants.CreateTenant(ctx, authz.OSActor(), "acme", ""); !errors.As(err, &rf) {
		t.Fatalf("a second tenant: %v", err)
	}
	if _, err := svc.Tenants.CreateChannel(ctx, authz.OSActor(), "main", "prod", store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Keys.Add(ctx, authz.OSActor(), "main", "prod", "file:a.pem", true); err != nil {
		t.Fatal(err)
	}
	stop := srv.run(t, cfg)
	srv.sameBothForms(t, "prod")
	if code, _ := srv.get("/other/prod/.well-known/duckdb-extension-repo.json"); code != 404 {
		t.Fatalf("an unknown first segment: %d", code)
	}
	stop()
	// a second tenant, by a multi-tenant configuration: the next single-tenant start is refused
	multi, err := NewServices(srv.config(t, ", multi_tenant: true", ""), st, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := multi.Tenants.CreateTenant(ctx, authz.OSActor(), "acme", ""); err != nil {
		t.Fatal(err)
	}
	srv.refused(t, srv.config(t, "", ""), "tenant acme is active or suspended", "serve.multi_tenant: true")
	srv.refused(t, srv.config(t, ", default_tenant: acme", ""), "tenant main is active or suspended", "tenant main holds this host's short prefixes")
}

// Spec 0051: the single-tenant start where the bootstrap makes the tenant (its section names no
// tenant: the server's tenant's): the bootstrap's tenant, with its display name, marked where it is
// made, its channel at both addresses.
func TestServeBootstrapMakesTenant(t *testing.T) {
	ctx := context.Background()
	srv := newSTServer(t)
	cfg := srv.config(t, "", "bootstrap:\n  versions: [ { version: v2.0.1, kind: release } ]\n  tenant: { display_name: Main }\n"+
		"  channels: [ { name: prod, kind: signed, versions: [v2.0.1], key: 'file:a.pem' } ]\n")
	if cfg.Bootstrap.Tenant.Name != "main" {
		t.Fatalf("the section's tenant: %q", cfg.Bootstrap.Tenant.Name)
	}
	stop := srv.run(t, cfg)
	srv.sameBothForms(t, "prod")
	stop()
	m, err := srv.store(t, cfg).GetTenant(ctx, "main")
	if err != nil || m.DisplayName != "Main" || m.ShortPrefixAt.IsZero() {
		t.Fatalf("the bootstrap's tenant: %+v %v", m, err)
	}
}

// Spec 0051: a channel of main named as a tenant row (here a tenant being deleted, made before the
// rule as a multi-tenant server would) is reachable at its long address alone: its short address is
// that tenant's long one, which answers 404. A store of deleting or deleted tenants alone, without main, refuses
// the start. The start marks main, made unmarked by a multi-tenant configuration (the upgrade path).
func TestServeTenantNamedChannel(t *testing.T) {
	ctx := context.Background()
	srv := newSTServer(t)
	multiCfg := srv.config(t, ", multi_tenant: true", "")
	st := srv.store(t, multiCfg)
	multi, err := NewServices(multiCfg, st, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	a := authz.OSActor()
	gone, err := multi.Tenants.CreateTenant(ctx, a, "gone", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := multi.Tenants.SetTenantState(ctx, a, "gone", store.TenantSuspended, gone.Version); err != nil {
		t.Fatal(err)
	}
	if _, _, err := multi.Tenants.Delete(ctx, a, "gone", 0, -time.Hour); err != nil {
		t.Fatal(err)
	}
	// a store of deleting or deleted tenants alone: main is made on a fresh store only
	srv.refused(t, srv.config(t, "", ""), "the store holds deleting or deleted tenants (gone) and no tenant main", "kista admin tenant create main")
	if _, err := multi.Tenants.CreateTenant(ctx, a, "main", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := multi.Tenants.CreateChannel(ctx, a, "main", "gone", store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := multi.Keys.Add(ctx, a, "main", "gone", "file:a.pem", true); err != nil {
		t.Fatal(err)
	}
	// the upgrade path: main, made by a multi-tenant configuration, is unmarked until the first
	// single-tenant start marks it
	if m, err := st.GetTenant(ctx, "main"); err != nil || !m.ShortPrefixAt.IsZero() {
		t.Fatalf("main before the start: %+v %v", m, err)
	}
	stop := srv.run(t, srv.config(t, "", ""))
	defer stop()
	if m, err := st.GetTenant(ctx, "main"); err != nil || m.ShortPrefixAt.IsZero() {
		t.Fatalf("main is not marked by the start: %+v %v", m, err)
	}
	if code, _ := srv.get("/main/gone/.well-known/duckdb-extension-repo.json"); code != 200 {
		t.Fatalf("the long address: %d", code)
	}
	if code, _ := srv.get("/gone/.well-known/duckdb-extension-repo.json"); code != 404 {
		t.Fatalf("the short address of a channel named as a tenant: %d", code)
	}
}

// Spec 0051: the mark after the bootstrap is the race guard: another row marked since the start's
// refusals stops the start.
func TestSingleTenantLayoutMarked(t *testing.T) {
	ctx := context.Background()
	st := storetest.SQLite(t)
	multi := &tenants.Service{Store: st, Authz: authz.ServerAdmin{}}
	for _, n := range []string{"main", "acme"} {
		if _, err := multi.CreateTenant(ctx, authz.OSActor(), n, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.MarkShortPrefix(ctx, "acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := singleTenantLayout(ctx, config.Default(), st, slog.New(slog.DiscardHandler)); !errors.Is(err, store.ErrShortPrefix) ||
		!strings.Contains(err.Error(), "tenant acme holds them") {
		t.Fatalf("another row marked: %v", err)
	}
	if m, _ := st.GetTenant(ctx, "main"); !m.ShortPrefixAt.IsZero() {
		t.Fatal("main was marked beside acme")
	}
}

// Spec 0051: the console's answer names a single-tenant server's tenant, and none on a multi-tenant
// server.
func TestConsoleInfoFlavour(t *testing.T) {
	cfg := config.Default()
	if c := ConsoleInfo(cfg); c == nil || c.DefaultTenant != "main" {
		t.Fatalf("single-tenant: %+v", c)
	}
	cfg.Serve.DefaultTenant = "acme"
	if c := ConsoleInfo(cfg); c.DefaultTenant != "acme" {
		t.Fatalf("another default: %+v", c)
	}
	cfg.Serve.DefaultTenant, cfg.Serve.MultiTenant = "", true
	if c := ConsoleInfo(cfg); c.DefaultTenant != "" {
		t.Fatalf("multi-tenant: %+v", c)
	}
}

// Spec 0051: the tenant a fresh store gets. Only a single-tenant server's, only on a store holding no
// tenant row (a tenant being deleted and a deleted tenant's tombstone are rows), and not when the
// bootstrap section is the tenant's (the bootstrap makes it, with its display name).
func TestFreshTenant(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		cfg  func(*config.Config)
		seed string // the phase of a tenant row the store holds first: deleting or deleted
		made string
	}{
		"single-tenant":          {cfg: func(*config.Config) {}, made: "main"},
		"another default":        {cfg: func(c *config.Config) { c.Serve.DefaultTenant = "acme" }, made: "acme"},
		"multi-tenant":           {cfg: func(c *config.Config) { c.Serve.MultiTenant = true }},
		"the bootstrap's":        {cfg: func(c *config.Config) { c.Bootstrap.Tenant.Name = "main" }},
		"the server's bootstrap": {cfg: func(c *config.Config) { c.Bootstrap.Versions = []config.BootstrapVersion{{Version: "v2.0.1"}} }, made: "main"},
		"a tenant being deleted": {cfg: func(*config.Config) {}, seed: store.TenantDeleting},
		"a tombstone":            {cfg: func(*config.Config) {}, seed: store.TenantDeleted},
	} {
		t.Run(name, func(t *testing.T) {
			st := storetest.SQLite(t)
			if c.seed != "" {
				multi := &tenants.Service{Store: st, Authz: authz.ServerAdmin{}}
				a := authz.OSActor()
				g, err := multi.CreateTenant(ctx, a, "gone", "")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := multi.SetTenantState(ctx, a, "gone", store.TenantSuspended, g.Version); err != nil {
					t.Fatal(err)
				}
				if _, _, err := multi.Delete(ctx, a, "gone", 0, -time.Hour); err != nil {
					t.Fatal(err)
				}
				if c.seed == store.TenantDeleted {
					if err := store.ExecRaw(ctx, st, "UPDATE tenants SET deleted_at = ? WHERE name = 'gone'", store.TimeArg(st, st.Now())); err != nil {
						t.Fatal(err)
					}
				}
				if g, err := st.GetTenantAny(ctx, "gone"); err != nil || g.Phase() != c.seed {
					t.Fatalf("the seed: %+v %v", g, err)
				}
			}
			cfg := config.Default()
			c.cfg(&cfg)
			made, err := FreshTenant(ctx, cfg, st)
			if err != nil || made != (c.made != "") {
				t.Fatalf("made %v, %v", made, err)
			}
			ts, err := st.ListTenants(ctx)
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if c.seed != "" {
				want = 1
			}
			if c.made != "" && (len(ts) != 1 || ts[0].Name != c.made || ts[0].ShortPrefixAt.IsZero()) || c.made == "" && len(ts) != want {
				t.Fatalf("the tenants: %+v", ts)
			}
		})
	}
}
