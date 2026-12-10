package release

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/icon"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0036 phase 1: a catalogue entry's metadata, an icon and a summary. A tenant's administrators
// and server administrators write the tenant's sources' entries; a publisher key, by a signed
// request, the tenant's own source's (spec 0053 phase 5a-3). Every refusal is the same not-found.

// MetaLimits bound an entry's metadata (spec 0050: the metadata block's settings, which replace
// spec 0036's constants).
type MetaLimits struct {
	// SummaryMax and LicenseMax are a summary's and the licence text's lengths in code points, after
	// NFC (metadata.summary_max, metadata.license_max).
	SummaryMax, LicenseMax int
	// URLMax is the length of docs, homepage and repository in bytes (metadata.url_max).
	URLMax int
	// Icon bounds the icon (metadata.icon_max_size, icon_min_side, icon_max_side).
	Icon icon.Limits
}

// maxMarks is how many combining marks may follow a base character.
const maxMarks = 4

var (
	// ErrStale is a signed metadata write older than the entry's last one, or of the same second
	// with another body: a captured request never undoes a newer write (409 stale).
	ErrStale = errors.New("release: the signed request is older than the entry's last metadata write; read it again")
	// ErrIconChanged is a write keeping an icon by a hash that is no longer the stored one: someone
	// else wrote meanwhile (409 conflict).
	ErrIconChanged = errors.New("release: the icon changed; read the metadata again")
)

// sha256Hex is a stored icon's hash, as a write keeping it names it.
var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// fillers are printable characters that show nothing: Enterest's summary rules refuse them too.
var fillers = map[rune]bool{0x115F: true, 0x1160: true, 0x3164: true, 0xFFA0: true, 0x2800: true}

// CheckSummary checks a summary (spec 0036) and returns it as stored: trimmed of spaces and
// normalised to NFC, "" for none. It is plain text: at most max code points
// (metadata.summary_max), each printable or a space, no format, line or paragraph separator, no
// invisible filler, and at most 4 combining marks after any base character.
func CheckSummary(s string, max int) (string, error) { return checkText("summary", s, max) }

// CheckLicense checks the licence text (spec 0050) and returns it as stored: plain text under the
// summary's character rules, at most max code points (metadata.license_max), "" for none. It is
// text, not an SPDX identifier: nothing reads it for meaning.
func CheckLicense(s string, max int) (string, error) { return checkText("license", s, max) }

func checkText(what, s string, max int) (string, error) {
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("%w: the %s is not valid UTF-8", store.ErrInvalid, what)
	}
	s = norm.NFC.String(strings.TrimSpace(s))
	if n := utf8.RuneCountInString(s); n > max {
		return "", fmt.Errorf("%w: the %s is at most %d characters (this one has %d)", store.ErrInvalid, what, max, n)
	}
	marks := 0
	for _, r := range s {
		switch {
		// IsPrint already excludes Cf, Zl and Zp (and every space but U+0020); they are named for the reader
		case unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) || !unicode.IsPrint(r) && r != ' ':
			return "", fmt.Errorf("%w: the %s is plain text on one line: it has a control, format or separator character (U+%04X)",
				store.ErrInvalid, what, r)
		case fillers[r]:
			return "", fmt.Errorf("%w: the %s has an invisible filler (U+%04X)", store.ErrInvalid, what, r)
		case unicode.Is(unicode.M, r):
			if marks++; marks > maxMarks {
				return "", fmt.Errorf("%w: the %s has more than %d combining marks after a character", store.ErrInvalid, what, maxMarks)
			}
		default:
			marks = 0
		}
	}
	return s, nil
}

// urlHost is a DNS name in its ASCII form (an internationalised name as its xn-- labels) or a
// dotted-quad IPv4 address: what a link's host is.
var urlHost = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)

