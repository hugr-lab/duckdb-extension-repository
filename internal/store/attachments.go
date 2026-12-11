package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
)

// Documents (spec 0011; spec 0053 phase 5b-2): a document is about a body of a catalogue entry,
// (source, package type, name, body hash), and names no tenant. Its writer (WrittenBy) is its source
// (a tenant's principals or keys writing its own source's, never a report) or the server (a server
// administrator or the OS, any source, any kind). A supersession stays within (source, type, name,
// body, kind, writer); a document's visibility is its writer's to set, and a server
// administrator's. A tenant sees a document by three rules (Documents): it is the document's source;
// a server administrator made the entry's documents visible to it (tenant_documents: the server's
// documents, and the source's own readers heads); or an upstream source wrote it (an index brings
// those, spec 0053 phase 6b). A document goes with the last build of its (source, type, name, body);
// a tombstone keeps the server's (a revived build shows them again).

// Attachment kinds, writers and visibilities.
const (
	KindSBOM            = "sbom"
	KindVulnerabilities = "vulnerabilities"
	KindReview          = "review"
	KindProvenance      = "provenance"
	KindNotes           = "notes"
	KindReport          = "report" // spec 0045: the server's alone (spec 0053 phase 5b-2)

	// WriterSource is a document its source wrote (a tenant's own source: its administrators or its
	// keys); WriterServer one a server administrator wrote, about any source's body.
	WriterSource = "source"
	WriterServer = "server"

	VisibleAdministrators = "administrators"
	VisibleReaders        = "readers"
)

// Limits on documents (spec 0011): ceilings the configuration sets (SetCeilings).
var (
	MaxAttachmentHeads   = 20     // per (source, type, name, body, kind, writer): chain heads only
	MaxSourceAttachments = 100000 // per writing source (spec 0053 phase 5b-2, P15: the server's are its operator's)
)

// AttachmentLock is a source's documents' lock (spec 0053 phase 5b-2): its ceiling and its chains are
// counted under it, whoever writes.
func AttachmentLock(source string) string { return "kista/attachments/" + source }

// Attachment is a document's record. Its content is the object attachments/<ID> in the storage
// domain, checked against ContentHash on every read.
type Attachment struct {
	ID, Source, PackageType, Name, BodyHash, Kind, MediaType, Title string
	Size                                                            int64
	ContentHash                                                     string // hex sha256 of the content
	Summary                                                         string // json, computed at intake
	WrittenBy, AttachedBy, Visibility                               string
	Version                                                         int64
	CreatedAt                                                       time.Time
	Supersedes                                                      string // the id of the version it supersedes
	// BuildPurged says no live build holds the document's body any more, only a purged build's
	// tombstone (Documents' server view: the server's documents stay with it)
	BuildPurged bool
}

// Of says whether a document is about a build of the entry (package type, name) of a source.
func (a Attachment) Of(source, packageType, name string) bool {
	return a.Source == source && a.PackageType == packageType && a.Name == name
}

const attachmentCols = `id, source, package_type, name, body_hash, kind, media_type, title, size, content_hash, summary, written_by,
attached_by, visibility, version, created_at, supersedes`

func scanAttachment(scan func(...any) error) (Attachment, error) {
	var a Attachment
	var sup sql.NullString
	err := scan(&a.ID, &a.Source, &a.PackageType, &a.Name, &a.BodyHash, &a.Kind, &a.MediaType, &a.Title, &a.Size, &a.ContentHash, &a.Summary,
		&a.WrittenBy, &a.AttachedBy, &a.Visibility, &a.Version, scanTime{&a.CreatedAt}, &sup)
	a.Supersedes = sup.String
	return a, err
}

// liveBuildOf is the condition that a build of the document's (source, type, name, body) is left (a
// tombstone is not, spec 0053 phase 5b-1).
const liveBuildOf = `EXISTS (SELECT 1 FROM builds b WHERE b.source = a.source AND b.package_type = a.package_type AND b.name = a.name
	AND b.body_hash = a.body_hash AND b.purged_at IS NULL`

