// Package licenses keeps licences (spec 0012 phase 1a): a tenant's rows, imported by its
// administrators or a server administrator, and the server rows the relay from credentialed upstreams
// and bundles write (spec 0053 phase 5b-3), every tenant whose channel serves their entry serving
// them, a tenant's own row of the entry winning there; removal and visibility, and what the DuckDB
// routes serve. kista issues nothing: every licence it stores verifies against a key that a live
// build of its extension declares, recorded from a trusted source (spec 0021). A licence belongs to a
// catalogue entry (spec 0035): a source's builds of the name, named by every write; it verifies
// against that entry's own keys, and a channel serves the licence of the entry it serves the name
// from.
package licenses

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Errors a caller maps to answers.
var (
	ErrOff      = errors.New("licenses: licensing is off (licenses.enabled: false)")
	ErrRefused  = errors.New("licenses: the licence is refused")      // with its rule
	ErrNotLive  = errors.New("licenses: the licence is not in force") // expired, or not yet valid
	ErrExists   = errors.New("licenses: a licence is stored for this extension; replace it with If-Match")
	ErrUpstream = errors.New("licenses: not an upstream that relays licences (a repository upstream with a credential, not in bundle mode)")
	ErrPaused   = errors.New("licenses: the upstream is paused: resume it to relay its licences")
	ErrChanged  = errors.New("licenses: the upstream changed during the relay (paused, removed, or another prefix or credential); the next run reads it again")
	// ErrSources is a licence read without its entry where the name has licences in several
	// entries (spec 0033 phase B; spec 0035).
	ErrSources = errors.New("licenses: the extension has licences in several entries")
	// ErrServerRow is a tenant's write of a licence the tenant serves from a server row (spec 0053
	// phase 5b-3): the server's, removed or changed by a server administrator only.
	ErrServerRow = errors.New("licenses: the licence is a server row (relayed, or brought by a bundle): a server administrator removes it or " +
		"changes its visibility (/api/v1/licenses); a licence imported into the entry here takes precedence over it")
)

// RuleOlder refuses a licence older (by iat) than the one its entry holds, from the same issuer for
// the same holder (spec 0037; spec 0053: within the entry).
const RuleOlder = "older"

// Create is Import's expected version for a licence that must not exist yet.
const Create = -1

// Service manages licences.
type Service struct {
	Store *store.Store
	Authz authz.Authorizer
	// Enabled is licenses.enabled: off, the licence routes and the relay are off.
	Enabled bool
	// Refuse are the kids that count nowhere (licenses.refuse_keys, spec 0021).
	Refuse map[string]bool
	// Fetch and Credentials are the relay's (spec 0009's egress client and credentials).
	Fetch       Fetcher
	Credentials *credential.Resolver
	// Hosts is egress.hosts (spec 0044), checked before a relay's token; nil: no list.
	Hosts egress.HostChecker
	// Interval is the time between an upstream's relay runs (licenses.refresh).
	Interval time.Duration
	Log      *slog.Logger
}

// WithAuthz returns a service with another authorizer, sharing the rest.
func (s *Service) WithAuthz(az authz.Authorizer) *Service {
	c := *s
	c.Authz = az
	return &c
}

// tenant authorizes admin on the tenant and reads it.
func (s *Service) tenant(ctx context.Context, a authz.Actor, name string) (store.Tenant, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: name}); err != nil {
		return store.Tenant{}, err
	}
	return s.Store.GetTenant(ctx, name)
}

// View is a licence as the API shows it: its claims and its state, never the token.
type View struct {
	// PackageType is the licence's package type when it is not the default (spec 0034).
	PackageType string `json:"package_type,omitempty"`
	Name        string `json:"name"`
	// Entry is the licence's catalogue entry (spec 0035), by its source: upstream:<name>,
	// tenant:<name>, or a removed upstream's upstream-id:<id>, on the server's routes too (spec 0053
	// phase 5b-5).
	Entry      string            `json:"entry"`
	ID         string            `json:"id"`
	Issuer     string            `json:"issuer"`
	HolderID   string            `json:"holder_id"`
	Holder     string            `json:"holder,omitempty"`
	Plan       string            `json:"plan"`
	Versions   *license.Versions `json:"versions,omitempty"`
	Limits     []license.Limit   `json:"limits,omitempty"`
	IssuedAt   string            `json:"issued_at"`
	ExpiresAt  string            `json:"expires_at"`
	GraceUntil string            `json:"grace_until"`
	Key        string            `json:"key"`
	Source     string            `json:"source"` // how it arrived: import or upstream
	// Upstream names the upstream a server row came through; on the server's routes with the
	// tenant it is attributed to until 5b-6 (UpstreamTenant)
	Upstream       string `json:"upstream,omitempty"`
	UpstreamTenant string `json:"upstream_tenant,omitempty"`
	Visibility     string `json:"visibility"`
	// Level is the row's level (spec 0053 phase 5b-3): tenant (the tenant's own) or server (relayed,
	// or brought by a bundle, served by every tenant whose channel serves the entry)
	Level   string          `json:"level"`
	Status  license.Status  `json:"status"`
	Version int64           `json:"-"`
	Claims  *license.Claims `json:"-"`
	Created bool            `json:"-"` // an import stored it where none was
}

