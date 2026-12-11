package config

import (
	"cmp"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential/credspec"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream/upspec"
)

// Bootstrap names what a first start creates (spec 0020 phase 4a): DuckDB versions, one tenant
// with its audiences, channels, keys, issuer, console client, grants and publisher keys, and the
// server's upstreams and credential rows. Each field is a parameter of the service call the admin
// command of the same purpose makes. It is applied once.
type Bootstrap struct {
	Versions []BootstrapVersion `yaml:"versions" json:"versions,omitempty"`
	Tenant   BootstrapTenant    `yaml:"tenant" json:"tenant,omitempty"`
	Channels []BootstrapChannel `yaml:"channels" json:"channels,omitempty"`
	Issuer   *BootstrapIssuer   `yaml:"issuer" json:"issuer,omitempty"`
	Grants   []BootstrapGrant   `yaml:"grants" json:"grants,omitempty"`
	// Upstreams are the server's upstreams (upstream add, spec 0024; spec 0053 phase 5c-5: a channel
	// names those it takes, in its follows or as a passthrough channel's upstream); omitempty keeps the
	// digest of a section without them as it was.
	Upstreams []BootstrapUpstream `yaml:"upstreams" json:"upstreams,omitempty"`
	// Credentials are the server's credential rows (credential add, spec 0049; spec 0053 phase 5c-6),
	// each signed by upstreams.client_key, in one name space with upstreams.credentials; an upstream of
	// the section may name one. omitempty keeps the digest of a section without them as it was.
	Credentials []BootstrapCredential `yaml:"credentials" json:"credentials,omitempty"`
	// PublisherKeys are the tenant's publisher keys (tenant publisher-key add, spec 0023; spec 0053
	// phase 5c-6), added whatever publishers.tenant_keys says: the bootstrap is the server's act.
	PublisherKeys []BootstrapPublisherKey `yaml:"publisher_keys" json:"publisher_keys,omitempty"`
}

// BootstrapCredential is a credential row of the server's (credential add, spec 0053 phase 5b-4):
// an OAuth 2.0 client_credentials login with private_key_jwt, its assertion signed by the server's
// client key; no secret.
type BootstrapCredential struct {
	Name        string `yaml:"name" json:"name,omitempty"`
	Prefix      string `yaml:"prefix" json:"prefix,omitempty"`
	TokenURL    string `yaml:"token_url" json:"token_url,omitempty"`
	ClientID    string `yaml:"client_id" json:"client_id,omitempty"`
	Scope       string `yaml:"scope" json:"scope,omitempty"`
	Audience    string `yaml:"audience" json:"audience,omitempty"`
	AllowPublic bool   `yaml:"allow_public" json:"allow_public,omitempty"`
}

// Spec is the row as credential add takes it.
func (c BootstrapCredential) Spec() credspec.Spec {
	return credspec.Spec{Name: c.Name, TokenURL: c.TokenURL, ClientID: c.ClientID, Scope: c.Scope, Audience: c.Audience, Prefix: c.Prefix,
		AllowPublic: c.AllowPublic}
}

// BootstrapPublisherKey is a publisher key of the tenant's (tenant publisher-key add): an OpenSSH
// public key line, and how long it lasts from the apply.
type BootstrapPublisherKey struct {
	PublicKey string `yaml:"public_key" json:"public_key,omitempty"`
	// Lifetime is a Go duration counted from the apply (8760h, a year), as every duration of the
	// configuration is and as limits.ceilings.publisher_key_lifetime bounds it (the coordinator's
	// review of 5c-6: not the CLI's -expires 365d, nor a time, which the section, kept in the file,
	// would pass); none: the key never expires.
	Lifetime string `yaml:"lifetime" json:"lifetime,omitempty"`
}

// MinKeyLifetime is the shortest lifetime a section's key takes: a key that expires before it is
// added is no key, and the apply never meets AddPublisherKey's refusal of an expiry already past.
const MinKeyLifetime = time.Minute

// LifetimeDuration is how long the key lasts from the apply; 0 when the section names none (it never
// expires). One under MinKeyLifetime is refused, at load and in the plan.
func (k BootstrapPublisherKey) LifetimeDuration() (time.Duration, error) {
	if k.Lifetime == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(k.Lifetime)
	switch {
	case err != nil || d <= 0:
		return 0, fmt.Errorf("%w: lifetime %q is no duration: 8760h for a year; none for a key that never expires", store.ErrInvalid,
			k.Lifetime)
	case d < MinKeyLifetime:
		return 0, fmt.Errorf("%w: lifetime %q is under %s: the key would expire before it is added", store.ErrInvalid, k.Lifetime,
			MinKeyLifetime)
	}
	return d, nil
}

