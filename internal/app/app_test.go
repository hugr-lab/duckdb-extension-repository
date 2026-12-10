package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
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
	cfg.Upstreams.Credentials = []config.Credential{{Name: "c", Prefixes: []string{"https://u.example/"},
		Kind: "token_file", TokenFile: "/t", AllowPublic: true}}
	cfg.Upstreams.BundleSources = []config.BundleSource{{Prefixes: []string{"https://b.example/"}, AllowPublic: true}}
	st := storetest.SQLite(t)
	svc, err := NewServices(cfg, st, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	m := svc.WithAuthz(authz.ServerAdmin{})
	may := func(cred string) bool { return m.Releases.MayPublish(ctx, nil, cred, time.Time{}) }
	if m.Upstreams.Credentials.Configured["c"] == nil || m.Releases.MayPublish == nil || !may("c") || may("x") {
		t.Fatal("the credentials are lost")
	}
	// spec 0014: a bundle's pseudo-credential follows upstreams.bundle_sources (spec 0053 phase 5b-6:
	// the server's, no tenant named)
	if !may("bundle:https://b.example/x") || may("bundle:https://c.example/x") {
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
	if !may("open") || may("closed") || may("tenant:open") || may("Open") {
		t.Error("a row's allow_public")
	}
	// a build that arrived before the row was made came through another credential of the name: the row
	// allows nothing of it (coordinator's review of 5b-4)
	if m.Releases.MayPublish(ctx, nil, "open", time.Now().Add(-time.Hour)) || !m.Releases.MayPublish(ctx, nil, "open", time.Now().Add(time.Hour)) {
		t.Error("a row and the builds that arrived before it")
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

// flakyOpener is a key source that fails while fail is set (unreachable, a timeout), else the file
// resolver's, opened for any purpose.
type flakyOpener struct {
	signer.Resolver
	fail *bool
}

func (f flakyOpener) OpenPurpose(ctx context.Context, ref, _ string) (signer.Signer, error) {
	if *f.fail {
		return nil, errors.New("vault: dial tcp 10.0.0.1:8200: i/o timeout")
	}
	_, name, _ := strings.Cut(ref, ":")
	return f.Open(ctx, "file:"+name)
}

// Spec 0053 phase 5b-4: a start opens the server's client key into the keys service the API copies.
// It refuses what another try does not change (a reference that cannot be opened, a channel key);
// a key source that fails is a warning, the key opened at its first use (coordinator's review: a KMS
// outage stops the rows' token requests, not serving). It refuses a name that is both a file entry
// and a row, and warns about rows over the ceiling and upstreams naming neither.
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
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	services := func(t *testing.T, st *store.Store, mut func(*config.Config)) (*Services, config.Config) {
		t.Helper()
		cfg := base
		mut(&cfg)
		svc, err := NewServices(cfg, st, authz.ServerAdmin{})
		if err != nil {
			t.Fatal(err)
		}
		return svc, cfg
	}
	start := func(t *testing.T, st *store.Store, mut func(*config.Config)) (*Services, error) {
		t.Helper()
		svc, cfg := services(t, st, mut)
		return svc, StartCredentials(ctx, cfg, svc, log)
	}
	st := storetest.SQLite(t)
	svc, err := start(t, st, func(*config.Config) {})
	if err != nil || svc.Keys.ClientKeyConfigured() || svc.Credentials.ClientKey() {
		t.Fatalf("no client key: %v", err)
	}
	svc, err = start(t, st, func(c *config.Config) { c.Upstreams.ClientKey = "file:client.pem" })
	k, opened := svc.Keys.Client.Opened()
	if err != nil || !opened || !svc.Credentials.ClientKey() {
		t.Fatalf("the client key: %+v %v", k, err)
	}
	if m := svc.WithAuthz(authz.ServerAdmin{}); m.Keys.Client != svc.Keys.Client {
		t.Fatal("the API's keys service has another client key")
	}
	if _, err := start(t, st, func(c *config.Config) { c.Upstreams.ClientKey = "file:missing.pem" }); err == nil ||
		!strings.Contains(err.Error(), "upstreams.client_key") {
		t.Fatalf("a key that cannot be opened: %v", err)
	}
	// a key source that fails: a warning, and the key opened at its first use
	fail := true
	svc, cfg := services(t, st, func(c *config.Config) { c.Upstreams.ClientKey = "vault:client.pem" })
	svc.Keys.Signers = flakyOpener{Resolver: signer.Resolver{FileDir: dir, AllowFile: true}, fail: &fail}
	if err := StartCredentials(ctx, cfg, svc, log); err != nil {
		t.Fatalf("a key source that fails at start: %v", err)
	}
	if _, ok := svc.Keys.Client.Opened(); ok || !strings.Contains(logs.String(), "it is opened at its first use") {
		t.Fatalf("not opened, said: %s", logs.String())
	}
	fail = false
	if got, err := svc.Keys.OpenClientKey(ctx); err != nil || got.Fingerprint != k.Fingerprint {
		t.Fatalf("opened at its first use: %+v %v", got, err)
	}
	if !strings.Contains(logs.String(), "level=INFO msg=\"keys: the client key (upstreams.client_key) opened at its first use\" fingerprint="+k.Fingerprint) {
		t.Fatalf("the late open, in the server's log: %s", logs.String())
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
		!strings.Contains(err.Error(), "is registered to another key") {
		t.Fatalf("a channel key as the client key: %v", err)
	}
	// warnings: the rows over the ceiling, an upstream naming neither a file entry nor a row
	row := store.Credential{Name: "enterest", TokenURL: "https://idp.example/token", ClientID: "c", Prefix: "https://u.example/"}
	if err := st.InTx(ctx, store.CredentialLock(), func(tx *store.Tx) error { return tx.InsertCredential(ctx, &row, "os:1:t") }); err != nil {
		t.Fatal(err)
	}
	ghost := store.Upstream{Name: "ghost", Kind: store.UpstreamRepo, Prefix: "https://u.example/x", Mode: store.ModeMirror,
		Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t", Credential: "gone",
		Keys: []string{"sha256:" + strings.Repeat("a", 64)}, Platforms: []string{"linux_amd64"}}
	if err := st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &ghost) }); err != nil {
		t.Fatal(err)
	}
	was := store.CurrentCeilings()
	low := was
	low.Credentials = 1
	store.SetCeilings(low)
	defer store.SetCeilings(was)
	extra := store.Credential{Name: "second", TokenURL: "https://idp.example/token", ClientID: "c", Prefix: "https://u.example/"}
	if err := store.ExecRaw(ctx, st, "INSERT INTO credentials (id, name, token_url, client_id, prefix, allow_public, version, created_at, "+
		"created_by, changed_at, changed_by) VALUES (?, ?, ?, ?, ?, ?, 1, ?, 'os:1:t', ?, 'os:1:t')", store.NewID(), extra.Name, extra.TokenURL,
		extra.ClientID, extra.Prefix, false, store.TimeArg(st, time.Now()), store.TimeArg(st, time.Now())); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	if _, err := start(t, st, func(*config.Config) {}); err != nil {
		t.Fatal(err)
	}
	if out := logs.String(); !strings.Contains(out, "more than limits.ceilings.credentials") || !strings.Contains(out, "credential=gone") ||
		!strings.Contains(out, "upstreams=ghost") || strings.Contains(out, "credential=enterest") {
		t.Fatalf("the start's warnings: %s", out)
	}
	// one name space: a row whose name the file gains refuses the start
	if _, err := start(t, st, func(c *config.Config) {
		c.Upstreams.Credentials = []config.Credential{{Name: "enterest", Prefixes: []string{"https://u.example/"},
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

// The API's authorizer gives what a principal holds (Held), through the services WithAuthz makes:
// a channel's administrator reads the catalogue by it (spec 0053 phase 5c-3, the coordinator's
// review), and an authorizer wrapping it without forwarding Held would leave the reader at 404.
func TestAPIAuthorizerHolds(t *testing.T) {
	cfg := config.Default()
	cfg.Store = config.Store{Kind: "sqlite", SQLite: config.SQLite{Path: "/tmp/x.db"}, Migrate: "auto", Login: config.Login{Kind: "password"}}
	st := storetest.SQLite(t)
	svc, err := NewServices(cfg, st, authz.ServerAdmin{})
	if err != nil {
		t.Fatal(err)
	}
	osAdmin := authz.Actor{Kind: authz.ActorOS, ID: "1:t"}
	tn, err := svc.Tenants.CreateTenant(ctx, osAdmin, "main", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"prod", "staging"} {
		if _, err := svc.Tenants.CreateChannel(ctx, osAdmin, "main", c, store.ChannelSigned, ""); err != nil {
			t.Fatal(err)
		}
	}
	is := store.Issuer{TenantID: tn.ID, Name: "corp", URL: "https://idp.example", JWKSURI: "https://idp.example/jwks",
		Algorithms: []string{"RS256"}, CreatedBy: osAdmin.String()}
	if err := st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertIssuer(ctx, &is) }); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Auth.AddGrant(ctx, osAdmin, "main", "subject:corp|carl", []string{store.VerbAdmin}, tenants.GrantOn{Channel: "prod"}); err != nil {
		t.Fatal(err)
	}
	carl := authz.Actor{Kind: authz.ActorPrincipal, ID: "main/" + is.ID + "|carl", Tenant: "main",
		Principals: auth.Principals{{IssuerID: is.ID, Kind: store.PrincipalSubject, Value: "carl"}: true}}
	az := APIAuthorizer(st, &auth.TenantAuths{Store: st})
	if _, err := svc.WithAuthz(az).Releases.CatalogueSources(ctx, carl, "main"); err != nil {
		t.Fatalf("a channel's administrator through the API's authorizer: %v", err)
	}
	// a decorator that forwards Allow only: the channel's administrator is refused
	dropped := struct{ authz.Authorizer }{az}
	if _, err := svc.WithAuthz(dropped).Releases.CatalogueSources(ctx, carl, "main"); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("an authorizer without Held: %v", err)
	}
}
