package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Attachments (spec 0011): documents about a body in a tenant, its administrators' or a publisher's
// (spec 0053 phase 5a-3: written with one of the tenant's publisher keys, or by a principal holding
// publish).
// A later version's supersedes names the id of the version it supersedes. Until spec 0053's phase 5b
// reworks the table, a document is also written with issuer_id its id, issued_at its creation,
// feedable false and issuer empty (NOT NULL columns without a default); none of them is read.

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

// Attachment is a document's record. Its content is the object attachments/<ID> in the tenant's
// storage domain, checked against ContentHash on every read.
type Attachment struct {
	ID, TenantID, BodyHash, Kind, MediaType, Title string
	Size                                           int64
	ContentHash                                    string // hex sha256 of the content
	Summary                                        string // json, computed at intake
	Origin, AttachedBy, Visibility                 string
	Version                                        int64
	CreatedAt                                      time.Time
	Supersedes                                     string // the id of the version it supersedes
}

const attachmentCols = `id, tenant_id, body_hash, kind, media_type, title, size, content_hash, summary, origin, attached_by,
visibility, version, created_at, supersedes`

func scanAttachment(scan func(...any) error) (Attachment, error) {
	var a Attachment
	var sup sql.NullString
	err := scan(&a.ID, &a.TenantID, &a.BodyHash, &a.Kind, &a.MediaType, &a.Title, &a.Size, &a.ContentHash, &a.Summary, &a.Origin,
		&a.AttachedBy, &a.Visibility, &a.Version, scanTime{&a.CreatedAt}, &sup)
	a.Supersedes = sup.String
	return a, err
}

