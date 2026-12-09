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
// is about a body of a source's entry; a tenant writes its own source's (never a report) and reads
// what it sees by the three rules (store.Documents); a server administrator writes and reads any
// source's, and says which tenants see an entry's documents (tenant_documents).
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

// Scope is where a call acts (spec 0053 phase 5b-2): a tenant's routes (Tenant set: what the tenant
// sees, Source an optional narrowing as the tenant names its sources; its own source's documents to
// write), or the server's (Tenant empty: Source names any source as a server administrator does,
// tenant:<name> or upstream:<id>).
type Scope struct{ Tenant, Source string }

// scope is a resolved Scope.
type scope struct {
	tenant store.Tenant // a tenant's routes: the tenant
	source string       // the stored form: the tenant's own on a write, the narrowing on a read; the server's entry
	label  string       // the source as its caller names it
	owner  string       // the server's: the tenant whose own source it is ("" for an upstream's)
}

func (sc scope) server() bool { return sc.tenant.ID == "" }

// own is the tenant's own source.
func (sc scope) own() string { return store.TenantSource(sc.tenant.ID) }

// writes says whether a document is the scope's own to change: on a tenant's routes one its own
// source wrote; on the server's one the server wrote.
func (sc scope) writes(a store.Attachment) bool {
	if sc.server() {
		return a.WrittenBy == store.WriterServer
	}
	return a.Source == sc.own() && a.WrittenBy == store.WriterSource
}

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

