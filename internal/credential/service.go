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
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Service manages the server's credential rows (spec 0049, simplified by spec 0053 phase 5b-4): a
// server administrator writes and reads them, with no restart. One name space with the
// configuration file's entries: a row is refused a file entry's name, and the file's entries are
// listed and read beside the rows. Every write, and the reads that guard one, run in one transaction
// under store.CredentialLock, the lock an upstream's add or credential change that names a row takes.
type Service struct {
	Store *store.Store
	Authz authz.Authorizer
	// Configured are the file's entries (upstreams.credentials): their names are not a row's.
	Configured Registry
	// ClientKey reports whether the server has a client key (upstreams.client_key): a row is written
	// only with one, as nothing else signs its assertion. nil: none.
	ClientKey func() bool
	// Hosts is egress.hosts (spec 0044), checked at a write for the token endpoint's host and the
	// prefix's; nil: no list. Nothing is resolved at a write: the dial decides again at a use.
	Hosts egress.HostChecker
	// Rows makes "check now"'s token request and drops a removed row's source.
	Rows *Rows
	// AllowHTTP is egress.allow_loopback_http (the dev profile): an http token_url to loopback.
	AllowHTTP bool
	Log       egress.Warner
}

// Errors of the service.
var (
	// ErrInUse is a credential an upstream names: it is not removed.
	ErrInUse = errors.New("credential: in use")
	// ErrFileEntry is a name of the configuration file's: no row takes it, and the file's entry is
	// changed in the file.
	ErrFileEntry = errors.New("credential: a file entry")
)

// Spec is what an administrator states of a credential row.
type Spec struct {
	Name, TokenURL, ClientID, Scope, Audience, Prefix string
	AllowPublic                                       bool
}