func seconds(n int64) string { return time.Unix(n, 0).UTC().Format(time.RFC3339) }

// labels names entries by their sources as the licence routes do (spec 0033 phase B; spec 0035): a
// live source as spec 0031 does (upstream:<name>, tenant:<name>), a removed upstream's by its id
// (upstream-id:<id>), a deleted tenant's by its name, never reused (spec 0053 phase 5b-5: an entry
// may be any tenant's, and a licence of it outlives that tenant). Read for the entries an answer
// names only.
type labels map[string]string

func (s *Service) labels(ctx context.Context, sources ...string) (labels, error) {
	lb, err := s.Store.SourceLabelsOf(ctx, sources...)
	if err != nil {
		return nil, err
	}
	return deletedTenants(ctx, lb, sources, s.Store.SourceLabel)
}

// txLabels is labels read in a transaction.
func txLabels(ctx context.Context, tx *store.Tx, sources ...string) (labels, error) {
	lb, err := tx.SourceLabelsOf(ctx, sources...)
	if err != nil {
		return nil, err
	}
	return deletedTenants(ctx, lb, sources, tx.SourceLabel)
}

// deletedTenants adds the labels of the tenant sources a live source's labels miss: a deleted
// tenant's, by its name.
func deletedTenants(ctx context.Context, lb map[string]string, sources []string, label func(context.Context, string) (string, error)) (labels, error) {
	for _, src := range sources {
		if _, ok := lb[src]; ok || !strings.HasPrefix(src, store.SourceTenantPrefix) {
			continue
		}
		l, err := label(ctx, src)
		if err != nil {
			return nil, err
		}
		lb[src] = l
	}
	return labels(lb), nil
}

// entriesOf are the entries licences name.
func entriesOf(ls []store.License) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.Entry
	}
	return out
}

func (lb labels) of(src string) string {
	if l, ok := lb[src]; ok {
		return l
	}
	return idLabel(src)
}

// idLabel is an upstream's source by its id: upstream-id:<id>.
func idLabel(src string) string {
	if id, ok := strings.CutPrefix(src, store.SourceUpstreamPrefix); ok {
		return store.SourceUpstreamIDPrefix + id
	}
	return src
}

// named reports whether a caller's name for a source (its label, or its id form) is src.
func (lb labels) named(src, given string) bool { return given == lb.of(src) || given == idLabel(src) }

// upstream is the name of the upstream a server row came through, as the tenant's labels name it
// (none for a removed one, named by its id form).
func (lb labels) upstream(l store.License) string {
	if l.Upstream() == "" {
		return ""
	}
	name, _ := strings.CutPrefix(lb[l.Entry], store.SourceUpstreamPrefix)
	return name
}

// view reads a stored licence's claims back from its token (verified when it was stored), its entry
// and its upstream named as the caller's route names them.
func (s *Service) view(l store.License, entry, upstream string) View {
	v := View{Name: l.Name, Entry: entry, ID: l.LicenseID, Issuer: l.Issuer, HolderID: l.HolderID, Holder: l.Holder, Plan: l.Plan,
		IssuedAt: seconds(l.IssuedAt), ExpiresAt: seconds(l.ExpiresAt), GraceUntil: seconds(l.GraceUntil), Key: l.Key,
		Source: l.Source(), Upstream: upstream, Visibility: l.Visibility, Level: l.Level(), Version: l.Version}
	if l.PackageType != pkgtype.Default {
		v.PackageType = l.PackageType
	}
	if t, err := license.Parse(l.Token); err == nil {
		v.Versions, v.Limits, v.Claims = t.Versions, t.Limits, &t.Claims
		v.Status = t.StatusAt(s.Store.Now())
	} else {
		v.Status = license.Invalid // a stored token that no longer parses: never served
	}
	return v
}

// tenantView is a licence as a tenant's routes show it, by the tenant's labels.
func (s *Service) tenantView(lb labels, l store.License) View {
	return s.view(l, lb.of(l.Entry), lb.upstream(l))
}

