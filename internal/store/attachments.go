package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Attachments (spec 0011): documents about a body in a tenant, the tenant's own or a publisher's.
// A document's issuer id is its own id, which a later version's supersedes names. The columns the
// feed's statements filled (issuer, key_fp, statement, signature, seq, ...) stay until spec 0053's
// phase 5b reworks the table: a document is written with their empty values and none is read.

// Attachment kinds, origins and visibilities.
const (
	KindSBOM            = "sbom"
	KindVulnerabilities = "vulnerabilities"
	KindReview          = "review"
	KindProvenance      = "provenance"
	KindNotes           = "notes"
	KindReport          = "report" // spec 0045

	AttachedByTenant    = "tenant"
	AttachedByPublisher = "publisher"

	VisibleAdministrators = "administrators"
	VisibleReaders        = "readers"
)

// Limits on attachments (spec 0011): ceilings the configuration sets (SetCeilings).
var (
	MaxAttachmentHeads   = 20 // per (body, kind, origin): chain heads only
	MaxTenantAttachments = 100000
)

// ErrAttachmentQuota is the tenant's document quota reached (limits.ceilings.attachments): it wraps
// into ErrInvalid.
var ErrAttachmentQuota = errors.New("store: the tenant's document quota is reached")

// Attachment is a document's record. Its content is the object attachments/<ID> in the tenant's
// storage domain, checked against ContentHash on every read.
type Attachment struct {
	ID, TenantID, BodyHash, Kind, MediaType, Title string
	Size                                           int64
	ContentHash                                    string // hex sha256 of the content
	Summary                                        string // json, computed at intake
	Origin, AttachedBy, Visibility                 string
	Version                                        int64
	CreatedAt, IssuedAt                            time.Time
	IssuerID                                       string // the document's own id
	Supersedes                                     string // the issuer id of the version it supersedes
}

const attachmentCols = `id, tenant_id, body_hash, kind, media_type, title, size, content_hash, summary, origin, attached_by,
visibility, version, created_at, issued_at, issuer_id, supersedes`

func scanAttachment(scan func(...any) error) (Attachment, error) {
	var a Attachment
	var sup sql.NullString
	err := scan(&a.ID, &a.TenantID, &a.BodyHash, &a.Kind, &a.MediaType, &a.Title, &a.Size, &a.ContentHash, &a.Summary, &a.Origin,
		&a.AttachedBy, &a.Visibility, &a.Version, scanTime{&a.CreatedAt}, scanTime{&a.IssuedAt}, &a.IssuerID, &sup)
	a.Supersedes = sup.String
	return a, err
}

