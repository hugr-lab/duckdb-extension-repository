package store_test

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0060 (spec 0050 phase 2) on a level-59 database: a channel made before counts from 0,
// the table arrives empty, and the level an older replica needs does not move.
func TestMigrationInfoVersion(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 59); err != nil {
			t.Fatal(err)
		}
		tn := store.Tenant{Name: "acme", DisplayName: "Acme"}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateTenant(ctx, &tn) })
		if err := store.ExecRaw(ctx, s, "INSERT INTO channels (id, tenant_id, name, kind, created_at, version, package_type) "+
			"VALUES ('c1', ?, 'prod', 'signed', ?, 1, 'duckdb_extension')", tn.ID, store.TimeArg(s, time.Now())); err != nil {
			t.Fatal(err)
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 60 AND min_reader = 58"); err != nil || n != 1 {
			t.Fatalf("migration 0060 needs no newer reader: %d %v", n, err)
		}
		if n, err := store.CountRaw(ctx, s, "channel_info_names", "1 = 1"); err != nil || n != 0 {
			t.Fatalf("channel_info_names: %d %v", n, err)
		}
		if c, err := s.GetChannel(ctx, "acme", "prod"); err != nil || c.InfoVersion != 0 {
			t.Fatalf("a channel from before: %+v %v", c, err)
		}
	})
}