// BootstrapUpstream is an upstream of the server's (upstream add, spec 0009): a mirror or
// pull-through upstream; bundle mode is an operator's, never the bootstrap's. It names no channel
// (spec 0053 phase 5c-5): the channels that take it say so.
type BootstrapUpstream struct {
	Name   string   `yaml:"name" json:"name,omitempty"`
	Kind   string   `yaml:"kind" json:"kind,omitempty"`
	Prefix string   `yaml:"prefix" json:"prefix,omitempty"`
	Keys   []string `yaml:"keys" json:"keys,omitempty"`
	Mode   string   `yaml:"mode" json:"mode,omitempty"`
	// Fetch is a mirror's: eager or lazy (spec 0032); "" is eager, never defaulted, so a section
	// applied before it keeps its digest
	Fetch      string                   `yaml:"fetch" json:"fetch,omitempty"`
	Platforms  []string                 `yaml:"platforms" json:"platforms,omitempty"`
	Extensions []BootstrapUpstreamEntry `yaml:"extensions" json:"extensions,omitempty"`
	Visibility string                   `yaml:"visibility" json:"visibility,omitempty"`
	Credential string                   `yaml:"credential" json:"credential,omitempty"`
	// DuckDBVersions is its own matrix's DuckDB versions (spec 0053 phase 4b), each registered on the
	// server or by the section; none: the server's registered versions. omitempty keeps the digest of
	// a section without it as it was.
	DuckDBVersions []string `yaml:"duckdb_versions" json:"duckdb_versions,omitempty"`
}

// BootstrapUpstreamEntry is an allowlist entry: a name and the versions taken (none: any).
type BootstrapUpstreamEntry struct {
	Name     string   `yaml:"name" json:"name,omitempty"`
	Versions []string `yaml:"versions" json:"versions,omitempty"`
	Eager    bool     `yaml:"eager" json:"eager,omitempty"` // a lazy mirror fetches it unasked (spec 0032)
}

// StoreEntries are the allowlist as the store holds it.
func (u BootstrapUpstream) StoreEntries() []store.UpstreamEntry {
	out := make([]store.UpstreamEntry, len(u.Extensions))
	for i, e := range u.Extensions {
		out[i] = store.UpstreamEntry{Name: e.Name, Versions: e.Versions, Eager: e.Eager}
	}
	return out
}

// BootstrapVersion is a server-wide DuckDB version (version add).
type BootstrapVersion struct {
	Version string   `yaml:"version" json:"version,omitempty"`
	Kind    string   `yaml:"kind" json:"kind,omitempty"`
	CAPIs   []string `yaml:"c_apis" json:"c_apis,omitempty"`
}

// BootstrapTenant is the tenant (tenant create) and its audiences (tenant audience add).
type BootstrapTenant struct {
	Name        string   `yaml:"name" json:"name,omitempty"`
	DisplayName string   `yaml:"display_name" json:"display_name,omitempty"`
	Audiences   []string `yaml:"audiences" json:"audiences,omitempty"`
	// Limits are the tenant's own limits (spec 0038): those named are set, the others left as they
	// are; omitempty keeps the digest of a section without them as it was
	Limits *Limits `yaml:"limits" json:"limits,omitempty"`
}

// BootstrapChannel is a channel (channel create), its DuckDB versions (added, never removed), its
// first key, added active, and what it takes (spec 0053 phase 5c-5): a passthrough channel's
// upstream, its one follow (channel create -upstream); a signed channel's hold (channel hold),
// follows (channel follow) and rules (channel source). Those are omitempty, so a section without
// them keeps its digest.
type BootstrapChannel struct {
	Name     string            `yaml:"name" json:"name,omitempty"`
	Kind     string            `yaml:"kind" json:"kind,omitempty"`
	Versions []string          `yaml:"versions" json:"versions,omitempty"`
	Key      string            `yaml:"key" json:"key,omitempty"`
	Upstream string            `yaml:"upstream" json:"upstream,omitempty"`
	Hold     string            `yaml:"hold" json:"hold,omitempty"` // a Go duration, as the API takes it: 24h; 0 for none
	Follows  []BootstrapFollow `yaml:"follows" json:"follows,omitempty"`
	Rules    []BootstrapRule   `yaml:"rules" json:"rules,omitempty"`
}

// BootstrapFollow is a follow of a whole source (channel follow): tenant:<name> or upstream:<name>,
// in a mode, auto (the default) or manual.
type BootstrapFollow struct {
	Source string `yaml:"source" json:"source,omitempty"`
	Mode   string `yaml:"mode" json:"mode,omitempty"`
}

// BootstrapRule is a name's source in the channel (channel source): tenant:<name> or
// upstream:<name>, in a mode, auto or manual (the default).
type BootstrapRule struct {
	Name   string `yaml:"name" json:"name,omitempty"`
	Source string `yaml:"source" json:"source,omitempty"`
	Mode   string `yaml:"mode" json:"mode,omitempty"`
}

// HoldDuration is the channel's hold, a Go duration as every duration of the configuration is and as
// the API takes a hold (24h; 0 for none); 0 when the section names none.
func (c BootstrapChannel) HoldDuration() (time.Duration, error) {
	if c.Hold == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(c.Hold)
	if err != nil {
		return 0, fmt.Errorf("%w: hold %q is no duration: 24h, 90m, 0 for none", store.ErrInvalid, c.Hold)
	}
	return d, nil
}

// BootstrapIssuer is the tenant's IdP (issuer add) and, optionally, its console client (issuer
// console).
type BootstrapIssuer struct {
	Name           string            `yaml:"name" json:"name,omitempty"`
	URL            string            `yaml:"url" json:"url,omitempty"`
	JWKSURI        string            `yaml:"jwks_uri" json:"jwks_uri,omitempty"`
	Algorithms     []string          `yaml:"algorithms" json:"algorithms,omitempty"`
	RequiredClaims map[string]string `yaml:"required_claims" json:"required_claims,omitempty"`
	RolesClaim     string            `yaml:"roles_claim" json:"roles_claim,omitempty"`
	GroupsClaim    string            `yaml:"groups_claim" json:"groups_claim,omitempty"`
	ClientClaim    string            `yaml:"client_claim" json:"client_claim,omitempty"`
	MaxLifetime    time.Duration     `yaml:"max_lifetime" json:"max_lifetime,omitempty"`
	Console        *BootstrapConsole `yaml:"console" json:"console,omitempty"`
}