// tenantViews are licences as a tenant's routes show them: by the tenant's labels, a removed
// upstream's server row naming its upstream from its source's row (as the server's routes do), read
// once for them all.
func (s *Service) tenantViews(ctx context.Context, lb labels, ls []store.License) ([]View, error) {
	out := make([]View, 0, len(ls))
	var removed []string
	for _, l := range ls {
		v := s.tenantView(lb, l)
		if v.Upstream == "" && l.Upstream() != "" {
			removed = append(removed, l.Upstream())
		}
		out = append(out, v)
	}
	if len(removed) == 0 {
		return out, nil
	}
	names, err := s.Store.UpstreamNames(ctx, removed)
	if err != nil {
		return nil, err
	}
	for i, l := range ls {
		if out[i].Upstream == "" && l.Upstream() != "" {
			out[i].Upstream = names[l.Upstream()].Name
		}
	}
	return out, nil
}

// inForce reports whether a stored licence may count at all: within its grace, its key not refused
// (licenses.refuse_keys). Whether its key is live is the caller's to check: in a channel by its
// snapshot, in a tenant by its entry's live keys (counts).
func (s *Service) inForce(l store.License) bool {
	return s.Store.Now().Unix() < l.GraceUntil && !s.Refuse[l.Key]
}

// counts reports whether a stored licence counts in a tenant (spec 0021: a licence whose key counts
// nowhere holds the entry for nobody): in force, and its key live for its entry there (spec 0035).
func (s *Service) counts(ctx context.Context, tx *store.Tx, tenantID string, l store.License) (bool, error) {
	if !s.inForce(l) {
		return false, nil
	}
	keys, err := tx.LiveLicenseKeys(ctx, tenantID, l.PackageType, l.Name, l.Entry)
	return slices.ContainsFunc(keys, func(k store.LicenseKey) bool { return k.Kid == l.Key }), err
}

// served picks, among a tenant's candidates of one entry (its own row first, then the server row:
// store.EntryLicenses' order), the licence it serves (spec 0053 phase 5b-3, the coordinator's review:
// its own row wins only while it counts): the first that counts; ok false when none does.
func (s *Service) served(ctx context.Context, tx *store.Tx, tenantID string, cands []store.License) (store.License, bool, error) {
	for _, l := range cands {
		if ok, err := s.counts(ctx, tx, tenantID, l); err != nil || ok {
			return l, ok, err
		}
	}
	return store.License{}, false, nil
}

// entries groups candidates (by name and entry, as the store reads them) by their entry.
func entries(ls []store.License) [][]store.License {
	var out [][]store.License
	for i, l := range ls {
		if i > 0 && l.Name == ls[i-1].Name && l.Entry == ls[i-1].Entry {
			out[len(out)-1] = append(out[len(out)-1], l)
			continue
		}
		out = append(out, []store.License{l})
	}
	return out
}

// parseType reads the package type a caller names (spec 0034): "" is the default, an unknown type
// invalid.
func parseType(t string) (string, error) {
	t, err := pkgtype.Parse(t)
	if err != nil {
		return "", fmt.Errorf("%w: %v", store.ErrInvalid, err)
	}
	return t, nil
}

// List lists the licences a tenant may serve of a package type ("": the default): its rows, and the
// server rows of its sources' entries (spec 0053 phase 5b-3: Level; an entry may list both, its own
// first, served while it counts), of one entry (its source's label or id form; "": every entry).
func (s *Service) List(ctx context.Context, a authz.Actor, tenant, packageType, source string) ([]View, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	if packageType, err = parseType(packageType); err != nil {
		return nil, err
	}
	ls, err := s.Store.ListLicenses(ctx, t.ID, packageType)
	if err != nil {
		return nil, err
	}
	lb, err := s.labels(ctx, entriesOf(ls)...)
	if err != nil {
		return nil, err
	}
	return s.tenantViews(ctx, lb, slices.DeleteFunc(ls, func(l store.License) bool { return source != "" && !lb.named(l.Entry, source) }))
}

// pick is the candidates of a name's entry a caller reads: of the entry it names, or without one of
// the name's only entry (ErrSources when there are several).
func pick(ls []store.License, lb labels, name, source string) ([]store.License, error) {
	var found [][]store.License
	for _, e := range entries(ls) {
		if source == "" || lb.named(e[0].Entry, source) {
			found = append(found, e)
		}
	}
	switch {
	case len(found) == 0 && source != "":
		return nil, fmt.Errorf("%w: no licence of %s from %s", store.ErrNotFound, name, source)
	case len(found) == 0:
		return nil, fmt.Errorf("%w: licence %s", store.ErrNotFound, name)
	case len(found) > 1:
		srcs := make([]string, 0, len(found))
		for _, e := range found {
			srcs = append(srcs, lb.of(e[0].Entry))
		}
		slices.Sort(srcs)
		return nil, fmt.Errorf("%w: %s", ErrSources, strings.Join(srcs, ", "))
	}
	return found[0], nil
}

