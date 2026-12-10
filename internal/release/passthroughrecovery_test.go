package release_test

import (
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-6 (P25, the coordinator's reviews): nothing is placed into a passthrough channel
// while its upstream does not fit it, and what arrived meanwhile is placed once it fits, with the
// upstream's visibility then. A pass while the upstream is private places nothing and records no look
// (the follow stays due); public again, the build is placed and served. A pass whose look reads the
// upstream fit and whose insert comes after a change made it private places nothing (the insert's
// check), though its look is recorded; public again, the change makes the follow looked at afresh
// (UpstreamChanged's LookAgain), and the build is placed and served. The clock moves past the look's
// skew, so nothing but these makes the follow due again.
func TestPassthroughRecovery(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		clock := time.Now().UTC().Truncate(time.Second)
		en.st.Now = func() time.Time { return clock }
		must(t, func() error {
			_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "mirror", []string{"v2.0.0"}, nil)
			return err
		})
		u := store.Upstream{Name: "core", Kind: store.UpstreamCore, Mode: store.ModeMirror, FetchMode: store.FetchEager,
			Visibility: store.Public, State: store.UpstreamActive, CreatedBy: "os:1:t"}
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
		})
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "mirror", "upstream:core", ""); err != nil {
			t.Fatal(err)
		}
		ch, err := en.st.GetChannel(ctx, "acme", "mirror")
		if err != nil {
			t.Fatal(err)
		}
		src := store.UpstreamSource(u.ID)
		// a change of the upstream's visibility, as the upstream service makes it
		change := func(vis string) {
			t.Helper()
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					cur, err := tx.GetUpstreamByID(ctx, u.ID)
					if err != nil {
						return err
					}
					fitBefore := store.PassthroughUpstream(cur) == nil
					if err := tx.SetUpstream(ctx, &cur, vis, "", 0); err != nil {
						return err
					}
					return release.UpstreamChanged(ctx, tx, admin, cur, fitBefore)
				})
			})
		}
		land := func(version string) {
			t.Helper()
			b := landUpstream(t, en, u, "json", version, "v2.0.0")
			must(t, func() error { // DuckDB's signature, which a passthrough channel serves
				return store.ExecRaw(ctx, en.st, "UPDATE builds SET origin_signature = ? WHERE id = ?", make([]byte, 256), b.ID)
			})
		}
		pass := func() {
			(&release.Placer{Service: en.rel, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, false)
		}
		released := func(version string) []store.Candidate {
			t.Helper()
			rs, err := en.st.ListReleases(ctx, ch.ID, "json")
			if err != nil {
				t.Fatal(err)
			}
			return slices.DeleteFunc(rs, func(r store.Candidate) bool { return r.PackageVersion != version })
		}
		served := func() string {
			t.Helper()
			c, err := en.st.GetChannel(ctx, "acme", "mirror")
			if err != nil {
				t.Fatal(err)
			}
			snap, err := (&release.Snapshots{Store: en.st}).Get(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			if f := snap.Flat("v2.0.0", "linux_amd64", "json", release.PublicOnly); f != nil {
				return f.PackageVersion
			}
			return ""
		}
		due := func() bool {
			t.Helper()
			fs, err := en.st.DueFollows(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			return slices.ContainsFunc(fs, func(f store.DueFollow) bool { return f.ChannelID == ch.ID && f.Source == src })
		}

		// private: a build lands; a pass places nothing and records no look
		change(store.Private)
		land("1.0")
		clock = clock.Add(10 * time.Minute) // past the look's skew
		pass()
		if rs := released("1.0"); len(rs) != 0 {
			t.Fatalf("placed while its upstream is private: %+v", rs)
		}
		if !due() {
			t.Fatal("a look recorded while its upstream is private: the follow is not due")
		}
		// public again: placed, public, served
		change(store.Public)
		pass()
		if rs := released("1.0"); len(rs) != 1 || rs[0].Visibility != store.Public || served() != "1.0" {
			t.Fatalf("once public: %+v, served %q", rs, served())
		}

		// a look that reads the upstream fit, then a change to private before its insert
		land("1.1")
		clock = clock.Add(10 * time.Minute)
		var once sync.Once
		release.SetBeforeInsert(en.rel, func(string, []string) { once.Do(func() { change(store.Private) }) })
		pass()
		release.SetBeforeInsert(en.rel, nil)
		if rs := released("1.1"); len(rs) != 0 {
			t.Fatalf("placed by a look the change to private came within: %+v", rs)
		}
		// public again: looked at afresh, placed and served
		change(store.Public)
		if !due() {
			t.Fatal("not looked at afresh once its upstream fits again")
		}
		pass()
		if rs := released("1.1"); len(rs) != 1 || rs[0].Visibility != store.Public || served() != "1.1" {
			t.Fatalf("once public again: %+v, served %q", rs, served())
		}
	})
}