// BootstrapConsole is a console client at the bootstrap's issuer.
type BootstrapConsole struct {
	ClientID          string `yaml:"client_id" json:"client_id,omitempty"`
	Scopes            string `yaml:"scopes" json:"scopes,omitempty"`
	Audience          string `yaml:"audience" json:"audience,omitempty"`
	AudienceParameter string `yaml:"audience_parameter" json:"audience_parameter,omitempty"`
}

// BootstrapGrant is a grant (grant add) to a principal of the bootstrap's issuer, tenant-wide or on
// one channel, extension or extension group.
type BootstrapGrant struct {
	Principal      string   `yaml:"principal" json:"principal,omitempty"`
	Verbs          []string `yaml:"verbs" json:"verbs,omitempty"`
	Channel        string   `yaml:"channel" json:"channel,omitempty"`
	Extension      string   `yaml:"extension" json:"extension,omitempty"`
	ExtensionGroup string   `yaml:"extension_group" json:"extension_group,omitempty"`
	// PackageType is the grant's package type (spec 0034): "" is the default for its shape (an
	// extension: duckdb_extension; none: "*", every type). Never filled in by Defaulted, and left out
	// of Key when it is that default, so a section applied before it keeps its digest and its plan.
	PackageType string `yaml:"package_type" json:"package_type,omitempty"`
}

// ScopeList is the console's scopes (commas or spaces), or DefaultConsoleScopes, as issuer console
// takes them.
func (c BootstrapConsole) ScopeList() []string {
	sc := strings.FieldsFunc(c.Scopes, func(r rune) bool { return r == ',' || r == ' ' })
	if len(sc) == 0 {
		return DefaultConsoleScopes
	}
	return sc
}

// Key names a grant by its principal, verbs (sorted, once each) and scope: the bootstrap's plan and
// its sameness compare grants by it.
func (g BootstrapGrant) Key() string {
	verbs := slices.Compact(slices.Sorted(slices.Values(g.Verbs)))
	k := g.Principal + " " + strings.Join(verbs, ",")
	switch {
	case g.Channel != "" && g.Extension != "":
		k += " on " + g.Channel + "/" + g.Extension
	case g.Channel != "":
		k += " on " + g.Channel
	case g.Extension != "":
		k += " on */" + g.Extension
	}
	if t := g.shownType(); t != "" {
		k += " of " + t
	}
	return k
}

// shownType is the grant's package type when it is not the default for its shape ("" when it is).
func (g BootstrapGrant) shownType() string {
	switch {
	case g.PackageType == "", g.Extension != "" && g.PackageType == pkgtype.Default, g.Extension == "" && g.PackageType == pkgtype.Any:
		return ""
	}
	return g.PackageType
}

// Defaulted is the section with its defaults filled in: the console's scopes; a channel's hold
// written as Go prints the duration (24h0m0s), a follow's mode (auto) and a rule's (manual), as the
// API defaults them; an upstream's mode (mirror) and visibility (private, whatever takes it: spec
// 0053 phase 5c-5); a publisher key's lifetime written as Go prints the duration (8760h0m0s, spec
// 0053 phase 5c-6). Its digest is taken from it, so writing a default out, or a duration otherwise, is no
// change.
func (b Bootstrap) Defaulted() Bootstrap {
	if b.Issuer != nil && b.Issuer.Console != nil {
		is, cc := *b.Issuer, *b.Issuer.Console
		cc.Scopes = strings.Join(cc.ScopeList(), " ")
		is.Console, b.Issuer = &cc, &is
	}
	if len(b.Channels) > 0 {
		chs := make([]BootstrapChannel, len(b.Channels))
		for i, ch := range b.Channels {
			if d, err := ch.HoldDuration(); err == nil && ch.Hold != "" {
				ch.Hold = d.String()
			}
			if len(ch.Follows) > 0 {
				ch.Follows = slices.Clone(ch.Follows)
				for j := range ch.Follows {
					ch.Follows[j].Mode = cmp.Or(ch.Follows[j].Mode, store.RuleAuto)
				}
			}
			if len(ch.Rules) > 0 {
				ch.Rules = slices.Clone(ch.Rules)
				for j := range ch.Rules {
					ch.Rules[j].Mode = cmp.Or(ch.Rules[j].Mode, store.RuleManual)
				}
			}
			chs[i] = ch
		}
		b.Channels = chs
	}
	if len(b.PublisherKeys) > 0 {
		ks := slices.Clone(b.PublisherKeys)
		for i, k := range ks {
			if d, err := k.LifetimeDuration(); err == nil && k.Lifetime != "" {
				ks[i].Lifetime = d.String()
			}
		}
		b.PublisherKeys = ks
	}
	if len(b.Upstreams) > 0 {
		ups := make([]BootstrapUpstream, len(b.Upstreams))
		for i, u := range b.Upstreams {
			if u.Mode == "" {
				u.Mode = store.ModeMirror
			}
			if u.Visibility == "" {
				u.Visibility = store.Private
			}
			if p, err := upspec.Prefix(u.Prefix, u.Mode, func(uint16) bool { return true }); err == nil && u.Prefix != "" {
				u.Prefix = p
			}
			u.Keys, u.Platforms, u.DuckDBVersions = upspec.Dedup(u.Keys), upspec.Dedup(u.Platforms), upspec.Dedup(u.DuckDBVersions)
			ext := make([]BootstrapUpstreamEntry, len(u.Extensions))
			for j, e := range u.Extensions {
				e.Versions = upspec.Dedup(e.Versions)
				ext[j] = e
			}
			u.Extensions = ext
			ups[i] = u
		}
		b.Upstreams = ups
	}
	return b
}

