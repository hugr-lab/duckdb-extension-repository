package attachment

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Service attaches, lists, reads and removes documents (spec 0011). Spec 0053 phase 5b-2: a document
// is about a body of a source's entry; a tenant's principals and keys write its own source's (never a
// report) and read what it sees by the three rules (store.Documents); a server administrator (or the
// OS) writes as the server, about any source's, any kind, changes and removes any, and says which
// tenants see an entry's documents (tenant_documents).
type Service struct {
	Store   *store.Store
	Blob    *blob.Service
	Authz   authz.Authorizer
	MaxSize int64 // a document's largest size; 0: 4 MiB
}

// DefaultMaxSize is a document's largest size unless configured (spec 0011: up to 16 MiB).
const DefaultMaxSize = 4 << 20

// DownloadDeadline bounds sending a document's content to a caller (16 MiB at least 140 KB/s): the
// API's download, and an icon on a channel's artifact route (spec 0050).
const DownloadDeadline = 2 * time.Minute

// MaxConfigurableSize is the largest attachments.max_size.
const MaxConfigurableSize = 16 << 20

func (s *Service) maxSize() int64 {
	if s.MaxSize > 0 {
		return s.MaxSize
	}
	return DefaultMaxSize
}

func subject(ext, id string) string { return "ext:" + ext + "/attachment:" + id }

// ErrNoBody refuses a document about a body no build of the source's entry holds (a 400 to its
// caller, unlike a source that does not exist).
var ErrNoBody = errors.New("attachment: the body is not one of the entry's")

// ErrNotWriter refuses a tenant's change of a document its own source did not write (403
// forbidden): a document is its writer's to change, and a server administrator's (spec 0053 phase
// 5b-2).
var ErrNotWriter = errors.New("attachment: the document is its writer's to change")

// ErrReport refuses a report a tenant's principal or key would write (403 forbidden): a report is the
// server's (spec 0053 phase 5b-2).
var ErrReport = errors.New("attachment: a report is the server's to write")

// Scope is where a call acts (spec 0053 phase 5b-2): a tenant's routes (Tenant set: what the tenant
// sees, Source an optional narrowing as the tenant names its sources; its own source's documents to
// write), or the server's (Tenant empty: Source names any source as a server administrator does,
// tenant:<name> or upstream:<id>).
type Scope struct{ Tenant, Source string }

// scope is a resolved Scope.
type scope struct {
	tenant store.Tenant // a tenant's routes: the tenant
	source string       // the stored form: the tenant's own on a write, the narrowing on a read; the server's entry
	label  string       // the server's routes: the source as named
	owner  string       // the server's routes: the tenant whose own source it is ("" for an upstream's)
	// asServer: the actor writes as the server (a server administrator or the OS, on either route):
	// its documents are the server's, and it changes any
	asServer bool
}

// onServer says the call came by the server's routes.
func (sc scope) onServer() bool { return sc.tenant.ID == "" }

// own is the tenant's own source.
func (sc scope) own() string { return store.TenantSource(sc.tenant.ID) }

// writer is whose the scope's documents are: the server's, or the source's.
func (sc scope) writer() string {
	if sc.asServer {
		return store.WriterServer
	}
	return store.WriterSource
}

// ownChain says a document is one the tenant's own source wrote (its administrators and keys).
func (sc scope) ownChain(a store.Attachment) bool {
	return !sc.onServer() && a.Source == sc.own() && a.WrittenBy == store.WriterSource
}

// changes says whether the scope's actor may change or remove a document: a server administrator
// any (moderation), a tenant what its own source wrote.
func (sc scope) changes(a store.Attachment) bool { return sc.asServer || sc.ownChain(a) }

// sourceLabel is the source of a document the scope writes as its caller names it in its events:
// the server's entry as named, a tenant's own source by the tenant's name.
func (sc scope) sourceLabel() string {
	if sc.onServer() {
		return sc.label
	}
	return store.SourceTenantPrefix + sc.tenant.Name
}

// owning is the tenant told of the scope's server writes besides the server: on a tenant's routes the
// tenant, on the server's the source's tenant.
func (sc scope) owning() string {
	if sc.onServer() {
		return sc.owner
	}
	return sc.tenant.ID
}

// asServer says an actor writes as the server: a server administrator's token, or the OS (the CLI).
func asServer(a authz.Actor) bool { return a.Kind == authz.ActorServer || a.Kind == authz.ActorOS }

