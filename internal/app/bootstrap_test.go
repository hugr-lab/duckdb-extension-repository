package app

import (
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bootstrap"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0020 phase 4a: serve applies the bootstrap before its listeners bind; a refused bootstrap
// stops it with nothing bound.
func TestServeBootstrapBeforeBind(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cfgPath := filepath.Join(dir, "kista.yaml")
	body := "profile: dev\nstore: { kind: sqlite, sqlite: { path: " + filepath.Join(dir, "k.db") + " } }\n" +
		"serve: { public_url: 'http://" + addr + "', multi_tenant: true, listeners: [ { addr: '" + addr + "', scheme: http } ] }\n" +
		"bootstrap: { tenant: { name: acme, display_name: Acme } }\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	// a tenant of that name made through the API, with another display name
	st, err := OpenStore(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewServices(cfg, st, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Tenants.CreateTenant(ctx, authz.OSActor(), "acme", "Other"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	err = Serve(ctx, cfg, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "bootstrap") || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("serve: %v", err)
	}
	l, err = net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("serve bound before its bootstrap: %v", err)
	}
	l.Close()
}

// Spec 0053 phase 5c-5: the bootstrap sets what a channel takes through the server's release service,
// the one its upstreams' service shares (BootstrapDeps passes it): the section's hold and follow made.
func TestBootstrapDepsTakes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := signer.GenerateKeyFile(filepath.Join(dir, "a.pem")); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Profile = config.ProfileDev
	cfg.Signers.FileDir = dir
	cfg.Bootstrap = config.Bootstrap{Tenant: config.BootstrapTenant{Name: "main"}, Channels: []config.BootstrapChannel{{Name: "prod",
		Kind: store.ChannelSigned, Key: "file:a.pem", Hold: "24h", Follows: []config.BootstrapFollow{{Source: "tenant:main"}}}}}
	st := storetest.SQLite(t)
	svc, err := NewServices(cfg, st, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	d := BootstrapDeps(svc, slog.New(slog.DiscardHandler))
	if d.Releases == nil || d.Releases != svc.Releases || d.Upstreams.Releases != d.Releases {
		t.Fatal("the bootstrap's release service is not the server's")
	}
	res, err := bootstrap.Run(ctx, d, cfg.Bootstrap, bootstrap.Options{Actor: authz.Bootstrap, Holder: "test", Retry: 1})
	if err != nil || !res.Applied {
		t.Fatalf("apply: %+v %v", res, err)
	}
	tn, err := st.GetTenant(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	ch, err := st.GetChannel(ctx, "main", "prod")
	if err != nil || ch.Hold != 24*time.Hour {
		t.Fatalf("prod's hold: %+v %v", ch, err)
	}
	if mode, err := st.FollowMode(ctx, ch.ID, store.TenantSource(tn.ID)); err != nil || mode != store.RuleAuto {
		t.Fatalf("prod's follow: %q %v", mode, err)
	}
}

// Spec 0053 phase 5c-6: the bootstrap makes its credential rows through the server's credential
// service (BootstrapDeps passes it), signed by the server's client key: a row made.
func TestBootstrapDepsCredentials(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	cfg.Upstreams.ClientKey = "file:client.pem" // configured; a row's write does not open it
	cfg.Bootstrap = config.Bootstrap{Credentials: []config.BootstrapCredential{{Name: "vendor", Prefix: "https://repo.example/vendor/",
		TokenURL: "https://login.example/oauth2/token", ClientID: "kista-mirror"}}}
	st := storetest.SQLite(t)
	svc, err := NewServices(cfg, st, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	d := BootstrapDeps(svc, slog.New(slog.DiscardHandler))
	if d.Credentials == nil || d.Credentials != svc.Credentials {
		t.Fatal("the bootstrap's credential service is not the server's")
	}
	res, err := bootstrap.Run(ctx, d, cfg.Bootstrap, bootstrap.Options{Actor: authz.Bootstrap, Holder: "test", Retry: 1})
	if err != nil || !res.Applied {
		t.Fatalf("apply: %+v %v", res, err)
	}
	if row, err := st.GetCredential(ctx, "vendor"); err != nil || row.ClientID != "kista-mirror" {
		t.Fatalf("the row: %+v %v", row, err)
	}
}