// Set reports whether the section names anything: a tenant, or the server's versions, upstreams or
// credential rows (spec 0051: a section without a tenant is the server's).
func (b Bootstrap) Set() bool {
	return b.Tenant.Name != "" || len(b.Versions) > 0 || len(b.Upstreams) > 0 || len(b.Credentials) > 0
}

// tenantParts reports whether the section names a tenant's parts: the tenant's own fields, channels,
// an issuer, grants or publisher keys (spec 0051: a section that does is a tenant's, on a
// single-tenant server the server's tenant's even when it names none).
func (b Bootstrap) tenantParts() bool {
	t := b.Tenant
	return t.Name != "" || t.DisplayName != "" || len(t.Audiences) > 0 || t.Limits != nil || len(b.Channels) > 0 || b.Issuer != nil ||
		len(b.Grants) > 0 || len(b.PublisherKeys) > 0
}

// forTenant is the section as a server whose default tenant is def reads it (spec 0051): on a
// single-tenant server a section without a tenant's name that names the tenant's parts is def's,
// its name filled in; any other section is as written (a multi-tenant server, def "", has no
// default). Load gives the configuration's section so, so its digest is the same whether the name
// is written or left out.
func (b Bootstrap) forTenant(def string) Bootstrap {
	if def != "" && b.Tenant.Name == "" && b.tenantParts() {
		b.Tenant.Name = def
	}
	return b
}

// IssuerRecord is the bootstrap's issuer as an issuer record (its claim paths parsed).
func (b BootstrapIssuer) IssuerRecord() (store.Issuer, error) {
	is := store.Issuer{Name: b.Name, URL: b.URL, JWKSURI: b.JWKSURI, Algorithms: b.Algorithms, RequiredClaims: b.RequiredClaims,
		MaxTokenLifetime: b.MaxLifetime}
	if is.RequiredClaims == nil {
		is.RequiredClaims = map[string]string{}
	}
	var err error
	for _, c := range []struct {
		raw string
		out *[]string
	}{{b.RolesClaim, &is.RolesClaim}, {b.GroupsClaim, &is.GroupsClaim}, {b.ClientClaim, &is.ClientClaim}} {
		if *c.out, err = auth.ParseClaimPath(c.raw); err != nil {
			return is, err
		}
	}
	return is, nil
}

var (
	signerRef = regexp.MustCompile(`^[a-z][a-z0-9-]*:\S+$`)
	capiRule  = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
)

