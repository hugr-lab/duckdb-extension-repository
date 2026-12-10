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

// Spec 0051 end to end in kista serve, on SQLite: told nothing, a server is single-tenant; migrate
// makes main on a fresh store (as the bootstrap's actor), the configuration's services make no other
// tenant, serve marks main's row and answers its channel at both addresses with the same bytes; a
// second tenant made by a multi-tenant configuration stops the next start, as does another default
// tenant once main holds the host's short prefixes, with nothing bound.
func TestServeSingleTenant(t *testing.T) {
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
	load := func(t *testing.T, serve string) config.Config {
		t.Helper()
		p := filepath.Join(dir, "kista.yaml")
		body := "profile: dev\nstore: { kind: sqlite, sqlite: { path: " + filepath.Join(dir, "k.db") + " } }\n" +
			"signers: { file_dir: " + keyDir + " }\nrotation: { min_trusted: 0s, min_demoted: 0s }\n" +
			"serve: { public_url: 'http://" + addr + "', drain_timeout: 1ms, shutdown_timeout: 2s, listeners: [ { addr: '" + addr + "', scheme: http } ]" +
			serve + " }\n"
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(p, nil)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	ctx := context.Background()
	cfg := load(t, "")
	st, err := OpenStore(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if made, err := FreshTenant(ctx, cfg, st); err != nil || !made {
		t.Fatalf("a fresh store's tenant: %v %v", made, err)
	}
	if made, err := FreshTenant(ctx, cfg, st); err != nil || made {
		t.Fatalf("made again: %v %v", made, err)
	}
	if evs, err := st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "tenant.create", Limit: 10}); err != nil || len(evs) != 1 ||
		evs[0].Actor != "system:bootstrap" || evs[0].Subject != "tenant:main" {
		t.Fatalf("tenant.create: %+v %v", evs, err)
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
	st.Close()

	// serve: both addresses, one answer
	sctx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- Serve(sctx, cfg, slog.New(slog.DiscardHandler)) }()
	get := func(path string) (int, string) {
		resp, err := http.Get("http://" + addr + path)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for start := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		if code, _ := get("/readyz"); code == 200 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("serve stopped: %v", err)
		default:
		}
		if time.Since(start) > 30*time.Second {
			t.Fatal("serve is not ready")
		}
	}
	shortCode, shortBody := get("/prod/.well-known/duckdb-extension-repo.json")
	longCode, longBody := get("/main/prod/.well-known/duckdb-extension-repo.json")
	if shortCode != 200 || longCode != 200 || shortBody != longBody || !strings.Contains(shortBody, "signature_keys") {
		t.Fatalf("the short form %d %q, the long form %d %q", shortCode, shortBody, longCode, longBody)
	}
	if code, _ := get("/other/prod/.well-known/duckdb-extension-repo.json"); code != 404 {
		t.Fatalf("an unknown first segment: %d", code)
	}
	stop()
	if err := <-done; err != nil {
		t.Fatalf("serve: %v", err)
	}
	st, err = OpenStore(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if m, err := st.GetTenant(ctx, "main"); err != nil || m.ShortPrefixAt.IsZero() {
		t.Fatalf("main is not marked: %+v %v", m, err)
	}
	// a second tenant, by a multi-tenant configuration: the next single-tenant start is refused
	multi, err := NewServices(load(t, ", multi_tenant: true"), st, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := multi.Tenants.CreateTenant(ctx, authz.OSActor(), "acme", ""); err != nil {
		t.Fatal(err)
	}
	st.Close()
	refused := func(serve string, want ...string) {
		t.Helper()
		err := Serve(ctx, load(t, serve), slog.New(slog.DiscardHandler))
		for _, w := range want {
			if err == nil || !strings.Contains(err.Error(), w) {
				t.Fatalf("serve%s: %v, want %q", serve, err, w)
			}
		}
		l, lerr := net.Listen("tcp", addr)
		if lerr != nil {
			t.Fatalf("a refused start bound its listener: %v", lerr)
		}
		l.Close()
	}
	refused("", "tenant acme is active or suspended", "serve.multi_tenant: true")
	refused(", default_tenant: acme", "tenant main is active or suspended", "tenant main holds this host's short prefixes")
}

// Spec 0051: the tenant a fresh store gets. Only a single-tenant server's, only on a store holding no
// tenant row (a deleted tenant's tombstone is one), and not when the bootstrap section is the
// tenant's (the bootstrap makes it, with its display name).
func TestFreshTenant(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		cfg  func(*config.Config)
		seed string // a tenant row the store holds first
		made string
	}{
		"single-tenant":            {cfg: func(*config.Config) {}, made: "main"},
		"another default":          {cfg: func(c *config.Config) { c.Serve.DefaultTenant = "acme" }, made: "acme"},
		"multi-tenant":             {cfg: func(c *config.Config) { c.Serve.MultiTenant = true }},
		"the bootstrap's":          {cfg: func(c *config.Config) { c.Bootstrap.Tenant.Name = "main" }},
		"the server's bootstrap":   {cfg: func(c *config.Config) { c.Bootstrap.Versions = []config.BootstrapVersion{{Version: "v2.0.1"}} }, made: "main"},
		"a store holding a tenant": {cfg: func(*config.Config) {}, seed: "gone"},
	} {
		t.Run(name, func(t *testing.T) {
			st := storetest.SQLite(t)
			if c.seed != "" {
				multi := &tenants.Service{Store: st, Authz: authz.ServerAdmin{}}
				if _, err := multi.CreateTenant(ctx, authz.OSActor(), c.seed, ""); err != nil {
					t.Fatal(err)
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
			if c.made != "" && (len(ts) != 1 || ts[0].Name != c.made) || c.made == "" && len(ts) != want {
				t.Fatalf("the tenants: %+v", ts)
			}
		})
	}
}