// View is a credential row as it is read back, with the upstreams that name it.
type View struct {
	store.Credential
	UsedBy []store.CredentialUse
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

// check is the grammar of every member.
func (s *Service) check(sp Spec) error {
	if !credentialName.MatchString(sp.Name) {
		return invalid("a credential's name must match [a-z][a-z0-9-]{0,31}")
	}
	if sp.Name == config.ReservedCredentialName {
		return invalid("%s is the route of the server's client key, no credential's name", sp.Name)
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

// fileEntry refuses a file entry's name (one name space): it is changed in the configuration file.
func (s *Service) fileEntry(name string) error {
	if _, ok := s.Configured[name]; ok {
		return fmt.Errorf("%w: %s is upstreams.credentials' entry: it is changed in the configuration file", ErrFileEntry, name)
	}
	return nil
}

// signable refuses a row that would sign with no client key: an add, and a change of what an
// assertion carries (a change of allow_public alone signs nothing).
func (s *Service) signable() error {
	if s.ClientKey == nil || !s.ClientKey() {
		return invalid("no client key: upstreams.client_key names the key that signs a credential row's assertion")
	}
	return nil
}

func names(uses []store.CredentialUse) string {
	out := make([]string, len(uses))
	for i, u := range uses {
		out[i] = u.Tenant + "/" + u.Upstream
	}
	return strings.Join(out, ", ")
}

// hosts checks the two hosts a credential names against egress.hosts (spec 0044): a refusal is the
// *egress.HostError, logged with the credential.
func (s *Service) hosts(sp Spec) error {
	for _, raw := range []string{sp.TokenURL, sp.Prefix} {
		if err := egress.CheckHost(s.Hosts, raw, s.Log, "credential", sp.Name); err != nil {
			return err
		}
	}
	return nil
}

// admin is the rows' one right: a server administrator's.
func (s *Service) admin(ctx context.Context, a authz.Actor) error {
	return s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server)
}

func subject(name string) string { return "credential:" + name }

func eventData(c store.Credential) map[string]any {
	return map[string]any{"name": c.Name, "token_url": c.TokenURL, "client_id": c.ClientID, "scope": c.Scope, "audience": c.Audience,
		"prefix": c.Prefix, "allow_public": c.AllowPublic}
}

// Add creates a row: a server event.
func (s *Service) Add(ctx context.Context, a authz.Actor, sp Spec) (View, error) {
	if err := s.admin(ctx, a); err != nil {
		return View{}, err
	}
	if err := s.check(sp); err != nil {
		return View{}, err
	}
	if err := s.fileEntry(sp.Name); err != nil {
		return View{}, err
	}
	if err := s.signable(); err != nil {
		return View{}, err
	}
	if err := s.hosts(sp); err != nil {
		return View{}, err
	}
	c := store.Credential{Name: sp.Name, TokenURL: sp.TokenURL, ClientID: sp.ClientID, Scope: sp.Scope, Audience: sp.Audience,
		Prefix: sp.Prefix, AllowPublic: sp.AllowPublic}
	err := s.Store.InTx(ctx, store.CredentialLock(), func(tx *store.Tx) error {
		// no silent adoption (spec 0053 phase 5b-4, coordinator's review): an upstream that names the
		// name already (a file entry or a row gone since) would take the new row without anyone naming it
		by, err := tx.UpstreamsNaming(ctx, c.Name)
		if err != nil {
			return err
		}
		if len(by) > 0 {
			return fmt.Errorf("%w: the upstreams %s name %s already: clear their credential first", ErrInUse, names(by), c.Name)
		}
		if err := tx.InsertCredential(ctx, &c, a.String()); err != nil {
			return err
		}
		return tx.Event(ctx, "", a.String(), "credential.add", subject(c.Name), eventData(c))
	})
	if err != nil {
		return View{}, err
	}
	return View{Credential: c}, nil
}

// Put replaces a row's members (expected: its version, 0 for any). Every member is stated; the name
// and the prefix cannot change: another prefix is another credential. A Put that changes nothing
// writes nothing; one that changes allow_public alone needs no client key. The change is a server
// event and, for the upstreams that name the row, an event in each of their tenants (the name, what
// changed and allow_public: no other tenant, no upstream).
func (s *Service) Put(ctx context.Context, a authz.Actor, sp Spec, expected int64) (View, error) {
	if err := s.admin(ctx, a); err != nil {
		return View{}, err
	}
	if err := s.fileEntry(sp.Name); err != nil {
		return View{}, err
	}
	if !credentialName.MatchString(sp.Name) { // a path that names no credential
		return View{}, fmt.Errorf("%w: a credential of that name", store.ErrNotFound)
	}
	if err := s.check(sp); err != nil {
		return View{}, err
	}
	var c store.Credential
	var usedBy []store.CredentialUse
	err := s.Store.InTx(ctx, store.CredentialLock(), func(tx *store.Tx) error {
		var err error
		if c, err = tx.GetCredential(ctx, sp.Name); err != nil {
			return err
		}
		if expected != 0 && expected != c.Version {
			return store.ErrConflict
		}
		if sp.Prefix != c.Prefix {
			return invalid("a credential's prefix does not change: another prefix is another credential")
		}
		// egress.hosts on the token endpoint only when it changes (the prefix never does): a host list
		// changed since does not hold back a change of allow_public, say (coordinator's post-PR review)
		if sp.TokenURL != c.TokenURL {
			if err := egress.CheckHost(s.Hosts, sp.TokenURL, s.Log, "credential", sp.Name); err != nil {
				return err
			}
		}
		if usedBy, err = tx.UpstreamsNaming(ctx, c.Name); err != nil {
			return err
		}
		var changed []string
		for _, m := range []struct {
			name     string
			old, new *string
		}{{"token_url", &c.TokenURL, &sp.TokenURL}, {"client_id", &c.ClientID, &sp.ClientID}, {"scope", &c.Scope, &sp.Scope},
			{"audience", &c.Audience, &sp.Audience}} {
			if *m.old != *m.new {
				*m.old = *m.new
				changed = append(changed, m.name)
			}
		}
		if c.AllowPublic != sp.AllowPublic {
			c.AllowPublic = sp.AllowPublic
			changed = append(changed, "allow_public")
		}
		if len(changed) == 0 {
			return nil
		}
		if changed[0] != "allow_public" { // the members an assertion carries
			if err := s.signable(); err != nil {
				return err
			}
		}
		if err := tx.UpdateCredential(ctx, &c, c.Version, a.String()); err != nil {
			return err
		}
		data := eventData(c)
		data["changed"] = changed
		if err := tx.Event(ctx, "", a.String(), "credential.change", subject(c.Name), data); err != nil {
			return err
		}
		told := map[string]bool{}
		for _, u := range usedBy {
			if told[u.TenantID] {
				continue
			}
			told[u.TenantID] = true
			if err := tx.Event(ctx, u.TenantID, a.String(), "credential.change", subject(c.Name),
				map[string]any{"name": c.Name, "changed": changed, "allow_public": c.AllowPublic}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return View{}, err
	}
	return View{Credential: c, UsedBy: usedBy}, nil
}

// Remove deletes a row (expected: its version, 0 for any). It is refused (ErrInUse, naming them)
// while an upstream names it: read in the removal's transaction, under the lock an upstream's add
// and credential change that name a row take. So a removal has no tenant to tell: it is a server
// event. A file entry's name is ErrFileEntry.
func (s *Service) Remove(ctx context.Context, a authz.Actor, name string, expected int64) error {
	if err := s.admin(ctx, a); err != nil {
		return err
	}
	if _, ok := s.Configured[name]; ok {
		return fmt.Errorf("%w: %s is upstreams.credentials' entry: it is removed from the configuration file", ErrFileEntry, name)
	}
	var id string
	err := s.Store.InTx(ctx, store.CredentialLock(), func(tx *store.Tx) error {
		c, err := tx.GetCredential(ctx, name)
		if err != nil {
			return err
		}
		if expected != 0 && expected != c.Version {
			return store.ErrConflict
		}
		by, err := tx.UpstreamsNaming(ctx, c.Name)
		if err != nil {
			return err
		}
		if len(by) > 0 {
			return fmt.Errorf("%w: the upstreams %s name the credential: give each another or none first", ErrInUse, names(by))
		}
		if err := tx.DeleteCredential(ctx, c); err != nil {
			return err
		}
		id = c.ID
		return tx.Event(ctx, "", a.String(), "credential.remove", subject(c.Name), map[string]any{"name": c.Name})
	})
	if err == nil {
		s.Rows.Drop(id)
	}
	return err
}

// List reads the rows, by name, each with the upstreams that name it.
func (s *Service) List(ctx context.Context, a authz.Actor) ([]View, error) {
	if err := s.admin(ctx, a); err != nil {
		return nil, err
	}
	cs, err := s.Store.Credentials(ctx)
	if err != nil {
		return nil, err
	}
	uses, err := s.Store.CredentialUses(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(cs))
	for _, c := range cs {
		out = append(out, View{Credential: c, UsedBy: uses[c.Name]})
	}
	return out, nil
}

// Get reads one row.
func (s *Service) Get(ctx context.Context, a authz.Actor, name string) (View, error) {
	if err := s.admin(ctx, a); err != nil {
		return View{}, err
	}
	c, err := s.Store.GetCredential(ctx, name)
	if err != nil {
		return View{}, err
	}
	var usedBy []store.CredentialUse
	err = s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		usedBy, err = tx.UpstreamsNaming(ctx, name)
		return err
	})
	return View{Credential: c, UsedBy: usedBy}, err
}

// Check makes one token request for a row now and answers what happened (a server administrator's).
// It is not an event. A file entry's name is ErrFileEntry.
func (s *Service) Check(ctx context.Context, a authz.Actor, name string) (CheckResult, error) {
	if err := s.admin(ctx, a); err != nil {
		return CheckResult{}, err
	}
	if _, ok := s.Configured[name]; ok {
		return CheckResult{}, fmt.Errorf("%w: %s is upstreams.credentials' entry: a check asks a row's token endpoint", ErrFileEntry, name)
	}
	c, err := s.Store.GetCredential(ctx, name)
	if err != nil {
		return CheckResult{}, err
	}
	if s.Rows == nil {
		return CheckResult{}, errors.New("credential: no token endpoint client is configured")
	}
	return s.Rows.Check(ctx, c)
}