func validateBootstrap(bad func(string, ...any), c Config) {
	def := c.DefaultTenant()
	b := c.Bootstrap.forTenant(def)
	switch t := b.Tenant; {
	case t.Name == "" && b.tenantParts():
		// spec 0051: a multi-tenant server's section without a tenant is the server's
		bad("bootstrap.tenant.name is required: the section names a tenant's parts (channels, an issuer, grants, publisher keys or the " +
			"tenant's fields), and a multi-tenant server's section without a tenant is the server's (versions, upstreams and credentials)")
		return
	case def != "" && t.Name != "" && t.Name != def:
		bad("bootstrap.tenant.name: %s is not this single-tenant server's tenant %s (serve.default_tenant, or main): leave the name out, "+
			"or set serve.default_tenant: %s", t.Name, def, t.Name)
	}
	if !b.Set() {
		return
	}
	for i, v := range b.Versions {
		where := fmt.Sprintf("bootstrap.versions[%d]", i)
		if err := store.ValidDuckDBVersion(v.Version); err != nil {
			bad("%s.version: %v", where, err)
		}
		if v.Kind != "release" && v.Kind != "dev" {
			bad("%s.kind must be release or dev", where)
		}
		for _, ca := range v.CAPIs {
			if !capiRule.MatchString(ca) {
				bad("%s.c_apis: %q is not a version", where, ca)
			}
		}
	}
	t := b.Tenant
	if t.Name != "" { // a section without a tenant is the server's (spec 0051)
		if err := store.ValidName(t.Name); err != nil {
			bad("bootstrap.tenant.name: %v", err)
		}
	}
	seen := map[string]bool{}
	once := func(what, v string) {
		if seen[what+"\x00"+v] {
			bad("bootstrap: %s %q is listed twice", what, v)
		}
		seen[what+"\x00"+v] = true
	}
	for _, v := range b.Versions {
		once("version", v.Version)
	}
	for _, a := range t.Audiences {
		switch pub := strings.TrimRight(c.Serve.PublicURL, "/"); {
		case strings.TrimSpace(a) != a || a == "":
			bad("bootstrap.tenant.audiences: %q", a)
		case pub != "" && strings.HasPrefix(a, pub+"/"):
			bad("bootstrap.tenant.audiences: %s is under serve.public_url: a tenant's canonical audience is never assigned", a)
		case slices.Contains(c.Auth.ServerAudiences, a):
			bad("bootstrap.tenant.audiences: %s is a server audience", a)
		}
		once("audience", a)
	}
	channels := map[string]bool{}
	for i, ch := range b.Channels {
		where := fmt.Sprintf("bootstrap.channels[%d]", i)
		if err := store.ValidName(ch.Name); err != nil {
			bad("%s.name: %v", where, err)
		} else if channels[ch.Name] {
			bad("%s.name %q is listed twice", where, ch.Name)
		}
		channels[ch.Name] = true
		switch ch.Kind {
		case store.ChannelSigned:
			if !signerRef.MatchString(ch.Key) {
				bad("%s.key must be a signer reference (scheme:…): a signed channel's first key", where)
			}
		case store.ChannelPassthrough:
			if ch.Key != "" {
				bad("%s: a passthrough channel holds no key", where)
			}
		default:
			bad("%s.kind must be %s or %s", where, store.ChannelSigned, store.ChannelPassthrough)
		}
		for _, v := range ch.Versions {
			if err := store.ValidDuckDBVersion(v); err != nil {
				bad("%s.versions: %v", where, err)
			}
			once(ch.Name+" version", v)
		}
		if ch.Key != "" {
			once("signer reference", ch.Key)
		}
	}
	if c.Upstreams.ClientKey != "" { // spec 0053 phase 5b-4: the server's client key is no channel key
		once("signer reference", c.Upstreams.ClientKey)
	}
	if is := b.Issuer; is != nil {
		if err := store.ValidIssuerName(is.Name); err != nil {
			bad("bootstrap.issuer.name: %v", err)
		}
		if rec, err := is.IssuerRecord(); err != nil {
			bad("bootstrap.issuer: %v", err)
		} else if err := auth.CheckIssuerUnder(&rec, c.Egress.AllowLoopbackHTTP, c.Limits.Ceilings.Settings().IssuerTokenLifetime); err != nil {
			bad("bootstrap.issuer: %v", err)
		}
		// spec 0044: the hosts the bootstrap's issuer is fetched from (a discovered jwks_uri is
		// checked when the bootstrap runs)
		for _, f := range [][2]string{{"url", is.URL}, {"jwks_uri", is.JWKSURI}} {
			if h := c.egressHostRefused(f[1]); f[1] != "" && h != "" {
				bad("bootstrap.issuer.%s: %s is not on egress.hosts", f[0], h)
			}
		}
		if is.MaxLifetime < 0 {
			bad("bootstrap.issuer.max_lifetime must not be negative")
		}
		if cc := is.Console; cc != nil {
			if cc.ClientID == "" {
				bad("bootstrap.issuer.console.client_id is required")
			}
			if cc.Audience != "" && !slices.Contains(t.Audiences, cc.Audience) {
				bad("bootstrap.issuer.console.audience must be one of bootstrap.tenant.audiences")
			}
			// a tenant's console never signs in at a server issuer (spec 0015): found at load, not
			// by every start failing
			for _, s := range c.Auth.ServerIssuers {
				if strings.TrimRight(s.URL, "/") == strings.TrimRight(is.URL, "/") {
					bad("bootstrap.issuer.console: %s is server issuer %s's URL; a tenant's console does not sign in there", is.URL, s.Name)
				}
			}
		}
	}
	for i, g := range b.Grants {
		where := fmt.Sprintf("bootstrap.grants[%d]", i)
		kind, issuer, _, err := auth.ParsePrincipalKey(g.Principal)
		switch {
		case err != nil:
			bad("%s.principal: %v", where, err)
		case kind == store.PrincipalIssuer:
			bad("%s.principal: an issuer-wide principal (every account of the issuer) is never the bootstrap's", where)
		case b.Issuer == nil || issuer != b.Issuer.Name:
			bad("%s.principal must be a principal of bootstrap.issuer (kind:%s|value)", where, issuerNameOr(b.Issuer))
		case kind == store.PrincipalClient && slices.Contains(g.Verbs, "admin"):
			bad("%s: a client principal is never an administrator", where)
		}
		if len(g.Verbs) == 0 {
			bad("%s.verbs is required", where)
		}
		for _, v := range g.Verbs {
			switch {
			case v == "publish": // spec 0053 phase 5b-1
				bad("%s.verbs: %s", where, store.PublishVerbGone)
			case !slices.Contains(store.Verbs, v):
				bad("%s.verbs: %q is none of %s", where, v, strings.Join(store.Verbs, ", "))
			}
		}
		if g.ExtensionGroup != "" {
			bad("%s: the bootstrap makes no extension groups; grant on one through the API", where)
		}
		// the bootstrap's channels are duckdb_extension's: a grant on one of that type is "*" there
		// (spec 0034: the store holds it so)
		same := g
		if same.Channel != "" && same.Extension == "" && same.PackageType == pkgtype.DuckDBExtension {
			same.PackageType = ""
		}
		switch t := g.PackageType; {
		case t == pkgtype.Any && g.Extension != "":
			bad("%s.package_type: a grant on an extension names its type, never \"*\"", where)
		case t != "" && t != pkgtype.Any && !pkgtype.Known(t):
			bad("%s.package_type: %q is not a package type this server knows (%s)", where, t, strings.Join(pkgtype.Types(), ", "))
		case same.PackageType != "" && same.PackageType != pkgtype.Any && slices.Contains(g.Verbs, store.VerbAudit):
			bad("%s: audit is granted on the tenant of every package type, never of one (no package_type)", where)
		}
		if g.Channel != "" && !channels[g.Channel] {
			bad("%s.channel %q is none of bootstrap.channels", where, g.Channel)
		}
		once("grant", same.Key())
	}
	validateBootstrapKeys(bad, b, c.Limits.Ceilings.Settings(), once)
	validateBootstrapCredentials(bad, c, once)
	validateBootstrapUpstreams(bad, c, once)
	validateBootstrapTakes(bad, b, c.Limits.Ceilings.Settings().MaxHold)
}