// Spec 0050: what moves a channel's index without a release moves channels.info_version and marks
// the name, in every signed channel of the tenant of the package's type, and moves no other
// counter: an entry's metadata, a document shared, stated, un-shared, removed or collected, an
// attestation key. InfoDocuments reads what the infos list.
func TestInfoVersion(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, ch := fixture(t, s)
		beta := store.Channel{TenantID: tn.ID, Name: "beta", Kind: store.ChannelSigned}
		mirror := store.Channel{TenantID: tn.ID, Name: "mirror", Kind: store.ChannelPassthrough}
		inTx(t, s, func(tx *store.Tx) error {
			if err := tx.CreateChannel(ctx, &beta); err != nil {
				return err
			}
			return tx.CreateChannel(ctx, &mirror)
		})
		b, other := cppBuild(tn, "tresor", "1.0", "a"), cppBuild(tn, "acl", "1.0", "b")
		alias := cppBuild(tn, "vault", "1.0", "a") // the same body under another name
		inTx(t, s, func(tx *store.Tx) error {
			for _, x := range []*store.Build{&b, &other, &alias} {
				if err := tx.FindOrInsertBuild(ctx, x); err != nil {
					return err
				}
			}
			return nil
		})
		at := func(name string) store.Channel {
			t.Helper()
			c, err := s.GetChannel(ctx, "acme", name)
			if err != nil {
				t.Fatal(err)
			}
			return c
		}
		// since reads the names marked in a channel after a count, and checks that the channel's
		// other counters stand
		since := func(name string, after int64) []string {
			t.Helper()
			c := at(name)
			if c.Version != ch.Version && name == "prod" || c.ReleaseVersion != 0 {
				t.Fatalf("%s: a counter of the snapshot moved: %+v", name, c)
			}
			names, err := s.InfoNamesSince(ctx, c.ID, after)
			if err != nil {
				t.Fatal(err)
			}
			return names
		}
		step := func(what string, want []string, fn func(tx *store.Tx) error) {
			t.Helper()
			before := at("prod").InfoVersion
			inTx(t, s, fn)
			after := at("prod").InfoVersion
			if (after > before) != (len(want) > 0) {
				t.Fatalf("%s: info_version %d -> %d", what, before, after)
			}
			for _, name := range []string{"prod", "beta"} {
				// the names marked at the channel's last count: one statement marks them all at one
				if got := since(name, at(name).InfoVersion-1); len(want) > 0 && !slices.Equal(got, want) {
					t.Fatalf("%s: %s marks %v, want %v", what, name, got, want)
				}
			}
			if a, b := at("prod").InfoVersion, at("beta").InfoVersion; a != b {
				t.Fatalf("%s: prod counts %d, beta %d", what, a, b)
			}
			if c := at("mirror"); c.InfoVersion != 0 { // a passthrough channel serves no index
				t.Fatalf("%s: the passthrough channel: %+v", what, c)
			}
		}

		meta := store.EntryMeta{TenantID: tn.ID, PackageType: pkgtype.DuckDBExtension, Source: store.SourceTenant, Name: "tresor",
			Summary: "A vault", SetBy: "os:1:t", SetAt: time.Now().UTC().Truncate(time.Microsecond)}
		step("an entry's metadata", []string{"tresor"}, func(tx *store.Tx) error { return tx.PutEntryMeta(ctx, meta) })
		step("a name marked alone", []string{"acl"}, func(tx *store.Tx) error {
			return tx.TouchInfoName(ctx, tn.ID, pkgtype.DuckDBExtension, "acl")
		})
		for _, name := range []string{"prod", "beta"} {
			if got := since(name, 0); !slices.Equal(got, []string{"acl", "tresor"}) {
				t.Fatalf("every name marked in %s: %v", name, got)
			}
		}
		// more names than one statement lists, in one change: each marked once, at one count
		var many []string
		for i := range 2*store.InfoNamesChunk + 3 {
			many = append(many, "n"+strconv.Itoa(i))
		}
		inTx(t, s, func(tx *store.Tx) error { return store.TouchInfo(ctx, tx, tn.ID, pkgtype.DuckDBExtension, many) })
		slices.Sort(many)
		for _, name := range []string{"prod", "beta"} {
			if got := since(name, at(name).InfoVersion-1); !slices.Equal(got, many) {
				t.Fatalf("%d names marked in %s: %d", len(many), name, len(got))
			}
		}
		// a channel made after a change has no mark, and counts from the next one
		late := store.Channel{TenantID: tn.ID, Name: "late", Kind: store.ChannelSigned}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateChannel(ctx, &late) })
		if got := since("late", -1); len(got) != 0 || at("late").InfoVersion != 0 {
			t.Fatalf("a new channel: %v", got)
		}
		step("a name of a type no channel serves", nil, func(tx *store.Tx) error {
			return tx.TouchInfoName(ctx, tn.ID, "other_type", "tresor")
		})

		doc := store.Attachment{TenantID: tn.ID, BodyHash: b.BodyHash, Kind: store.KindNotes, MediaType: "text/markdown", Title: "t", Size: 1,
			ContentHash: strings.Repeat("0", 64), Summary: `{}`, Origin: store.AttachedByTenant, AttachedBy: "os:1:t",
			Visibility: store.VisibleAdministrators}
		step("a document attached, not shared", nil, func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &doc) })
		both := []string{"tresor", "vault"}
		step("a document shared", both, func(tx *store.Tx) error {
			return tx.SetAttachmentFlags(ctx, &doc, store.VisibleAdministrators, true, 0)
		})
		state := func(seq int64, withdrawn bool) func(tx *store.Tx) error {
			return func(tx *store.Tx) error {
				return tx.InsertStatement(ctx, store.IssuedStatement{TenantID: tn.ID, Seq: seq, IssuerID: doc.IssuerID, BodyHash: b.BodyHash,
					Withdrawn: withdrawn, Statement: []byte(`{"seq":1}`), Signature: []byte{1, 2}, IssuedAt: time.Now()})
			}
		}
		step("its statement", both, state(1, false))
		docs, err := s.InfoDocuments(ctx, tn.ID, pkgtype.DuckDBExtension)
		if err != nil || len(docs) != 2 || len(docs["tresor"].Shared) != 1 || docs["tresor"].Shared[0].ID != doc.ID ||
			len(docs["vault"].Latest) != 1 || docs["vault"].Latest[0].Seq != 1 || docs["acl"] != nil {
			t.Fatalf("the documents of every name: %+v %v", docs, err)
		}
		step("a statement again", both, state(2, false))
		key := store.Key{TenantID: tn.ID, Fingerprint: "sha256:" + strings.Repeat("e", 64), SignerRef: "file:e", PublicKey: []byte{1},
			State: store.KeyActive}
		step("an attestation key", both, func(tx *store.Tx) error { return tx.InsertAttestationKey(ctx, &key, "os:1:t") })
		step("an attestation key's state", both, func(tx *store.Tx) error {
			return tx.SetAttestationKeyState(ctx, &key, store.KeyTrusted, "os:1:t")
		})
		step("un-shared", both, func(tx *store.Tx) error {
			return tx.SetAttachmentFlags(ctx, &doc, store.VisibleAdministrators, false, 0)
		})
		step("its withdrawal", both, state(3, true))
		docs, err = s.InfoDocumentsOf(ctx, tn.ID, pkgtype.DuckDBExtension, []string{"tresor", "acl"})
		if err != nil || len(docs) != 1 || len(docs["tresor"].Shared) != 0 || len(docs["tresor"].Latest) != 1 ||
			docs["tresor"].Latest[0].Seq != 3 || !docs["tresor"].Latest[0].Withdrawn {
			t.Fatalf("the documents of the names asked: %+v %v", docs, err)
		}
		step("shared again and removed", both, func(tx *store.Tx) error {
			if err := tx.SetAttachmentFlags(ctx, &doc, store.VisibleAdministrators, true, 0); err != nil {
				return err
			}
			_, err := tx.RemoveAttachment(ctx, doc)
			return err
		})
		step("its statements collected", both, func(tx *store.Tx) error { return tx.DeleteStatements(ctx, tn.ID, doc.IssuerID) })
		if docs, err := s.InfoDocuments(ctx, tn.ID, pkgtype.DuckDBExtension); err != nil || len(docs) != 0 {
			t.Fatalf("after the collector: %+v %v", docs, err)
		}
		// no name asked reads nothing, not every name
		if docs, err := s.InfoDocumentsOf(ctx, tn.ID, pkgtype.DuckDBExtension, nil); err != nil || len(docs) != 0 {
			t.Fatalf("the documents of no name: %+v %v", docs, err)
		}
		// a chain re-linked by a removal marks the name, though the document removed was not shared:
		// which documents an info leaves out first depends on the links
		chain := make([]store.Attachment, 3)
		for i := range chain {
			chain[i] = doc
			chain[i].ID, chain[i].IssuerID, chain[i].Feedable, chain[i].Supersedes = "", "", false, ""
			if i > 0 {
				chain[i].Supersedes = chain[i-1].ID
			}
			step("a link of a chain attached", nil, func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &chain[i]) })
		}
		step("the middle of the chain removed", both, func(tx *store.Tx) error {
			_, err := tx.RemoveAttachment(ctx, chain[1])
			return err
		})
		step("a document nothing supersedes removed, not shared", nil, func(tx *store.Tx) error {
			_, err := tx.RemoveAttachment(ctx, chain[2])
			return err
		})
		step("the statements of a document that has none", nil, func(tx *store.Tx) error { return tx.DeleteStatements(ctx, tn.ID, doc.IssuerID) })
	})
}