// numericLabel is a host's last label that a browser reads as a number (decimal, octal or hex): the
// host is then an IPv4 address in whatever form, and https://2130706433/ opens 127.0.0.1.
var numericLabel = regexp.MustCompile(`^([0-9]+|0[xX][0-9A-Fa-f]*)$`)

// CheckURL checks one of an entry's links (spec 0050: docs, homepage, repository) and returns it
// as stored: trimmed of spaces, "" for none. It is an absolute https URL without credentials, at
// most max bytes (metadata.url_max), written in ASCII: the characters of RFC 3986 only, so anything
// else is percent-encoded and an internationalised host is in its xn-- form. Its host is a DNS
// name, or an IPv4 address written as four decimal parts of 0 to 255: a host whose last label is a
// number in any other form is refused, since a browser would open another address than the one
// written. A port, when written, is 1 to 5 digits up to 65535. So the host a reader sees in the
// stored text is the host a browser opens (compared without case). The URL is shown, never
// fetched. The console's linkProblem applies the same rule: the cases of testdata/links.json hold
// both.
func CheckURL(member, s string, max int) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	bad := func(why string) (string, error) {
		return "", fmt.Errorf("%w: %s is an absolute https URL without credentials: %s", store.ErrInvalid, member, why)
	}
	if len(s) > max {
		return bad(fmt.Sprintf("at most %d bytes (this one has %d)", max, len(s)))
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'; !letter && strings.IndexByte("-._~:/?#[]@!$&'()*+,;=%", c) < 0 {
			return bad("it is written in ASCII, anything else percent-encoded")
		}
	}
	if !strings.HasPrefix(s, "https://") {
		return bad("it begins with https://")
	}
	u, err := url.Parse(s)
	if err != nil {
		return bad("it does not parse")
	}
	if u.User != nil {
		return bad("it names a user")
	}
	host := u.Hostname()
	if !urlHost.MatchString(host) {
		return bad("its host is a DNS name in ASCII")
	}
	if last := host[strings.LastIndexByte(host, '.')+1:]; numericLabel.MatchString(last) {
		if a, err := netip.ParseAddr(host); err != nil || !a.Is4() {
			return bad("a host that ends in a number is an IPv4 address of four decimal parts")
		}
	}
	if strings.HasSuffix(u.Host, ":") {
		return bad("its port is empty")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || len(p) > 5 || n > 65535 {
			return bad("its port is at most 65535")
		}
	}
	return s, nil
}

// maxEventLink bounds a link in the catalogue.meta event: the event says that the link changed and
// where it points, the entry holds it whole. Three links at the widest metadata.url_max would
// otherwise take the event past its size.
const maxEventLink = 400

// eventLink is a link as its event carries it: cut at maxEventLink bytes (it is ASCII), marked.
func eventLink(s string) string {
	if len(s) <= maxEventLink {
		return s
	}
	return s[:maxEventLink] + "…"
}

// metaText is a write's text members, checked and as stored ("" for none).
type metaText struct{ summary, docs, homepage, repository, license string }

// checkMetaText checks a write's text members against the limits: a member nil is cleared.
func (s *Service) checkMetaText(w MetaWrite) (metaText, error) {
	var t metaText
	var err error
	opt := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	if t.summary, err = CheckSummary(opt(w.Summary), s.Meta.SummaryMax); err != nil {
		return t, err
	}
	if t.license, err = CheckLicense(opt(w.License), s.Meta.LicenseMax); err != nil {
		return t, err
	}
	for _, l := range []struct {
		member string
		in     *string
		out    *string
	}{{"docs", w.Docs, &t.docs}, {"homepage", w.Homepage, &t.homepage}, {"repository", w.Repository, &t.repository}} {
		if *l.out, err = CheckURL(l.member, opt(l.in), s.Meta.URLMax); err != nil {
			return t, err
		}
	}
	return t, nil
}

// IconInput is a write's icon: a new one's bytes and declared type, or the stored one kept by its
// hash.
type IconInput struct {
	ContentType string
	Data        []byte
	Keep        string // the stored icon's hash
}