// validateBootstrapKeys checks the tenant's publisher keys (spec 0053 phase 5c-6) as tenant
// publisher-key add checks a key: an ssh-ed25519 or ecdsa-sha2-nistp256 line, a fingerprint once,
// a lifetime a duration from the apply within limits.ceilings.publisher_key_lifetime, at most
// limits.ceilings.publisher_keys of them. What the tenant holds is the plan's.
func validateBootstrapKeys(bad func(string, ...any), b Bootstrap, ceil store.Ceilings, once func(what, v string)) {
	if len(b.PublisherKeys) > ceil.PublisherKeys {
		bad("bootstrap.publisher_keys: at most %d (limits.ceilings.publisher_keys)", ceil.PublisherKeys)
	}
	for i, k := range b.PublisherKeys {
		where := fmt.Sprintf("bootstrap.publisher_keys[%d]", i)
		if pk, err := auth.ParsePublicKey(k.PublicKey); err != nil {
			bad("%s.public_key: %v", where, err)
		} else {
			once("publisher key", pk.Fingerprint)
		}
		switch d, err := k.LifetimeDuration(); {
		case err != nil:
			bad("%s.lifetime: %q is no duration of a minute or more: 8760h for a year, as every duration here (not the CLI's 365d); "+
				"none for a key that never expires", where, k.Lifetime)
		case d > ceil.PublisherKeyLifetime:
			bad("%s.lifetime: a key expires within %s (limits.ceilings.publisher_key_lifetime), or never", where, ceil.PublisherKeyLifetime)
		}
	}
}

// validateBootstrapCredentials checks the server's credential rows (spec 0053 phase 5c-6) as
// credential add checks a row: its members' grammar (credspec), a name no file entry has (one name
// space with upstreams.credentials), a client key to sign its assertion (upstreams.client_key), and
// egress.hosts for its token endpoint and prefix. A row of the name on the server is the plan's.
func validateBootstrapCredentials(bad func(string, ...any), c Config, once func(what, v string)) {
	b, ceil := c.Bootstrap, c.Limits.Ceilings.Settings()
	if len(b.Credentials) == 0 {
		return
	}
	if c.Upstreams.ClientKey == "" {
		bad("bootstrap.credentials: a credential row's assertion is signed by the server's client key: set upstreams.client_key")
	}
	if len(b.Credentials) > ceil.Credentials {
		bad("bootstrap.credentials: at most %d (limits.ceilings.credentials)", ceil.Credentials)
	}
	files := map[string]bool{}
	for _, cr := range c.Upstreams.Credentials {
		files[cr.Name] = true
	}
	for i, cr := range b.Credentials {
		where := fmt.Sprintf("bootstrap.credentials[%d]", i)
		if err := credspec.Check(cr.Spec(), c.loopbackHTTP()); err != nil {
			bad("%s: %v", where, err)
		}
		if files[cr.Name] {
			bad("%s.name: %s is upstreams.credentials' entry: one name names one credential", where, cr.Name)
		}
		once("credential", cr.Name)
		for _, f := range [][2]string{{"token_url", cr.TokenURL}, {"prefix", cr.Prefix}} {
			if h := c.egressHostRefused(f[1]); f[1] != "" && h != "" {
				bad("%s.%s: %s is not on egress.hosts", where, f[0], h)
			}
		}
	}
}

