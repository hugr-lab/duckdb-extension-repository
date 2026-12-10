package store_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 5c-2 (P35): the channels of any tenant that take an upstream's source, by each of
// ChannelsTaking's clauses (a follow with its mode, a rule, a release), with their counts, a rule a
// follow wrote (mode follow) not counted while the channel follows the source, counted once it no
// longer does (the coordinator's post-PR review: RemoveFollow keeps it, acting as manual); a channel
// taking another source, or none, is not listed, nor a deleting tenant's; paged by channel id.
func TestUpstreamChannels(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		const up, another = "upstream:u1", "upstream:u2"
		now := store.TimeArg(s, time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC))
		tenant := func(name string) store.Tenant {
			t.Helper()
			tn := store.Tenant{Name: name}
			inTx(t, s, func(tx *store.Tx) error { return tx.CreateTenant(ctx, &tn) })
			return tn
		}
		channel := func(tn store.Tenant, name string) store.Channel {
			t.Helper()
			ch := store.Channel{TenantID: tn.ID, Name: name, Kind: store.ChannelSigned}
			inTx(t, s, func(tx *store.Tx) error { return tx.CreateChannel(ctx, &ch) })
			return ch
		}
		follow := func(ch store.Channel, src, mode string) {
			t.Helper()
			inTx(t, s, func(tx *store.Tx) error { _, _, err := tx.SetFollow(ctx, ch.ID, src, mode, "os:1:t"); return err })
		}
		rule := func(ch store.Channel, name, src string, mode ...string) {
			t.Helper()
			m := store.RuleManual
			if len(mode) > 0 {
				m = mode[0]
			}
			inTx(t, s, func(tx *store.Tx) error {
				_, err := tx.SetChannelRule(ctx, ch.ID, name, src, m, "os:1:t")
				return err
			})
		}
		n := 0
		release := func(ch store.Channel, src string) {
			t.Helper()
			n++
			b, r := fmt.Sprintf("b%d", n), fmt.Sprintf("r%d", n)
			for _, q := range [][]any{
				{"INSERT INTO builds (id, source, name, package_version, platform, abi, duckdb_version, slot, body_hash, origin, " +
					"created_at, created_by, checked) VALUES (?, ?, 'json', ?, 'linux_amd64', 'cpp', 'v2.0.0', 'v2.0.0', ?, 'publication', ?, 'os:1:t', ?)",
					b, src, fmt.Sprintf("1.%d", n), strings.Repeat(fmt.Sprint(n%10), 64), now, true},
				{"INSERT INTO releases (id, tenant_id, channel_id, build_id, name, package_version, platform, slot, state, visibility, seq, created_at, " +
					"created_by, state_changed_at, state_changed_by, version, origin, source) VALUES (?, ?, ?, ?, 'json', ?, 'linux_amd64', 'v2.0.0', " +
					"'active', 'public', ?, ?, 'os:1:t', ?, 'os:1:t', 1, 'publication', ?)", r, ch.TenantID, ch.ID, b, fmt.Sprintf("1.%d", n), n, now, now, src},
			} {
				if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
					t.Fatalf("%s: %v", q[0], err)
				}
			}
		}
		acme, other, gone := tenant("acme"), tenant("other"), tenant("gone")
		follows, rules, holds, both := channel(acme, "follows"), channel(acme, "rules"), channel(other, "holds"), channel(other, "both")
		elsewhere, deleting, unfollowed := channel(other, "elsewhere"), channel(gone, "deleting"), channel(acme, "unfollowed")
		channel(acme, "none") // takes nothing
		follow(follows, up, store.RuleAuto)
		rule(follows, "json", up, store.RuleFollow) // the follow's: not a rule of its own
		rule(rules, "json", up, store.RuleAuto)
		rule(rules, "parquet", up)
		rule(rules, "h3", up, store.RuleFollow) // a follow's, with no follow: a rule of its own
		// followed, a rule the follow wrote, then unfollowed: the rule stays and counts
		follow(unfollowed, up, store.RuleAuto)
		rule(unfollowed, "json", up, store.RuleFollow)
		inTx(t, s, func(tx *store.Tx) error { return tx.RemoveFollow(ctx, unfollowed.ID, up) })
		release(holds, up)
		release(holds, up)
		follow(both, up, store.RuleManual)
		rule(both, "json", up)
		release(both, up)
		follow(elsewhere, another, store.RuleAuto)
		rule(elsewhere, "json", another)
		release(elsewhere, another)
		follow(deleting, up, store.RuleAuto)
		if err := store.ExecRaw(ctx, s, "UPDATE tenants SET deleting_at = ? WHERE id = ?", now, gone.ID); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{follows.ID: "acme/follows auto 0 0", rules.ID: "acme/rules - 3 0", holds.ID: "other/holds - 0 2",
			both.ID: "other/both manual 1 1", unfollowed.ID: "acme/unfollowed - 1 0"}
		ids := slices.Sorted(maps.Keys(want))
		line := func(f store.UpstreamChannel) string {
			mode := f.Follow
			if mode == "" {
				mode = "-"
			}
			return fmt.Sprintf("%s/%s %s %d %d", f.Tenant, f.Channel, mode, f.Rules, f.Releases)
		}
		var got []string
		var gotIDs []string
		after := ""
		for page := 0; ; page++ {
			if page > len(want) {
				t.Fatal("the pages do not end: the cursor does not move")
			}
			fs, err := s.UpstreamChannels(ctx, up, after, 3)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range fs {
				got, gotIDs = append(got, line(f)), append(gotIDs, f.ChannelID)
			}
			if len(fs) < 3 {
				if page != 1 {
					t.Fatalf("pages of 3: %d", page+1)
				}
				break
			}
			after = fs[len(fs)-1].ChannelID
		}
		var wantLines []string
		for _, id := range ids {
			wantLines = append(wantLines, want[id])
		}
		if !slices.Equal(gotIDs, ids) || !slices.Equal(got, wantLines) {
			t.Fatalf("the channels:\n got %q\nwant %q", got, wantLines)
		}
		if fs, err := s.UpstreamChannels(ctx, "upstream:none", "", 10); err != nil || len(fs) != 0 {
			t.Fatalf("a source nobody takes: %v %v", fs, err)
		}
	})
}