// MetaWrite is a metadata write: the whole metadata, replacing what the entry had (a field nil
// clears it). A signed request's carry its signed-at, its body's hash and the signing key.
type MetaWrite struct {
	Summary *string
	Icon    *IconInput
	// Docs, Homepage and Repository are the entry's links, License its licence text (spec 0050)
	Docs, Homepage, Repository, License *string
	// SignedAt, BodySHA256, KeyID and KeyFingerprint are a signed request's (zero for a token's)
	SignedAt                          time.Time
	BodySHA256, KeyID, KeyFingerprint string
	// Admit, when set, is asked once the write's checks before any upload passed (the API spends the
	// caller's rate there, so a refused or replayed write takes none); its error is the write's
	Admit func() error
}

// EntryMetaView is an entry's metadata as answers show it: the row (its fields zero for an entry
// without metadata) and the source's label; Own says the source is the reading tenant's (spec 0053
// phase 5b-5: who wrote another source's metadata is not shown).
type EntryMetaView struct {
	store.EntryMeta
	Label string
	Own   bool
}

// serverActor reports whether an actor is a server administrator (a server token, the CLI).
func serverActor(a authz.Actor) bool { return a.Kind == authz.ActorServer || a.Kind == authz.ActorOS }

// metaTarget is an entry whose metadata a caller reaches; own: the tenant's own source (on the
// server's route, t zero: any source, the server's to write).
type metaTarget struct {
	t                     store.Tenant
	typ, src, label, name string
	own                   bool
}

// metaTarget decides whether a caller reaches an entry's metadata (spec 0036), to write or to read,
// and resolves it: a tenant-wide administrator or a server administrator reads any source's (spec
// 0053 phase 5b-5: every tenant reads every source) and writes the tenant's own source's only (phase
// 5b-6: an upstream's is the server's to write; another's is authz.ErrServerOnly, 403); a publisher
// key, by a signed request, its tenant's own
// source only (tenant:<the tenant's name>; phase 5a-3). On the server's route (tenant "": PUT
// /api/v1/catalogue/{source}/extensions/{ext}/meta, phase 5b-6) a server administrator writes any
// source's, an upstream's above all; on a tenant's route a server administrator's (or the OS's) write
// of a source not the tenant's own is the server's write too, as a document's is (phase 5b-2), so the
// CLI's catalogue meta writes an upstream's. A deleted tenant's source is reached by a server
// administrator, and by a tenant's principal while the sources list names it (readSource; phase
// 5c-1). The entry must exist: a build of the name and type from the source. Every other refusal is
// authz.ErrDenied or store.ErrNotFound, both the same 404.
func (s *Service) metaTarget(ctx context.Context, a authz.Actor, tenant, typ, label, name string, write bool) (metaTarget, error) {
	if typ == "" {
		typ = pkgtype.Default
	}
	if !pkgtype.Known(typ) {
		return metaTarget{}, fmt.Errorf("%w: package type %q", store.ErrInvalid, typ)
	}
	x := metaTarget{typ: typ, name: name}
	var err error
	switch {
	case tenant == "":
		if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
			return x, err
		}
		x.src, err = s.Store.ResolveAnySource(ctx, label) // a deleted tenant's too: the server's routes'
	case a.Kind == authz.ActorPublisher:
		if a.Tenant != tenant {
			return x, authz.ErrDenied
		}
		if x.t, err = s.Store.GetTenant(ctx, tenant); err != nil {
			return x, err
		}
		if x.t.State != store.TenantActive {
			return x, authz.ErrDenied
		}
		x.src = store.TenantSource(x.t.ID)
		if label != store.SourceTenantPrefix+x.t.Name {
			return x, authz.ErrDenied // another source: refused (the same 404), and audited
		}
	case serverActor(a) || a.Kind == authz.ActorPrincipal:
		if x.t, err = s.mayAdminTenant(ctx, a, tenant); err != nil {
			return x, err
		}
		x.src, err = s.readSource(ctx, a, label)
	default:
		return x, authz.ErrDenied
	}
	if errors.Is(err, store.ErrNoSource) {
		return x, fmt.Errorf("%w: no source %q", store.ErrNotFound, label)
	}
	if err != nil {
		return x, err
	}
	if ok, err := s.Store.EntryExists(ctx, typ, x.src, name); err != nil || !ok {
		if err == nil {
			err = fmt.Errorf("%w: no build of %s from %s", store.ErrNotFound, name, label)
		}
		return x, err
	}
	switch {
	case tenant == "": // the server's: it writes any source's
		x.own = true
	case write && serverActor(a) && store.SourceTenant(x.src) != x.t.ID:
		x.t, x.own = store.Tenant{}, true // the server's write (commitMeta: its locks and events)
	default:
		if x.own = store.SourceTenant(x.src) == x.t.ID; write && !x.own {
			why := "another tenant's source: its metadata is its own to write"
			if strings.HasPrefix(x.src, store.SourceUpstreamPrefix) {
				why = "an upstream, the server's: its metadata is a server administrator's to write"
			}
			return x, fmt.Errorf("%w: %s is %s", authz.ErrServerOnly, label, why)
		}
	}
	x.label, err = s.Store.SourceLabel(ctx, x.src) // the source as answers name it (spec 0053 phase 5c-1: one form)
	return x, err
}