// licenseOf reads a licence a caller names, in a transaction: of its entry's candidates, the one the
// tenant serves (served), else the first: its own, or the server row when it has none; with the
// labels of the name's entries.
func (s *Service) licenseOf(ctx context.Context, tx *store.Tx, tenantID, packageType, name, source string) (store.License, labels, error) {
	ls, err := tx.NameLicenses(ctx, tenantID, packageType, name)
	if err != nil {
		return store.License{}, nil, err
	}
	lb, err := txLabels(ctx, tx, entriesOf(ls)...)
	if err != nil {
		return store.License{}, nil, err
	}
	cands, err := pick(ls, lb, name, source)
	if err != nil {
		return store.License{}, nil, err
	}
	if l, ok, err := s.served(ctx, tx, tenantID, cands); err != nil || ok {
		return l, lb, err
	}
	return cands[0], lb, nil
}

// Get reads the licence a tenant serves for a package (type, "": the default; name) in an entry (its
// source's label or id form; "": the name's only entry): its row while it counts, else the server
// row of the entry that does, else the first: its own, or the server row when it has none.
func (s *Service) Get(ctx context.Context, a authz.Actor, tenant, packageType, name, source string) (View, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return View{}, err
	}
	if packageType, err = parseType(packageType); err != nil {
		return View{}, err
	}
	var l store.License
	var lb labels
	if err := s.Store.InTxLocks(ctx, nil, func(tx *store.Tx) error {
		l, lb, err = s.licenseOf(ctx, tx, t.ID, packageType, name, source)
		return err
	}); err != nil {
		return View{}, err
	}
	vs, err := s.tenantViews(ctx, lb, []store.License{l})
	if err != nil {
		return View{}, err
	}
	return vs[0], nil
}

// Token is the token of the licence a tenant serves, as received (the CLI's license token), as Get
// reads it.
func (s *Service) Token(ctx context.Context, a authz.Actor, tenant, packageType, name, source string) (string, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return "", err
	}
	if packageType, err = parseType(packageType); err != nil {
		return "", err
	}
	var l store.License
	err = s.Store.InTxLocks(ctx, nil, func(tx *store.Tx) error {
		l, _, err = s.licenseOf(ctx, tx, t.ID, packageType, name, source)
		return err
	})
	return l.Token, err
}

// parse reads a token for storing: a licence in force now (valid or in grace), its signature not
// verified yet (verify, with the name's keys).
func (s *Service) parse(token string) (*license.Token, error) {
	if !s.Enabled {
		return nil, ErrOff
	}
	t, err := license.Parse(token)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRefused, err)
	}
	switch st := t.StatusAt(s.Store.Now()); st {
	case license.Valid, license.Grace:
		return t, nil
	default:
		return nil, fmt.Errorf("%w: %s", ErrNotLive, st)
	}
}

// refused is the refusal of a key the server refuses (licenses.refuse_keys); nil for another key.
func (s *Service) refused(t *license.Token) error {
	if !s.Refuse[t.Key] {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrRefused, &license.Error{Rule: license.RuleKeyUntrusted,
		Msg: "key " + t.Key + " is refused by the server (licenses.refuse_keys)"})
}

// verify checks a token's signature against keys: the live keys of its name in its entry (spec
// 0021, 0035). A key the server refuses counts nowhere.
func (s *Service) verify(t *license.Token, keys []store.LicenseKey, whose string) error {
	if err := s.refused(t); err != nil {
		return err
	}
	pems := make([]string, 0, len(keys))
	for _, k := range keys {
		if !s.Refuse[k.Kid] {
			pems = append(pems, k.PEM)
		}
	}
	if len(pems) == 0 {
		return fmt.Errorf("%w: %w", ErrRefused, &license.Error{Rule: license.RuleKeyUntrusted,
			Msg: "no live build of " + t.Extension + whose + " declares a licence key"})
	}
	ks, err := license.ParseKeys(pems)
	if err != nil { // recorded keys were checked when read from the binary
		return err
	}
	if err := t.Verify(ks); err != nil {
		var le *license.Error
		if errors.As(err, &le) && le.Rule == license.RuleKeyUntrusted {
			err = &license.Error{Rule: license.RuleKeyUntrusted, Msg: "key " + t.Key + " is declared by no live build of " + t.Extension + whose}
		}
		return fmt.Errorf("%w: %w", ErrRefused, err)
	}
	return nil
}

