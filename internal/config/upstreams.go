package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Upstreams configures upstream runs (spec 0009). The whole block is file-only.
type Upstreams struct {
	Concurrency  int           `yaml:"concurrency"`   // cells fetched at once per replica; default 4
	FetchTimeout time.Duration `yaml:"fetch_timeout"` // one file's download; default 10m
	MinRate      ByteSize      `yaml:"min_rate"`      // a download's least rate; default 64 KiB/s
	Interval     time.Duration `yaml:"interval"`      // between a mirror's scheduled runs; default 6h
	NegativeTTL  time.Duration `yaml:"negative_ttl"`  // a pull-through miss is not retried within it; default 1h
	// What one replica fetches at once and keeps waiting (spec 0009 phase 2, spec 0032; spec 0053
	// phase 5a: settings, no longer constants). 0 is the default.
	MaxPerHost          int `yaml:"max_per_host"`           // cells fetched at once per upstream host (runs, pull-through); default 2
	PullQueue           int `yaml:"pull_queue"`             // misses waiting for a worker; a full queue drops a miss; default 256
	PullTenantShare     int `yaml:"pull_tenant_share"`      // misses one tenant may have waiting; default 32
	PullCallerShare     int `yaml:"pull_caller_share"`      // misses one caller may have waiting; default 8
	PullMaxPerTenant    int `yaml:"pull_max_per_tenant"`    // fetches at once per tenant (never every worker); default 4
	PullTenantPerMinute int `yaml:"pull_tenant_per_minute"` // fetches a tenant may start in a minute; default 60
	PullMaxPerHost      int `yaml:"pull_max_per_host"`      // a lazy mirror's first requests at once per host and tenant; default 1
	NegativeMax         int `yaml:"negative_max"`           // cells remembered as not to fetch again yet; default 10000
	// Credentials are the named credentials private upstreams use (phase 3).
	Credentials []Credential `yaml:"credentials"`
	// BundleKeys are the bundle keys a site accepts, per tenant (spec 0014).
	BundleKeys []BundleKey `yaml:"bundle_keys"`
	// BundleSources say which authenticated bundle sources' releases may be public (spec 0014).
	BundleSources []BundleSource `yaml:"bundle_sources"`
	// ClientKey is the server's client key (spec 0049, simplified by spec 0053 phase 5b-4): a signer
	// reference, the key that signs every credential row's private_key_jwt assertion. Opened at start
	// for its purpose (client-assertion); never a channel key. Empty: no credential row can be
	// written or sign.
	ClientKey string `yaml:"client_key"`
	// TokenMaxSize and TokenMaxLife bound what a credential row's token endpoint answers: a longer
	// access_token is no token (default 16 KiB), and a token is cached no longer whatever expires_in
	// says (default 1h).
	TokenMaxSize ByteSize      `yaml:"token_max_size"`
	TokenMaxLife time.Duration `yaml:"token_max_life"`
}

// BundleSource plays a credential's part for bundle imports (spec 0014): releases from cells the
// exporting side needed a credential for, from these prefixes, into these tenants, may be public.
type BundleSource struct {
	Prefixes    []string `yaml:"prefixes"` // https source prefixes
	Tenants     []string `yaml:"tenants"`  // tenant names, or "*"
	AllowPublic bool     `yaml:"allow_public"`
}

// BundleKey pins a bundle key's fingerprint for some tenants (spec 0014): bundles signed by it may
// be imported into them.
type BundleKey struct {
	Fingerprint string   `yaml:"fingerprint"`
	Tenants     []string `yaml:"tenants"` // tenant names, or "*"
}

// BundleKeysFor returns the fingerprints pinned for a tenant.
func (c Config) BundleKeysFor(tenant string) []string {
	var out []string
	for _, k := range c.Upstreams.BundleKeys {
		if slices.Contains(k.Tenants, "*") || slices.Contains(k.Tenants, tenant) {
			out = append(out, k.Fingerprint)
		}
	}
	return out
}