// validateBootstrapTakes checks what each channel takes (spec 0053 phase 5c-5) as the commands that
// set it check their arguments: a passthrough channel's upstream, one of the section's (a public eager
// duckdb-core mirror) or a name the plan reads on the server; a signed channel's hold, follows and
// rules, each source tenant:<name> or upstream:<name> (a removed one, upstream-id:<id>, brings
// nothing), a source once in a channel's follows and a name once in its rules; a hold up to the
// configuration's limits.ceilings.max_hold. Whether a source exists is the plan's (the section's
// tenant and upstreams counting as made).
func validateBootstrapTakes(bad func(string, ...any), b Bootstrap, maxHold time.Duration) {
	ups := map[string]BootstrapUpstream{}
	for _, u := range b.Defaulted().Upstreams {
		ups[u.Name] = u
	}
	source := func(where, label string) {
		switch {
		case strings.HasPrefix(label, store.SourceUpstreamIDPrefix):
			bad("%s: %s names a removed upstream, which brings nothing: tenant:<name> or upstream:<name>", where, label)
		case !store.SourceForm(label):
			bad("%s: %q is no source: tenant:<name> or upstream:<name>", where, label)
		}
	}
	mode := func(where, m string) {
		if err := store.ValidRuleMode(m); err != nil {
			bad("%s.mode must be %s or %s", where, store.RuleAuto, store.RuleManual)
		}
	}
	for i, ch := range b.Defaulted().Channels {
		where := fmt.Sprintf("bootstrap.channels[%d]", i)
		if ch.Kind == store.ChannelPassthrough {
			if ch.Hold != "" {
				bad("%s.hold: a passthrough channel serves DuckDB's core builds as they come, without a hold", where)
			}
			if len(ch.Follows)+len(ch.Rules) > 0 {
				bad("%s: a passthrough channel's one follow is its upstream: it takes no follows or rules", where)
			}
		}
		if ch.Upstream != "" {
			if ch.Kind != store.ChannelPassthrough {
				bad("%s.upstream is a passthrough channel's: a signed channel names the upstreams it takes in follows or rules", where)
			} else if err := store.ValidName(ch.Upstream); err != nil {
				bad("%s.upstream: %v", where, err)
			} else if u, ok := ups[ch.Upstream]; ok {
				// a passthrough channel's one follow (store.PassthroughUpstream): another name is the
				// server's, checked when the plan reads it
				switch {
				case u.Kind != store.UpstreamCore:
					bad("%s.upstream: a passthrough channel follows a duckdb-core upstream; %s is %s", where, u.Name, u.Kind)
				case u.Mode != store.ModeMirror:
					bad("%s.upstream: a passthrough channel takes mirrors only; %s is %s", where, u.Name, u.Mode)
				case u.Fetch == store.FetchLazy:
					bad("%s.upstream: a passthrough channel takes no lazy mirror (its callers carry no token); %s is lazy", where, u.Name)
				case u.Visibility != store.Public:
					bad("%s.upstream: a passthrough channel's upstream is public: add \"visibility: public\" to upstream %s", where, u.Name)
				}
			}
		}
		if ch.Hold != "" && ch.Kind == store.ChannelSigned {
			if d, err := ch.HoldDuration(); err != nil {
				bad("%s.hold: %q is no duration: 24h, 90m, 0 for none", where, ch.Hold)
			} else if err := store.ValidHoldUnder(d, maxHold); err != nil {
				bad("%s.hold: %v (limits.ceilings.max_hold)", where, err)
			}
		}
		followed := map[string]bool{}
		for j, f := range ch.Follows {
			at := fmt.Sprintf("%s.follows[%d]", where, j)
			source(at+".source", f.Source)
			mode(at, f.Mode)
			if followed[f.Source] {
				bad("%s: %s is followed twice", at, f.Source)
			}
			followed[f.Source] = true
		}
		ruled := map[string]bool{}
		for j, r := range ch.Rules {
			at := fmt.Sprintf("%s.rules[%d]", where, j)
			if err := release.ValidName(r.Name); err != nil {
				bad("%s.name: %v", at, err)
			}
			source(at+".source", r.Source)
			mode(at, r.Mode)
			if ruled[r.Name] {
				bad("%s: %s has two rules in the channel", at, r.Name)
			}
			ruled[r.Name] = true
		}
	}
}

func issuerNameOr(is *BootstrapIssuer) string {
	if is == nil {
		return "<issuer>"
	}
	return is.Name
}

