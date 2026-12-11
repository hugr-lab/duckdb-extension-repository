// Package app wires configuration to the store and services.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	rdsauth "github.com/aws/aws-sdk-go-v2/feature/rds/auth"
	"golang.org/x/oauth2"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/audit/sinks"
	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bootstrap"
	awscloud "github.com/hugr-lab/duckdb-extension-repository/internal/cloud/aws"
	"github.com/hugr-lab/duckdb-extension-repository/internal/cloud/azure"
	gcpcloud "github.com/hugr-lab/duckdb-extension-repository/internal/cloud/gcp"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/icon"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource/awskms"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource/azurekv"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource/gcpkms"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource/kubesecret"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource/vault"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
	"github.com/hugr-lab/duckdb-extension-repository/internal/vaultapi"
	"github.com/hugr-lab/duckdb-extension-repository/internal/vaultlogin"
)

// OpenStore opens the configured store and migrates it (store.migrate auto) or checks it (check).
func OpenStore(ctx context.Context, cfg config.Config) (*store.Store, error) {
	var login store.Login
	switch cfg.Store.Login.Kind {
	case "entra":
		id := cfg.Azure.Identity
		cloudName := cfg.Azure.Cloud
		if cloudName == "" {
			cloudName = "public"
		}
		cred, err := azure.Credential(azure.Identity{Kind: id.Kind, ClientID: id.ClientID, TenantID: id.TenantID}, cloudName,
			cfg.Profile == config.ProfileDev)
		if err != nil {
			return nil, err
		}
		scope := store.ScopePostgres
		if cfg.Store.Kind == "sqlserver" {
			scope = store.ScopeSQLServer
		}
		login = store.EntraLogin{Credential: cred, Scope: scope}
	case "aws":
		l, err := rdsLogin(cfg)
		if err != nil {
			return nil, err
		}
		login = l
	case "gcp":
		l, err := cloudSQLLogin(cfg)
		if err != nil {
			return nil, err
		}
		login = l
	case "vault":
		l, err := VaultLogin(cfg)
		if err != nil {
			return nil, err
		}
		login = l
	default:
		login = store.PasswordLogin{Env: cfg.Store.Login.PasswordEnv, File: cfg.Store.Login.PasswordFile}
	}
	var (
		s   *store.Store
		err error
	)
	switch cfg.Store.Kind {
	case "sqlite":
		s, err = store.OpenSQLite(ctx, cfg.Store.SQLite.Path)
	case "postgres":
		s, err = store.OpenPostgres(ctx, cfg.Store.DSN, login, cfg.Store.MaxOpenConns, []byte(cfg.Store.CAPEM))
	case "sqlserver":
		s, err = store.OpenSQLServer(ctx, cfg.Store.DSN, login, cfg.Store.MaxOpenConns)
	default:
		return nil, fmt.Errorf("app: unknown store kind %q", cfg.Store.Kind)
	}
	if err != nil {
		return nil, err
	}
	if cfg.Store.Migrate == "auto" {
		err = s.Migrate(ctx)
	} else {
		err = s.Check(ctx)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	s.EventClients = cfg.EventSettings().ClientAddresses
	// the server's ceilings (spec 0038, amended: limits.ceilings), in force before any check reads them
	store.SetCeilings(cfg.Limits.Ceilings.Settings())
	if s.LimitDefaults, err = cfg.LimitSettings(); err != nil { // spec 0038 (validated at load)
		s.Close()
		return nil, err
	}
	// events written here carry the configured sinks' bits (spec 0010)
	if len(cfg.Events.Sinks) > 0 {
		// a sink without a free bit gets none until a serve replica frees a removed sink's
		if _, err := sinks.Attach(ctx, s, cfg.Events.Sinks); err != nil && !errors.Is(err, store.ErrNoSinkBit) {
			s.Close()
			return nil, err
		}
	}
	return s, nil
}

// Services are the service layer over one store.
type Services struct {
	Store    *store.Store
	Sources  *keysource.Registry
	Tenants  *tenants.Service
	Keys     *keys.Service
	Releases *release.Service // Blob is set by callers that store bodies (WithBlob)
	Auth     *tenants.AuthAdmin
	// Upstreams manages upstreams (spec 0009); runs need a blob service (WithBlob).
	Upstreams *upstream.Service
	// Attachments holds documents about bodies (spec 0011); it needs a blob service (WithBlob).
	Attachments *attachment.Service
	// Licenses are the tenants' licences (spec 0012).
	Licenses *licenses.Service
	// Credentials are the server's credential rows (spec 0049; spec 0053 phase 5b-4): a server
	// administrator writes them.
	Credentials *credential.Service
}

// WithBlob gives the release, upstream and attachment services a blob service (adding a release
// stores its body, an attachment its content).
func (s *Services) WithBlob(b *blob.Service) {
	s.Releases.Blob, s.Upstreams.Blob, s.Attachments.Blob = b, b, b
}

// KeySources builds the registry of key sources from config (spec 0004): the built-in file source
// and every configured vault or KMS. Sources are not contacted here: kista starts even when one is
// unreachable, and signing through it fails closed.
func KeySources(cfg config.Config) (*keysource.Registry, error) {
	reg := keysource.NewRegistry(signer.Resolver{FileDir: cfg.Signers.FileDir, AllowFile: cfg.FileSignersAllowed()})
	for _, src := range cfg.Signers.Sources {
		opts := keysource.Options{Allow: src.Allow, MaxConcurrency: src.MaxConcurrency, Recheck: src.Recheck, Timeout: src.Timeout}
		switch src.Kind {
		case "vault":
			v := src.Vault
			api, err := vaultapi.New(vaultapi.Config{
				Address: v.Address, Namespace: v.Namespace, CAFile: v.CAFile,
				AuthKind: v.Auth.Kind, AuthMount: v.Auth.Mount, Role: v.Auth.Role, TokenFile: v.Auth.TokenFile,
				AllowHTTP: cfg.Profile == config.ProfileDev, Timeout: src.Timeout,
			})
			if err != nil {
				return nil, fmt.Errorf("app: source %s: %w", src.Name, err)
			}
			if err := reg.Add(src.Name, vault.New(api, v.Mount), opts); err != nil {
				return nil, err
			}
		case "azurekv":
			a := src.AzureKV
			cloudName := a.Cloud
			if cloudName == "" {
				cloudName = "public"
			}
			host, err := azure.Host(cloudName, a.Vault, a.ManagedHSM)
			if err != nil {
				return nil, fmt.Errorf("app: source %s: %w", src.Name, err)
			}
			cred, err := azure.Credential(azure.Identity{Kind: src.Identity.Kind, ClientID: src.Identity.ClientID,
				TenantID: src.Identity.TenantID}, cloudName, cfg.Profile == config.ProfileDev)
			if err != nil {
				return nil, fmt.Errorf("app: source %s: %w", src.Name, err)
			}
			requireHSM := a.RequireHSM == nil || *a.RequireHSM
			b, err := azurekv.New(host, cred, requireHSM, azurekv.Options{Timeout: src.Timeout, Transport: azure.HTTPClient()})
			if err != nil {
				return nil, fmt.Errorf("app: source %s: %w", src.Name, err)
			}
			if err := reg.Add(src.Name, b, opts); err != nil {
				return nil, err
			}
		case "awskms":
			a := src.AWSKMS
			dev := cfg.Profile == config.ProfileDev
			creds, err := awscloud.Credentials(AWSIdentity(src.Identity, a.RoleARN), a.Region,
				awscloud.Options{Dev: dev, FIPS: a.FIPS, STSEndpoint: a.EndpointURL})
			if err != nil {
				return nil, fmt.Errorf("app: source %s: %w", src.Name, err)
			}
			b, err := awskms.New(a.Region, a.Account, a.AllowMultiRegion, creds, awskms.Options{Endpoint: a.EndpointURL, FIPS: a.FIPS})
			if err != nil {
				return nil, fmt.Errorf("app: source %s: %w", src.Name, err)
			}
			if err := reg.Add(src.Name, b, opts); err != nil {
				return nil, err
			}
		case "gcpkms":
			g := src.GCPKMS
			ts, hc, err := GCPTokens(cfg, g.GCPCreds)
			if err != nil {
				return nil, fmt.Errorf("app: source %s: %w", src.Name, err)
			}
			requireHSM := g.RequireHSM == nil || *g.RequireHSM
			if err := reg.Add(src.Name, gcpkms.New(g.KeyRing, ts, requireHSM, hc, gcpkms.Options{Endpoint: g.EndpointURL}), opts); err != nil {
				return nil, err
			}
		case "kubesecret":
			// spec 0026: the Secret volume is checked at every open, not here
			b, err := kubesecret.New(src.KubeSecret.Dir, kubesecret.Options{})
			if err != nil {
				return nil, fmt.Errorf("app: source %s: %w", src.Name, err)
			}
			if err := reg.Add(src.Name, b, opts); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("app: source %s: kind %s is not available in this build", src.Name, src.Kind)
		}
	}
	return reg, nil
}

// rdsLogin is RDS IAM authentication (spec 0020): a token signed locally with the service's AWS
// identity for each new connection, bound to its host, port and user, good for 15 minutes.
func rdsLogin(cfg config.Config) (store.Login, error) {
	creds, err := awscloud.Credentials(AWSIdentity(cfg.AWS.Identity, ""), cfg.AWS.Region,
		awscloud.Options{Dev: cfg.Profile == config.ProfileDev})
	if err != nil {
		return nil, fmt.Errorf("app: store.login aws: %w", err)
	}
	region := cfg.AWS.Region
	return store.TokenLogin{For: func(ctx context.Context, t store.Target) (string, error) {
		tok, err := rdsauth.BuildAuthToken(ctx, net.JoinHostPort(t.Host, strconv.Itoa(int(t.Port))), region, t.User, creds)
		if err != nil {
			return "", fmt.Errorf("store: the service's AWS identity did not give a database token: %w", err)
		}
		return tok, nil
	}}, nil
}

// VaultLogin is the database password from Vault or OpenBao (spec 0027): a client of its own (never
// a key source's, whose role signs), a KV v2 field or a static role's password, the DSN's user.
func VaultLogin(cfg config.Config) (*vaultlogin.Login, error) {
	v := cfg.Store.Login.Vault
	api, err := vaultapi.New(vaultapi.Config{
		Address: v.Address, Namespace: v.Namespace, CAFile: v.CAFile,
		AuthKind: v.Auth.Kind, AuthMount: v.Auth.Mount, Role: v.Auth.Role, TokenFile: v.Auth.TokenFile,
		AllowHTTP: cfg.Profile == config.ProfileDev,
	})
	if err != nil {
		return nil, fmt.Errorf("app: store.login vault: %w", err)
	}
	user, err := store.DSNUser(cfg.Store.Kind, cfg.Store.DSN)
	if err != nil {
		return nil, fmt.Errorf("app: store.login vault: %w", err)
	}
	o := vaultlogin.Options{User: user}
	switch {
	case v.KV != nil:
		o.Kind, o.Mount, o.Path, o.Field, o.Version, o.Cache = vaultlogin.KV, v.KV.Mount, v.KV.Path, v.KV.Field, v.KV.Version,
			v.VaultLoginCacheOrDefault()
	case v.StaticRole != nil:
		o.Kind, o.Mount, o.Name = vaultlogin.StaticRole, v.StaticRole.Mount, v.StaticRole.Name
	}
	l, err := vaultlogin.New(api, o)
	if err != nil {
		return nil, fmt.Errorf("app: store.login vault: %w", err)
	}
	return l, nil
}

// metadataURL replaces the metadata server for the gcp database login in tests.
var metadataURL string

// cloudSQLLogin is Cloud SQL IAM database authentication (spec 0020): an access token of the
// service's principal, scoped to the database login only.
func cloudSQLLogin(cfg config.Config) (store.Login, error) {
	c := cfg.GCP.GCPCreds
	var ts oauth2.TokenSource
	if c.EndpointURL != "" {
		ts = gcpcloud.StaticToken()
	} else {
		var err error
		ts, err = gcpcloud.TokenSource(c.CredentialsFile, c.Principal, gcpcloud.Options{Dev: cfg.Profile == config.ProfileDev,
			HTTPClient: gcpcloud.HTTPClient(), Scopes: []string{gcpcloud.SQLLoginScope}, MetadataURL: metadataURL})
		if err != nil {
			return nil, fmt.Errorf("app: store.login gcp: %w", err)
		}
	}
	return store.TokenLogin{For: func(ctx context.Context, _ store.Target) (string, error) {
		tok, err := gcpcloud.Token(ctx, ts)
		if err != nil {
			return "", fmt.Errorf("store: the service's Google identity did not give a database token: %w", err)
		}
		return tok.AccessToken, nil
	}}, nil
}

// GCPTokens are the Google credentials of a source or a domain (spec 0004 phase 4), with the HTTP
// client their calls use. A development fake (endpoint_url) gets a fixed token and no credential.
func GCPTokens(cfg config.Config, c config.GCPCreds) (oauth2.TokenSource, *http.Client, error) {
	hc := gcpcloud.HTTPClient()
	if c.EndpointURL != "" {
		return gcpcloud.StaticToken(), hc, nil
	}
	ts, err := gcpcloud.TokenSource(c.CredentialsFile, c.Principal, gcpcloud.Options{Dev: cfg.Profile == config.ProfileDev, HTTPClient: hc})
	return ts, hc, err
}

// AWSIdentity is a configured AWS identity, with the role to assume after it ("" for none).
func AWSIdentity(id *config.Identity, assume string) awscloud.Identity {
	out := awscloud.Identity{AssumeRole: assume}
	if id != nil {
		out.Kind, out.PlatformRole, out.AccessKeyFile, out.SecretKeyFile = id.Kind, id.RoleARN, id.AccessKeyFile, id.SecretKeyFile
	}
	return out
}

// APIAuthorizer is the API's authorizer: the tenants' grants (authz.Grants), which also give what a
// principal holds in a tenant, read once (Held: the catalogue's reads test a channel's
// administrators' channels in memory, spec 0053 phase 5c-3). Anything wrapping it forwards Held, or
// a channel's administrator reads no catalogue (TestAPIAuthorizerHolds).
func APIAuthorizer(st *store.Store, auths *auth.TenantAuths) authz.Authorizer {
	return authz.Grants{Store: st, Auths: auths}
}

// NewServices builds the services with an authorizer.
func NewServices(cfg config.Config, s *store.Store, az authz.Authorizer) (*Services, error) {
	reg, err := KeySources(cfg)
	if err != nil {
		return nil, err
	}
	eg, err := Egress(cfg)
	if err != nil {
		return nil, err
	}
	ks := &keys.Service{
		Store:      s,
		Signers:    reg,
		Authz:      az,
		MinTrusted: cfg.Rotation.MinTrusted,
		MinDemoted: cfg.Rotation.MinDemoted,
		Client:     keys.NewServerClientKey(cfg.Upstreams.ClientKey), // opened by StartCredentials, or at first use
	}
	cat := cfg.CatalogueSettings()
	rel := &release.Service{Store: s, Signers: ks, Authz: az, MaxBytes: int64(cat.MaxBytes), KeepLanded: cat.KeepLanded,
		Meta: MetaLimits(cfg), TenantKeysOff: !cfg.Publishers.TenantKeysOn(), Log: slog.Default()}
	maxBody, maxIngests := cfg.BlobLimits()
	ul := cfg.UpstreamLimits()
	creds, err := Credentials(cfg)
	if err != nil {
		return nil, err
	}
	bundles, err := credential.NewBundleSources(cfg.Upstreams.BundleSources)
	if err != nil {
		return nil, err
	}
	// the one resolver (spec 0049), shared by upstreams and the licence relay: the file's entries and
	// the credential rows (spec 0053 phase 5b-4), whose token endpoints' answers are bounded and go
	// through the tenants' egress client (eg), never the file entries' own; the rows' assertions are
	// signed by the server's client key (ks.Client, opened at start)
	rows := &credential.Rows{Store: s, Post: eg, Hosts: eg, Keys: ks, MaxSize: int(ul.TokenMaxSize), MaxLife: ul.TokenMaxLife,
		Log: slog.Default()}
	resolver := &credential.Resolver{Configured: creds, Bundles: bundles, Rows: rows}
	// what a private upstream brought becomes public only as the one rule allows: a file entry's or
	// a row's allow_public (spec 0009 phase 3, spec 0053 phase 5b-4), upstreams.bundle_sources for
	// an authenticated bundle source (0014)
	rel.MayPublish = resolver.MayPublish
	// a purge before every replica keeps purged slots could see its slot refilled (spec 0016)
	rel.PurgeOff = cfg.GCSettings().Interval == 0
	rel.RetentionInterval = cfg.Retention.IntervalOrDefault() // spec 0042: a channel's next run
	at := &attachment.Service{Store: s, Authz: az, MaxSize: cfg.Attachments.MaxSize}
	lic := &licenses.Service{Store: s, Authz: az, Enabled: cfg.Licenses.On(), Refuse: cfg.Licenses.Refused(), Fetch: eg, Hosts: eg, Credentials: resolver,
		Interval: cfg.Licenses.RefreshOrDefault(), Log: slog.Default()}
	return &Services{
		Store:    s,
		Sources:  reg,
		Tenants:  &tenants.Service{Store: s, Authz: az, DefaultTenant: cfg.DefaultTenant()},
		Keys:     ks,
		Releases: rel,
		Auth: &tenants.AuthAdmin{Store: s, Authz: az, Fetch: eg, Hosts: eg, PublicURL: cfg.Serve.PublicURL,
			AllowHTTP: cfg.Egress.AllowLoopbackHTTP, ServerAudiences: cfg.ServerAudiences(),
			ServerIssuerURLs: serverIssuerURLs(cfg), TenantKeysOff: !cfg.Publishers.TenantKeysOn()},
		Upstreams: &upstream.Service{Store: s, Releases: rel, Fetch: eg, Hosts: eg, Authz: az, MaxBody: maxBody, MaxIngests: maxIngests,
			TempDir: filepath.Join(cfg.SpoolDir(), "upstream"), Log: slog.Default(),
			Config: upstream.Config{Concurrency: ul.Concurrency, PerHost: ul.MaxPerHost, LazyPerHost: ul.PullMaxPerHost,
				FetchTimeout: ul.FetchTimeout, MinRate: int64(ul.MinRate), Interval: ul.Interval}, Credentials: resolver, Uploads: uploadSettings(cfg), Licenses: lic},
		Attachments: at,
		Licenses:    lic,
		Credentials: &credential.Service{Store: s, Authz: az, Configured: creds, ClientKey: ks.ClientKeyConfigured,
			Hosts: eg, Rows: rows, AllowHTTP: cfg.Egress.AllowLoopbackHTTP, Log: slog.Default()},
	}, nil
}

// MetaLimits are the metadata block's bounds on an entry's metadata (spec 0050).
func MetaLimits(cfg config.Config) release.MetaLimits {
	m := cfg.MetadataSettings()
	return release.MetaLimits{SummaryMax: m.SummaryMax, LicenseMax: m.LicenseMax, URLMax: m.URLMax,
		Icon: icon.Limits{MaxBytes: int64(m.IconMaxSize), MinSide: m.IconMinSide, MaxSide: m.IconMaxSide}}
}

// Credentials builds the private upstreams' credentials (spec 0009 phase 3): each token endpoint
// through egress with egress.allow and the credential's own allowlist; the platform's identity for
// client_auth azure. Nothing is contacted here.
func Credentials(cfg config.Config) (credential.Registry, error) {
	d := credential.Deps{Poster: func(c config.Credential) (credential.Poster, error) { return egressWith(cfg, c.Allow, 0, nil) }}
	if cfg.Azure.Identity.Kind != "" {
		id := cfg.Azure.Identity
		cloudName := cfg.Azure.Cloud
		if cloudName == "" {
			cloudName = "public"
		}
		// Entra's federated credential audience per cloud
		d.AzureExchange = map[string]string{"public": "api://AzureADTokenExchange", "china": "api://AzureADTokenExchangeChina",
			"usgov": "api://AzureADTokenExchangeUSGov"}[cloudName]
		// one credential, made at first use: its token cache is reused
		cred := sync.OnceValues(func() (azcore.TokenCredential, error) {
			return azure.Credential(azure.Identity{Kind: id.Kind, ClientID: id.ClientID, TenantID: id.TenantID}, cloudName,
				cfg.Profile == config.ProfileDev)
		})
		d.Azure = func(ctx context.Context, scope string) (string, error) {
			c, err := cred()
			if err != nil {
				return "", err
			}
			tok, err := c.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{scope}})
			return tok.Token, err
		}
	}
	return credential.New(cfg.Upstreams.Credentials, d)
}