// TouchBuild reports whether the tenant holds a Build of a package (type, name) with the body, and
// refreshes its used_at in the transaction (spec 0016's intake rule: the collector cannot remove it
// meanwhile).
func (t *Tx) TouchBuild(ctx context.Context, tenantID, packageType, name, bodyHash string) (bool, error) {
	res, err := t.exec(ctx, "UPDATE builds SET used_at = ? WHERE tenant_id = ? AND package_type = ? AND name = ? AND body_hash = ?",
		t.s.d.timeArg(t.Now()), tenantID, packageType, name, bodyHash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PublishedBy reports whether an actor's publication released the body under a package (type,
// name) in the tenant.
func (t *Tx) PublishedBy(ctx context.Context, tenantID, packageType, name, bodyHash, actor string) (bool, error) {
	var n int
	err := t.queryRow(ctx, `SELECT COUNT(*) FROM releases r JOIN builds b ON b.id = r.build_id WHERE b.tenant_id = ? AND b.package_type = ?
AND b.name = ? AND b.body_hash = ? AND r.origin = ? AND r.created_by = ?`, tenantID, packageType, name, bodyHash, OriginPublication, actor).Scan(&n)
	return n > 0, err
}

// InsertAttachment adds a document's record (its object is already stored). The caller holds the
// tenant's attachment lock: the limits are counted here.
func (t *Tx) InsertAttachment(ctx context.Context, a *Attachment) error {
	// what refuses it whatever the room (its chain, the heads limit) is judged first
	if err := t.judgeAttachment(ctx, a); err != nil {
		return err
	}
	var total int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM attachments WHERE tenant_id = ?", a.TenantID).Scan(&total); err != nil {
		return err
	}
	if total >= MaxTenantAttachments {
		return fmt.Errorf("%w: %w: a tenant holds at most %d attachments", ErrInvalid, ErrAttachmentQuota, MaxTenantAttachments)
	}
	if a.ID == "" {
		a.ID = NewID()
	}
	a.IssuerID = a.ID
	a.CreatedAt, a.Version = t.Now(), 1
	a.IssuedAt = a.CreatedAt
	_, err := t.exec(ctx, `INSERT INTO attachments (`+attachmentCols+`, feedable, issuer)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')`,
		a.ID, a.TenantID, a.BodyHash, a.Kind, a.MediaType, a.Title, a.Size, a.ContentHash, a.Summary, a.Origin, a.AttachedBy,
		a.Visibility, a.Version, t.s.d.timeArg(a.CreatedAt), t.s.d.timeArg(a.IssuedAt), a.IssuerID, nullable(a.Supersedes), false)
	return t.s.mapErr(err, "attachment")
}

// judgeAttachment checks a document against what refuses it whatever room the tenant's quota has:
// the document it supersedes, and the heads limit of its (body, kind, origin). The quota itself is
// InsertAttachment's.
func (t *Tx) judgeAttachment(ctx context.Context, a *Attachment) error {
	if a.Supersedes != "" {
		prev, err := scanAttachment(t.queryRow(ctx, "SELECT "+attachmentCols+" FROM attachments WHERE tenant_id = ? AND issuer_id = ?",
			a.TenantID, a.Supersedes).Scan)
		switch err = notFound(err, "attachment"); {
		case err != nil:
			return fmt.Errorf("%w: the document it supersedes: %w", ErrInvalid, err)
		case prev.BodyHash != a.BodyHash || prev.Kind != a.Kind || prev.Origin != a.Origin:
			return fmt.Errorf("%w: a document supersedes one of the same body, kind and origin", ErrInvalid)
		}
		var later int
		if err := t.queryRow(ctx, "SELECT COUNT(*) FROM attachments WHERE tenant_id = ? AND supersedes = ?", a.TenantID, a.Supersedes).Scan(&later); err != nil {
			return err
		}
		if later > 0 {
			return fmt.Errorf("%w: the document it supersedes is superseded already", ErrInvalid)
		}
		return nil
	}
	// a new chain: count the heads of (body, kind, origin)
	var heads int
	if err := t.queryRow(ctx, `SELECT COUNT(*) FROM attachments a WHERE a.tenant_id = ? AND a.body_hash = ? AND a.kind = ? AND a.origin = ?
AND NOT EXISTS (SELECT 1 FROM attachments n WHERE n.tenant_id = a.tenant_id AND n.supersedes = a.issuer_id)`,
		a.TenantID, a.BodyHash, a.Kind, a.Origin).Scan(&heads); err != nil {
		return err
	}
	if heads >= MaxAttachmentHeads {
		return fmt.Errorf("%w: at most %d documents of a kind per body and origin: supersede one", ErrInvalid, MaxAttachmentHeads)
	}
	return nil
}

// GetAttachment reads a tenant's document.
func (s *Store) GetAttachment(ctx context.Context, tenantID, id string) (Attachment, error) {
	a, err := scanAttachment(s.db.QueryRowContext(ctx, s.d.rebind("SELECT "+attachmentCols+" FROM attachments WHERE tenant_id = ? AND id = ?"),
		tenantID, id).Scan)
	return a, notFound(err, "attachment")
}

// GetAttachment reads a tenant's document in a transaction.
func (t *Tx) GetAttachment(ctx context.Context, tenantID, id string) (Attachment, error) {
	a, err := scanAttachment(t.queryRow(ctx, "SELECT "+attachmentCols+" FROM attachments WHERE tenant_id = ? AND id = ?", tenantID, id).Scan)
	return a, notFound(err, "attachment")
}

// ExtensionAttachments lists the documents of the bodies the tenant holds under a
// package (type, name), by body hash, kind and creation.
func (s *Store) ExtensionAttachments(ctx context.Context, tenantID, packageType, name string) ([]Attachment, error) {
	return s.listAttachments(ctx, `SELECT `+prefixed("a.", attachmentCols)+` FROM attachments a WHERE a.tenant_id = ?
AND EXISTS (SELECT 1 FROM builds b WHERE b.tenant_id = a.tenant_id AND b.package_type = ? AND b.name = ? AND b.body_hash = a.body_hash)
ORDER BY a.body_hash, a.kind, a.created_at, a.id`, tenantID, packageType, name)
}

// ExtensionAttachmentsOf is ExtensionAttachments narrowed to the bodies of the package's builds of
// one source (its id; "": any) and one package version ("": any): the documents about a version
// that waits for a decision (spec 0045).
func (s *Store) ExtensionAttachmentsOf(ctx context.Context, tenantID, packageType, name, source, version string) ([]Attachment, error) {
	cond, args := "", []any{tenantID, packageType, name}
	if source != "" {
		cond, args = cond+" AND b.source = ?", append(args, source)
	}
	if version != "" {
		cond, args = cond+" AND b.package_version = ?", append(args, version)
	}
	return s.listAttachments(ctx, `SELECT `+prefixed("a.", attachmentCols)+` FROM attachments a WHERE a.tenant_id = ?
AND EXISTS (SELECT 1 FROM builds b WHERE b.tenant_id = a.tenant_id AND b.package_type = ? AND b.name = ? AND b.body_hash = a.body_hash`+cond+`)
ORDER BY a.body_hash, a.kind, a.created_at, a.id`, args...)
}

// BodyAttachments lists the documents of one body in the tenant.
func (s *Store) BodyAttachments(ctx context.Context, tenantID, bodyHash string) ([]Attachment, error) {
	return s.listAttachments(ctx, "SELECT "+attachmentCols+" FROM attachments WHERE tenant_id = ? AND body_hash = ? ORDER BY kind, created_at, id",
		tenantID, bodyHash)
}

func (s *Store) listAttachments(ctx context.Context, q string, args ...any) ([]Attachment, error) {
	var out []Attachment
	err := s.eachRow(ctx, q, args, func(sc func(...any) error) error {
		a, err := scanAttachment(sc)
		if err != nil {
			return err
		}
		out = append(out, a)
		return nil
	})
	return out, err
}

func prefixed(p, cols string) string {
	fs := strings.Split(cols, ",")
	for i, f := range fs {
		fs[i] = p + strings.TrimSpace(f)
	}
	return strings.Join(fs, ", ")
}

// SetAttachmentVisibility changes a document's visibility (compare-and-set on its version; expected
// 0 takes the record's).
func (t *Tx) SetAttachmentVisibility(ctx context.Context, a *Attachment, visibility string, expected int64) error {
	if visibility != VisibleAdministrators && visibility != VisibleReaders {
		return fmt.Errorf("%w: visibility %q", ErrInvalid, visibility)
	}
	if expected == 0 {
		expected = a.Version
	}
	return t.cas(ctx, "UPDATE attachments SET visibility = ?, version = version + 1 WHERE id = ? AND version = ?",
		[]any{visibility, a.ID, expected}, func() { a.Visibility, a.Version = visibility, expected+1 })
}

// RemoveAttachment removes a document; its object is the caller's to delete.
func (t *Tx) RemoveAttachment(ctx context.Context, a Attachment) error {
	// its successor takes over what it superseded: the chain stays one chain, and an older version
	// never becomes a head again (spec 0011)
	if _, err := t.exec(ctx, "UPDATE attachments SET supersedes = ? WHERE tenant_id = ? AND supersedes = ?",
		nullable(a.Supersedes), a.TenantID, a.IssuerID); err != nil {
		return err
	}
	return t.cas(ctx, "DELETE FROM attachments WHERE id = ?", []any{a.ID}, func() {})
}

// SupersededBefore lists up to limit documents of a domain's tenants superseded before a time (spec
// 0011: superseded versions older than a year are collected).
func (s *Store) SupersededBefore(ctx context.Context, domain string, before time.Time, limit int) ([]Attachment, error) {
	return s.listAttachments(ctx, `SELECT `+prefixed("a.", attachmentCols)+` FROM attachments a JOIN tenants t ON t.id = a.tenant_id
WHERE t.storage_domain = ? AND EXISTS (SELECT 1 FROM attachments n WHERE n.tenant_id = a.tenant_id
AND n.supersedes = a.issuer_id AND n.created_at < ?) ORDER BY a.id`+s.limit(limit),
		domain, s.d.timeArg(before))
}

// RemoveSuperseded removes a document the collector found superseded before a time, if it still is.
func (s *Store) RemoveSuperseded(ctx context.Context, a Attachment, before time.Time) (bool, error) {
	var ok bool
	err := s.tx(ctx, []string{"kista/attachments/" + a.TenantID}, func(t *Tx) error {
		ok = false
		var n int
		if err := t.queryRow(ctx, `SELECT COUNT(*) FROM attachments WHERE tenant_id = ? AND supersedes = ? AND created_at < ?`,
			a.TenantID, a.IssuerID, t.s.d.timeArg(before)).Scan(&n); err != nil || n == 0 {
			return err
		}
		cur, err := t.GetAttachment(ctx, a.TenantID, a.ID)
		if errors.Is(err, ErrNotFound) {
			return nil // removed meanwhile
		}
		if err != nil {
			return err
		}
		if err := t.RemoveAttachment(ctx, cur); err != nil {
			return err
		}
		ok = true
		return nil
	})
	return ok, err
}

// AttachmentsOfGoneBodies lists up to limit documents of a domain's tenants whose body the tenant no
// longer holds (no Build) and has not blocked (spec 0011: they go with the last Build, but stay with
// a block).
func (s *Store) AttachmentsOfGoneBodies(ctx context.Context, domain string, limit int) ([]Attachment, error) {
	return s.listAttachments(ctx, `SELECT `+prefixed("a.", attachmentCols)+` FROM attachments a JOIN tenants t ON t.id = a.tenant_id
WHERE t.storage_domain = ? AND NOT EXISTS (SELECT 1 FROM builds b WHERE b.tenant_id = a.tenant_id AND b.body_hash = a.body_hash)
AND NOT EXISTS (SELECT 1 FROM blocks k WHERE k.tenant_id = a.tenant_id AND k.body_hash = a.body_hash) ORDER BY a.id`+s.limit(limit), domain)
}

// DeleteAttachmentRecord deletes a record the collector found orphaned, if its body is still gone.
func (s *Store) DeleteAttachmentRecord(ctx context.Context, a Attachment) (bool, error) {
	var ok bool
	err := s.tx(ctx, nil, func(t *Tx) error {
		res, err := t.exec(ctx, `DELETE FROM attachments WHERE id = ? AND NOT EXISTS (SELECT 1 FROM builds b WHERE b.tenant_id = ? AND b.body_hash = ?)
AND NOT EXISTS (SELECT 1 FROM blocks k WHERE k.tenant_id = ? AND k.body_hash = ?)`, a.ID, a.TenantID, a.BodyHash, a.TenantID, a.BodyHash)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		ok = n > 0
		return err
	})
	return ok, err
}

// AttachmentRecordsExist answers which of ids have a record (an object is never collected while its
// record exists).
func (s *Store) AttachmentRecordsExist(ctx context.Context, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	q := "SELECT id FROM attachments WHERE id IN (" + marks(len(ids)) + ")"
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	err := s.eachRow(ctx, q, args, func(sc func(...any) error) error {
		var id string
		if err := sc(&id); err != nil {
			return err
		}
		out[id] = true
		return nil
	})
	return out, err
}