// Spec 0050: two replicas marking at once lose no mark. Each change counts every signed channel of
// the type once, under the channels' row locks, so the counts are strictly increasing and a name's
// mark is the count of the last change that touched it.
func TestInfoVersionConcurrent(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		stores := e.Fresh(t, 2)
		if err := stores[0].Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		tn, ch := fixture(t, stores[0])
		const rounds = 20
		type seen struct {
			version int64
			names   []string
		}
		var mu sync.Mutex
		var all []seen
		var wg sync.WaitGroup
		for w, s := range stores {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range rounds {
					// one name both replicas mark, one of the replica's own, one of this change alone
					names := []string{"shared", "own" + strconv.Itoa(w), "n" + strconv.Itoa(w) + "x" + strconv.Itoa(i)}
					var at int64
					err := s.InTx(ctx, "", func(tx *store.Tx) error {
						if err := store.TouchInfo(ctx, tx, tn.ID, pkgtype.DuckDBExtension, names); err != nil {
							return err
						}
						c, err := tx.GetChannel(ctx, "acme", "prod")
						at = c.InfoVersion
						return err
					})
					if err != nil {
						t.Errorf("replica %d, change %d: %v", w, i, err)
						return
					}
					mu.Lock()
					all = append(all, seen{at, names})
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if t.Failed() {
			return
		}
		want := map[string]int64{}
		counts := map[int64]bool{}
		for _, x := range all {
			if counts[x.version] || x.version < 1 || x.version > 2*rounds {
				t.Fatalf("two changes at the count %d, or one outside 1..%d", x.version, 2*rounds)
			}
			counts[x.version] = true
			for _, n := range x.names {
				want[n] = max(want[n], x.version)
			}
		}
		c, err := stores[0].GetChannel(ctx, "acme", "prod")
		if err != nil || c.InfoVersion != 2*rounds {
			t.Fatalf("the channel after %d changes: %+v %v", 2*rounds, c, err)
		}
		for name, v := range want {
			at, err := stores[1].InfoNamesSince(ctx, ch.ID, v-1)
			before, err2 := stores[1].InfoNamesSince(ctx, ch.ID, v)
			if err != nil || err2 != nil || !slices.Contains(at, name) || slices.Contains(before, name) {
				t.Fatalf("%s is not marked at %d: %v %v", name, v, err, err2)
			}
		}
	})
}