// allowed asks the authorizer: a refusal is false, any other error an error.
func (s *Service) allowed(ctx context.Context, a authz.Actor, verb authz.Verb, r authz.Resource) (bool, error) {
	err := s.Authz.Allow(ctx, a, verb, r)
	if errors.Is(err, authz.ErrDenied) {
		return false, nil
	}
	return err == nil, err
}

// administers reports whether an actor administers ext's documents: a tenant administrator, or an
// administrator of the extension whose grant has no channel (a document is shown in every channel,
// so a right on one must not change what another shows).
func (s *Service) administers(ctx context.Context, a authz.Actor, tenant string, pkg pkgtype.Key) (bool, error) {
	return s.allowed(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant, Package: pkg.Name, PackageType: pkg.Type})
}

// reads reports whether an actor reads ext's documents: its administrators, and the tenant's
// auditors.
func (s *Service) reads(ctx context.Context, a authz.Actor, tenant string, pkg pkgtype.Key) (bool, error) {
	if ok, err := s.administers(ctx, a, tenant, pkg); ok || err != nil {
		return ok, err
	}
	return s.allowed(ctx, a, authz.VerbAudit, authz.Resource{Tenant: tenant})
}

// resolve authorises a read (write false) of ext's documents, or resolves a write the caller
// authorised, and resolves the scope: on a tenant's routes ext's readers (its administrators and the
// tenant's auditors), the narrowing source one of the tenant's; on the server's a server
// administrator, the source any existing one.
func (s *Service) resolve(ctx context.Context, a authz.Actor, sc Scope, pkg pkgtype.Key, write bool) (scope, error) {
	if sc.Tenant == "" {
		if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
			return scope{}, err
		}
		src, _, err := s.Store.ServerSource(ctx, sc.Source)
		if errors.Is(err, store.ErrNoSource) {
			return scope{}, fmt.Errorf("%w: source %q", store.ErrNotFound, sc.Source)
		}
		if err != nil {
			return scope{}, err
		}
		owner, isTenant := strings.CutPrefix(src, store.SourceTenantPrefix)
		if !isTenant {
			owner = ""
		}
		return scope{source: src, label: sc.Source, owner: owner, asServer: true}, nil
	}
	if !write {
		ok, err := s.reads(ctx, a, sc.Tenant, pkg)
		if err != nil {
			return scope{}, err
		}
		if !ok {
			return scope{}, authz.ErrDenied
		}
	}
	t, err := s.Store.GetTenant(ctx, sc.Tenant)
	if err != nil {
		return scope{}, err
	}
	out := scope{tenant: t, asServer: asServer(a)}
	if write {
		out.source = out.own()
	} else if sc.Source != "" {
		if out.source, err = s.Store.ResolveSource(ctx, t.ID, sc.Source); err != nil {
			return scope{}, err
		}
	}
	return out, nil
}

// AttachInput is a document to attach.
type AttachInput struct {
	BodyHash, Kind, MediaType, Title, Supersedes string
	Content                                      []byte
	// KeyID and KeyFingerprint are the tenant's publisher key that signed the request (spec 0053
	// phase 5a-3), "" for another caller: a key removed while the document is in flight refuses it
	// (store.ErrSourceGone), as a publication is refused; attachment.add names it.
	KeyID, KeyFingerprint string
}