// resolve authorises a read (write false) or a write of ext's documents and resolves the scope: on
// a tenant's routes ext's readers (its administrators and the tenant's auditors) or writers (its
// administrators; a key, checked by Attach), the narrowing source one of the tenant's; on the
// server's a server administrator, the source any existing one.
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
		owner, _ := strings.CutPrefix(src, store.SourceTenantPrefix)
		if owner == src {
			owner = ""
		}
		return scope{source: src, label: sc.Source, owner: owner}, nil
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
	out := scope{tenant: t}
	if write {
		out.source, out.label = out.own(), store.SourceTenantPrefix+t.Name
	} else if sc.Source != "" {
		if out.source, err = s.Store.ResolveSource(ctx, t.ID, sc.Source); err != nil {
			return scope{}, err
		}
		out.label = sc.Source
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

// Attach stores a document about a body of ext. On a tenant's routes it is the tenant's own
// source's: its administrators (tenant-wide, or of the extension without a channel) attach any kind
// but a report, which is the server's (spec 0053 phase 5b-2); one of the tenant's publisher keys
// (publish, a key's alone: phase 5b-1) attaches an SBOM or provenance for a body it published. On
// the server's a server administrator attaches any kind about a body of the named source's entry.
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
		if in.Kind == store.KindReport {
			return store.Attachment{}, fmt.Errorf("%w: a report is the server's to write", authz.ErrServerOnly)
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
	writer := store.WriterSource
	if sco.server() {
		writer = store.WriterServer
	}
	if in.Supersedes != "" {
		// one of ext's documents this caller writes, and a key's of a key's: one answer for every other
		// case, so the check tells nothing of documents elsewhere
		prev, err := s.Store.GetAttachment(ctx, in.Supersedes)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return store.Attachment{}, err
		}
		if err != nil || !prev.Of(sco.source, pkg.Type, pkg.Name) || !sco.writes(prev) || key && prev.AttachedBy != a.String() {
			return store.Attachment{}, fmt.Errorf("%w: supersedes names none of the documents this caller may supersede", store.ErrInvalid)
		}
	}
	rec := store.Attachment{ID: store.NewID(), Source: sco.source, PackageType: pkg.Type, Name: pkg.Name, BodyHash: in.BodyHash, Kind: in.Kind,
		MediaType: mt, Title: in.Title, Size: int64(len(in.Content)), ContentHash: blob.ContentHash(in.Content), Summary: summary,
		WrittenBy: writer, AttachedBy: a.String(), Visibility: store.VisibleAdministrators, Supersedes: in.Supersedes}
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

// sourceLabel is the source of a document the scope changes as its caller names it in its events:
// the server's entry as named, a tenant's own source by the tenant's name (a tenant changes its own
// source's only).
func (sc scope) sourceLabel() string {
	if sc.server() {
		return sc.label
	}
	return store.SourceTenantPrefix + sc.tenant.Name
}

// teller writes an event of a document's change where it is told (inTx).
type teller func(actor string, kind audit.Kind, subject string, f map[string]any) error

// inTx runs fn under locks: on a tenant's routes in a transaction of the writable tenant (spec
// 0019), its events in the tenant and at the server (the source's events, spec 0053 phase 5b-1's
// P16); on the server's in any, its events at the server and, for a tenant's own source, in that
// tenant while it is writable (a deleted tenant's builds stay in the catalogue).
func (s *Service) inTx(ctx context.Context, sco scope, locks []string, fn func(tx *store.Tx, tell teller) error) error {
	if !sco.server() {
		return s.Store.InTenantTx(ctx, sco.tenant.ID, locks, func(tx *store.Tx) error {
			return fn(tx, func(actor string, kind audit.Kind, subj string, f map[string]any) error {
				if err := tx.Event(ctx, sco.tenant.ID, actor, kind, subj, f); err != nil {
					return err
				}
				return tx.Event(ctx, "", actor, kind, subj, f)
			})
		})
	}
	return s.Store.InTxLocks(ctx, locks, func(tx *store.Tx) error {
		writable := sco.owner != ""
		if writable {
			switch err := tx.WritableTenant(ctx, sco.owner, false); {
			case errors.Is(err, store.ErrDeleting), errors.Is(err, store.ErrNotFound):
				writable = false
			case err != nil:
				return err
			}
		}
		return fn(tx, func(actor string, kind audit.Kind, subj string, f map[string]any) error {
			if err := tx.Event(ctx, "", actor, kind, subj, f); err != nil {
				return err
			}
			if !writable {
				return nil
			}
			return tx.Event(ctx, sco.owner, actor, kind, subj, f)
		})
	})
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
// of its sources when the scope names one; every version of its own source's documents, and the
// heads of the others' (spec 0053 phase 5b-2: a tenant shows every head to its administrators). On
// the server's: every document of the source's entry.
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
	if err != nil || sco.server() {
		return all, err
	}
	heads := map[string]bool{}
	for _, x := range Heads(all) {
		heads[x.ID] = true
	}
	out := all[:0]
	for _, x := range all {
		if heads[x.ID] || sco.writes(x) {
			out = append(out, x)
		}
	}
	return out, nil
}

// Labels name the documents' sources as the scope's caller names them: on a tenant's routes its own
// source by its name, its upstreams by theirs, another tenant's source by that tenant's name; on the
// server's as its routes name them, tenant:<name> or upstream:<id> (until spec 0053's 5b-5).
func (s *Service) Labels(ctx context.Context, sc Scope, docs []store.Attachment) (map[string]string, error) {
	out := map[string]string{}
	if len(docs) == 0 {
		return out, nil
	}
	var own map[string]string
	if sc.Tenant != "" {
		t, err := s.Store.GetTenant(ctx, sc.Tenant)
		if err != nil {
			return nil, err
		}
		if own, err = s.Store.SourceLabels(ctx, t.ID); err != nil {
			return nil, err
		}
	}
	for _, d := range docs {
		if _, ok := out[d.Source]; ok {
			continue
		}
		l, ok := own[d.Source]
		if !ok {
			var err error
			if l, err = s.label(ctx, sc.Tenant == "", d.Source); err != nil {
				return nil, err
			}
		}
		out[d.Source] = l
	}
	return out, nil
}

// label is a source as answers name it (store.SourceLabel), but an upstream's on the server's routes
// by its id, as they name it.
func (s *Service) label(ctx context.Context, server bool, source string) (string, error) {
	if server && strings.HasPrefix(source, store.SourceUpstreamPrefix) {
		return source, nil
	}
	return s.Store.SourceLabel(ctx, source)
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
		all, err := s.list(ctx, scope{tenant: sco.tenant, source: rec.Source, label: sco.label, owner: sco.owner}, pkg, "")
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
	all, err := s.list(ctx, scope{tenant: sco.tenant, source: sco.source, owner: sco.owner}, pkg, "")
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
// source wrote (another's: 403); on the server's a server administrator's, the document the server's
// to change (onlyServer: its visibility) or any (its removal: a server administrator corrects what a
// source wrote).
func (s *Service) writable(ctx context.Context, a authz.Actor, sc Scope, pkg pkgtype.Key, id string, tenantWide, onlyServer bool) (scope, store.Attachment, error) {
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
		sco = scope{tenant: t} // any document it sees is found; its own source's alone is changed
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
	if !sco.server() {
		sco.source = sco.own()
	}
	if (!sco.server() || onlyServer) && !sco.writes(rec) {
		return scope{}, store.Attachment{}, fmt.Errorf("%w: the document is its writer's to change (written by the %s)", authz.ErrServerOnly, rec.WrittenBy)
	}
	return sco, rec, nil
}

// SetVisibility changes a document's visibility (expected: its version, 0 for any): its writer's (spec
// 0053 phase 5b-2): on a tenant's routes a tenant administrator's, of its own source's; on the
// server's a server administrator's, of the server's.
func (s *Service) SetVisibility(ctx context.Context, a authz.Actor, sc Scope, pkg pkgtype.Key, id, visibility string, expected int64) (store.Attachment, error) {
	sco, rec, err := s.writable(ctx, a, sc, pkg, id, true, true)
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
// the extension without a channel, of its own source's; on the server's a server administrator's,
// any document of the entry.
func (s *Service) Remove(ctx context.Context, a authz.Actor, sc Scope, pkg pkgtype.Key, id string) error {
	sco, rec, err := s.writable(ctx, a, sc, pkg, id, false, false)
	if err != nil {
		return err
	}
	return s.remove(ctx, a, sco, subject(pkg.Name, rec.ID), rec)
}

func (s *Service) remove(ctx context.Context, a authz.Actor, sco scope, subj string, rec store.Attachment) error {
	err := s.inTx(ctx, sco, []string{store.AttachmentLock(rec.Source)}, func(tx *store.Tx, tell teller) error {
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
		return tell(a.String(), "attachment.remove", subj, f)
	})
	if err != nil {
		return err
	}
	// the object after the record: an object without a record is collected anyway
	return s.Blob.DeleteAttachment(ctx, store.DefaultDomain, rec.ID)
}

// BlockedDocuments lists the documents of a blocked body of the tenant's own source (spec 0011; spec
// 0053 phase 5b-2: its own source's only, under any name): a tenant administrator's.
func (s *Service) BlockedDocuments(ctx context.Context, a authz.Actor, tenant, hash string) (store.Tenant, []store.Attachment, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return store.Tenant{}, nil, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return t, nil, err
	}
	if blocked, err := s.Store.Blocked(ctx, t.ID, hash); err != nil || !blocked {
		if err == nil {
			err = fmt.Errorf("%w: block %s", store.ErrNotFound, hash)
		}
		return t, nil, err
	}
	all, err := s.Store.SourceBodyDocuments(ctx, store.TenantSource(t.ID), hash)
	return t, all, err
}

// RemoveBlockedDocument removes a document of a blocked body its own source wrote.
func (s *Service) RemoveBlockedDocument(ctx context.Context, a authz.Actor, tenant, hash, id string) error {
	t, all, err := s.BlockedDocuments(ctx, a, tenant, hash)
	if err != nil {
		return err
	}
	sco := scope{tenant: t, source: store.TenantSource(t.ID)}
	for _, rec := range all {
		if rec.ID != id {
			continue
		}
		if !sco.writes(rec) {
			return fmt.Errorf("%w: the document is its writer's to change (%s)", authz.ErrServerOnly, rec.WrittenBy)
		}
		return s.remove(ctx, a, sco, "block:"+hash+"/attachment:"+id, rec)
	}
	return fmt.Errorf("%w: attachment %s", store.ErrNotFound, id)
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

// Visibility is a tenant's row of an entry: its source as a server administrator names it.
type Visibility struct {
	store.TenantDocuments
	Label string
}

// SetTenantDocuments makes an entry's documents visible to a tenant (a server administrator's: PUT
// /api/v1/tenants/{t}/documents/{source}/extensions/{ext}); created says the row is new.
// documents.set is told in the tenant.
func (s *Service) SetTenantDocuments(ctx context.Context, a authz.Actor, tenant, source string, pkg pkgtype.Key) (Visibility, bool, error) {
	t, src, err := s.visibilityScope(ctx, a, tenant, source, pkg)
	if err != nil {
		return Visibility{}, false, err
	}
	d := store.TenantDocuments{TenantID: t.ID, PackageType: pkg.Type, Source: src, Name: pkg.Name, SetBy: a.String()}
	var created bool
	err = s.Store.InTenantTx(ctx, t.ID, []string{documentsLock(t)}, func(tx *store.Tx) error {
		d = store.TenantDocuments{TenantID: t.ID, PackageType: pkg.Type, Source: src, Name: pkg.Name, SetBy: a.String()}
		var err error
		if created, err = tx.SetTenantDocuments(ctx, &d); err != nil || !created {
			return err
		}
		return tx.Event(ctx, t.ID, a.String(), "documents.set", "ext:"+pkg.Name, visibilityFields(source, pkg))
	})
	return Visibility{TenantDocuments: d, Label: source}, created, err
}

// ClearTenantDocuments removes a tenant's visibility of an entry's documents (a server
// administrator's); ErrNotFound when it has none. documents.clear is told in the tenant.
func (s *Service) ClearTenantDocuments(ctx context.Context, a authz.Actor, tenant, source string, pkg pkgtype.Key) error {
	t, src, err := s.visibilityScope(ctx, a, tenant, source, pkg)
	if err != nil {
		return err
	}
	return s.Store.InTenantTx(ctx, t.ID, []string{documentsLock(t)}, func(tx *store.Tx) error {
		if err := tx.ClearTenantDocuments(ctx, t.ID, pkg.Type, src, pkg.Name); err != nil {
			return err
		}
		return tx.Event(ctx, t.ID, a.String(), "documents.clear", "ext:"+pkg.Name, visibilityFields(source, pkg))
	})
}

func documentsLock(t store.Tenant) string { return "kista/documents/" + t.ID }

func visibilityFields(source string, pkg pkgtype.Key) map[string]any {
	f := map[string]any{"source": source, "name": pkg.Name}
	if pkg.Type != pkgtype.Default {
		f["package_type"] = pkg.Type
	}
	return f
}

// visibilityScope authorises a server administrator's write of a tenant's row and resolves the
// tenant and the source (any existing one, as the server's routes name it, a removed one too: its
// rows stay bound to its id).
func (s *Service) visibilityScope(ctx context.Context, a authz.Actor, tenant, source string, pkg pkgtype.Key) (store.Tenant, string, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return store.Tenant{}, "", err
	}
	if err := release.ValidName(pkg.Name); err != nil {
		return store.Tenant{}, "", err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return store.Tenant{}, "", err
	}
	src, _, err := s.Store.ServerSource(ctx, source)
	if errors.Is(err, store.ErrNoSource) {
		return store.Tenant{}, "", fmt.Errorf("%w: source %q", store.ErrNotFound, source)
	}
	return t, src, err
}

// TenantDocuments lists a tenant's visibility rows: a server administrator's, and the tenant's
// auditors' (P14); each row's source as answers name it.
func (s *Service) TenantDocuments(ctx context.Context, a authz.Actor, tenant string) ([]Visibility, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAudit, authz.Resource{Tenant: tenant}); err != nil {
		return nil, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return nil, err
	}
	rows, err := s.Store.ListTenantDocuments(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	out := make([]Visibility, 0, len(rows))
	for _, r := range rows {
		label, err := s.label(ctx, true, r.Source)
		if err != nil {
			return nil, err
		}
		out = append(out, Visibility{TenantDocuments: r, Label: label})
	}
	return out, nil
}
