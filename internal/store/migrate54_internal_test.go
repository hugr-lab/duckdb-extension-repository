package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Migration 0054 (spec 0046) rebuilds SQLite's attachments to drop its kind's CHECK: the rows, the
// issuer's uniqueness and the body index survive, and a kind this binary does not know, refused by
// the schema before, is stored after.
func TestMigration54KeepsAttachments(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "k.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ms, err := loadMigrations(s.d.Name)
	if err != nil {
		t.Fatal(err)
	}
	upTo := func(n int) {
		t.Helper()
		for {
			next, err := s.migrateOne(ctx, ms[:n])
			if err != nil {
				t.Fatal(err)
			}
			if !next {
				return
			}
		}
	}
	upTo(53)
	tn := Tenant{Name: "acme"}
	body := strings.Repeat("a", 64)
	doc := Attachment{BodyHash: body, Kind: KindReview, MediaType: "application/vnd.kista.review.v1+json", Title: "R", Size: 7,
		ContentHash: strings.Repeat("0", 64), Summary: `{"verdict":"approved"}`, Origin: AttachedByTenant, AttachedBy: "os:1:t",
		Visibility: VisibleReaders}
	report := doc
	report.Kind = "report"
	// the rows as schema 53 has them (no narrowed)
	insert := func(a *Attachment) error {
		a.ID = NewID()
		_, err := s.db.ExecContext(ctx, `INSERT INTO attachments (id, tenant_id, body_hash, kind, media_type, title, size, content_hash, summary,
origin, attached_by, visibility, feedable, version, created_at, issuer, issuer_id, issued_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 1, '2026-11-01T00:00:00.000000Z', '', ?, '2026-11-01T00:00:00.000000Z')`,
			a.ID, a.TenantID, a.BodyHash, a.Kind, a.MediaType, a.Title, a.Size, a.ContentHash, a.Summary, a.Origin, a.AttachedBy, a.Visibility, a.ID)
		return err
	}
	// as the schema at that level has it (spec 0053 phase 5a-4: a tenant's source row from 0069)
	tn.ID = NewID()
	if _, err := s.db.ExecContext(ctx, "INSERT INTO tenants (id, name, display_name, state, created_at, version) VALUES (?, ?, '', 'active', ?, 1)",
		tn.ID, tn.Name, s.d.timeArg(time.Now())); err != nil {
		t.Fatal(err)
	}
	doc.TenantID, report.TenantID = tn.ID, tn.ID
	if err := insert(&doc); err != nil {
		t.Fatal(err)
	}
	if err := insert(&report); err == nil {
		t.Fatal("schema 53 stored an attachment of a sixth kind")
	}
	report.ID = ""

	upTo(54)
	if cur, minReader, err := s.schemaState(ctx, s.db); err != nil || cur != 54 || minReader != 53 {
		t.Fatalf("after 0054: schema %d, min_reader %d, %v", cur, minReader, err)
	}
	upTo(len(ms)) // the rest, for this binary's reads and writes below
	after, err := s.GetAttachment(ctx, tn.ID, doc.ID)
	if err != nil || after.Kind != doc.Kind || after.Title != "R" || after.Size != 7 || after.Summary != doc.Summary ||
		after.Visibility != VisibleReaders || after.Version != 1 || after.CreatedAt.IsZero() || after.Origin != AttachedByTenant {
		t.Fatalf("the row after the rebuild: %+v %v", after, err)
	}
	var own int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM attachments WHERE id = ? AND issuer_id = id", doc.ID).Scan(&own); err != nil || own != 1 {
		t.Fatalf("the rebuild keeps the document's issuer id its own: %d %v", own, err)
	}
	// the kind is the code's to validate now; the issuer's uniqueness and the index are kept
	if err := s.InTx(ctx, "", func(tx *Tx) error { return tx.InsertAttachment(ctx, &report) }); err != nil {
		t.Fatalf("an attachment of a sixth kind: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO attachments (id, tenant_id, body_hash, kind, media_type, title, size, content_hash, summary,
origin, attached_by, visibility, feedable, version, created_at, issuer, issuer_id, issued_at)
SELECT ?, tenant_id, body_hash, kind, media_type, title, size, content_hash, summary, origin, attached_by, visibility, feedable, version,
created_at, issuer, issuer_id, issued_at FROM attachments WHERE id = ?`, NewID(), doc.ID); err == nil {
		t.Fatal("an issuer's document twice")
	}
	var idx int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'ix_attachments_body' AND tbl_name = 'attachments'").
		Scan(&idx); err != nil || idx != 1 {
		t.Fatalf("the body index: %d %v", idx, err)
	}
	for _, bad := range []string{"origin", "visibility"} { // the other checks stand
		if _, err := s.db.ExecContext(ctx, "UPDATE attachments SET "+bad+" = 'nope' WHERE id = ?", doc.ID); err == nil {
			t.Fatalf("the check on %s went with the kind's", bad)
		}
	}
}