// verifyIn verifies a token against the live keys of its name in an entry (spec 0035: only that
// entry's own builds count). label names the entry in a refusal.
func (s *Service) verifyIn(ctx context.Context, tx *store.Tx, tenantID, packageType, entry string, tok *license.Token, label string) error {
	if err := s.refused(tok); err != nil {
		return err
	}
	keys, err := tx.LiveLicenseKeys(ctx, tenantID, packageType, tok.Extension, entry)
	if err != nil {
		return err
	}
	return s.verify(tok, keys, " from "+label)
}

// entry reads the catalogue entry a caller names by its source (spec 0035): a live upstream or tenant
// (spec 0053 phase 5a-3; phase 5b-5: any tenant's, an entry being the server's), whose builds can
// declare licence keys (upstream:<name>, tenant:<a tenant's name>, upstream-id:<id>). With removed
// set (a removal), a removed upstream's id form names its entry too, live false. A deleted tenant's
// name names its entry, live false, only to a tenant that has to do with it (spec 0053 phase 5b-5, the
// coordinator's review: it releases a build of it, or holds a licence of it, the renewal path); to
// any other it is no source, as an unknown name. Anything else is invalid, naming why.
func (s *Service) entry(ctx context.Context, tenantID, packageType, label string, removed bool) (src string, live bool, err error) {
	invalid := func(why string) (string, bool, error) {
		return "", false, fmt.Errorf("%w: ?source= %s", store.ErrInvalid, why)
	}
	switch {
	case label == "":
		return invalid("names the licence's entry: upstream:<name>, tenant:<a tenant's name> or upstream-id:<id>")
	case !store.SourceForm(label):
		return invalid(fmt.Sprintf("%q is malformed: upstream:<name>, tenant:<a tenant's name> or upstream-id:<id>", label))
	}
	noSource := func() (string, bool, error) { return invalid(fmt.Sprintf("%q is no source", label)) }
	if src, err = s.Store.ResolveAnySource(ctx, label); errors.Is(err, store.ErrNoSource) {
		return noSource()
	} else if err != nil {
		return "", false, err
	}
	live, kind, err := s.Store.LicenseEntrySource(ctx, src)
	switch {
	case err != nil:
		return "", false, err
	case !live && strings.HasPrefix(src, store.SourceTenantPrefix):
		if ok, err := s.hasToDo(ctx, tenantID, packageType, src); err != nil {
			return "", false, err
		} else if !ok {
			return noSource()
		}
		return src, false, nil
	case !live && removed && strings.HasPrefix(label, store.SourceUpstreamIDPrefix):
		return src, false, nil
	case !live:
		return invalid(fmt.Sprintf("%q is removed", label))
	case kind != "" && kind != store.UpstreamRepo:
		return invalid(fmt.Sprintf("%q is a DuckDB %s upstream: it declares no licence keys, so its entries carry no licence", label,
			strings.TrimPrefix(kind, "duckdb-")))
	}
	return src, true, nil
}

// hasToDo reports whether a tenant has to do with a deleted tenant's entry (entry): it releases a
// build of it, or holds a licence of it (of the type).
func (s *Service) hasToDo(ctx context.Context, tenantID, packageType, src string) (bool, error) {
	if ok, err := s.Store.ReleasesEntry(ctx, tenantID, packageType, src, ""); err != nil || ok {
		return ok, err
	}
	ls, err := s.Store.ListLicenses(ctx, tenantID, packageType)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(ls, func(l store.License) bool { return l.Entry == src }), nil
}

// importable reads a write's entry again in its transaction, under the tenant's licence lock, which
// an upstream's removal takes too (spec 0035): a source removed since the entry was read (label, as
// the caller named it) takes no import and no visibility change, but a deleted tenant's entry where
// the tenant still releases a build of the name, as its keys count there (spec 0053 phase 5b-5, the
// coordinator's review: its versions stay in the channels that took them, so a licence of one is
// renewed and made public); otherwise "is removed".
func importable(ctx context.Context, tx *store.Tx, tenantID, packageType, name, entry, label string) error {
	ok, _, err := tx.LicenseEntrySource(ctx, entry)
	if err != nil || ok {
		return err
	}
	if strings.HasPrefix(entry, store.SourceTenantPrefix) {
		if ok, err = tx.ReleasesEntry(ctx, tenantID, packageType, entry, name); err != nil || ok {
			return err
		}
	}
	return fmt.Errorf("%w: ?source= %q is removed", store.ErrInvalid, label)
}

