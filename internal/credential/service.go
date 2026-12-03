package credential

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Service manages a tenant's credentials (spec 0049): its administrators write them, its
// administrators and auditors read them. Every write, and the reads that guard one, run in one
// transaction under the tenant's upstream lock, the lock a client key's retire and an upstream's
// add or change take.
type Service struct {
	Store *store.Store
	Authz authz.Authorizer
	// Hosts is egress.hosts (spec 0044), checked at a write for the token endpoint's host and the
	// prefix's; nil: no list. Nothing is resolved at a write: the dial decides again at a use.
	Hosts egress.HostChecker
	// Tenants makes "check now"'s token request and drops a removed row's source.
	Tenants *Tenants
	// AllowHTTP is egress.allow_loopback_http (the dev profile): an http token_url to loopback.
	AllowHTTP bool
	Log       egress.Warner
}

// ErrInUse is a credential an upstream names: it is not removed.
var ErrInUse = errors.New("credential: in use")

// Spec is what an administrator states of a credential. KeyID "" is the tenant's only live client
// key.
type Spec struct {
	Name, TokenURL, ClientID, Scope, Audience, Prefix, KeyID string
}

// View is a credential as it is read back: with its key's fingerprint and public key, and the
// upstreams that name it.
type View struct {
	store.TenantCredential
	Fingerprint string
	PublicKey   []byte // SPKI DER
	UsedBy      []string
}

// Lengths are the columns' widths.
const (
	maxURL   = 1024
	maxID    = 255
	maxScope = 1024
)

var credentialName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{store.ErrInvalid}, args...)...)
}

// printable reports printable ASCII without a space (%x21-7E): no control character reaches the
// form, an event or a log.
func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// plainAuthority reports a URL whose authority (between "//" and the path) holds no "%": Go's
// parser decodes one there, and a host could then carry a control character or bytes that are not
// UTF-8 into a host member, an event, a record, the operator's table or a log.
func plainAuthority(raw string) bool {
	_, rest, ok := strings.Cut(raw, "//")
	if !ok {
		return false
	}
	authority, _, _ := strings.Cut(rest, "/")
	return !strings.Contains(authority, "%")
}