// StartCredentials makes a start's checks of the credentials (spec 0053 phase 5b-4). It opens the
// server's client key (upstreams.client_key) and refuses to start on what another try does not
// change (a bad reference, the wrong purpose, a failed check, another key's fingerprint); a key
// source that fails (unreachable, a timeout) is a warning, the key opened at its first use once the
// source is back (logged with its fingerprint then): a KMS outage stops the rows' token requests, not
// serving. It refuses a name that is both a file entry and a credential row (one name space; the row
// was written before the file gained the entry), and warns about rows over
// limits.ceilings.credentials and upstreams whose credential names neither.
func StartCredentials(ctx context.Context, cfg config.Config, svc *Services, log *slog.Logger) error {
	if svc.Keys.ClientKeyConfigured() {
		svc.Keys.Client.Log = log // a late open is said in the server's log
		k, err := svc.Keys.OpenClientKey(ctx)
		switch {
		case errors.Is(err, keys.ErrSigner):
			return fmt.Errorf("upstreams.client_key: %w", err)
		case err != nil:
			log.Warn("serve: the client key (upstreams.client_key) could not be opened: it is opened at its first use; until then credential "+
				"rows bring no token", "error", err)
		default:
			log.Info("serve: the client key", "fingerprint", k.Fingerprint)
		}
	}
	rows, err := svc.Store.Credentials(ctx)
	if err != nil {
		return err
	}
	var both []string
	for _, c := range rows {
		if _, ok := svc.Credentials.Configured[c.Name]; ok {
			both = append(both, c.Name)
		}
	}
	if len(both) > 0 {
		return fmt.Errorf("upstreams.credentials: %s is both an entry of the configuration file and a credential row: one name names one "+
			"credential; rename the file's entry, or remove the row (DELETE /api/v1/credentials/{name}) from a kista without the entry",
			strings.Join(both, ", "))
	}
	if len(rows) > store.MaxCredentials {
		log.Warn("serve: the credential rows are more than limits.ceilings.credentials: no row is added until some are removed",
			"rows", len(rows), "ceiling", store.MaxCredentials)
	}
	none, err := svc.Store.UpstreamsNamingNone(ctx)
	if err != nil {
		return err
	}
	for name, ups := range none {
		if _, ok := svc.Credentials.Configured[name]; !ok {
			log.Warn("serve: upstreams name a credential that is neither an entry of the configuration file nor a credential row: they fetch "+
				"nothing private until it is written or they name another", "credential", name, "upstreams", strings.Join(ups, ", "))
		}
	}
	return nil
}

