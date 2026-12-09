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
// the schema before, is stored after. Pinned at level 70: 0071 makes the table again (spec 0053
// phase 5b-2).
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
	tenantID := NewID()
	body := strings.Repeat("a", 64)
	// the rows as schema 53 has them (no narrowed), with raw SQL: migration 0071 (spec 0053 phase 5b-2)
	// makes attachments again, so this test stops at 70
	insert := func(id, kind string) error {
		_, err := s.db.ExecContext(ctx, `INSERT INTO attachments (id, tenant_id, body_hash, kind, media_type, title, size, content_hash, summary,
origin, attached_by, visibility, feedable, version, created_at, issuer, issuer_id, issued_at)
VALUES (?, ?, ?, ?, 'application/vnd.kista.review.v1+json', 'R', 7, ?, '{"verdict":"approved"}', 'tenant', 'os:1:t', 'readers', 0, 1,
'2026-11-01T00:00:00.000000Z', '', ?, '2026-11-01T00:00:00.000000Z')`, id, tenantID, body, kind, strings.Repeat("0", 64), id)
		return err
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO tenants (id, name, display_name, state, created_at, version) VALUES (?, 'acme', '', 'active', ?, 1)",
		tenantID, s.d.timeArg(time.Now())); err != nil {
		t.Fatal(err)
	}
	docID := NewID()
	if err := insert(docID, KindReview); err != nil {
		t.Fatal(err)
	}
	if err := insert(NewID(), "report"); err == nil {
		t.Fatal("schema 53 stored an attachment of a sixth kind")
	}

	upTo(54)
	if cur, minReader, err := s.schemaState(ctx, s.db); err != nil || cur != 54 || minReader != 53 {
		t.Fatalf("after 0054: schema %d, min_reader %d, %v", cur, minReader, err)
	}
	upTo(70) // the levels that keep this table
	var kind, title, summary, visibility, origin string
	var size, version int64
	if err := s.db.QueryRowContext(ctx, "SELECT kind, title, size, summary, visibility, version, origin FROM attachments WHERE id = ? AND issuer_id = id",
		docID).Scan(&kind, &title, &size, &summary, &visibility, &version, &origin); err != nil || kind != KindReview || title != "R" || size != 7 ||
		summary != `{"verdict":"approved"}` || visibility != VisibleReaders || version != 1 || origin != "tenant" {
		t.Fatalf("the row after the rebuild: %s %s %d %s %s %d %s %v", kind, title, size, summary, visibility, version, origin, err)
	}
	// the kind is the code's to validate now; the issuer's uniqueness and the index are kept
	if err := insert(NewID(), "report"); err != nil {
		t.Fatalf("an attachment of a sixth kind: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO attachments (id, tenant_id, body_hash, kind, media_type, title, size, content_hash, summary,
origin, attached_by, visibility, feedable, version, created_at, issuer, issuer_id, issued_at)
SELECT ?, tenant_id, body_hash, kind, media_type, title, size, content_hash, summary, origin, attached_by, visibility, feedable, version,
created_at, issuer, issuer_id, issued_at FROM attachments WHERE id = ?`, NewID(), docID); err == nil {
		t.Fatal("an issuer's document twice")
	}
	var idx int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'ix_attachments_body' AND tbl_name = 'attachments'").
		Scan(&idx); err != nil || idx != 1 {
		t.Fatalf("the body index: %d %v", idx, err)
	}
	for _, bad := range []string{"origin", "visibility"} { // the other checks stand
		if _, err := s.db.ExecContext(ctx, "UPDATE attachments SET "+bad+" = 'nope' WHERE id = ?", docID); err == nil {
			t.Fatalf("the check on %s went with the kind's", bad)
		}
	}
}
