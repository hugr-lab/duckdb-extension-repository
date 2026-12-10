package release_test

import (
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-6 (P25): a server administrator's change that leaves a passthrough channel's
// duckdb-core upstream unfit (private, lazy) proceeds and keeps the follow; while
// store.PassthroughUpstream fails for it the channel serves nothing, and it serves again by itself
// once the upstream fits; once the upstream is removed it serves nothing.
func TestPassthroughUnfit(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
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
		b := landUpstream(t, en, u, "json", "1.0", "v2.0.0")
		must(t, func() error {
			return store.ExecRaw(ctx, en.st, "UPDATE builds SET origin_signature = ? WHERE id = ?", make([]byte, 256), b.ID)
		})
		// the run's arrival: placed at once in the passthrough channel following it (P22)
		if err := en.rel.PlaceArrivals(ctx, store.UpstreamSource(u.ID), []string{"json"}, ""); err != nil {
			t.Fatal(err)
		}
		snaps := &release.Snapshots{Store: en.st}
		served := func() bool {
			t.Helper()
			ch, err := en.st.GetChannel(ctx, "acme", "mirror")
			if err != nil {
				t.Fatal(err)
			}
			snap, err := snaps.Get(ctx, ch)
			if err != nil {
				t.Fatal(err)
			}
			return snap.Flat("v2.0.0", "linux_amd64", "json", release.Everything) != nil
		}
		if !served() {
			t.Fatal("the passthrough channel serves nothing of its fitting upstream")
		}
		// a change of the upstream, as the upstream service makes it: the record, then the channels
		// that take it bumped
		change := func(fn func(tx *store.Tx, cur *store.Upstream) error) {
			t.Helper()
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					cur, err := tx.GetUpstreamByID(ctx, u.ID)
					if err != nil {
						return err
					}
					if err := fn(tx, &cur); err != nil {
						return err
					}
					ids, err := tx.ChannelsTaking(ctx, store.UpstreamSource(u.ID))
					if err != nil {
						return err
					}
					for _, id := range ids {
						if err := tx.BumpReleaseVersion(ctx, id); err != nil {
							return err
						}
					}
					return nil
				})
			})
		}
		for _, c := range []struct {
			what       string
			unfit, fit func(tx *store.Tx, cur *store.Upstream) error
		}{
			{"private", func(tx *store.Tx, cur *store.Upstream) error { return tx.SetUpstream(ctx, cur, store.Private, "", 0) },
				func(tx *store.Tx, cur *store.Upstream) error { return tx.SetUpstream(ctx, cur, store.Public, "", 0) }},
			{"lazy", func(tx *store.Tx, cur *store.Upstream) error {
				return tx.SetUpstreamFetchMode(ctx, cur, store.FetchLazy, 0)
			},
				func(tx *store.Tx, cur *store.Upstream) error {
					return tx.SetUpstreamFetchMode(ctx, cur, store.FetchEager, 0)
				}},
		} {
			change(c.unfit)
			if served() {
				t.Errorf("%s: the passthrough channel serves its unfit upstream's build", c.what)
			}
			if fs, err := en.rel.Follows(ctx, admin, "acme", "mirror"); err != nil || len(fs) != 1 {
				t.Errorf("%s: the follow kept: %+v %v", c.what, fs, err)
			}
			change(c.fit)
			if !served() {
				t.Errorf("%s: the passthrough channel does not recover once its upstream fits again", c.what)
			}
		}
		// removed: nothing served
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error {
				cur, err := tx.GetUpstreamByID(ctx, u.ID)
				if err != nil {
					return err
				}
				ids, err := tx.ChannelsTaking(ctx, store.UpstreamSource(u.ID))
				if err != nil {
					return err
				}
				if err := tx.DeleteUpstream(ctx, cur, 0); err != nil {
					return err
				}
				for _, id := range ids {
					if err := tx.BumpReleaseVersion(ctx, id); err != nil {
						return err
					}
				}
				return nil
			})
		})
		if served() {
			t.Error("the passthrough channel serves its removed upstream's build")
		}
	})
}