// Attach stores a document about a body of ext. On a tenant's routes it is about the tenant's own
// source's build: its administrators (tenant-wide, or of the extension without a channel) attach any
// kind but a report (spec 0053 phase 5b-2), as the source; one of the tenant's publisher keys
// (publish, a key's alone: phase 5b-1) attaches an SBOM or provenance for a body it published; a
// server administrator or the OS attaches any kind as the server. On the server's routes a server
// administrator attaches any kind about a body of the named source's entry, as the server.
func (s *Service) Attach(ctx context.Context, a authz.Actor, sc Scope, pkg pkgtype.Key, in AttachInput) (store.Attachment, error) {
	if sc.Tenant != "" && sc.Source != "" {
		return store.Attachment{}, fmt.Errorf("%w: a tenant writes its own source's documents only", store.ErrInvalid)
	}
	key := false
	if sc.Tenant != "" {
		admin, err := s.administers(ctx, a, sc.Tenant, pkg)
		if err != nil {
			return store.Attachment{}, err
		}
		if !admin {
			if a.Kind != authz.ActorPublisher {
				return store.Attachment{}, authz.ErrDenied
			}
			ok, err := s.allowed(ctx, a, authz.VerbPublish, authz.Resource{Tenant: sc.Tenant, Package: pkg.Name, PackageType: pkg.Type})
			if err != nil {
				return store.Attachment{}, err
			}
			if !ok {
				return store.Attachment{}, authz.ErrDenied
			}
			if in.Kind != store.KindSBOM && in.Kind != store.KindProvenance {
				return store.Attachment{}, fmt.Errorf("%w: a publisher key attaches an SBOM or provenance", store.ErrInvalid)
			}
			key = true
		}
		if in.Kind == store.KindReport && !asServer(a) {
			return store.Attachment{}, ErrReport
		}
	}
	sco, err := s.resolve(ctx, a, sc, pkg, true)
	if err != nil {
		return store.Attachment{}, err
	}
	if err := release.ValidName(pkg.Name); err != nil {
		return store.Attachment{}, err
	}
	if !hexHash(in.BodyHash) {
		return store.Attachment{}, fmt.Errorf("%w: body_hash is 64 lowercase hex", store.ErrInvalid)
	}
	mt, err := CanonicalMediaType(in.Kind, in.MediaType)
	if err != nil {
		return store.Attachment{}, err
	}
	if err := ValidTitle(in.Title); err != nil {
		return store.Attachment{}, err
	}
	if int64(len(in.Content)) > s.maxSize() || len(in.Content) == 0 {
		return store.Attachment{}, fmt.Errorf("%w: a document is 1 byte to %d bytes", store.ErrInvalid, s.maxSize())
	}
	summary, err := Summarize(in.Kind, mt, in.BodyHash, in.Content)
	if err != nil {
		return store.Attachment{}, fmt.Errorf("%w: %w", store.ErrInvalid, err)
	}
	if in.Supersedes != "" {
		// one of ext's documents of the same writer, and a key's of a key's: one answer for every other
		// case, so the check tells nothing of documents elsewhere
		prev, err := s.Store.GetAttachment(ctx, in.Supersedes)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return store.Attachment{}, err
		}
		if err != nil || !prev.Of(sco.source, pkg.Type, pkg.Name) || prev.WrittenBy != sco.writer() || key && prev.AttachedBy != a.String() {
			return store.Attachment{}, fmt.Errorf("%w: supersedes names none of the documents this caller may supersede", store.ErrInvalid)
		}
	}
	rec := store.Attachment{ID: store.NewID(), Source: sco.source, PackageType: pkg.Type, Name: pkg.Name, BodyHash: in.BodyHash, Kind: in.Kind,
		MediaType: mt, Title: in.Title, Size: int64(len(in.Content)), ContentHash: blob.ContentHash(in.Content), Summary: summary,
		WrittenBy: sco.writer(), AttachedBy: a.String(), Visibility: store.VisibleAdministrators, Supersedes: in.Supersedes}
	// the object first: a record never names a missing object; an object without a record is collected
	if err := s.Blob.PutAttachment(ctx, store.DefaultDomain, rec.ID, in.Content); err != nil {
		return store.Attachment{}, err
	}
	// a key's document takes the tenant's auth lock too, which removing a key takes: one sees the other
	locks := []string{store.AttachmentLock(sco.source)}
	if in.KeyID != "" {
		locks = append(locks, store.PublisherAuthLock(sco.tenant.ID))
	}
	err = s.inTx(ctx, sco, locks, func(tx *store.Tx, tell teller) error {
		if err := tx.PublicationLive(ctx, in.KeyID); err != nil {
			return err
		}
		held, err := tx.TouchBuild(ctx, sco.source, pkg.Type, pkg.Name, in.BodyHash)
		if err != nil {
			return err
		}
		if !held {
			return fmt.Errorf("%w: %w: body %s of %s", ErrNoBody, store.ErrNotFound, in.BodyHash, pkg.Name)
		}
		if key {
			ok, err := tx.PublishedBy(ctx, sco.source, pkg.Type, pkg.Name, in.BodyHash, a.String())
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%w: a publisher key attaches to a body the tenant's keys published", store.ErrInvalid)
			}
		}
		if err := tx.InsertAttachment(ctx, &rec); err != nil {
			return err
		}
		f := fields(sco, rec)
		f["size"] = rec.Size
		if in.KeyID != "" {
			f["key"], f["fingerprint"] = in.KeyID, in.KeyFingerprint
		}
		return tell(a.String(), "attachment.add", subject(pkg.Name, rec.ID), f)
	})
	if err != nil {
		// refused: the object goes now, unless a commit reported as failed did happen (a retry is then
		// refused) and the record names it; on any other error the object stays, and the collector
		// takes it after the grace if no record names it
		if errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrSourceGone) {
			ctx := context.WithoutCancel(ctx)
			if _, gerr := s.Store.GetAttachment(ctx, rec.ID); errors.Is(gerr, store.ErrNotFound) {
				_ = s.Blob.DeleteAttachment(ctx, store.DefaultDomain, rec.ID)
			}
		}
		return store.Attachment{}, err
	}
	return rec, nil
}