// ReservedCredentialName is no credential's name, a file entry's or a row's: the API's route of the
// server's client key (spec 0053 phase 5b-4).
const ReservedCredentialName = "client-key"

// Credential is how kista obtains a token for a private upstream (spec 0009 phase 3): no secret
// in the database, none in the API. These are the file's entries; a server administrator writes
// credential rows too (spec 0053 phase 5b-4), one name space with these.
type Credential struct {
	Name        string   `yaml:"name"`
	Tenants     []string `yaml:"tenants"`      // tenant names, or "*"; none by default
	Prefixes    []string `yaml:"prefixes"`     // https upstream prefixes it is sent to
	AllowPublic bool     `yaml:"allow_public"` // releases it brings may be made public
	Kind        string   `yaml:"kind"`         // client_credentials | token_file
	// token_file
	TokenFile string `yaml:"token_file"`
	// client_credentials
	TokenURL          string        `yaml:"token_url"`
	ClientID          string        `yaml:"client_id"`
	Scope             string        `yaml:"scope"`
	Audience          string        `yaml:"audience"`
	ClientAuth        string        `yaml:"client_auth"`        // azure | file | key_file | secret
	AssertionFile     string        `yaml:"assertion_file"`     // file
	AssertionAudience string        `yaml:"assertion_audience"` // key_file: the JWT's aud (default token_url)
	KeyFile           string        `yaml:"key_file"`           // key_file: ZITADEL's JSON or a PEM key
	KeyID             string        `yaml:"key_id"`             // key_file with a PEM key
	ClientSecretFile  string        `yaml:"client_secret_file"` // secret
	ClientSecretEnv   string        `yaml:"client_secret_env"`  // secret
	Allow             []EgressAllow `yaml:"allow"`              // the token endpoint's addresses, beside egress.allow
}

// Defaults of upstreams:.
const (
	DefaultUpstreamConcurrency         = 4
	DefaultUpstreamFetchTimeout        = 10 * time.Minute
	DefaultUpstreamMinRate             = ByteSize(64 << 10)
	DefaultUpstreamInterval            = 6 * time.Hour
	DefaultUpstreamNegativeTTL         = time.Hour
	DefaultUpstreamMaxPerHost          = 2
	DefaultUpstreamPullQueue           = 256
	DefaultUpstreamPullTenantShare     = 32
	DefaultUpstreamPullCallerShare     = 8
	DefaultUpstreamPullMaxPerTenant    = 4
	DefaultUpstreamPullTenantPerMinute = 60
	DefaultUpstreamPullMaxPerHost      = 1
	DefaultUpstreamNegativeMax         = 10000
	DefaultTokenMaxSize                = ByteSize(16 << 10)
	DefaultTokenMaxLife                = time.Hour
)

// UpstreamLimits returns upstreams: with its defaults.
func (c Config) UpstreamLimits() Upstreams {
	u := c.Upstreams
	if u.Concurrency == 0 {
		u.Concurrency = DefaultUpstreamConcurrency
	}
	if u.FetchTimeout == 0 {
		u.FetchTimeout = DefaultUpstreamFetchTimeout
	}
	if u.MinRate == 0 {
		u.MinRate = DefaultUpstreamMinRate
	}
	if u.Interval == 0 {
		u.Interval = DefaultUpstreamInterval
	}
	if u.NegativeTTL == 0 {
		u.NegativeTTL = DefaultUpstreamNegativeTTL
	}
	for _, f := range u.fetchFields() {
		if *f.v == 0 {
			*f.v = f.def
		}
	}
	if u.TokenMaxSize == 0 {
		u.TokenMaxSize = DefaultTokenMaxSize
	}
	if u.TokenMaxLife == 0 {
		u.TokenMaxLife = DefaultTokenMaxLife
	}
	return u
}

// fetchField is one of what a replica fetches at once and keeps waiting: its key, its value, its
// default and the most it may be.
type fetchField struct {
	key       string
	v         *int
	def, most int
}