// WithAuthz returns the services with another authorizer (the API's), sharing everything else.
func (s *Services) WithAuthz(az authz.Authorizer) *Services {
	ten, ks, rel, au, up, at := *s.Tenants, *s.Keys, *s.Releases, *s.Auth, s.Upstreams.WithAuthz(az), *s.Attachments
	ten.Authz, ks.Authz, rel.Authz, au.Authz, at.Authz = az, az, az, az, az
	rel.Signers = &ks
	up.Releases = &rel
	cr := *s.Credentials // the token sources (Rows) stay the one instance
	cr.Authz = az
	return &Services{Store: s.Store, Sources: s.Sources, Tenants: &ten, Keys: &ks, Releases: &rel, Auth: &au, Upstreams: up, Attachments: &at,
		Licenses: s.Licenses.WithAuthz(az), Credentials: &cr}
}

func serverIssuerURLs(cfg config.Config) []string {
	var out []string
	for _, s := range cfg.Auth.ServerIssuers {
		out = append(out, s.URL)
	}
	return out
}

// BootstrapDeps are the services the configuration's bootstrap acts through (spec 0020 phase 4a).
func BootstrapDeps(svc *Services, log *slog.Logger) bootstrap.Deps {
	return bootstrap.Deps{Store: svc.Store, Tenants: svc.Tenants, Auth: svc.Auth, Keys: svc.Keys, Upstreams: svc.Upstreams, Releases: svc.Releases,
		Credentials: svc.Credentials, Log: log}
}

// uploadSettings are the bundles block's limits on uploads (spec 0014 phase 2).
func uploadSettings(cfg config.Config) upstream.UploadSettings {
	b := cfg.Bundles.Settings()
	return upstream.UploadSettings{MaxSize: int64(b.MaxSize), ChunkSize: int64(b.ChunkSize), MaxBytes: int64(b.MaxBytes), MaxUploads: b.MaxUploads,
		TTL: b.UploadTTL, MaxAge: b.UploadMaxAge}
}