// checkTokenURL is token_url's grammar: an https URL with a host, no user info, no query, no
// fragment, no "..", no percent-encoding in the host, at most 1,024 bytes; http to a loopback
// address or localhost when allowHTTP.
func checkTokenURL(raw string, allowHTTP bool) error {
	bad := func(why string) error { return invalid("token_url %s", why) }
	if raw == "" || len(raw) > maxURL || !printable(raw) {
		return bad(fmt.Sprintf("is 1 to %d bytes of printable ASCII without a space", maxURL))
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" || u.Hostname() == "" {
		return bad("is not an absolute URL")
	}
	if !plainAuthority(raw) {
		return bad("takes no percent-encoding in its host")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(raw, "?#") {
		return bad("takes no user info, query or fragment")
	}
	if slices.Contains(strings.Split(u.Path, "/"), "..") || slices.Contains(strings.Split(u.EscapedPath(), "/"), "..") {
		return bad("takes no \"..\"")
	}
	switch u.Scheme {
	case "https":
	case "http":
		a, err := netip.ParseAddr(u.Hostname())
		if !allowHTTP || (err != nil || !a.Unmap().IsLoopback()) && !strings.EqualFold(u.Hostname(), "localhost") {
			return bad("must be https")
		}
	default:
		return bad("must be https")
	}
	return nil
}

// checkPrefix is prefix's grammar, a configured credential's (httpsPrefix): an https URL without
// user info, query, fragment or "..", at most 1,024 bytes.
func checkPrefix(raw string) error {
	bad := invalid("prefix must be an https URL without user info, query, fragment, \"..\" or a percent-encoded host, of at most %d bytes", maxURL)
	if raw == "" || len(raw) > maxURL || !printable(raw) || strings.ContainsAny(raw, "?#") || !plainAuthority(raw) {
		return bad
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" ||
		u.Fragment != "" || strings.Contains(u.Path, "..") {
		return bad
	}
	return nil
}

// scopeToken reports one RFC 6749 scope token: %x21 / %x23-5B / %x5D-7E, at least one.
func scopeToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// check is the grammar of every member but the key.
func (s *Service) check(sp Spec) error {
	if !credentialName.MatchString(sp.Name) {
		return invalid("a credential's name must match [a-z][a-z0-9-]{0,31}")
	}
	if err := checkTokenURL(sp.TokenURL, s.AllowHTTP); err != nil {
		return err
	}
	if err := checkPrefix(sp.Prefix); err != nil {
		return err
	}
	if sp.ClientID == "" || len(sp.ClientID) > maxID || !printable(sp.ClientID) {
		return invalid("client_id is 1 to %d bytes of printable ASCII without a space", maxID)
	}
	if len(sp.Audience) > maxID || !printable(sp.Audience) {
		return invalid("audience is at most %d bytes of printable ASCII without a space", maxID)
	}
	if sp.Scope != "" {
		if len(sp.Scope) > maxScope || slices.ContainsFunc(strings.Split(sp.Scope, " "), func(t string) bool { return !scopeToken(t) }) {
			return invalid("scope is scope tokens separated by single spaces, at most %d bytes", maxScope)
		}
	}
	return nil
}

// hosts checks the two hosts a credential names against egress.hosts (spec 0044): a refusal is the
// *egress.HostError, logged with the tenant.
func (s *Service) hosts(tenant string, sp Spec) error {
	for _, raw := range []string{sp.TokenURL, sp.Prefix} {
		if err := egress.CheckHost(s.Hosts, raw, s.Log, "tenant", tenant, "credential", store.TenantCredentialRef(sp.Name)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) admin(ctx context.Context, a authz.Actor, tenant string) (store.Tenant, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return store.Tenant{}, err
	}
	return s.Store.GetTenant(ctx, tenant)
}

func (s *Service) reader(ctx context.Context, a authz.Actor, tenant string) (store.Tenant, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAudit, authz.Resource{Tenant: tenant}); err != nil {
		return store.Tenant{}, err
	}
	return s.Store.GetTenant(ctx, tenant)
}

// key picks the client key a credential signs with, read in the write's transaction: the one
// named, a live key of this tenant; or, with none named, the tenant's only live key.
func key(ctx context.Context, tx *store.Tx, tenantID, keyID string) (store.ClientKey, error) {
	ks, err := tx.ClientKeys(ctx, tenantID)
	if err != nil {
		return store.ClientKey{}, err
	}
	var live []store.ClientKey
	for _, k := range ks {
		if !k.Retired() {
			live = append(live, k)
		}
	}
	if keyID == "" {
		switch len(live) {
		case 0:
			return store.ClientKey{}, invalid("the tenant has no live client key: a server administrator registers one")
		case 1:
			return live[0], nil
		}
		return store.ClientKey{}, invalid("the tenant has %d live client keys: key_id names one", len(live))
	}
	for _, k := range live {
		if k.ID == keyID {
			return k, nil
		}
	}
	// another tenant's, a retired one, or none: one answer
	return store.ClientKey{}, invalid("key_id is not a live client key of this tenant")
}

func subject(name string) string { return "credential:" + name }

func eventData(c store.TenantCredential, k store.ClientKey) map[string]any {
	return map[string]any{"name": c.Name, "token_url": c.TokenURL, "client_id": c.ClientID, "scope": c.Scope, "audience": c.Audience,
		"prefix": c.Prefix, "key": k.ID, "fingerprint": k.Fingerprint}
}

func view(c store.TenantCredential, k store.ClientKey, usedBy []string) View {
	return View{TenantCredential: c, Fingerprint: k.Fingerprint, PublicKey: k.PublicKey, UsedBy: usedBy}
}

// Add creates a credential.
func (s *Service) Add(ctx context.Context, a authz.Actor, tenant string, sp Spec) (View, error) {
	t, err := s.admin(ctx, a, tenant)
	if err != nil {
		return View{}, err
	}
	if err := s.check(sp); err != nil {
		return View{}, err
	}
	if err := s.hosts(tenant, sp); err != nil {
		return View{}, err
	}
	c := store.TenantCredential{TenantID: t.ID, Name: sp.Name, TokenURL: sp.TokenURL, ClientID: sp.ClientID, Scope: sp.Scope,
		Audience: sp.Audience, Prefix: sp.Prefix}
	var k store.ClientKey
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.TenantUpstreamLock(t.ID)}, func(tx *store.Tx) error {
		var err error
		if k, err = key(ctx, tx, t.ID, sp.KeyID); err != nil {
			return err
		}
		c.KeyID = k.ID
		if err := tx.InsertTenantCredential(ctx, &c, a.String()); err != nil {
			return err
		}
		return tx.Event(ctx, t.ID, a.String(), "credential.add", subject(c.Name), eventData(c, k))
	})
	if err != nil {
		return View{}, err
	}
	return view(c, k, nil), nil
}