// fields are a document's event fields: its source as the caller names it, body, kind and writer.
func fields(sco scope, a store.Attachment) map[string]any {
	f := map[string]any{"source": sco.sourceLabel(), "body_hash": a.BodyHash, "kind": a.Kind, "written_by": a.WrittenBy}
	if a.PackageType != pkgtype.Default {
		f["package_type"] = a.PackageType
	}
	return f
}

// teller writes an event of a document's change where it is told (inTx).
type teller func(actor string, kind audit.Kind, subject string, f map[string]any) error

// inTx runs fn under locks: on a tenant's routes in a transaction of the writable tenant (spec
// 0019), on the server's in any. A tenant's own act is told in the tenant only; the server's (a
// server administrator's or the OS's, on either route) at the server and in the source's tenant while
// that tenant is writable (spec 0053 phase 5b-2: the developer sees a report arrive; a deleted
// tenant's builds stay in the catalogue).
func (s *Service) inTx(ctx context.Context, sco scope, locks []string, fn func(tx *store.Tx, tell teller) error) error {
	run := func(tx *store.Tx, writable bool) error {
		return fn(tx, func(actor string, kind audit.Kind, subj string, f map[string]any) error {
			if sco.asServer {
				if err := tx.Event(ctx, "", actor, kind, subj, f); err != nil {
					return err
				}
			}
			if !writable || sco.owning() == "" {
				return nil
			}
			return tx.Event(ctx, sco.owning(), actor, kind, subj, f)
		})
	}
	if !sco.onServer() {
		return s.Store.InTenantTx(ctx, sco.tenant.ID, locks, func(tx *store.Tx) error { return run(tx, true) })
	}
	return s.Store.InTxLocks(ctx, locks, func(tx *store.Tx) error {
		writable, err := writableTenant(ctx, tx, sco.owner)
		if err != nil {
			return err
		}
		return run(tx, writable)
	})
}

