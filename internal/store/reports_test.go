package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0045 on every dialect: the attachments list narrowed to a source and a version (the documents
// about a version that waits for a decision); the document quota and the heads limit refuse.
func TestAttachmentsOfAVersion(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, ch := fixture(t, s)
		own := store.Publisher{TenantID: tn.ID, Name: "ci"}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &own) })
		mirror := store.Upstream{TenantID: tn.ID, Name: "repo", Kind: store.UpstreamRepo, Prefix: "https://r.example", ChannelID: ch.ID,
			Mode: store.ModeMirror, Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t", FetchMode: store.FetchEager}
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &mirror) })
		up := store.UpstreamSource(mirror.ID)
		h := func(c string) string { return strings.Repeat(c, 64) }
		// landed catalogue builds: two versions from the upstream, one version from the publisher
		for _, b := range []struct{ version, hash, source string }{{"1.0", "1", up}, {"2.0", "c", up}, {"1.0", "d", store.PublisherSource(own.ID)}} {
			x := cppBuild(tn, "up-released", b.version, b.hash)
			x.Source = b.source
			inTx(t, s, func(tx *store.Tx) error {
				if err := tx.FindOrInsertBuild(ctx, &x); err != nil {
					return err
				}
				return tx.SetLanded(ctx, x.ID)
			})
		}
		doc := func(body, title string) store.Attachment {
			return store.Attachment{TenantID: tn.ID, BodyHash: body, Kind: "report", MediaType: "application/vnd.kista.report+json", Title: title,
				Size: 1, ContentHash: h("0"), Summary: `{}`, Origin: store.AttachedByTenant, AttachedBy: "os:1:t", Visibility: store.VisibleAdministrators}
		}
		for body, title := range map[string]string{h("1"): "r-1.0", h("c"): "r-2.0", h("d"): "r-own"} {
			a := doc(body, title)
			inTx(t, s, func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &a) })
		}
		titles := func(source, version string) []string {
			t.Helper()
			as, err := s.ExtensionAttachmentsOf(ctx, tn.ID, "duckdb_extension", "up-released", source, version)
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
			{store.PublisherSource(own.ID), "1.0", []string{"r-own"}},
			{up, "3.0", nil},
			{store.SourceTenant, "", nil},
		} {
			if got := titles(c.source, c.version); !slices.Equal(got, c.want) {
				t.Errorf("source %q version %q: %v, want %v", c.source, c.version, got, c.want)
			}
		}

		// --- the document quota and the heads limit refuse a document ---
		wasMax := store.MaxTenantAttachments
		store.MaxTenantAttachments = 3
		defer func() { store.MaxTenantAttachments = wasMax }()
		over := doc(h("2"), "over")
		err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &over) })
		if !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "at most 3 attachments") {
			t.Fatalf("a document over the quota: %v", err)
		}
		store.MaxTenantAttachments = wasMax
		wasHeads := store.MaxAttachmentHeads
		store.MaxAttachmentHeads = 1
		defer func() { store.MaxAttachmentHeads = wasHeads }()
		second := doc(h("1"), "second-head")
		err = s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &second) })
		if !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "supersede one") {
			t.Fatalf("a head over the limit: %v", err)
		}
	})
}