// Put replaces a credential's members (expected: its version, 0 for any). Every member is stated;
// the name and the prefix cannot change: another prefix is another credential. A Put that changes
// nothing writes nothing.
func (s *Service) Put(ctx context.Context, a authz.Actor, tenant string, sp Spec, expected int64) (View, error) {
	t, err := s.admin(ctx, a, tenant)
	if err != nil {
		return View{}, err
	}
	if !credentialName.MatchString(sp.Name) { // a path that names no credential
		return View{}, fmt.Errorf("%w: a credential of that name", store.ErrNotFound)
	}
	if err := s.check(sp); err != nil {
		return View{}, err
	}
	if err := s.hosts(tenant, sp); err != nil {
		return View{}, err
	}
	var c store.TenantCredential
	var k store.ClientKey
	var usedBy []string
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.TenantUpstreamLock(t.ID)}, func(tx *store.Tx) error {
		var err error
		if c, err = tx.GetTenantCredential(ctx, t.ID, sp.Name); err != nil {
			return err
		}
		if expected != 0 && expected != c.Version {
			return store.ErrConflict
		}
		if sp.Prefix != c.Prefix {
			return invalid("a credential's prefix does not change: another prefix is another credential")
		}
		if k, err = key(ctx, tx, t.ID, sp.KeyID); err != nil {
			return err
		}
		if usedBy, err = tx.UpstreamsNaming(ctx, t.ID, store.TenantCredentialRef(c.Name)); err != nil {
			return err
		}
		var changed []string
		for _, m := range []struct {
			name     string
			old, new *string
		}{{"token_url", &c.TokenURL, &sp.TokenURL}, {"client_id", &c.ClientID, &sp.ClientID}, {"scope", &c.Scope, &sp.Scope},
			{"audience", &c.Audience, &sp.Audience}, {"key", &c.KeyID, &k.ID}} {
			if *m.old != *m.new {
				*m.old = *m.new
				changed = append(changed, m.name)
			}
		}
		if len(changed) == 0 {
			return nil
		}
		if err := tx.UpdateTenantCredential(ctx, &c, c.Version, a.String()); err != nil {
			return err
		}
		data := eventData(c, k)
		data["changed"] = changed
		return tx.Event(ctx, t.ID, a.String(), "credential.change", subject(c.Name), data)
	})
	if err != nil {
		return View{}, err
	}
	return view(c, k, usedBy), nil
}

// Remove deletes a credential (expected: its version, 0 for any). It is refused (ErrInUse, naming
// them) while an upstream names it: read in the removal's transaction, under the lock an
// upstream's add and change take.
func (s *Service) Remove(ctx context.Context, a authz.Actor, tenant, name string, expected int64) error {
	t, err := s.admin(ctx, a, tenant)
	if err != nil {
		return err
	}
	var id string
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.TenantUpstreamLock(t.ID)}, func(tx *store.Tx) error {
		c, err := tx.GetTenantCredential(ctx, t.ID, name)
		if err != nil {
			return err
		}
		if expected != 0 && expected != c.Version {
			return store.ErrConflict
		}
		by, err := tx.UpstreamsNaming(ctx, t.ID, store.TenantCredentialRef(c.Name))
		if err != nil {
			return err
		}
		if len(by) > 0 {
			return fmt.Errorf("%w: the upstreams %s name the credential: give each another or none first", ErrInUse, strings.Join(by, ", "))
		}
		if err := tx.DeleteTenantCredential(ctx, c); err != nil {
			return err
		}
		id = c.ID
		return tx.Event(ctx, t.ID, a.String(), "credential.remove", subject(c.Name), map[string]any{"name": c.Name})
	})
	if err == nil {
		s.Tenants.Drop(id)
	}
	return err
}

// List reads a tenant's credentials, by name.
func (s *Service) List(ctx context.Context, a authz.Actor, tenant string) ([]View, error) {
	t, err := s.reader(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	cs, err := s.Store.TenantCredentials(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	return s.views(ctx, t.ID, cs)
}

// Get reads one credential of a tenant.
func (s *Service) Get(ctx context.Context, a authz.Actor, tenant, name string) (View, error) {
	if _, err := s.reader(ctx, a, tenant); err != nil {
		return View{}, err
	}
	c, err := s.Store.TenantCredentialOf(ctx, tenant, name)
	if err != nil {
		return View{}, err
	}
	vs, err := s.views(ctx, c.TenantID, []store.TenantCredential{c})
	if err != nil {
		return View{}, err
	}
	return vs[0], nil
}

func (s *Service) views(ctx context.Context, tenantID string, cs []store.TenantCredential) ([]View, error) {
	ks, err := s.Store.ClientKeys(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	uses, err := s.Store.CredentialUses(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(cs))
	for _, c := range cs {
		var k store.ClientKey
		for _, e := range ks {
			if e.ID == c.KeyID {
				k = e
			}
		}
		out = append(out, view(c, k, uses[c.Name]))
	}
	return out, nil
}

// Check makes one token request for a credential now and answers what happened (its
// administrators). It is not an event.
func (s *Service) Check(ctx context.Context, a authz.Actor, tenant, name string) (CheckResult, error) {
	if _, err := s.admin(ctx, a, tenant); err != nil {
		return CheckResult{}, err
	}
	c, err := s.Store.TenantCredentialOf(ctx, tenant, name)
	if err != nil {
		return CheckResult{}, err
	}
	if s.Tenants == nil {
		return CheckResult{}, errors.New("credential: no token endpoint client is configured")
	}
	return s.Tenants.Check(ctx, tenant, c)
}
