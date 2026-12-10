package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0045 on every dialect: the documents narrowed to a source and a version (the documents about a
// version that waits for a decision); the quota per writing source (spec 0053 phase 5b-2, P15: the
// server's documents count nothing) and the heads limit refuse.
func TestAttachmentsOfAVersion(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, _ := fixture(t, s)
		own := store.TenantSource(tn.ID)
		mirror := testUpstream(t, s, tn, "repo")
		up := store.UpstreamSource(mirror.ID)
		h := func(c string) string { return strings.Repeat(c, 64) }
		// landed catalogue builds: two versions from the upstream, one version of the tenant's own
		for _, b := range []struct{ version, hash, source string }{{"1.0", "1", up}, {"2.0", "c", up}, {"1.0", "d", own}} {
			x := cppBuild(tn, "up-released", b.version, b.hash)
			x.Source = b.source
			inTx(t, s, func(tx *store.Tx) error {
				if err := tx.FindOrInsertBuild(ctx, store.SourceTenant(x.Source), &x); err != nil {
					return err
				}
				return tx.SetLanded(ctx, x.ID)
			})
		}
		doc := func(source, body, title, writer string) store.Attachment {
			return store.Attachment{Source: source, PackageType: "duckdb_extension", Name: "up-released", BodyHash: body, Kind: "report",
				MediaType: "application/vnd.kista.report+json", Title: title, Size: 1, ContentHash: h("0"), Summary: `{}`, WrittenBy: writer,
				AttachedBy: "os:1:t", Visibility: store.VisibleAdministrators}
		}
		for _, d := range []store.Attachment{doc(up, h("1"), "r-1.0", store.WriterServer), doc(up, h("c"), "r-2.0", store.WriterServer),
			doc(own, h("d"), "r-own", store.WriterServer)} {
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &d) })
		}
		titles := func(source, version string) []string {
			t.Helper()
			as, err := s.Documents(ctx, store.DocumentFilter{PackageType: "duckdb_extension", Name: "up-released", Source: source, Version: version})
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for _, a := range as {
				out = append(out, a.Title)
			}
			slices.Sort(out)
			return out
		}
		for _, c := range []struct {
			source, version string
			want            []string
		}{
			{"", "", []string{"r-1.0", "r-2.0", "r-own"}},
			{up, "", []string{"r-1.0", "r-2.0"}},
			{"", "1.0", []string{"r-1.0", "r-own"}},
			{up, "2.0", []string{"r-2.0"}},
			{own, "1.0", []string{"r-own"}},
			{up, "3.0", nil},
			{store.TenantSource("00000000-0000-0000-0000-000000000000"), "", nil},
		} {
			if got := titles(c.source, c.version); !slices.Equal(got, c.want) {
				t.Errorf("source %q version %q: %v, want %v", c.source, c.version, got, c.want)
			}
		}

		// --- the document quota (per writing source) and the heads limit refuse a document ---
		wasMax := store.MaxSourceAttachments
		store.MaxSourceAttachments = 2
		defer func() { store.MaxSourceAttachments = wasMax }()
		for i, title := range []string{"own-1", "own-2"} {
			d := doc(own, h("d"), title, store.WriterSource)
			d.Kind = []string{"notes", "sbom"}[i]
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &d) })
		}
		over := doc(own, h("d"), "over", store.WriterSource)
		err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &over) })
		if !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "at most 2 documents") {
			t.Fatalf("a document over the quota: %v", err)
		}
		// the server's documents are bounded by its operator only, another source's by its own count
		server := doc(own, h("d"), "server-2", store.WriterServer)
		server.Kind = "notes"
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &server) })
		upOwn := doc(up, h("1"), "up-own", store.WriterSource)
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &upOwn) })
		store.MaxSourceAttachments = wasMax
		wasHeads := store.MaxAttachmentHeads
		store.MaxAttachmentHeads = 1
		defer func() { store.MaxAttachmentHeads = wasHeads }()
		second := doc(up, h("1"), "second-head", store.WriterServer)
		err = s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &second) })
		if !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "supersede one") {
			t.Fatalf("a head over the limit: %v", err)
		}
	})
}