// readSource resolves a source a catalogue read names (spec 0053 phase 5c-1): a server administrator
// reads any (store.ResolveAnySource: a deleted tenant's too, so its entries are read, and its builds
// purged, from the server's view of any tenant); a tenant's principal a deleted tenant's only while
// the sources list names it (store.ResolveListedSource).
func (s *Service) readSource(ctx context.Context, a authz.Actor, label string) (string, error) {
	if serverActor(a) {
		return s.Store.ResolveAnySource(ctx, label)
	}
	return s.Store.ResolveListedSource(ctx, label)
}

func (x metaTarget) view(m store.EntryMeta, ok bool) EntryMetaView {
	if !ok {
		m = store.EntryMeta{PackageType: x.typ, Source: x.src, Name: x.name}
	}
	return EntryMetaView{EntryMeta: m, Label: x.label, Own: x.own}
}

// EntryMeta reads an entry's metadata (spec 0036): the callers who may write it, and the catalogue's
// readers.
func (s *Service) EntryMeta(ctx context.Context, a authz.Actor, tenant, packageType, source, name string) (EntryMetaView, error) {
	x, err := s.metaTarget(ctx, a, tenant, packageType, source, name, false)
	if err != nil {
		return EntryMetaView{}, err
	}
	m, ok, err := s.Store.EntryMeta(ctx, x.typ, x.src, name)
	return x.view(m, ok), err
}

// EntryIcon reads an entry's icon, checked against its row (blob.ErrCorrupt for an object missing
// or not matching): the metadata's readers. Nothing is read from the storage domain before the
// caller is authorized and the entry found.
func (s *Service) EntryIcon(ctx context.Context, a authz.Actor, tenant, packageType, source, name string) ([]byte, error) {
	x, err := s.metaTarget(ctx, a, tenant, packageType, source, name, false)
	if err != nil {
		return nil, err
	}
	m, ok, err := s.Store.EntryMeta(ctx, x.typ, x.src, name)
	if err != nil {
		return nil, err
	}
	if !ok || m.IconSHA256 == "" {
		return nil, fmt.Errorf("%w: the entry has no icon", store.ErrNotFound)
	}
	return s.Blob.ReadIcon(ctx, store.DefaultDomain, m.IconSHA256, m.IconBytes)
}

// MayWriteEntryMeta reports whether a caller may write an entry's metadata (the checks
// SetEntryMeta makes first): the API asks before it reads the body.
func (s *Service) MayWriteEntryMeta(ctx context.Context, a authz.Actor, tenant, packageType, source, name string) error {
	_, err := s.metaTarget(ctx, a, tenant, packageType, source, name, true)
	return err
}