// older refuses (rule older) a licence l when its entry holds a later one, by iat, of the same
// package from the same issuer for the same holder, that still counts (spec 0037; spec 0053: a
// licence with an earlier issue time never replaces a later one in the same entry). It counts until
// its grace ends, or while the server refuses its key (licenses.refuse_keys: a licence signed with a
// key later compromised blocks nothing). An equal iat is not older. It compares within l's level
// (spec 0053 phase 5b-3): a tenant's import is not compared with its entry's server row, nor the
// reverse. The caller holds the level's licence lock (the tenant's, or the entry's server lock),
// which every write of that level takes: nothing is stored between this check and its write.
func (s *Service) older(ctx context.Context, tx *store.Tx, lb labels, l store.License) error {
	ls, err := tx.LaterLicenses(ctx, l.TenantID, l.PackageType, l.Name, l.Entry, l.Issuer, l.HolderID, l.IssuedAt)
	if err != nil {
		return err
	}
	now := s.Store.Now().Unix()
	for _, o := range ls {
		if o.GraceUntil <= now || s.Refuse[o.Key] {
			continue
		}
		return fmt.Errorf("%w: %w", ErrRefused, &license.Error{Rule: RuleOlder, Msg: fmt.Sprintf(
			"a later licence of %s from this issuer for this holder is stored in %s (issued %s, this one %s): to go back, remove it first",
			l.Name, lb.of(o.Entry), seconds(o.IssuedAt), seconds(l.IssuedAt))})
	}
	return nil
}

func record(t *license.Token, tenantID, packageType, token, actor string) store.License {
	return store.License{TenantID: tenantID, PackageType: packageType, Name: t.Extension, LicenseID: t.ID, Issuer: t.Issuer, HolderID: t.HolderID,
		Holder: t.Holder, Plan: t.Plan, Token: token, Key: t.Key, IssuedAt: t.IssuedAt, ExpiresAt: t.ExpiresAt,
		GraceUntil: t.GraceUntil(), Visibility: store.Private, Actor: actor}
}

// Import stores a licence an administrator posts, under the name it names, of the package type the
// import names ("": the default; spec 0034), in the catalogue entry the import names by its source
// (spec 0035). It verifies against that entry's live keys. expected is the stored licence's version
// to replace (If-Match), 0 for whichever is stored (If-Match: *), or Create for none: a stored
// licence is never replaced without an If-Match.
func (s *Service) Import(ctx context.Context, a authz.Actor, tenant, packageType, source, token string, expected int64) (View, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return View{}, err
	}
	if packageType, err = parseType(packageType); err != nil {
		return View{}, err
	}
	if !s.Enabled {
		return View{}, ErrOff
	}
	// a deleted tenant's entry too, where the tenant releases its build (checked under the lock below)
	src, live, err := s.entry(ctx, t.ID, packageType, source, true)
	if err != nil {
		return View{}, err
	}
	if !live && !strings.HasPrefix(src, store.SourceTenantPrefix) {
		return View{}, fmt.Errorf("%w: ?source= %q is removed", store.ErrInvalid, source)
	}
	// spec 0053 phase 5b-5 (the coordinator's review; the interim until 5b-6): no entry of another
	// tenant's upstream, which no channel of the tenant takes
	if foreign, err := s.Store.ForeignUpstream(ctx, t.ID, src); err != nil {
		return View{}, err
	} else if foreign {
		return View{}, fmt.Errorf("%w: ?source= %s is another tenant's upstream: a licence's entry is any tenant's own source, "+
			"or one of this tenant's upstreams, until upstreams are the server's", store.ErrInvalid, source)
	}
	tok, err := s.parse(token)
	if err != nil {
		return View{}, err
	}
	lb, err := s.labels(ctx, src)
	if err != nil {
		return View{}, err
	}
	l := record(tok, t.ID, packageType, token, a.String())
	l.Entry = src
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.LicenseLock(t.ID)}, func(tx *store.Tx) error {
		if err := importable(ctx, tx, t.ID, l.PackageType, l.Name, src, source); err != nil {
			return err
		}
		// the entry's live keys: those its source recorded on its own live builds anywhere in the
		// tenant, or on its newest available version in the catalogue
		if err := s.verifyIn(ctx, tx, t.ID, l.PackageType, src, tok, lb.of(src)); err != nil {
			return err
		}
		// spec 0037: never older than the licence its entry holds, a replacement's too; before the
		// stored one is compared, so the refusal names the rule (not 409 without If-Match)
		if err := s.older(ctx, tx, lb, l); err != nil {
			return err
		}
		old, err := tx.GetLicense(ctx, t.ID, l.PackageType, l.Name, src)
		replaced := ""
		switch {
		case errors.Is(err, store.ErrNotFound):
			if expected > 0 {
				return store.ErrConflict
			}
			old.Version = 0
		case err != nil:
			return err
		case expected == Create:
			return ErrExists
		case expected != 0 && expected != old.Version:
			return store.ErrConflict
		default:
			l.Visibility, replaced = old.Visibility, old.LicenseID
		}
		if err := tx.PutLicense(ctx, &l, old.Version); err != nil {
			return err
		}
		return tx.Event(ctx, t.ID, a.String(), "license.import", "license:"+l.Name, typed(map[string]any{"name": l.Name,
			"license": l.LicenseID, "issuer": l.Issuer, "holder": l.HolderID, "plan": l.Plan, "expires_at": seconds(l.ExpiresAt),
			"replaced": replaced, "source": lb.of(src)}, l.PackageType))
	})
	if err != nil {
		return View{}, err
	}
	v := s.tenantView(lb, l)
	v.Created = l.Version == 1
	return v, nil
}