// fetchFields are what a replica fetches at once and keeps waiting (spec 0053 phase 5a). The queue is
// allocated at start, about 120 bytes a slot.
func (u *Upstreams) fetchFields() []fetchField {
	return []fetchField{
		{"max_per_host", &u.MaxPerHost, DefaultUpstreamMaxPerHost, 32},
		{"pull_queue", &u.PullQueue, DefaultUpstreamPullQueue, 65536},
		{"pull_tenant_share", &u.PullTenantShare, DefaultUpstreamPullTenantShare, 65536},
		{"pull_caller_share", &u.PullCallerShare, DefaultUpstreamPullCallerShare, 65536},
		{"pull_max_per_tenant", &u.PullMaxPerTenant, DefaultUpstreamPullMaxPerTenant, 32},
		{"pull_tenant_per_minute", &u.PullTenantPerMinute, DefaultUpstreamPullTenantPerMinute, 100_000},
		{"pull_max_per_host", &u.PullMaxPerHost, DefaultUpstreamPullMaxPerHost, 32},
		{"negative_max", &u.NegativeMax, DefaultUpstreamNegativeMax, 10_000_000},
	}
}

func validateUpstreams(bad func(string, ...any), c Config) {
	u := c.Upstreams
	if u.Concurrency < 0 || u.Concurrency > 32 {
		bad("upstreams.concurrency must be within 1..32")
	}
	if u.FetchTimeout != 0 && (u.FetchTimeout < time.Minute || u.FetchTimeout > 2*time.Hour) {
		bad("upstreams.fetch_timeout must be within 1m..2h")
	}
	if u.Interval != 0 && (u.Interval < 15*time.Minute || u.Interval > 7*24*time.Hour) {
		bad("upstreams.interval must be within 15m..168h")
	}
	if u.NegativeTTL != 0 && (u.NegativeTTL < time.Minute || u.NegativeTTL > 24*time.Hour) {
		bad("upstreams.negative_ttl must be within 1m..24h")
	}
	if u.MinRate != 0 && u.MinRate < 1<<10 {
		bad("upstreams.min_rate must be at least 1KiB")
	}
	for _, f := range u.fetchFields() {
		if *f.v != 0 && (*f.v < 1 || *f.v > f.most) {
			bad("upstreams.%s must be 0 (%d) or within 1..%d", f.key, f.def, f.most)
		}
	}
	// spec 0049: the answer is read up to egress's own limit (1 MiB), so a larger bound would bound nothing
	if u.TokenMaxSize != 0 && (u.TokenMaxSize < 64 || u.TokenMaxSize > 1<<20) {
		bad("upstreams.token_max_size must be within 64B..1MiB")
	}
	if u.TokenMaxLife != 0 && (u.TokenMaxLife < time.Minute || u.TokenMaxLife > 24*time.Hour) {
		bad("upstreams.token_max_life must be within 1m..24h")
	}
	if u.ClientKey != "" && !signerRef.MatchString(u.ClientKey) {
		bad("upstreams.client_key must be a signer reference (scheme:…)")
	}
	names := map[string]bool{}
	for i, cr := range u.Credentials {
		where := fmt.Sprintf("upstreams.credentials[%d]", i)
		if !sinkName.MatchString(cr.Name) || names[cr.Name] {
			bad("%s.name must match [a-z][a-z0-9-]{0,31} and be unique", where)
		}
		if cr.Name == ReservedCredentialName {
			bad("%s.name: %s is the route of the server's client key (GET /api/v1/credentials/client-key)", where, cr.Name)
		}
		names[cr.Name] = true
		if len(cr.Tenants) == 0 {
			bad("%s.tenants names the tenants that may use it (or *)", where)
		}
		for _, t := range cr.Tenants {
			if t != "*" && !tenantName.MatchString(t) {
				bad("%s.tenants: %q is not a tenant name or *", where, t)
			}
		}
		if len(cr.Prefixes) == 0 {
			bad("%s.prefixes names the upstream prefixes it is sent to", where)
		}
		for j, p := range cr.Prefixes {
			if !httpsPrefix(p) {
				bad("%s.prefixes[%d] must be an https URL without user info, query or fragment", where, j)
			}
		}
		abs := func(field, v string) {
			if v == "" || !filepath.IsAbs(v) {
				bad("%s.%s must be an absolute path", where, field)
			}
		}
		switch cr.Kind {
		case "token_file":
			abs("token_file", cr.TokenFile)
			if len(cr.Allow) > 0 {
				bad("%s.allow is for a token endpoint (client_credentials)", where)
			}
		case "client_credentials":
			tu, err := url.Parse(cr.TokenURL)
			devHTTP := tu != nil && tu.Scheme == "http" && c.Profile == ProfileDev && c.Egress.AllowLoopbackHTTP // egress checks loopback
			if err != nil || tu.Host == "" || tu.User != nil || tu.Scheme != "https" && !devHTTP {
				bad("%s.token_url must be an https URL", where)
			}
			if cr.ClientID == "" {
				bad("%s.client_id is required", where)
			}
			switch cr.ClientAuth {
			case "azure":
				if c.Azure.Identity.Kind == "" {
					bad("%s.client_auth azure needs azure.identity", where)
				}
			case "file":
				abs("assertion_file", cr.AssertionFile)
			case "key_file":
				abs("key_file", cr.KeyFile)
			case "secret":
				if (cr.ClientSecretFile == "") == (cr.ClientSecretEnv == "") {
					bad("%s: client_auth secret takes one of client_secret_file and client_secret_env", where)
				}
				if cr.ClientSecretFile != "" {
					abs("client_secret_file", cr.ClientSecretFile)
				}
			default:
				bad("%s.client_auth must be azure, file, key_file or secret", where)
			}
			for j, a := range cr.Allow {
				if _, err := netip.ParsePrefix(a.CIDR); err != nil || slices.Contains(a.Ports, 0) {
					bad("%s.allow[%d] is not a CIDR with ports", where, j)
				}
			}
		default:
			bad("%s.kind must be client_credentials or token_file", where)
		}
	}
	if len(u.BundleKeys) > 10 {
		bad("upstreams.bundle_keys: at most 10")
	}
	fps := map[string]bool{}
	for i, k := range u.BundleKeys {
		where := fmt.Sprintf("upstreams.bundle_keys[%d]", i)
		if !bundleFP.MatchString(k.Fingerprint) || fps[k.Fingerprint] {
			bad("%s.fingerprint must be sha256:<64 lowercase hex> and unique", where)
		}
		fps[k.Fingerprint] = true
		if len(k.Tenants) == 0 {
			bad("%s.tenants names the tenants it may sign for (or *)", where)
		}
		for _, t := range k.Tenants {
			if t != "*" && !tenantName.MatchString(t) {
				bad("%s.tenants: %q is not a tenant name or *", where, t)
			}
		}
	}
	if len(u.BundleSources) > 100 {
		bad("upstreams.bundle_sources: at most 100")
	}
	for i, b := range u.BundleSources {
		where := fmt.Sprintf("upstreams.bundle_sources[%d]", i)
		if len(b.Tenants) == 0 {
			bad("%s.tenants names the tenants it applies to (or *)", where)
		}
		for _, t := range b.Tenants {
			if t != "*" && !tenantName.MatchString(t) {
				bad("%s.tenants: %q is not a tenant name or *", where, t)
			}
		}
		if len(b.Prefixes) == 0 {
			bad("%s.prefixes names the bundle sources it covers", where)
		}
		for j, p := range b.Prefixes {
			if !httpsPrefix(p) {
				bad("%s.prefixes[%d] must be an https URL without user info, query or fragment", where, j)
			}
		}
	}
}

// httpsPrefix reports whether p is an https URL prefix without user info, query, fragment or "..".
func httpsPrefix(p string) bool {
	pu, err := url.Parse(p)
	return err == nil && pu.Scheme == "https" && pu.Host != "" && pu.User == nil && pu.RawQuery == "" &&
		pu.Fragment == "" && !strings.Contains(pu.Path, "..")
}

var bundleFP = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