// TouchBuild reports whether one of the tenant's sources holds a Build of a package (type, name) with
// the body (spec 0053 phase 5a-4: a tenant reads the builds of its sources), and
// refreshes its used_at in the transaction (spec 0016's intake rule: the collector cannot remove it
// meanwhile).
func (t *Tx) TouchBuild(ctx context.Context, tenantID, packageType, name, bodyHash string) (bool, error) {
	res, err := t.exec(ctx, "UPDATE builds SET used_at = ? WHERE source IN "+t.s.d.ofTenant()+" AND package_type = ? AND name = ? AND body_hash = ? AND purged_at IS NULL",
		t.s.d.timeArg(t.Now()), tenantID, packageType, name, bodyHash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PublishedBy reports whether an actor's publication brought the body under a package (type, name)
// in the tenant: a build it published into the catalogue (spec 0053 phase 4d: the one publication
// route), or a release a channel's publication made before; and no other source of the tenant that
// still exists holds the body (phase 4d, review: a publisher documents only a body that is its own
// alone; spec 0053 phase 5a-3: every key of the tenant is one actor, publisher:<tenant>, so it
// documents what any of them published).
func (t *Tx) PublishedBy(ctx context.Context, tenantID, packageType, name, bodyHash, actor string) (bool, error) {
	srcs, err := t.strings(ctx, `SELECT DISTINCT b.source FROM builds b WHERE b.source IN `+t.s.d.ofTenant()+` AND b.package_type = ? AND b.name = ? AND b.body_hash = ?
AND b.purged_at IS NULL AND (b.origin = ? AND b.created_by = ? OR EXISTS (SELECT 1 FROM releases r WHERE r.build_id = b.id AND r.origin = ? AND r.created_by = ?))`,
		tenantID, packageType, name, bodyHash, OriginPublication, actor, OriginPublication, actor)
	if err != nil || len(srcs) == 0 {
		return false, err
	}
	// the body's sources, of any name, that still exist (post-PR review: a removed one's leftovers
	// hold nothing); the publication's own source alone may
	all, err := t.strings(ctx, "SELECT DISTINCT source FROM builds WHERE source IN "+t.s.d.ofTenant()+" AND body_hash = ? AND purged_at IS NULL", tenantID, bodyHash)
	if err != nil {
		return false, err
	}
	var live []string
	for _, o := range all {
		ok, err := t.LiveSource(ctx, tenantID, o)
		if err != nil {
			return false, err
		}
		if ok {
			live = append(live, o)
		}
	}
	return len(live) == 1 && slices.Contains(srcs, live[0]), nil
}

// InsertAttachment adds a document's record (its object is already stored). The caller holds the
// tenant's attachment lock: the limits are counted here.
func (t *Tx) InsertAttachment(ctx context.Context, a *Attachment) error {
	if a.Supersedes != "" {
		prev, err := t.GetAttachment(ctx, a.TenantID, a.Supersedes)
		switch {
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
	} else {
		// a new chain: count the heads of (body, kind, origin)
		var heads int
		if err := t.queryRow(ctx, `SELECT COUNT(*) FROM attachments a WHERE a.tenant_id = ? AND a.body_hash = ? AND a.kind = ? AND a.origin = ?
AND NOT EXISTS (SELECT 1 FROM attachments n WHERE n.tenant_id = a.tenant_id AND n.supersedes = a.id)`,
			a.TenantID, a.BodyHash, a.Kind, a.Origin).Scan(&heads); err != nil {
			return err
		}
		if heads >= MaxAttachmentHeads {
			return fmt.Errorf("%w: at most %d documents of a kind per body and origin: supersede one", ErrInvalid, MaxAttachmentHeads)
		}
	}
	var total int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM attachments WHERE tenant_id = ?", a.TenantID).Scan(&total); err != nil {
		return err
	}
	if total >= MaxTenantAttachments {
		return fmt.Errorf("%w: a tenant holds at most %d attachments", ErrInvalid, MaxTenantAttachments)
	}
	if a.ID == "" {
		a.ID = NewID()
	}
	a.CreatedAt, a.Version = t.Now(), 1
	_, err := t.exec(ctx, `INSERT INTO attachments (`+attachmentCols+`, issued_at, issuer_id, feedable, issuer)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')`,
		a.ID, a.TenantID, a.BodyHash, a.Kind, a.MediaType, a.Title, a.Size, a.ContentHash, a.Summary, a.Origin, a.AttachedBy,
		a.Visibility, a.Version, t.s.d.timeArg(a.CreatedAt), nullable(a.Supersedes), t.s.d.timeArg(a.CreatedAt), a.ID, false)
	return t.s.mapErr(err, "attachment")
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

// ExtensionAttachments lists the documents of the bodies the tenant's sources hold under a package
// (type, name), by body hash, kind and creation.
func (s *Store) ExtensionAttachments(ctx context.Context, tenantID, packageType, name string) ([]Attachment, error) {
	return s.listAttachments(ctx, `SELECT `+prefixed("a.", attachmentCols)+` FROM attachments a WHERE a.tenant_id = ?
AND EXISTS (SELECT 1 FROM builds b WHERE b.source IN `+s.d.sourcesOf("a.tenant_id")+` AND b.package_type = ? AND b.name = ? AND b.body_hash = a.body_hash
	AND b.purged_at IS NULL)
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
AND EXISTS (SELECT 1 FROM builds b WHERE b.source IN `+s.d.sourcesOf("a.tenant_id")+` AND b.package_type = ? AND b.name = ? AND b.body_hash = a.body_hash
	AND b.purged_at IS NULL`+cond+`)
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
		nullable(a.Supersedes), a.TenantID, a.ID); err != nil {
		return err
	}
	return t.cas(ctx, "DELETE FROM attachments WHERE id = ?", []any{a.ID}, func() {})
}

// SupersededBefore lists up to limit documents superseded before a time (spec 0011: superseded
// versions older than a year are collected).
func (s *Store) SupersededBefore(ctx context.Context, before time.Time, limit int) ([]Attachment, error) {
	return s.listAttachments(ctx, `SELECT `+prefixed("a.", attachmentCols)+` FROM attachments a
WHERE EXISTS (SELECT 1 FROM attachments n WHERE n.tenant_id = a.tenant_id
AND n.supersedes = a.id AND n.created_at < ?) ORDER BY a.id`+s.limit(limit),
		s.d.timeArg(before))
}

// RemoveSuperseded removes a document the collector found superseded before a time, if it still is.
func (s *Store) RemoveSuperseded(ctx context.Context, a Attachment, before time.Time) (bool, error) {
	var ok bool
	err := s.tx(ctx, []string{"kista/attachments/" + a.TenantID}, func(t *Tx) error {
		ok = false
		var n int
		if err := t.queryRow(ctx, `SELECT COUNT(*) FROM attachments WHERE tenant_id = ? AND supersedes = ? AND created_at < ?`,
			a.TenantID, a.ID, t.s.d.timeArg(before)).Scan(&n); err != nil || n == 0 {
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

// AttachmentsOfGoneBodies lists up to limit documents whose body their tenant's sources no longer
// hold (no Build) and that it has not blocked (spec 0011: they go with the last Build, but stay with
// a block).
func (s *Store) AttachmentsOfGoneBodies(ctx context.Context, limit int) ([]Attachment, error) {
	return s.listAttachments(ctx, `SELECT `+prefixed("a.", attachmentCols)+` FROM attachments a
WHERE NOT EXISTS (SELECT 1 FROM builds b WHERE b.source IN `+s.d.sourcesOf("a.tenant_id")+` AND b.body_hash = a.body_hash AND b.purged_at IS NULL)
AND NOT EXISTS (SELECT 1 FROM blocks k WHERE k.tenant_id = a.tenant_id AND k.body_hash = a.body_hash) ORDER BY a.id`+s.limit(limit))
}

// DeleteAttachmentRecord deletes a record the collector found orphaned, if its body is still gone.
func (s *Store) DeleteAttachmentRecord(ctx context.Context, a Attachment) (bool, error) {
	var ok bool
	err := s.tx(ctx, nil, func(t *Tx) error {
		res, err := t.exec(ctx, `DELETE FROM attachments WHERE id = ? AND NOT EXISTS (SELECT 1 FROM builds b WHERE b.source IN `+t.s.d.ofTenant()+` AND b.body_hash = ?
	AND b.purged_at IS NULL)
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
