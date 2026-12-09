package app

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

var ctx = context.Background()

// KeySources builds every configured source without contacting it.
func TestKeySources(t *testing.T) {
	cfg := config.Default()
	cfg.Store = config.Store{Kind: "sqlite", SQLite: config.SQLite{Path: "/tmp/x.db"}, Migrate: "auto", Login: config.Login{Kind: "password"}}
	cfg.Signers.Sources = []config.Source{
		{Name: "prod", Kind: "azurekv", Allow: []string{"ext-"}, AzureKV: &config.AzureKVSource{Vault: "kista-prod", Cloud: "usgov"},
			Identity: &config.Identity{Kind: "managed", ClientID: "c"}},
		{Name: "bao", Kind: "vault", Allow: []string{"ext-"}, Vault: &config.VaultSource{Address: "https://bao.example:8200",
			Mount: "transit", SoftwareKeys: true, Auth: config.VaultAuth{Kind: "token_file", TokenFile: "/run/t"}}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	reg, err := KeySources(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, k, err := reg.Parse("prod:EXT-a/0123456789abcdef0123456789abcdef"); err != nil || k.Name != "ext-a" {
		t.Fatalf("azurekv reference: %+v %v", k, err)
	}
	if _, _, err := reg.Parse("bao:ext-a:v3"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Parse("prod:other/0123456789abcdef0123456789abcdef"); !errors.Is(err, keysource.ErrReference) {
		t.Fatalf("allow list: %v", err)
	}
}

// The API's services keep the private upstreams' credentials and the release service's rule.
func TestServicesWithAuthzKeepCredentials(t *testing.T) {
	cfg := config.Default()
	cfg.Store = config.Store{Kind: "sqlite", SQLite: config.SQLite{Path: "/tmp/x.db"}, Migrate: "auto", Login: config.Login{Kind: "password"}}
	cfg.Upstreams.Credentials = []config.Credential{{Name: "c", Tenants: []string{"acme"}, Prefixes: []string{"https://u.example/"},
		Kind: "token_file", TokenFile: "/t", AllowPublic: true}}
	cfg.Upstreams.BundleSources = []config.BundleSource{{Prefixes: []string{"https://b.example/"}, Tenants: []string{"acme"}, AllowPublic: true}}
	st := storetest.SQLite(t)
	svc, err := NewServices(cfg, st, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	m := svc.WithAuthz(authz.ServerAdmin{})
	may := func(tenant, cred string) bool { return m.Releases.MayPublish(ctx, nil, tenant, cred) }
	if m.Upstreams.Credentials.Configured["c"] == nil || m.Releases.MayPublish == nil || !may("acme", "c") || may("acme", "x") {
		t.Fatal("the credentials are lost")
	}
	// spec 0014: a bundle's pseudo-credential follows upstreams.bundle_sources, per tenant
	if !may("acme", "bundle:https://b.example/x") || may("beta", "bundle:https://b.example/x") || may("acme", "bundle:https://c.example/x") {
		t.Error("bundle_sources")
	}
	// spec 0053 phase 5b-4: a credential row by its own allow_public, read from the store; the old
	// tenant:<name> form is no name
	for _, row := range []store.Credential{{Name: "open", AllowPublic: true}, {Name: "closed"}} {
		row.TokenURL, row.ClientID, row.Prefix = "https://idp.example/token", "c", "https://u.example/"
		if err := st.InTx(ctx, store.CredentialLock(), func(tx *store.Tx) error { return tx.InsertCredential(ctx, &row, "os:1:t") }); err != nil {
			t.Fatal(err)
		}
	}
	if !may("acme", "open") || !may("beta", "open") || may("acme", "closed") || may("acme", "tenant:open") || may("acme", "Open") {
		t.Error("a row's allow_public")
	}
	// the one resolver and its token sources are shared by the services and survive WithAuthz
	if m.Upstreams.Credentials != svc.Upstreams.Credentials || m.Licenses.Credentials != svc.Upstreams.Credentials ||
		svc.Upstreams.Credentials.Rows == nil || m.Credentials == nil || m.Credentials == svc.Credentials ||
		m.Credentials.Rows != svc.Upstreams.Credentials.Rows || m.Credentials.Authz == nil || m.Credentials.Configured["c"] == nil {
		t.Error("the resolver or its token sources are not the one instance")
	}
	if rs := svc.Upstreams.Credentials.Rows; rs.MaxSize != 16<<10 || rs.MaxLife != time.Hour || rs.Post == nil || rs.Keys == nil {
		t.Errorf("the rows' token bounds: %d %s", rs.MaxSize, rs.MaxLife)
	}
	if m.Credentials.ClientKey() {
		t.Error("a client key without upstreams.client_key")
	}
	cfg.Upstreams.TokenMaxSize, cfg.Upstreams.TokenMaxLife = 1<<10, time.Minute
	on, err := NewServices(cfg, st, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	if rs := on.Upstreams.Credentials.Rows; rs.MaxSize != 1<<10 || rs.MaxLife != time.Minute {
		t.Errorf("the rows' token bounds, set: %d %s", rs.MaxSize, rs.MaxLife)
	}
}

// Spec 0053 phase 5b-4: a start opens the server's client key into the keys service the API copies,
// refuses a reference that cannot be opened or a channel key, and refuses a name that is both a file
// entry and a row.
func TestStartCredentials(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"client.pem", "channel.pem"} {
		if err := signer.GenerateKeyFile(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	base := config.Default()
	base.Profile = config.ProfileDev
	base.Signers.FileDir = dir
	start := func(t *testing.T, st *store.Store, mut func(*config.Config)) (*Services, error) {
		t.Helper()
		cfg := base
		mut(&cfg)
		svc, err := NewServices(cfg, st, authz.ServerAdmin{})
		if err != nil {
			t.Fatal(err)
		}
		return svc, StartCredentials(ctx, cfg, svc)
	}
	st := storetest.SQLite(t)
	svc, err := start(t, st, func(*config.Config) {})
	if err != nil || svc.Keys.Client.Configured() || svc.Credentials.ClientKey() {
		t.Fatalf("no client key: %+v %v", svc.Keys.Client, err)
	}
	svc, err = start(t, st, func(c *config.Config) { c.Upstreams.ClientKey = "file:client.pem" })
	if err != nil || !svc.Keys.Client.Configured() || !svc.Credentials.ClientKey() {
		t.Fatalf("the client key: %+v %v", svc.Keys.Client, err)
	}
	if m := svc.WithAuthz(authz.ServerAdmin{}); m.Keys.Client.Fingerprint != svc.Keys.Client.Fingerprint {
		t.Fatal("the API's keys service has no client key")
	}
	if _, err := start(t, st, func(c *config.Config) { c.Upstreams.ClientKey = "file:missing.pem" }); err == nil ||
		!strings.Contains(err.Error(), "upstreams.client_key") {
		t.Fatalf("a key that cannot be opened: %v", err)
	}
	// a channel key is no client key
	tn := store.Tenant{Name: "acme"}
	ch := store.Channel{Name: "prod", Kind: store.ChannelSigned}
	if err := st.InTx(ctx, "", func(tx *store.Tx) error {
		if err := tx.CreateTenant(ctx, &tn); err != nil {
			return err
		}
		ch.TenantID = tn.ID
		return tx.CreateChannel(ctx, &ch)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Keys.Add(ctx, authz.OSActor(), "acme", "prod", "file:channel.pem", true); err != nil {
		t.Fatal(err)
	}
	if _, err := start(t, st, func(c *config.Config) { c.Upstreams.ClientKey = "file:channel.pem" }); err == nil ||
		!strings.Contains(err.Error(), "is a channel key") {
		t.Fatalf("a channel key as the client key: %v", err)
	}
	// one name space: a row whose name the file gains refuses the start
	row := store.Credential{Name: "enterest", TokenURL: "https://idp.example/token", ClientID: "c", Prefix: "https://u.example/"}
	if err := st.InTx(ctx, store.CredentialLock(), func(tx *store.Tx) error { return tx.InsertCredential(ctx, &row, "os:1:t") }); err != nil {
		t.Fatal(err)
	}
	if _, err := start(t, st, func(c *config.Config) {
		c.Upstreams.Credentials = []config.Credential{{Name: "enterest", Tenants: []string{"acme"}, Prefixes: []string{"https://u.example/"},
			Kind: "token_file", TokenFile: "/t"}}
	}); err == nil || !strings.Contains(err.Error(), "enterest is both an entry of the configuration file and a credential row") {
		t.Fatalf("a name both a file entry and a row: %v", err)
	}
}

// The placement pass runs on the services' releases, holder named (spec 0053 phase 5a-3: a follow
// takes any name, no grants read: release's TestFollowUnderGrants).
func TestPlacementPass(t *testing.T) {
	cfg := config.Default()
	cfg.Store = config.Store{Kind: "sqlite", SQLite: config.SQLite{Path: "/tmp/x.db"}, Migrate: "auto", Login: config.Login{Kind: "password"}}
	svc, err := NewServices(cfg, nil, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	p := placementPass(svc, "h", slog.New(slog.DiscardHandler))
	if p.Service != svc.Releases || p.Holder != "h" {
		t.Fatalf("the placement pass: %+v", p)
	}
}

// Spec 0053 phase 5a: the host gates' settings reach the upstream service (upstreams.max_per_host,
// upstreams.pull_max_per_host), and the shares reach the puller each in its place: every value
// different, so two swapped are seen.
func TestFetchSettingsWiring(t *testing.T) {
	cfg := config.Default()
	cfg.Store = config.Store{Kind: "sqlite", SQLite: config.SQLite{Path: "/tmp/x.db"}, Migrate: "auto", Login: config.Login{Kind: "password"}}
	cfg.Upstreams.MaxPerHost, cfg.Upstreams.PullMaxPerHost = 3, 2
	cfg.Upstreams.PullQueue, cfg.Upstreams.PullTenantShare, cfg.Upstreams.PullCallerShare = 101, 102, 103
	cfg.Upstreams.PullMaxPerTenant, cfg.Upstreams.PullTenantPerMinute, cfg.Upstreams.NegativeMax = 5, 105, 106
	svc, err := NewServices(cfg, nil, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	if c := svc.Upstreams.Config; c.PerHost != 3 || c.LazyPerHost != 2 {
		t.Fatalf("the host gates: %+v", c)
	}
	if l := PullLimits(cfg); l != (upstream.PullLimits{Queue: 101, TenantShare: 102, CallerShare: 103, MaxPerTenant: 5, TenantPerMinute: 105,
		NegativeMax: 106}) {
		t.Fatalf("the shares: %+v", l)
	}
	if l := PullLimits(config.Default()); l != (upstream.PullLimits{Queue: config.DefaultUpstreamPullQueue,
		TenantShare: config.DefaultUpstreamPullTenantShare, CallerShare: config.DefaultUpstreamPullCallerShare,
		MaxPerTenant: config.DefaultUpstreamPullMaxPerTenant, TenantPerMinute: config.DefaultUpstreamPullTenantPerMinute,
		NegativeMax: config.DefaultUpstreamNegativeMax}) {
		t.Fatalf("the defaults: %+v", l)
	}
}