// typed adds an event's package_type when it is not the default (spec 0034).
func typed(f map[string]any, packageType string) map[string]any {
	if packageType != pkgtype.Default {
		f["package_type"] = packageType
	}
	return f
}

// Remove removes a tenant's licence of a package (type, "": the default; name) in the entry the
// caller names by its source (spec 0035: required; a removed source's by its id form)
// (expected: its version; 0 any): its own row only, a server row it serves being ErrServerRow.
func (s *Service) Remove(ctx context.Context, a authz.Actor, tenant, packageType, name, source string, expected int64) error {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return err
	}
	if packageType, err = parseType(packageType); err != nil {
		return err
	}
	src, live, err := s.entry(ctx, t.ID, packageType, source, true)
	if err != nil {
		return err
	}
	lb, err := s.labels(ctx, src)
	if err != nil {
		return err
	}
	return s.Store.InTenantTx(ctx, t.ID, []string{store.LicenseLock(t.ID)}, func(tx *store.Tx) error {
		l, err := tx.GetLicense(ctx, t.ID, packageType, name, src)
		if errors.Is(err, store.ErrNotFound) {
			err = serverRow(ctx, tx, t.ID, packageType, name, src, err)
		}
		if errors.Is(err, store.ErrNotFound) && !live {
			return fmt.Errorf("%w: ?source= %q is removed, and its entry holds no licence of %s", store.ErrInvalid, source, name)
		}
		if err != nil {
			return err
		}
		if err := tx.DeleteLicense(ctx, l, expected); err != nil {
			return err
		}
		return tx.Event(ctx, t.ID, a.String(), "license.remove", "license:"+name,
			typed(map[string]any{"name": name, "license": l.LicenseID, "reason": "admin", "source": lb.of(src)}, packageType))
	})
}

// SetVisibility makes a tenant's licence private or public, in the entry the caller names by its
// source (spec 0035: required) (expected: its version; 0 any): its own row only, a server row it
// serves being ErrServerRow.
func (s *Service) SetVisibility(ctx context.Context, a authz.Actor, tenant, packageType, name, source, visibility string, expected int64) (View, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return View{}, err
	}
	if packageType, err = parseType(packageType); err != nil {
		return View{}, err
	}
	// a deleted tenant's entry too, where the tenant releases its build (importable, under the lock)
	src, live, err := s.entry(ctx, t.ID, packageType, source, false)
	if err != nil {
		return View{}, err
	}
	if !live && !strings.HasPrefix(src, store.SourceTenantPrefix) {
		return View{}, fmt.Errorf("%w: ?source= %q is removed", store.ErrInvalid, source)
	}
	lb, err := s.labels(ctx, src)
	if err != nil {
		return View{}, err
	}
	var l store.License
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.LicenseLock(t.ID)}, func(tx *store.Tx) error {
		if err := importable(ctx, tx, t.ID, packageType, name, src, source); err != nil {
			return err
		}
		if l, err = tx.GetLicense(ctx, t.ID, packageType, name, src); errors.Is(err, store.ErrNotFound) {
			return serverRow(ctx, tx, t.ID, packageType, name, src, err)
		} else if err != nil {
			return err
		}
		if expected == 0 {
			expected = l.Version
		}
		if l.Visibility == visibility && expected == l.Version {
			return nil
		}
		if err := tx.SetLicenseVisibility(ctx, &l, visibility, a.String(), expected); err != nil {
			return err
		}
		return tx.Event(ctx, t.ID, a.String(), "license.change", "license:"+name,
			typed(map[string]any{"name": name, "license": l.LicenseID, "visibility": visibility, "source": lb.of(src)}, packageType))
	})
	if err != nil {
		return View{}, err
	}
	return s.tenantView(lb, l), nil
}