// checkWrite checks a write against the entry's current metadata: a signed request older than the
// entry's mark, or of its second with another body (ErrStale), and an icon kept by a hash that is no
// longer the stored one (ErrIconChanged).
func checkWrite(cur store.EntryMeta, had bool, w MetaWrite, keep string) error {
	at := w.SignedAt.UTC().Truncate(time.Microsecond)
	if had && !w.SignedAt.IsZero() && (at.Before(cur.SignedAt) || at.Equal(cur.SignedAt) && w.BodySHA256 != cur.SignedBody) {
		return ErrStale
	}
	if keep != "" && cur.IconSHA256 != keep {
		return ErrIconChanged
	}
	return nil
}

// SetEntryMeta writes an entry's metadata, replacing what it had (spec 0036). A new icon is checked
// (internal/icon). Before anything is uploaded the write is checked against the entry's current
// metadata (stale, a kept icon changed), a publisher key against the store, and a new icon
// against the source's byte cap (catalogue.max_bytes, its growth only; a tenant's or a server
// administrator's write is not bounded); an icon the entry has already is not uploaded again while
// its object is there and matches (and is uploaded after all if the entry's icon changed
// meanwhile). A new one is claimed (waiting at most the blob service's icon claim wait on the
// collector) and uploaded to the storage domain, and committed with the row. The row's
// transaction takes the tenant's auth lock and checks it all again. Writing the same metadata again
// changes nothing and makes no event; a signed
// write always advances the entry's mark, a token's that changes something moves it to the later of
// the server's clock and the mark, and a token's no-op writes nothing.
func (s *Service) SetEntryMeta(ctx context.Context, a authz.Actor, tenant, packageType, source, name string, w MetaWrite) (EntryMetaView, error) {
	x, err := s.metaTarget(ctx, a, tenant, packageType, source, name, true)
	if err != nil {
		return EntryMetaView{}, err
	}
	text, err := s.checkMetaText(w)
	if err != nil {
		return EntryMetaView{}, err
	}
	var data []byte
	var info icon.Info
	keep := ""
	switch {
	case w.Icon == nil:
	case w.Icon.Keep != "" || w.Icon.Data == nil && w.Icon.ContentType == "":
		if w.Icon.Data != nil || w.Icon.ContentType != "" {
			return EntryMetaView{}, fmt.Errorf("%w: an icon is new (content_type and data) or kept (sha256), not both", store.ErrInvalid)
		}
		if !sha256Hex.MatchString(w.Icon.Keep) {
			return EntryMetaView{}, fmt.Errorf("%w: a kept icon's sha256 is the stored icon's hash (64 lowercase hex digits)", store.ErrInvalid)
		}
		keep = w.Icon.Keep
	default:
		if w.Icon.ContentType != icon.ContentType {
			return EntryMetaView{}, fmt.Errorf("%w: the icon's content_type is %s", store.ErrInvalid, icon.ContentType)
		}
		if info, err = icon.Check(ctx, w.Icon.Data, s.Meta.Icon); errors.Is(err, icon.ErrInvalid) {
			return EntryMetaView{}, fmt.Errorf("%w: %s", store.ErrInvalid, strings.TrimPrefix(err.Error(), icon.ErrInvalid.Error()+": "))
		} else if err != nil {
			return EntryMetaView{}, err
		}
		data = w.Icon.Data
	}
	// the checks the row's transaction makes again, made before anything is uploaded
	cur, had, err := s.Store.EntryMeta(ctx, x.typ, x.src, name)
	if err != nil {
		return EntryMetaView{}, err
	}
	derived := false // the client sent the bytes of the icon the entry has: kept by the server, not by the client
	if data != nil && blob.ContentHash(data) == cur.IconSHA256 {
		// not uploaded again while its object is there and matches; a missing or changed one is
		// uploaded again below (the write repairs it), so a row never stands without its object
		switch _, err := s.Blob.ReadIcon(ctx, store.DefaultDomain, cur.IconSHA256, cur.IconBytes); {
		case err == nil:
			keep, data, derived = cur.IconSHA256, nil, true
		case !errors.Is(err, blob.ErrCorrupt):
			return EntryMetaView{}, err
		}
	}
	if err := checkWrite(cur, had, w, keep); err != nil {
		return EntryMetaView{}, err
	}
	if a.Kind == authz.ActorPublisher {
		if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error { return tx.PublicationLive(ctx, w.KeyID) }); err != nil {
			return EntryMetaView{}, err
		}
	}
	if w.Admit != nil {
		if err := w.Admit(); err != nil {
			return EntryMetaView{}, err
		}
	}
	if data == nil {
		v, err := s.commitMeta(ctx, a, x, w, text, keep, "", "", info, 0)
		if !derived || !errors.Is(err, ErrIconChanged) {
			return v, err
		}
		// the entry's icon changed meanwhile: the bytes the client sent are uploaded after all,
		// rather than answering a conflict the client could not have caused
		data = w.Icon.Data
		if cur, _, err = s.Store.EntryMeta(ctx, x.typ, x.src, name); err != nil {
			return EntryMetaView{}, err
		}
	}
	if a.Kind == authz.ActorPublisher && s.MaxBytes > 0 {
		// read outside any lock, as room's: writes at once may pass it together
		used, err := s.Store.SourceUsage(ctx, x.src)
		if err != nil {
			return EntryMetaView{}, err
		}
		if growth := int64(len(data)) - cur.IconBytes; growth > 0 && used+growth > s.MaxBytes {
			return EntryMetaView{}, fmt.Errorf("%w (catalogue.max_bytes): the source's stored builds and its entries' icons "+
				"hold as many bytes as it may", store.ErrCatalogueFull)
		}
	}
	for attempt := 0; ; attempt++ {
		sha, claim, err := s.Blob.PutIcon(ctx, store.DefaultDomain, data)
		if err != nil {
			return EntryMetaView{}, err
		}
		v, err := s.commitMeta(ctx, a, x, w, text, "", sha, claim, info, int64(len(data)))
		if errors.Is(err, store.ErrClaimLost) && attempt < 2 {
			continue // claim again, upload again
		}
		if err != nil {
			_ = s.Blob.ReleaseIcon(context.WithoutCancel(ctx), store.DefaultDomain, sha, claim)
			err = &UploadedError{Err: err}
		}
		return v, err
	}
}

