package store_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Documents (spec 0011; spec 0053 phase 5b-2: a source's entry's body, no tenant): records, chains
// and heads per writer, limits, the publisher's check, removal, and what the collector finds once no
// build of the body is left (a blocked one's too); a tombstone keeps the server's documents, and the
// collector's removal of one is told at the server.
func TestAttachments(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		own := store.TenantSource(tn.ID)
		b := cppBuild(tn, "tresor", "1.0", "a")
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) })
		doc := func(kind, writer, supersedes string) store.Attachment {
			return store.Attachment{Source: own, PackageType: pkgtype.DuckDBExtension, Name: "tresor", BodyHash: b.BodyHash, Kind: kind,
				MediaType: "text/markdown", Title: "t", Size: 1, ContentHash: strings.Repeat("0", 64), Summary: `{}`, WrittenBy: writer,
				AttachedBy: "os:1:t", Visibility: store.VisibleAdministrators, Supersedes: supersedes}
		}
		insert := func(a *store.Attachment) error {
			return s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertAttachment(ctx, a) })
		}
		// the body is held by the source under its name only; a touch refreshes used_at
		u := testUpstream(t, s, tn, "repo")
		inTx(t, s, func(tx *store.Tx) error {
			for _, c := range []struct {
				source, name string
				want         bool
			}{{own, "tresor", true}, {own, "other", false}, {store.UpstreamSource(u.ID), "tresor", false}} {
				if held, err := tx.TouchBuild(ctx, c.source, pkgtype.DuckDBExtension, c.name, b.BodyHash); err != nil || held != c.want {
					t.Errorf("%s %s: %v %v", c.source, c.name, held, err)
				}
			}
			return nil
		})

		first := doc(store.KindNotes, store.WriterSource, "")
		if err := insert(&first); err != nil || first.ID == "" || first.Version != 1 {
			t.Fatalf("insert: %+v %v", first, err)
		}
		second := doc(store.KindNotes, store.WriterSource, first.ID)
		if err := insert(&second); err != nil {
			t.Fatal(err)
		}
		otherEntry := doc(store.KindNotes, store.WriterSource, second.ID)
		otherEntry.Name = "acl"
		for name, a := range map[string]store.Attachment{
			"a superseded one again":  doc(store.KindNotes, store.WriterSource, first.ID),
			"another kind":            doc(store.KindSBOM, store.WriterSource, second.ID),
			"another writer":          doc(store.KindNotes, store.WriterServer, second.ID),
			"another entry":           otherEntry,
			"one that does not exist": doc(store.KindNotes, store.WriterSource, store.NewID()),
			"no writer":               doc(store.KindNotes, "tenant", ""),
		} {
			if err := insert(&a); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}
		// heads per (source, type, name, body, kind, writer) are limited; superseded versions do not count
		for range store.MaxAttachmentHeads - 1 {
			a := doc(store.KindNotes, store.WriterSource, "")
			if err := insert(&a); err != nil {
				t.Fatal(err)
			}
		}
		if a := doc(store.KindNotes, store.WriterSource, ""); !errors.Is(insert(&a), store.ErrInvalid) {
			t.Fatal("a head beyond the limit")
		}
		srv := doc(store.KindNotes, store.WriterServer, "")
		if insert(&srv) != nil {
			t.Fatal("another writer has its own limit")
		}
		all, err := s.Documents(ctx, store.DocumentFilter{PackageType: pkgtype.DuckDBExtension, Name: "tresor"})
		if err != nil || len(all) != store.MaxAttachmentHeads+2 {
			t.Fatalf("listed %d %v", len(all), err)
		}
		if other, _ := s.Documents(ctx, store.DocumentFilter{PackageType: pkgtype.DuckDBExtension, Name: "other"}); len(other) != 0 {
			t.Fatal("another name lists them")
		}

		// the visibility compares the version
		inTx(t, s, func(tx *store.Tx) error { return tx.SetAttachmentVisibility(ctx, &second, store.VisibleReaders, 1) })
		if err := s.InTx(ctx, "", func(tx *store.Tx) error {
			return tx.SetAttachmentVisibility(ctx, &second, store.VisibleAdministrators, 1)
		}); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a stale version: %v", err)
		}
		got, _ := s.GetAttachment(ctx, second.ID)
		if got.Visibility != store.VisibleReaders || got.Version != 2 || got.Source != own || got.WrittenBy != store.WriterSource {
			t.Fatalf("visibility: %+v", got)
		}

		// removing a middle version links its successor to its predecessor; the collector takes a
		// version superseded before its cutoff (and links its successor the same way)
		c1 := doc(store.KindProvenance, store.WriterSource, "")
		if err := insert(&c1); err != nil {
			t.Fatal(err)
		}
		c2 := doc(store.KindProvenance, store.WriterSource, c1.ID)
		if err := insert(&c2); err != nil {
			t.Fatal(err)
		}
		c3 := doc(store.KindProvenance, store.WriterSource, c2.ID)
		if err := insert(&c3); err != nil {
			t.Fatal(err)
		}
		inTx(t, s, func(tx *store.Tx) error { return tx.RemoveAttachment(ctx, c2) })
		if g, _ := s.GetAttachment(ctx, c3.ID); g.Supersedes != c1.ID {
			t.Fatalf("the successor was not linked: %+v", g)
		}
		ids := func(as []store.Attachment) map[string]bool {
			m := map[string]bool{}
			for _, a := range as {
				m[a.ID] = true
			}
			return m
		}
		if old, err := s.SupersededBefore(ctx, time.Now().Add(-time.Hour), 100); err != nil || ids(old)[c1.ID] {
			t.Fatalf("superseded an hour ago: %v %v", ids(old), err)
		}
		later := time.Now().Add(time.Hour)
		if old, err := s.SupersededBefore(ctx, later, 100); err != nil || !ids(old)[c1.ID] || ids(old)[c3.ID] {
			t.Fatalf("superseded before an hour from now: %v %v", ids(old), err)
		}
		if ok, err := s.RemoveSuperseded(ctx, c1, later); err != nil || !ok {
			t.Fatalf("remove superseded: %v %v", ok, err)
		}
		if g, _ := s.GetAttachment(ctx, c3.ID); g.Supersedes != "" {
			t.Fatalf("the head still names a removed version: %+v", g)
		}
		if ok, err := s.RemoveSuperseded(ctx, c3, later); err != nil || ok {
			t.Fatalf("a head removed as superseded: %v %v", ok, err)
		}

		// the publisher check: a build of the source the actor published into the catalogue (spec 0053
		// phase 5a-3: every key of the tenant is one actor, publisher:<tenant>); another source's build
		// of the same body is no matter (phase 5b-2: a document is its source's)
		pb := cppBuild(tn, "tresor", "1.1", "c")
		pb.Origin, pb.CreatedBy = store.OriginPublication, "publisher:acme"
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(pb.Source), &pb) })
		db := cppBuild(tn, "tresor", "1.1", "c")
		db.Source = store.UpstreamSource(u.ID)
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(db.Source), &db) })
		inTx(t, s, func(tx *store.Tx) error {
			for _, c := range []struct {
				source, body, actor string
				want                bool
			}{{own, pb.BodyHash, "publisher:acme", true}, {own, b.BodyHash, "publisher:acme", false}, {own, pb.BodyHash, "principal:acme/i|bob", false},
				{store.UpstreamSource(u.ID), pb.BodyHash, "publisher:acme", false}} {
				if ok, err := tx.PublishedBy(ctx, c.source, pkgtype.DuckDBExtension, "tresor", c.body, c.actor); err != nil || ok != c.want {
					t.Errorf("%s by %s on %s: %v %v", c.source, c.actor, c.body[:1], ok, err)
				}
			}
			return nil
		})

		// removal: the record goes
		inTx(t, s, func(tx *store.Tx) error { return tx.RemoveAttachment(ctx, first) })
		if _, err := s.GetAttachment(ctx, first.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a removed document kept: %v", err)
		}

		// the collector: nothing while a build of the source holds the body; another source's build of
		// it keeps none of them; a blocked body's go with its last build (phase 5b-2), and a tombstone
		// holds nothing
		up := doc(store.KindNotes, store.WriterServer, "")
		up.Source, up.BodyHash = store.UpstreamSource(u.ID), db.BodyHash
		if err := insert(&up); err != nil {
			t.Fatal(err)
		}
		if gone, _ := s.AttachmentsOfGoneBodies(ctx, 100); len(gone) != 0 {
			t.Fatalf("gone while held: %d", len(gone))
		}
		if err := store.ExecRaw(ctx, s, "DELETE FROM builds WHERE id = ?", db.ID); err != nil {
			t.Fatal(err)
		}
		inTx(t, s, func(tx *store.Tx) error {
			return tx.InsertBlock(ctx, &store.Block{TenantID: tn.ID, BodyHash: b.BodyHash, Reason: "cve", CreatedBy: "os:1:t"})
		})
		if err := store.ExecRaw(ctx, s, "UPDATE builds SET purged_at = ? WHERE id = ?", store.TimeArg(s, time.Now()), b.ID); err != nil {
			t.Fatal(err)
		}
		gone, err := s.AttachmentsOfGoneBodies(ctx, 100)
		if goneIDs := ids(gone); err != nil || !goneIDs[up.ID] || !goneIDs[second.ID] || !goneIDs[c3.ID] || goneIDs[srv.ID] {
			t.Fatalf("gone: %v %v", goneIDs, err)
		}
		if ok, err := s.DeleteAttachmentRecord(ctx, srv); err != nil || ok {
			t.Fatalf("a tombstone's server document deleted: %v %v", ok, err)
		}
		if ok, err := s.DeleteAttachmentRecord(ctx, up); err != nil || !ok {
			t.Fatalf("delete: %v %v", ok, err)
		}
		if ok, err := s.DeleteAttachmentRecord(ctx, second); err != nil || !ok {
			t.Fatalf("delete a source's document of a tombstone: %v %v", ok, err)
		}
		// the server's document's removal is the server's event, the source's none, its source by its
		// label (spec 0053 phase 5c-1), never the stored form
		evs, err := s.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "attachment.remove", Limit: 10})
		if err != nil || len(evs) != 1 || evs[0].Actor != "system:gc" || evs[0].Subject != "ext:tresor/attachment:"+up.ID ||
			!strings.Contains(evs[0].Data, `"written_by":"server"`) || !strings.Contains(evs[0].Data, `"source":"upstream:repo"`) {
			t.Fatalf("the collector's events: %+v %v", evs, err)
		}
		// the same body published again revives the tombstone: the server's document is read again
		if err := store.ExecRaw(ctx, s, "UPDATE builds SET purged_at = NULL WHERE id = ?", b.ID); err != nil {
			t.Fatal(err)
		}
		if all, err := s.Documents(ctx, store.DocumentFilter{PackageType: pkgtype.DuckDBExtension, Name: "tresor", Source: own}); err != nil ||
			!ids(all)[srv.ID] || ids(all)[second.ID] {
			t.Fatalf("after the revival: %v %v", ids(all), err)
		}
		if ok, err := s.DeleteAttachmentRecord(ctx, c3); err != nil || ok {
			t.Fatalf("a held body's document deleted: %v %v", ok, err)
		}
		have, err := s.AttachmentRecordsExist(ctx, []string{up.ID, second.ID, srv.ID, store.NewID()})
		if err != nil || len(have) != 1 || !have[srv.ID] {
			t.Fatalf("records exist: %v %v", have, err)
		}
	})
}