// validateBootstrapUpstreams checks the section's upstreams with upstream add's own field checks
// (spec 0024); what depends on what exists (collisions, a source's keys) is the bootstrap's check.
func validateBootstrapUpstreams(bad func(string, ...any), c Config, once func(what, v string)) {
	b, ceil := c.Bootstrap, c.Limits.Ceilings.Settings()
	// spec 0053 phase 4b: a matrix is the server's DuckDB versions (a development build's for a
	// repository upstream only), counted here from those the section names: its versions and its
	// channels' (each registered on the server); the store counts them all at the apply
	dev := map[string]bool{}
	for _, v := range b.Versions {
		dev[v.Version] = v.Kind == "dev"
	}
	for _, ch := range b.Channels {
		for _, v := range ch.Versions {
			if _, ok := dev[v]; !ok {
				dev[v] = false
			}
		}
	}
	matrix := map[bool]int{} // a repository upstream's, any other's
	for _, d := range dev {
		matrix[true]++
		if !d {
			matrix[false]++
		}
	}
	if len(b.Upstreams) > ceil.Upstreams {
		bad("bootstrap.upstreams: at most %d", ceil.Upstreams)
	}
	portAllowed := func(p uint16) bool {
		if p == 443 || c.loopbackHTTP() {
			return true
		}
		for _, a := range c.Egress.Allow {
			if slices.Contains(a.Ports, p) {
				return true
			}
		}
		return false
	}
	// the file's entries and the section's rows (spec 0053 phase 5c-6), each checked as a file entry is
	creds := map[string]Credential{}
	for _, cr := range c.Upstreams.Credentials {
		creds[cr.Name] = cr
	}
	for _, cr := range b.Credentials {
		if _, file := creds[cr.Name]; !file { // one name space: the file's entry refused above
			creds[cr.Name] = Credential{Name: cr.Name, Prefixes: []string{cr.Prefix}, AllowPublic: cr.AllowPublic}
		}
	}
	for i, u := range b.Defaulted().Upstreams {
		where := fmt.Sprintf("bootstrap.upstreams[%d]", i)
		if err := store.ValidName(u.Name); err != nil {
			bad("%s.name: %v", where, err)
		}
		once("upstream", u.Name)
		switch u.Mode {
		case store.ModeMirror, store.ModePullThrough:
		default:
			bad("%s.mode must be %s or %s (bundle mode is an operator's)", where, store.ModeMirror, store.ModePullThrough)
		}
		if u.Visibility != store.Public && u.Visibility != store.Private {
			bad("%s.visibility must be %s or %s", where, store.Public, store.Private)
		}
		switch {
		case u.Mode != store.ModeMirror && u.Fetch != "":
			bad("%s.fetch: only a mirror takes one", where)
		case u.Mode == store.ModeMirror && u.Fetch != "" && u.Fetch != store.FetchEager && u.Fetch != store.FetchLazy:
			bad("%s.fetch must be %s or %s", where, store.FetchEager, store.FetchLazy)
		}
		switch u.Kind {
		case store.UpstreamCore, store.UpstreamCommunity:
			if u.Prefix != "" || len(u.Keys) > 0 {
				bad("%s: a %s upstream takes no prefix or keys", where, u.Kind)
			}
			if u.Credential != "" {
				bad("%s.credential: only a repository upstream takes one", where)
			}
		case store.UpstreamRepo:
			if _, err := upspec.Prefix(u.Prefix, u.Mode, portAllowed); err != nil {
				bad("%s.prefix: %v", where, err)
			} else if strings.HasPrefix(strings.ToLower(u.Prefix), "http://") && (!c.loopbackHTTP() || !loopbackHost(u.Prefix)) {
				// plain http reaches loopback only, in development (egress); a fetch would refuse it
				bad("%s.prefix: not https", where)
			}
			if len(u.Keys) == 0 {
				bad("%s.keys: a repository upstream pins at least one key", where)
			}
		default:
			bad("%s.kind must be %s, %s or %s", where, store.UpstreamCore, store.UpstreamCommunity, store.UpstreamRepo)
		}
		// spec 0044: the host the upstream is fetched from, its prefix's or its kind's built-in one
		if src := cmp.Or(upspec.BuiltIn(u.Kind), u.Prefix); src != "" {
			if h := c.egressHostRefused(src); h != "" {
				bad("%s: %s is not on egress.hosts", where, h)
			}
		}
		if len(u.Keys) > ceil.UpstreamKeys {
			bad("%s.keys: at most %d", where, ceil.UpstreamKeys)
		}
		for _, k := range u.Keys {
			if err := upspec.Fingerprint(k); err != nil {
				bad("%s.keys: %v", where, err)
			}
		}
		if len(u.Platforms) == 0 {
			bad("%s.platforms: at least one", where)
		}
		for _, p := range u.Platforms {
			if err := release.ValidPlatform(p); err != nil {
				bad("%s.platforms: %v", where, err)
			}
		}
		if u.Mode == store.ModeMirror && len(u.Extensions) == 0 {
			bad("%s.extensions: a mirror names at least one", where)
		}
		if len(u.Extensions) > ceil.UpstreamEntries {
			bad("%s.extensions: at most %d", where, ceil.UpstreamEntries)
		}
		names := map[string]bool{}
		for j, e := range u.StoreEntries() {
			if err := upspec.Entry(u.Kind, u.Mode, &e); err != nil {
				bad("%s.extensions[%d]: %v", where, j, err)
			}
			if len(e.Versions) > ceil.EntryVersions {
				bad("%s.extensions[%d].versions: at most %d", where, j, ceil.EntryVersions)
			}
			if names[e.Name] {
				bad("%s.extensions: %q is listed twice", where, e.Name)
			}
			names[e.Name] = true
		}
		// spec 0053 phase 5b-6 (P27): the server's credential, a file entry or one of the section's rows
		// (phase 5c-6) checked here, a row the server has when the plan reads the upstream
		if cr, ok := creds[u.Credential]; ok && u.Kind == store.UpstreamRepo && u.Prefix != "" {
			switch prefix := u.Prefix; { // Defaulted normalised it
			case !upspec.Covers(parsePrefixes(cr.Prefixes), prefix):
				bad("%s.credential %q is not sent to %s (its prefixes)", where, u.Credential, prefix)
			case u.Visibility == store.Public && !cr.AllowPublic:
				bad("%s.credential %q does not allow public releases (allow_public)", where, u.Credential)
			}
		}
		for _, v := range u.DuckDBVersions {
			if err := store.ValidDuckDBVersion(v); err != nil {
				bad("%s.duckdb_versions: %v", where, err)
			} else if dev[v] && u.Kind != store.UpstreamRepo { // the section's development build
				bad("%s.duckdb_versions: %s is a development build: DuckDB's repositories publish nothing for one", where, v)
			}
		}
		// the matrix: the server's DuckDB versions (or its own list) × platforms × entries, as the
		// store counts them
		versions := matrix[u.Kind == store.UpstreamRepo]
		if len(u.DuckDBVersions) > 0 {
			versions = len(u.DuckDBVersions)
		}
		cells := versions * len(u.Platforms) * len(names)
		if cells > ceil.UpstreamCells {
			bad("%s: its matrix would be %d cells (at most %d)", where, cells, ceil.UpstreamCells)
		}
	}
}

func parsePrefixes(raw []string) []*url.URL {
	var out []*url.URL
	for _, p := range raw {
		if u, err := url.Parse(p); err == nil {
			out = append(out, u)
		}
	}
	return out
}

// loopbackHost reports whether a URL's host is loopback (localhost, 127.0.0.0/8, ::1), the only
// place egress takes plain http to, in development.
func loopbackHost(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := u.Hostname()
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