// TouchBuild reports whether a source holds a build of a package (type, name) with the body, not a
// tombstone, and refreshes its used_at in the transaction (spec 0016's intake rule: the collector
// cannot remove it meanwhile).
func (t *Tx) TouchBuild(ctx context.Context, source, packageType, name, bodyHash string) (bool, error) {
	res, err := t.exec(ctx, "UPDATE builds SET used_at = ? WHERE source = ? AND package_type = ? AND name = ? AND body_hash = ? AND purged_at IS NULL",
		t.s.d.timeArg(t.Now()), source, packageType, name, bodyHash)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PublishedBy reports whether an actor's publication brought the body under a package (type, name)
// of a source: a build it published into the catalogue (spec 0053 phase 4d: the one publication
// route; phase 5a-3: every key of a tenant is one actor, publisher:<tenant>).
func (t *Tx) PublishedBy(ctx context.Context, source, packageType, name, bodyHash, actor string) (bool, error) {
	var n int
	err := t.queryRow(ctx, `SELECT COUNT(*) FROM builds WHERE source = ? AND package_type = ? AND name = ? AND body_hash = ? AND purged_at IS NULL
AND origin = ? AND created_by = ?`, source, packageType, name, bodyHash, OriginPublication, actor).Scan(&n)
	return n > 0, err
}

// sameChain is the condition that a row n is of the document a's (source, type, name, body).
const sameChain = "n.source = a.source AND n.package_type = a.package_type AND n.name = a.name AND n.body_hash = a.body_hash"

// InsertAttachment adds a document's record (its object is already stored). The caller holds the
// source's attachment lock (AttachmentLock): the limits are counted here.
func (t *Tx) InsertAttachment(ctx context.Context, a *Attachment) error {
	if a.WrittenBy != WriterSource && a.WrittenBy != WriterServer {
		return fmt.Errorf("%w: written_by %q", ErrInvalid, a.WrittenBy)
	}
	if a.Supersedes != "" {
		prev, err := t.GetAttachment(ctx, a.Supersedes)
		switch {
		case err != nil:
			return fmt.Errorf("%w: the document it supersedes: %w", ErrInvalid, err)
		case !prev.Of(a.Source, a.PackageType, a.Name) || prev.BodyHash != a.BodyHash || prev.Kind != a.Kind || prev.WrittenBy != a.WrittenBy:
			return fmt.Errorf("%w: a document supersedes one of the same entry, body, kind and writer", ErrInvalid)
		}
		var later int
		if err := t.queryRow(ctx, "SELECT COUNT(*) FROM attachments WHERE source = ? AND package_type = ? AND name = ? AND body_hash = ? AND supersedes = ?",
			a.Source, a.PackageType, a.Name, a.BodyHash, a.Supersedes).Scan(&later); err != nil {
			return err
		}
		if later > 0 {
			return fmt.Errorf("%w: the document it supersedes is superseded already", ErrInvalid)
		}
	} else {
		// a new chain: count the heads of (source, type, name, body, kind, writer)
		var heads int
		if err := t.queryRow(ctx, `SELECT COUNT(*) FROM attachments a WHERE a.source = ? AND a.package_type = ? AND a.name = ? AND a.body_hash = ?
AND a.kind = ? AND a.written_by = ? AND NOT EXISTS (SELECT 1 FROM attachments n WHERE `+sameChain+` AND n.supersedes = a.id)`,
			a.Source, a.PackageType, a.Name, a.BodyHash, a.Kind, a.WrittenBy).Scan(&heads); err != nil {
			return err
		}
		if heads >= MaxAttachmentHeads {
			return fmt.Errorf("%w: at most %d documents of a kind per body and writer: supersede one", ErrInvalid, MaxAttachmentHeads)
		}
	}
	if a.WrittenBy == WriterSource { // P15: the ceiling counts per writing source; the server's are its operator's
		var total int
		if err := t.queryRow(ctx, "SELECT COUNT(*) FROM attachments WHERE source = ? AND written_by = ?", a.Source, WriterSource).Scan(&total); err != nil {
			return err
		}
		if total >= MaxSourceAttachments {
			return fmt.Errorf("%w: a source holds at most %d documents of its own", ErrInvalid, MaxSourceAttachments)
		}
	}
	if a.ID == "" {
		a.ID = NewID()
	}
	a.CreatedAt, a.Version = t.Now(), 1
	_, err := t.exec(ctx, `INSERT INTO attachments (`+attachmentCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Source, a.PackageType, a.Name, a.BodyHash, a.Kind, a.MediaType, a.Title, a.Size, a.ContentHash, a.Summary, a.WrittenBy,
		a.AttachedBy, a.Visibility, a.Version, t.s.d.timeArg(a.CreatedAt), nullable(a.Supersedes))
	return t.s.mapErr(err, "attachment")
}

// GetAttachment reads a document.
func (s *Store) GetAttachment(ctx context.Context, id string) (Attachment, error) {
	a, err := scanAttachment(s.db.QueryRowContext(ctx, s.d.rebind("SELECT "+attachmentCols+" FROM attachments WHERE id = ?"), id).Scan)
	return a, notFound(err, "attachment")
}

// GetAttachment reads a document in a transaction.
func (t *Tx) GetAttachment(ctx context.Context, id string) (Attachment, error) {
	a, err := scanAttachment(t.queryRow(ctx, "SELECT "+attachmentCols+" FROM attachments WHERE id = ?", id).Scan)
	return a, notFound(err, "attachment")
}

// DocumentFilter selects the documents of an entry's bodies (spec 0053 phase 5b-2).
type DocumentFilter struct {
	PackageType, Name string
	Source            string // one source's (the stored form; "": any)
	Version           string // the bodies of one package version's builds ("": any; spec 0045)
	// Tenant is the reading tenant's id: the documents it sees by the three rules; "" reads every
	// document (the server's view)
	Tenant string
}

// Documents lists the documents of a package's (type, name) bodies that a build of their source
// still holds (not a tombstone), by body hash, kind and creation: those the filter's tenant sees by
// the three rules (spec 0053 phase 5b-2), or every one for the server. By a visibility row a tenant
// sees the server's documents and the source's own readers heads only (never an older version in a
// head's place, nor one the source keeps to its administrators).
func (s *Store) Documents(ctx context.Context, f DocumentFilter) ([]Attachment, error) {
	cond, args := "", []any{f.PackageType, f.Name}
	if f.Source != "" {
		cond, args = cond+" AND a.source = ?", append(args, f.Source)
	}
	held := liveBuildOf
	if f.Tenant == "" {
		// the server's view: a purged build's tombstone keeps the server's documents, listed (and so
		// read and removed) as on a purged build
		held = strings.Replace(liveBuildOf, "AND b.purged_at IS NULL", "AND (b.purged_at IS NULL OR a.written_by = 'server')", 1)
	}
	cond += " AND " + held
	if f.Version != "" {
		cond, args = cond+" AND b.package_version = ?", append(args, f.Version)
	}
	cond += ")"
	if f.Tenant != "" {
		cond += ` AND (a.source = ? OR a.written_by = ? AND a.source LIKE 'upstream:%'
	OR EXISTS (SELECT 1 FROM tenant_documents d WHERE d.tenant_id = ? AND d.package_type = a.package_type AND d.source = a.source AND d.name = a.name)
		AND (a.written_by = ? OR a.visibility = ? AND NOT EXISTS (SELECT 1 FROM attachments n WHERE ` + sameChain + ` AND n.supersedes = a.id)))`
		args = append(args, TenantSource(f.Tenant), WriterSource, f.Tenant, WriterServer, VisibleReaders)
	}
	var out []Attachment
	err := s.eachRow(ctx, `SELECT `+prefixed("a.", attachmentCols)+`, CASE WHEN `+liveBuildOf+`) THEN 0 ELSE 1 END
FROM attachments a WHERE a.package_type = ? AND a.name = ?`+cond+`
ORDER BY a.body_hash, a.kind, a.created_at, a.id`, args, func(sc func(...any) error) error {
		var purged int
		a, err := scanAttachment(func(dest ...any) error { return sc(append(dest, &purged)...) })
		if err != nil {
			return err
		}
		a.BuildPurged = purged == 1
		out = append(out, a)
		return nil
	})
	return out, err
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
	if err := t.cas(ctx, "DELETE FROM attachments WHERE id = ?", []any{a.ID}, func() {}); err != nil {
		return err
	}
	// its successor takes over what it superseded: the chain stays one chain, and an older version
	// never becomes a head again (spec 0011); after the delete, so a document has one successor at
	// every moment (ux_attachments_supersedes)
	_, err := t.exec(ctx, "UPDATE attachments SET supersedes = ? WHERE source = ? AND package_type = ? AND name = ? AND body_hash = ? AND supersedes = ?",
		nullable(a.Supersedes), a.Source, a.PackageType, a.Name, a.BodyHash, a.ID)
	return err
}

// SupersededBefore lists up to limit documents superseded before a time (spec 0011: superseded
// versions older than a year are collected).
func (s *Store) SupersededBefore(ctx context.Context, before time.Time, limit int) ([]Attachment, error) {
	return s.listAttachments(ctx, `SELECT `+prefixed("a.", attachmentCols)+` FROM attachments a
WHERE EXISTS (SELECT 1 FROM attachments n WHERE `+sameChain+` AND n.supersedes = a.id AND n.created_at < ?) ORDER BY a.id`+s.limit(limit),
		s.d.timeArg(before))
}

// RemoveSuperseded removes a document the collector found superseded before a time, if it still is.
func (s *Store) RemoveSuperseded(ctx context.Context, a Attachment, before time.Time) (bool, error) {
	var ok bool
	err := s.tx(ctx, []string{AttachmentLock(a.Source)}, func(t *Tx) error {
		ok = false
		var n int
		if err := t.queryRow(ctx, `SELECT COUNT(*) FROM attachments WHERE source = ? AND package_type = ? AND name = ? AND body_hash = ?
AND supersedes = ? AND created_at < ?`, a.Source, a.PackageType, a.Name, a.BodyHash, a.ID, t.s.d.timeArg(before)).Scan(&n); err != nil || n == 0 {
			return err
		}
		cur, err := t.GetAttachment(ctx, a.ID)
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

// keeps is the condition that a build b keeps a document written by writer (?): a live build, or for
// the server's document a tombstone too (spec 0053 phase 5b-2: the report outlives a purge, and a
// revived build shows it again).
const keeps = "(b.purged_at IS NULL OR ? = 'server')"

// AttachmentsOfGoneBodies lists up to limit documents no build of their (source, type, name, body)
// keeps any more (spec 0053 phase 5b-2: a document goes with the last build of its body, a blocked
// one's too; a tombstone keeps the server's).
func (s *Store) AttachmentsOfGoneBodies(ctx context.Context, limit int) ([]Attachment, error) {
	return s.listAttachments(ctx, `SELECT `+prefixed("a.", attachmentCols)+` FROM attachments a WHERE NOT EXISTS (SELECT 1 FROM builds b
	WHERE b.source = a.source AND b.package_type = a.package_type AND b.name = a.name AND b.body_hash = a.body_hash
	AND (b.purged_at IS NULL OR a.written_by = 'server')) ORDER BY a.id`+s.limit(limit))
}

// DeleteAttachmentRecord deletes a record the collector found orphaned, if its body is still gone; a
// server's document's removal is told at the server (attachment.remove by system:gc), its source by
// the form that reaches it (SourceLabel; spec 0053 phase 5c-1).
func (s *Store) DeleteAttachmentRecord(ctx context.Context, a Attachment) (bool, error) {
	var ok bool
	err := s.tx(ctx, nil, func(t *Tx) error {
		res, err := t.exec(ctx, `DELETE FROM attachments WHERE id = ? AND NOT EXISTS (SELECT 1 FROM builds b WHERE b.source = ? AND b.package_type = ?
	AND b.name = ? AND b.body_hash = ? AND `+keeps+`)`, a.ID, a.Source, a.PackageType, a.Name, a.BodyHash, a.WrittenBy)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if ok = n > 0; err != nil || !ok || a.WrittenBy != WriterServer {
			return err
		}
		label, err := t.SourceLabel(ctx, a.Source)
		if err != nil {
			return err
		}
		f := map[string]any{"source": label, "body_hash": a.BodyHash, "kind": a.Kind, "written_by": a.WrittenBy, "size": a.Size}
		if a.PackageType != pkgtype.Default {
			f["package_type"] = a.PackageType
		}
		return t.Event(ctx, "", "system:gc", "attachment.remove", "ext:"+a.Name+"/attachment:"+a.ID, f)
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

// --- a tenant's visibility of documents (spec 0053 phase 5b-2) ---

// TenantDocuments is a row of tenant_documents: the tenant sees the documents of an entry (package
// type, source, name), a server administrator's to write. A source's removal keeps it, bound to the
// source's id; the tenant's deletion reaps it.
type TenantDocuments struct {
	TenantID, PackageType, Source, Name, SetBy string
	SetAt                                      time.Time
}

const tenantDocumentsCols = "tenant_id, package_type, source, name, set_by, set_at"

func scanTenantDocuments(scan func(...any) error) (TenantDocuments, error) {
	var d TenantDocuments
	err := scan(&d.TenantID, &d.PackageType, &d.Source, &d.Name, &d.SetBy, scanTime{&d.SetAt})
	return d, err
}

// SetTenantDocuments writes a tenant's row of an entry; it reports whether the row is new (an
// existing one is answered as stored, unchanged).
func (t *Tx) SetTenantDocuments(ctx context.Context, d *TenantDocuments) (bool, error) {
	if !ValidSource(d.Source) {
		return false, fmt.Errorf("%w: source %q", ErrInvalid, d.Source)
	}
	cur, err := scanTenantDocuments(t.queryRow(ctx, "SELECT "+tenantDocumentsCols+" FROM tenant_documents WHERE tenant_id = ? AND package_type = ? AND source = ? AND name = ?",
		d.TenantID, d.PackageType, d.Source, d.Name).Scan)
	if err == nil {
		*d = cur
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	d.SetAt = t.Now()
	_, err = t.exec(ctx, "INSERT INTO tenant_documents ("+tenantDocumentsCols+") VALUES (?, ?, ?, ?, ?, ?)",
		d.TenantID, d.PackageType, d.Source, d.Name, d.SetBy, t.s.d.timeArg(d.SetAt))
	return err == nil, t.s.mapErr(err, "visibility of "+d.Name)
}

// ClearTenantDocuments deletes a tenant's row of an entry; ErrNotFound when it has none.
func (t *Tx) ClearTenantDocuments(ctx context.Context, tenantID, packageType, source, name string) error {
	res, err := t.exec(ctx, "DELETE FROM tenant_documents WHERE tenant_id = ? AND package_type = ? AND source = ? AND name = ?",
		tenantID, packageType, source, name)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = fmt.Errorf("%w: no visibility of %s's documents", ErrNotFound, name)
		}
		return err
	}
	return nil
}

// TenantDocumentsOf reads a tenant's row of an entry (spec 0053 phase 5c-9, P43); ErrNotFound when
// it has none.
func (s *Store) TenantDocumentsOf(ctx context.Context, tenantID, packageType, source, name string) (TenantDocuments, error) {
	d, err := scanTenantDocuments(s.queryRow(ctx, "SELECT "+tenantDocumentsCols+" FROM tenant_documents WHERE tenant_id = ? AND package_type = ? AND source = ? AND name = ?",
		tenantID, packageType, source, name).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return TenantDocuments{}, fmt.Errorf("%w: no visibility of %s's documents", ErrNotFound, name)
	}
	return d, err
}

// TenantDocumentsAfter is a position in a tenant's rows: the last (package type, source, name) read.
type TenantDocumentsAfter struct{ PackageType, Source, Name string }

// ListTenantDocuments lists a tenant's rows by package type, source and name, after a position (its
// zero value: from the start), at most limit (0: every one).
func (s *Store) ListTenantDocuments(ctx context.Context, tenantID string, after TenantDocumentsAfter, limit int) ([]TenantDocuments, error) {
	q, args := "SELECT "+tenantDocumentsCols+" FROM tenant_documents WHERE tenant_id = ?", []any{tenantID}
	if after != (TenantDocumentsAfter{}) {
		q += " AND (package_type > ? OR package_type = ? AND (source > ? OR source = ? AND name > ?))"
		args = append(args, after.PackageType, after.PackageType, after.Source, after.Source, after.Name)
	}
	q += " ORDER BY package_type, source, name"
	if limit > 0 {
		q += s.limit(limit)
	}
	var out []TenantDocuments
	err := s.eachRow(ctx, q, args, func(sc func(...any) error) error {
		d, err := scanTenantDocuments(sc)
		if err != nil {
			return err
		}
		out = append(out, d)
		return nil
	})
	return out, err
}
