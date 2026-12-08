package app

import (
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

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
	svc, err := NewServices(cfg, nil, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	m := svc.WithAuthz(authz.ServerAdmin{})
	if m.Upstreams.Credentials.Configured["c"] == nil || m.Releases.MayPublish == nil || !m.Releases.MayPublish("acme", "c") || m.Releases.MayPublish("acme", "x") {
		t.Fatal("the credentials are lost")
	}
	// spec 0014: a bundle's pseudo-credential follows upstreams.bundle_sources, per tenant
	if !m.Releases.MayPublish("acme", "bundle:https://b.example/x") || m.Releases.MayPublish("beta", "bundle:https://b.example/x") ||
		m.Releases.MayPublish("acme", "bundle:https://c.example/x") {
		t.Error("bundle_sources")
	}
	// spec 0049: a tenant's credential by the one setting, off by default; the one resolver and its
	// token sources are shared by the services and survive WithAuthz
	if m.Releases.MayPublish("acme", "tenant:c") || svc.Upstreams.Credentials.TenantPublic {
		t.Error("a tenant's credential may publish by default")
	}
	if m.Upstreams.Credentials != svc.Upstreams.Credentials || m.Licenses.Credentials != svc.Upstreams.Credentials ||
		svc.Upstreams.Credentials.Tenants == nil || m.Credentials == nil || m.Credentials == svc.Credentials ||
		m.Credentials.Tenants != svc.Upstreams.Credentials.Tenants || m.Credentials.Authz == nil {
		t.Error("the resolver or its token sources are not the one instance")
	}
	if tc := svc.Upstreams.Credentials.Tenants; tc.MaxSize != 16<<10 || tc.MaxLife != time.Hour || tc.Post == nil || tc.Keys == nil {
		t.Errorf("the tenants' token bounds: %d %s", tc.MaxSize, tc.MaxLife)
	}
	cfg.Upstreams.TenantCredentialsPublic, cfg.Upstreams.TenantTokenMaxSize, cfg.Upstreams.TenantTokenMaxLife = true, 1<<10, time.Minute
	on, err := NewServices(cfg, nil, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	if !on.Releases.MayPublish("acme", "tenant:c") || !on.Releases.MayPublish("beta", "tenant:anything") || on.Releases.MayPublish("acme", "tenant:Bad") ||
		!on.Releases.MayPublish("acme", "c") || on.Releases.MayPublish("acme", "x") {
		t.Error("upstreams.tenant_credentials_public: true")
	}
	if tc := on.Upstreams.Credentials.Tenants; tc.MaxSize != 1<<10 || tc.MaxLife != time.Minute {
		t.Errorf("the tenants' token bounds, set: %d %s", tc.MaxSize, tc.MaxLife)
	}
}

// The placement pass reads the tenants' grants as the API does (spec 0033): a follow of a publisher
// takes the names the publisher holds publish on, not the server administrator's authorizer the
// other passes run under (release's TestFollowUnderGrants: under it a follow takes no name).
func TestPlacementPassReadsGrants(t *testing.T) {
	cfg := config.Default()
	cfg.Store = config.Store{Kind: "sqlite", SQLite: config.SQLite{Path: "/tmp/x.db"}, Migrate: "auto", Login: config.Login{Kind: "password"}}
	svc, err := NewServices(cfg, nil, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	p := placementPass(svc, authz.Grants{}, "h", slog.New(slog.DiscardHandler))
	if _, ok := p.Service.Authz.(authz.Grants); !ok || p.Service == svc.Releases || p.Holder != "h" {
		t.Fatalf("the placement pass runs under %T", p.Service.Authz)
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