// serverRow is a tenant's write's refusal where its entry holds no row of the tenant (notFound):
// ErrServerRow when a server row of the entry is there and the entry is one of the tenant's sources,
// live or removed (a server row it may serve: until 5b-6 its own upstreams' only), else notFound, so
// no tenant learns of another's server rows (the coordinator's review of 5b-3).
func serverRow(ctx context.Context, tx *store.Tx, tenantID, packageType, name, entry string, notFound error) error {
	if owner, _, err := tx.SourceTenantOf(ctx, entry); err != nil {
		return err
	} else if owner != tenantID {
		return notFound
	}
	if _, err := tx.GetLicense(ctx, "", packageType, name, entry); err == nil {
		return ErrServerRow
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return notFound
}

// Served adapts the service to the DuckDB routes (serve.Licenses).
type Served struct{ *Service }

// Enabled reports whether licensing is on (licenses.enabled).
func (s Served) Enabled() bool { return s.Service.Enabled }

// List is every licence a tenant may serve of a package type (a channel's: spec 0034, a licence is
// served only by a channel of its type; spec 0053 phase 5b-3: its rows and the server rows of its
// sources' entries, by name and entry, its own first), of every entry, in force (within its grace,
// its key not refused); the route serves, of the entries its channel serves the names from, each
// entry's first whose key a live build there declares.
func (s Served) List(ctx context.Context, tenantID, packageType string) ([]store.License, error) {
	if !s.Service.Enabled {
		return nil, nil
	}
	ls, err := s.Store.ListLicenses(ctx, tenantID, packageType)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(ls, func(l store.License) bool { return !s.inForce(l) }), nil
}

// Serve is what a DuckDB route may serve for a package (the channel's type, a name) in a tenant from
// an entry (the source the channel serves the name from, spec 0035): the candidates in force (within
// their grace, their key not refused), the tenant's own row first, then the entry's server row (spec
// 0053 phase 5b-3). The route serves the first whose key a live build of the entry in the channel
// declares (its own row wins only while it counts: the coordinator's review), then decides the
// caller by that one alone (its visibility, the caller's grant): it never falls back on them.
func (s *Service) Serve(ctx context.Context, tenantID, packageType, name, source string) ([]store.License, error) {
	if !s.Enabled || source == "" {
		return nil, nil
	}
	ls, err := s.Store.EntryLicenses(ctx, tenantID, packageType, name, source)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(ls, func(l store.License) bool { return !s.inForce(l) }), nil
}

// NameKeys are the licence keys of a name's live builds (spec 0021).
type NameKeys struct {
	Name string    `json:"name"`
	Keys []KeyView `json:"keys"`
}

// KeyView is a licence key and the entries for which it is live (spec 0035): what an import into
// each would accept for the key, each with the number of its builds declaring the key.
type KeyView struct {
	Kid     string            `json:"kid"`
	Sources []store.KeySource `json:"sources"`
}

// LicenseKeys lists the keys a tenant's licences of a package type ("": the default) are verified
// with, by name (one name, or all: name ""), without the keys the server refuses: exactly what an
// import's key check would accept now, per entry (spec 0035; of one entry, named by its source, or
// of all: source "").
func (s *Service) LicenseKeys(ctx context.Context, a authz.Actor, tenant, packageType, name, source string) ([]NameKeys, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return nil, err
	}
	if packageType, err = parseType(packageType); err != nil {
		return nil, err
	}
	src := ""
	if source != "" {
		var live bool
		if src, live, err = s.entry(ctx, t.ID, packageType, source, false); err != nil {
			return nil, err
		}
		// a deleted tenant's entry where the tenant releases a build of it (of the name): the renewal
		// path's read (spec 0053 phase 5b-5, the coordinator's review)
		if !live {
			ok := false
			if strings.HasPrefix(src, store.SourceTenantPrefix) {
				if ok, err = s.Store.ReleasesEntry(ctx, t.ID, packageType, src, name); err != nil {
					return nil, err
				}
			}
			if !ok {
				return nil, fmt.Errorf("%w: ?source= %q is removed", store.ErrInvalid, source)
			}
		}
	}
	ks, err := s.Store.TenantLicenseKeys(ctx, t.ID, packageType, name, src)
	if err != nil {
		return nil, err
	}
	out := []NameKeys{}
	for _, k := range ks {
		if s.Refuse[k.Kid] {
			continue
		}
		if len(out) == 0 || out[len(out)-1].Name != k.Name {
			out = append(out, NameKeys{Name: k.Name})
		}
		last := &out[len(out)-1]
		last.Keys = append(last.Keys, KeyView{Kid: k.Kid, Sources: k.Sources})
	}
	return out, nil
}
