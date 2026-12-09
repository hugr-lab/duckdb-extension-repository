package store_test

import (
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 4d (post-PR review): a rule whose source changes from a removed one records the
// removed source it replaced only where that one had a current release and the new source has none
// (a not-current release is not one), and never in a passthrough channel.
func TestReplacedBy(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, prod := fixture(t, s)
		core := store.Channel{TenantID: tn.ID, Name: "core", Kind: store.ChannelPassthrough}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateChannel(ctx, &core) })
		ids := map[string]string{}
		for _, name := range []string{"gone", "next"} {
			ids[name] = store.NewID()
			if err := store.ExecRaw(ctx, s, "INSERT INTO upstreams (id, tenant_id, name, kind, mode, visibility, state, version, "+
				"request_dry_run, created_at, created_by) VALUES (?, ?, ?, 'repository', 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')",
				ids[name], tn.ID, name, false, store.TimeArg(s, s.Now())); err != nil {
				t.Fatal(err)
			}
			rawSource(t, s, ids[name], name, tn.ID)
		}
		gone, next := store.UpstreamSource(ids["gone"]), store.UpstreamSource(ids["next"])
		n := 0
		release := func(ch store.Channel, source string, seq int64) {
			t.Helper()
			n++
			b := cppBuild(tn, "acl", "1."+string(rune('0'+n)), string(rune('a'+n)))
			b.Source = source
			inTx(t, s, func(tx *store.Tx) error {
				if err := tx.FindOrInsertBuild(ctx, tn.ID, &b); err != nil {
					return err
				}
				r := store.Release{TenantID: tn.ID, ChannelID: ch.ID, BuildID: b.ID, Name: "acl", Source: source, PackageVersion: b.PackageVersion,
					Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseActive, Visibility: store.Public, Seq: seq}
				return tx.InsertRelease(ctx, &r, "os:1:t")
			})
		}
		rule := func(ch store.Channel, source string) string {
			t.Helper()
			inTx(t, s, func(tx *store.Tx) error {
				_, err := tx.SetChannelRule(ctx, ch.ID, "acl", source, store.RuleManual, "os:1:t")
				return err
			})
			rep, err := s.ChannelReplaced(ctx, ch.ID)
			if err != nil {
				t.Fatal(err)
			}
			return rep["acl"]
		}
		for _, ch := range []store.Channel{prod, core} {
			rule(ch, gone)
			release(ch, gone, 1)
		}
		// as DeleteUpstream does: its row goes, its source's row stays, removed (spec 0053 phase 5a-4)
		for _, q := range []string{"DELETE FROM upstreams WHERE id = ?", "UPDATE sources SET removed_at = '2026-12-09T00:00:00Z' WHERE kind = 'upstream' AND id = ?"} {
			if err := store.ExecRaw(ctx, s, q, ids["gone"]); err != nil {
				t.Fatal(err)
			}
		}
		for _, ch := range []store.Channel{prod, core} {
			release(ch, next, 0) // the new source's not-current release is no current one
			want := gone
			if ch.Kind == store.ChannelPassthrough {
				want = ""
			}
			if got := rule(ch, next); got != want {
				t.Fatalf("%s: the rule replaced %q, want %q", ch.Name, got, want)
			}
		}
		// a new source with a current release replaces nothing
		rule(prod, gone)
		release(prod, next, 2)
		if got := rule(prod, next); got != "" {
			t.Fatalf("a source with a current release: the rule replaced %q", got)
		}
	})
}