// writableTenant says whether a tenant is there and not being deleted ("" is none).
func writableTenant(ctx context.Context, tx *store.Tx, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	switch err := tx.WritableTenant(ctx, id, false); {
	case errors.Is(err, store.ErrDeleting), errors.Is(err, store.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

func hexHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// List answers ext's documents (management), narrowed to the bodies of one package version's builds
// ("": any; spec 0045: the documents about a version that waits for a decision). On a tenant's
// routes (its administrators and auditors): what the tenant sees by the three rules, narrowed to one
// of its sources when the scope names one; the chains its own source wrote, and the heads of the
// others (spec 0053 phase 5b-2: a tenant shows every head to its administrators). On the server's:
// every document of the source's entry.
func (s *Service) List(ctx context.Context, a authz.Actor, sc Scope, pkg pkgtype.Key, version string) ([]store.Attachment, error) {
	sco, err := s.resolve(ctx, a, sc, pkg, false)
	if err != nil {
		return nil, err
	}
	return s.list(ctx, sco, pkg, version)
}

func (s *Service) list(ctx context.Context, sco scope, pkg pkgtype.Key, version string) ([]store.Attachment, error) {
	all, err := s.Store.Documents(ctx, store.DocumentFilter{PackageType: pkg.Type, Name: pkg.Name, Source: sco.source, Version: version,
		Tenant: sco.tenant.ID})
	if err != nil || sco.onServer() {
		return all, err
	}
	heads := map[string]bool{}
	for _, x := range Heads(all) {
		heads[x.ID] = true
	}
	out := all[:0]
	for _, x := range all {
		if heads[x.ID] || sco.ownChain(x) {
			out = append(out, x)
		}
	}
	return out, nil
}

// labeler names sources as a caller does, reading each source once (spec 0053 phase 5b-2): for a
// tenant, its own source by its name, its upstreams by theirs (a removed one upstream:(removed)),
// another tenant's source by that tenant's name and another tenant's upstream upstream:<id> (until
// 5b-5 names upstreams server-wide); for the server, a tenant's source by its name and an upstream
// upstream:<id>, as the server's routes name them.
type labeler struct {
	s      *store.Store
	tenant string // the reading tenant's id; "": the server
	cache  map[string]string
}

func (s *Service) labeler(ctx context.Context, tenant string) (*labeler, error) {
	l := &labeler{s: s.Store, cache: map[string]string{}}
	if tenant == "" {
		return l, nil
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return nil, err
	}
	l.tenant = t.ID
	if l.cache, err = s.Store.SourceLabels(ctx, t.ID); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *labeler) label(ctx context.Context, source string) (string, error) {
	if v, ok := l.cache[source]; ok {
		return v, nil
	}
	v := source
	if strings.HasPrefix(source, store.SourceTenantPrefix) {
		var err error
		if v, err = l.s.SourceLabel(ctx, source); err != nil {
			return "", err
		}
	} else if l.tenant != "" {
		owner, err := l.s.SourceOwner(ctx, source)
		if err != nil {
			return "", err
		}
		if owner == l.tenant {
			v = store.SourceUpstreamPrefix + "(removed)" // the tenant's own, removed: as its other answers name it
		}
	}
	l.cache[source] = v
	return v, nil
}

// Labels name the documents' sources as the scope's caller names them (labeler).
func (s *Service) Labels(ctx context.Context, sc Scope, docs []store.Attachment) (map[string]string, error) {
	out := map[string]string{}
	if len(docs) == 0 {
		return out, nil
	}
	l, err := s.labeler(ctx, sc.Tenant)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		if out[d.Source], err = l.label(ctx, d.Source); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Get answers one of ext's documents (management), as List would list it.
func (s *Service) Get(ctx context.Context, a authz.Actor, sc Scope, pkg pkgtype.Key, id string) (store.Attachment, error) {
	sco, err := s.resolve(ctx, a, sc, pkg, false)
	if err != nil {
		return store.Attachment{}, err
	}
	return s.ofExtension(ctx, sco, pkg, id)
}

// ofExtension reads a document the scope lists under ext (a body under two names is two builds: its
// documents are each name's).
func (s *Service) ofExtension(ctx context.Context, sco scope, pkg pkgtype.Key, id string) (store.Attachment, error) {
	rec, err := s.Store.GetAttachment(ctx, id)
	if err != nil {
		return store.Attachment{}, err
	}
	if rec.PackageType == pkg.Type && rec.Name == pkg.Name && (sco.source == "" || rec.Source == sco.source) {
		of := sco
		of.source = rec.Source
		all, err := s.list(ctx, of, pkg, "")
		if err != nil {
			return store.Attachment{}, err
		}
		for _, x := range all {
			if x.ID == id {
				return x, nil
			}
		}
	}
	return store.Attachment{}, fmt.Errorf("%w: attachment %s", store.ErrNotFound, id)
}

// Heads answers, of ext's documents the scope lists, which head their chains.
func (s *Service) Heads(ctx context.Context, a authz.Actor, sc Scope, pkg pkgtype.Key) (map[string]bool, error) {
	sco, err := s.resolve(ctx, a, sc, pkg, false)
	if err != nil {
		return nil, err
	}
	all, err := s.list(ctx, sco, pkg, "")
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, x := range Heads(all) {
		out[x.ID] = true
	}
	return out, nil
}

// Content hands a document and its content, checked against its record, to use (the content is
// held in memory until use returns).
func (s *Service) Content(ctx context.Context, a authz.Actor, sc Scope, pkg pkgtype.Key, id string, use func(store.Attachment, []byte) error) error {
	rec, err := s.Get(ctx, a, sc, pkg, id)
	if err != nil {
		return err
	}
	return s.Blob.ReadAttachment(ctx, store.DefaultDomain, rec.ID, rec.ContentHash, rec.Size, func(b []byte) error { return use(rec, b) })
}

// ReadContent hands a document's content to use, for the index, whose caller the API has already
// checked may read it.
func (s *Service) ReadContent(ctx context.Context, rec store.Attachment, use func([]byte) error) error {
	return s.Blob.ReadAttachment(ctx, store.DefaultDomain, rec.ID, rec.ContentHash, rec.Size, use)
}

// writable resolves a change of one of ext's documents: on a tenant's routes by verb (admin on the
// tenant for its visibility, on ext for its removal), the document one the tenant sees and its own
// source wrote (another writer's: ErrNotWriter) unless the actor writes as the server; on the
// server's a server administrator's, any document of the entry (spec 0053 phase 5b-2: moderation).
func (s *Service) writable(ctx context.Context, a authz.Actor, sc Scope, pkg pkgtype.Key, id string, tenantWide bool) (scope, store.Attachment, error) {
	var sco scope
	if sc.Tenant != "" {
		if sc.Source != "" {
			return scope{}, store.Attachment{}, fmt.Errorf("%w: a tenant changes its own source's documents only", store.ErrInvalid)
		}
		res := authz.Resource{Tenant: sc.Tenant, Package: pkg.Name, PackageType: pkg.Type}
		if tenantWide {
			res = authz.Resource{Tenant: sc.Tenant}
		}
		if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, res); err != nil {
			return scope{}, store.Attachment{}, err
		}
		t, err := s.Store.GetTenant(ctx, sc.Tenant)
		if err != nil {
			return scope{}, store.Attachment{}, err
		}
		sco = scope{tenant: t, asServer: asServer(a)} // any document it sees is found
	} else {
		var err error
		if sco, err = s.resolve(ctx, a, sc, pkg, false); err != nil {
			return scope{}, store.Attachment{}, err
		}
	}
	rec, err := s.ofExtension(ctx, sco, pkg, id)
	if err != nil {
		return scope{}, store.Attachment{}, err
	}
	if !sco.changes(rec) {
		return scope{}, store.Attachment{}, fmt.Errorf("%w (written by the %s)", ErrNotWriter, rec.WrittenBy)
	}
	if sco.asServer && !sco.onServer() {
		// a server administrator's change on a tenant's route is the server's act about the document's
		// own source: told as on the server's routes (at the server, and in that source's tenant), the
		// source named as the server names it
		if sco, err = s.serverScope(ctx, rec.Source); err != nil {
			return scope{}, store.Attachment{}, err
		}
	}
	return sco, rec, nil
}

// serverScope is the server's routes' scope of a source (stored form): its label as the server names
// it (tenant:<name>, upstream:<id>) and, for a tenant's own source, that tenant.
func (s *Service) serverScope(ctx context.Context, source string) (scope, error) {
	sco := scope{source: source, label: source, asServer: true}
	if owner, ok := strings.CutPrefix(source, store.SourceTenantPrefix); ok {
		label, err := s.Store.SourceLabel(ctx, source)
		if err != nil {
			return scope{}, err
		}
		sco.label, sco.owner = label, owner
	}
	return sco, nil
}

// SetVisibility changes a document's visibility (expected: its version, 0 for any): its writer's (spec
// 0053 phase 5b-2): on a tenant's routes a tenant administrator's, of its own source's; a server
// administrator's, of any.
func (s *Service) SetVisibility(ctx context.Context, a authz.Actor, sc Scope, pkg pkgtype.Key, id, visibility string, expected int64) (store.Attachment, error) {
	sco, rec, err := s.writable(ctx, a, sc, pkg, id, true)
	if err != nil {
		return store.Attachment{}, err
	}
	if expected != 0 && expected != rec.Version {
		return store.Attachment{}, store.ErrConflict
	}
	var out store.Attachment
	err = s.inTx(ctx, sco, []string{store.AttachmentLock(rec.Source)}, func(tx *store.Tx, tell teller) error {
		cur := rec // a copy: a retried transaction starts again from what was read
		out = cur
		if visibility == cur.Visibility {
			return nil
		}
		change := map[string]any{"visibility": map[string]string{"old": cur.Visibility, "new": visibility}}
		if err := tx.SetAttachmentVisibility(ctx, &cur, visibility, expected); err != nil {
			return err
		}
		out = cur
		f := fields(sco, cur)
		f["change"] = change
		return tell(a.String(), "attachment.change", subject(pkg.Name, cur.ID), f)
	})
	if err != nil {
		return store.Attachment{}, err
	}
	return out, nil
}

// Remove removes a document: on a tenant's routes a tenant administrator's or an administrator of
// the extension without a channel, of its own source's; a server administrator's, any document of
// the entry.
func (s *Service) Remove(ctx context.Context, a authz.Actor, sc Scope, pkg pkgtype.Key, id string) error {
	sco, rec, err := s.writable(ctx, a, sc, pkg, id, false)
	if err != nil {
		return err
	}
	err = s.inTx(ctx, sco, []string{store.AttachmentLock(rec.Source)}, func(tx *store.Tx, tell teller) error {
		// read again under the lock: one removed meanwhile is gone
		rec, err := tx.GetAttachment(ctx, rec.ID)
		if err != nil {
			return err
		}
		if err := tx.RemoveAttachment(ctx, rec); err != nil {
			return err
		}
		f := fields(sco, rec)
		f["size"] = rec.Size
		return tell(a.String(), "attachment.remove", subject(pkg.Name, rec.ID), f)
	})
	if err != nil {
		return err
	}
	// the object after the record: an object without a record is collected anyway
	return s.Blob.DeleteAttachment(ctx, store.DefaultDomain, rec.ID)
}

// Heads keeps the documents that head their chains: none supersedes them (spec 0011).
func Heads(all []store.Attachment) []store.Attachment {
	superseded := map[string]bool{}
	for _, a := range all {
		if a.Supersedes != "" {
			superseded[a.Supersedes] = true
		}
	}
	var out []store.Attachment
	for _, a := range all {
		if !superseded[a.ID] {
			out = append(out, a)
		}
	}
	return out
}

// Body is a body of a source: what an index row shows a document of.
type Body struct{ Source, Hash string }

// Readable keeps what readers see: chain heads, readers-visible, of a source's bodies in their view
// (spec 0011: never an older version in a head's place).
func Readable(all []store.Attachment, bodies map[Body]bool) []store.Attachment {
	var out []store.Attachment
	for _, a := range Heads(all) {
		if a.Visibility == store.VisibleReaders && bodies[Body{a.Source, a.BodyHash}] {
			out = append(out, a)
		}
	}
	return out
}

// --- a tenant's visibility of an entry's documents (spec 0053 phase 5b-2) ---

// Visibility is a tenant's row of an entry, its source as its caller names it (labeler).
type Visibility struct {
	store.TenantDocuments
	Label string
}

// SetTenantDocuments makes an entry's documents visible to a tenant (a server administrator's: PUT
// /api/v1/tenants/{t}/documents/{source}/extensions/{ext}); created says the row is new.
// documents.set is told in the tenant, at the server, and in the source's tenant while it is
// writable (a source learns who sees its documents).
func (s *Service) SetTenantDocuments(ctx context.Context, a authz.Actor, tenant, source string, pkg pkgtype.Key) (Visibility, bool, error) {
	vs, err := s.visibilityScope(ctx, a, tenant, source, pkg)
	if err != nil {
		return Visibility{}, false, err
	}
	var d store.TenantDocuments
	var created bool
	err = s.Store.InTenantTx(ctx, vs.tenant.ID, []string{documentsLock(vs.tenant)}, func(tx *store.Tx) error {
		d = store.TenantDocuments{TenantID: vs.tenant.ID, PackageType: pkg.Type, Source: vs.source, Name: pkg.Name, SetBy: a.String()}
		var err error
		if created, err = tx.SetTenantDocuments(ctx, &d); err != nil || !created {
			return err
		}
		return vs.tell(ctx, tx, a.String(), "documents.set", pkg)
	})
	return Visibility{TenantDocuments: d, Label: vs.named}, created, err // a server administrator's answer: the server's naming
}

// ClearTenantDocuments removes a tenant's visibility of an entry's documents (a server
// administrator's); ErrNotFound when it has none. documents.clear is told as documents.set is.
func (s *Service) ClearTenantDocuments(ctx context.Context, a authz.Actor, tenant, source string, pkg pkgtype.Key) error {
	vs, err := s.visibilityScope(ctx, a, tenant, source, pkg)
	if err != nil {
		return err
	}
	return s.Store.InTenantTx(ctx, vs.tenant.ID, []string{documentsLock(vs.tenant)}, func(tx *store.Tx) error {
		if err := tx.ClearTenantDocuments(ctx, vs.tenant.ID, pkg.Type, vs.source, pkg.Name); err != nil {
			return err
		}
		return vs.tell(ctx, tx, a.String(), "documents.clear", pkg)
	})
}

func documentsLock(t store.Tenant) string { return "kista/documents/" + t.ID }

// visibility is a resolved write of a tenant's row: the tenant, the source (stored form), and the
// source as the tenant, the server and the source's own tenant name it.
type visibility struct {
	tenant        store.Tenant
	source, label string // the stored form; as the tenant names it
	named, owner  string // as the server's routes name it; the source's own tenant ("" for an upstream)
}

// tell writes a row's event in the tenant, at the server (naming the tenant), and in the source's
// tenant while it is writable and another (naming the tenant too).
func (vs visibility) tell(ctx context.Context, tx *store.Tx, actor string, kind audit.Kind, pkg pkgtype.Key) error {
	f := func(source string, withTenant bool) map[string]any {
		out := map[string]any{"source": source, "name": pkg.Name}
		if pkg.Type != pkgtype.Default {
			out["package_type"] = pkg.Type
		}
		if withTenant {
			out["tenant"] = vs.tenant.Name
		}
		return out
	}
	subj := "ext:" + pkg.Name
	if err := tx.Event(ctx, vs.tenant.ID, actor, kind, subj, f(vs.label, false)); err != nil {
		return err
	}
	if err := tx.Event(ctx, "", actor, kind, subj, f(vs.named, true)); err != nil {
		return err
	}
	if vs.owner == "" || vs.owner == vs.tenant.ID {
		return nil
	}
	if ok, err := writableTenant(ctx, tx, vs.owner); err != nil || !ok {
		return err
	}
	return tx.Event(ctx, vs.owner, actor, kind, subj, f(vs.named, true))
}

// visibilityScope authorises a server administrator's write of a tenant's row and resolves the
// tenant and the source (any existing one, as the server's routes name it, a removed one too: its
// rows stay bound to its id).
func (s *Service) visibilityScope(ctx context.Context, a authz.Actor, tenant, source string, pkg pkgtype.Key) (visibility, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return visibility{}, err
	}
	if err := release.ValidName(pkg.Name); err != nil {
		return visibility{}, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return visibility{}, err
	}
	src, _, err := s.Store.ServerSource(ctx, source)
	if errors.Is(err, store.ErrNoSource) {
		return visibility{}, fmt.Errorf("%w: source %q", store.ErrNotFound, source)
	}
	if err != nil {
		return visibility{}, err
	}
	l, err := s.labeler(ctx, tenant)
	if err != nil {
		return visibility{}, err
	}
	label, err := l.label(ctx, src)
	if err != nil {
		return visibility{}, err
	}
	vs := visibility{tenant: t, source: src, label: label, named: source}
	if owner, ok := strings.CutPrefix(src, store.SourceTenantPrefix); ok {
		vs.owner = owner // its own source, named tenant:<its name> as the server's routes name it
	}
	return vs, nil
}

// TenantDocuments lists a tenant's visibility rows after a position, at most limit (0: every one):
// a server administrator's, and the tenant's auditors' (P14); each row's source as the caller names
// it (a server administrator as the server's routes do, upstream:<id>, so a removed upstream's row
// clears by its id; the tenant's auditors as the tenant does), each source read once.
func (s *Service) TenantDocuments(ctx context.Context, a authz.Actor, tenant string, after store.TenantDocumentsAfter, limit int) ([]Visibility, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAudit, authz.Resource{Tenant: tenant}); err != nil {
		return nil, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return nil, err
	}
	naming := tenant
	if asServer(a) {
		naming = ""
	}
	l, err := s.labeler(ctx, naming)
	if err != nil {
		return nil, err
	}
	rows, err := s.Store.ListTenantDocuments(ctx, t.ID, after, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Visibility, 0, len(rows))
	for _, r := range rows {
		label, err := l.label(ctx, r.Source)
		if err != nil {
			return nil, err
		}
		out = append(out, Visibility{TenantDocuments: r, Label: label})
	}
	return out, nil
}