// UploadedError is a metadata write that failed after its icon was uploaded (the object is left
// for the collector): the API records it.
type UploadedError struct{ Err error }

func (e *UploadedError) Error() string { return e.Err.Error() }
func (e *UploadedError) Unwrap() error { return e.Err }

// commitMeta writes the row (step 4 of an icon's write when sha is a new icon's), under the
// tenant's auth lock, checking again what the write was checked against before.
func (s *Service) commitMeta(ctx context.Context, a authz.Actor, x metaTarget, w MetaWrite, text metaText, keep, sha, claim string,
	info icon.Info, size int64) (EntryMetaView, error) {
	if s.beforeMetaCommit != nil {
		s.beforeMetaCommit()
	}
	// the source's lock, which orders its entries' writes: a tenant's own source's auth lock, an
	// upstream's own (spec 0053 phase 5b-6: the server's route)
	locks := []string{store.PublisherAuthLock(store.SourceTenant(x.src))}
	if id, ok := strings.CutPrefix(x.src, store.SourceUpstreamPrefix); ok {
		locks = []string{store.UpstreamLock(id)}
	}
	if sha != "" {
		locks = append(locks, store.IconLock(store.DefaultDomain, sha))
	}
	in := func(fn func(tx *store.Tx) error) error { return s.Store.InTenantTx(ctx, x.t.ID, locks, fn) }
	if x.t.ID == "" {
		in = func(fn func(tx *store.Tx) error) error { return s.Store.InTxLocks(ctx, locks, fn) }
	}
	var out EntryMetaView
	err := in(func(tx *store.Tx) error {
		if !serverActor(a) {
			if active, err := tx.TenantActive(ctx, x.t.ID); err != nil {
				return err
			} else if !active {
				return authz.ErrDenied // suspended meanwhile
			}
		}
		if a.Kind == authz.ActorPublisher {
			if err := tx.PublicationLive(ctx, w.KeyID); err != nil {
				return err // its key removed meanwhile: nothing is written
			}
		}
		cur, had, err := tx.EntryMeta(ctx, x.typ, x.src, x.name)
		if err != nil {
			return err
		}
		if err := checkWrite(cur, had, w, keep); err != nil {
			return err
		}
		next := store.EntryMeta{PackageType: x.typ, Source: x.src, Name: x.name, Summary: text.summary,
			Docs: text.docs, Homepage: text.homepage, Repository: text.repository, License: text.license}
		switch {
		case keep != "":
			next.IconSHA256, next.IconWidth, next.IconHeight, next.IconBytes = cur.IconSHA256, cur.IconWidth, cur.IconHeight, cur.IconBytes
		case sha != "":
			if err := tx.CommitIcon(ctx, store.DefaultDomain, sha, claim); err != nil {
				return err
			}
			next.IconSHA256, next.IconWidth, next.IconHeight, next.IconBytes = sha, info.Width, info.Height, size
		}
		changed := next.Summary != cur.Summary || next.IconSHA256 != cur.IconSHA256 || next.Docs != cur.Docs ||
			next.Homepage != cur.Homepage || next.Repository != cur.Repository || next.License != cur.License
		signed := !w.SignedAt.IsZero()
		if !changed && !signed {
			out = x.view(cur, had) // a token's no-op writes nothing, its mark included
			return nil
		}
		next.SetBy, next.SetAt = cur.SetBy, cur.SetAt
		if changed || !had {
			next.SetBy, next.SetAt = a.String(), tx.Now().UTC().Truncate(time.Microsecond)
		}
		if signed {
			next.SignedAt, next.SignedBody = w.SignedAt.UTC().Truncate(time.Microsecond), w.BodySHA256
		} else {
			// a token's write: no signed request made before it undoes it, and the mark never goes
			// back (a signed write may have been dated ahead of the server's clock)
			next.SignedAt = tx.Now().UTC().Truncate(time.Microsecond)
			if cur.SignedAt.After(next.SignedAt) {
				next.SignedAt = cur.SignedAt
			}
		}
		if err := tx.PutEntryMeta(ctx, x.t.ID, next); err != nil {
			return err
		}
		out = x.view(next, true)
		if !changed {
			return nil
		}
		f := map[string]any{"source": x.label, "name": x.name, "summary": next.Summary, "icon": next.IconSHA256, "icon_before": cur.IconSHA256,
			"docs": eventLink(next.Docs), "homepage": eventLink(next.Homepage), "repository": eventLink(next.Repository), "license": next.License}
		if w.KeyID != "" {
			f["key"], f["fingerprint"] = w.KeyID, w.KeyFingerprint
		}
		// spec 0053 phase 5b-1: the tenant's own source's told at the server too; phase 5b-6: the
		// server's write of a tenant's source's told in that tenant while it is writable, an upstream's
		// at the server only
		tenantID := x.t.ID
		if tenantID == "" {
			if tid, writable, err := tx.SourceTenantOf(ctx, x.src); err != nil {
				return err
			} else if writable {
				tenantID = tid
			}
		}
		return sourceEvent(ctx, tx, tenantID, x.src, a.String(), "catalogue.meta", "ext:"+x.name, typedEvent(f, x.typ))
	})
	return out, err
}
