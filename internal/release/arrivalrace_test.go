package release_test

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 4c (review): two arrivals racing. A look chooses 1.0 for prod's auto rule; before
// its insert, 1.1 arrives and is placed; the insert, under prod's lock, finds the newer version live
// and makes nothing, so 1.0 never becomes prod's current, and the pass after places nothing more.
func TestArrivalRaceNewerLive(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "tresor", "publisher:ci", "auto"); err != nil {
			t.Fatal(err)
		}
		p.publish(t, cpp("1.0"))
		prod, err := p.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		src := store.PublisherSource(p.ci.ID)
		var once sync.Once
		release.SetBeforeInsert(p.rel, func(name string, vs []string) {
			if name != "tresor" || !slices.Equal(vs, []string{"1.0"}) {
				return
			}
			once.Do(func() { // another arrival, placed meanwhile
				p.publish(t, cpp("1.1"))
				if err := p.rel.PlaceArrivals(ctx, prod.TenantID, src, []string{"tresor"}, ""); err != nil {
					t.Error(err)
				}
			})
		})
		defer release.SetBeforeInsert(p.rel, nil)
		if err := p.rel.PlaceArrivals(ctx, prod.TenantID, src, []string{"tresor"}, ""); err != nil {
			t.Fatal(err)
		}
		if got := p.prod(t); got != "1.1@v2.0.0:active" {
			t.Fatalf("prod after the race: %q", got)
		}
		p.pass(t, true)
		if got := p.prod(t); got != "1.1@v2.0.0:active" {
			t.Fatalf("prod after a pass: %q", got)
		}
	})
}

// Spec 0053 phase 4c (review): the race when the source is an upstream, whose versions (commit
// hashes) are ordered by what its cells hold, read again in the insert's transaction
// (Tx.SourceBuilds, Tx.CellBodies): the look chooses f0e1d2c, the upstream's cell then holds
// 0a1b2c3 (a string sorting lower), placed meanwhile; f0e1d2c is not made, prod serves 0a1b2c3.
func TestArrivalRaceUpstreamOrder(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		prod, err := p.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		u := store.Upstream{TenantID: prod.TenantID, Name: "theirs", Kind: store.UpstreamRepo, Prefix: "https://repo.example/acme/stable",
			ChannelID: prod.ID, Mode: store.ModeMirror, FetchMode: store.FetchEager, Visibility: store.Public, State: store.UpstreamActive,
			CreatedBy: "os:1:t"}
		must(t, func() error {
			return p.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertUpstream(ctx, &u) })
		})
		src := store.UpstreamSource(u.ID)
		land := func(version, hash string) {
			t.Helper()
			b := store.Build{TenantID: prod.TenantID, Source: src, Name: "json", PackageVersion: version, Platform: "linux_amd64",
				ABI: store.ABICPP, DuckDBVersion: "v2.0.0", BodyHash: hash, Origin: store.OriginUpstream, Visibility: store.Public,
				Checked: true, CreatedBy: "system:upstream:acme/theirs"}
			must(t, func() error {
				return p.st.InTx(ctx, "", func(tx *store.Tx) error {
					if err := tx.FindOrInsertBuild(ctx, &b); err != nil {
						return err
					}
					return tx.PutCell(ctx, store.UpstreamCell{UpstreamID: u.ID, DuckDBVersion: "v2.0.0", Platform: "linux_amd64", Name: "json",
						BodyHash: hash, Outcome: store.CellLanded, FetchedAt: time.Now()})
				})
			})
		}
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "json", "upstream:theirs", "auto"); err != nil {
			t.Fatal(err)
		}
		land("f0e1d2c", strings.Repeat("a", 64))
		var once sync.Once
		release.SetBeforeInsert(p.rel, func(name string, vs []string) {
			if name != "json" || !slices.Equal(vs, []string{"f0e1d2c"}) {
				return
			}
			once.Do(func() { // the upstream's next build, landed and placed meanwhile
				land("0a1b2c3", strings.Repeat("b", 64))
				if err := p.rel.PlaceArrivals(ctx, prod.TenantID, src, []string{"json"}, ""); err != nil {
					t.Error(err)
				}
			})
		})
		defer release.SetBeforeInsert(p.rel, nil)
		if err := p.rel.PlaceArrivals(ctx, prod.TenantID, src, []string{"json"}, ""); err != nil {
			t.Fatal(err)
		}
		rs, err := p.st.ListReleases(ctx, prod.ID, "json")
		if err != nil {
			t.Fatal(err)
		}
		if len(rs) != 1 || rs[0].PackageVersion != "0a1b2c3" || rs[0].State != store.ReleaseActive {
			t.Fatalf("prod's json after the race: %+v", rs)
		}
	})
}

// Spec 0053 phase 4c (review): a completion raced. prod holds 1.0 for v2.0.0 and starts serving
// v2.1.0; its look chooses 1.0's build for v2.1.0 (a completion, current then) and 1.1 (new); before
// the inserts 1.1 is placed by hand. The completion is not made current: it is not made then, and the
// pass after places it not current, 1.1 staying current.
func TestArrivalRaceCompletion(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		must(t, func() error {
			_, err := p.ten.AddVersion(ctx, admin, "v2.1.0", "release", []string{"v1.5.6", "v2.0.0"})
			return err
		})
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "tresor", "publisher:ci", "auto"); err != nil {
			t.Fatal(err)
		}
		prod, err := p.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		src := store.PublisherSource(p.ci.ID)
		p.toCat(t, "tresor", cpp("1.0"))
		if err := p.rel.PlaceArrivals(ctx, prod.TenantID, src, []string{"tresor"}, ""); err != nil {
			t.Fatal(err)
		}
		must(t, func() error {
			_, err := p.ten.SetChannelVersions(ctx, admin, "acme", "prod", []string{"v2.1.0"}, nil)
			return err
		})
		on21 := func(v string) extfile.Metadata {
			m := cpp(v)
			m.DuckDBVersion = "v2.1.0"
			return m
		}
		p.toCat(t, "tresor", on21("1.1"))
		var once sync.Once
		release.SetBeforeInsert(p.rel, func(name string, vs []string) {
			if name != "tresor" || !slices.Contains(vs, "1.0") {
				return
			}
			once.Do(func() {
				if _, _, err := p.rel.Place(ctx, admin, "acme", "prod", "tresor", release.PlaceOptions{Source: "publisher:ci", Version: "1.1"}); err != nil {
					t.Error(err)
				}
			})
		})
		defer release.SetBeforeInsert(p.rel, nil)
		p.toCat(t, "tresor", on21("1.0"))
		if err := p.rel.PlaceArrivals(ctx, prod.TenantID, src, []string{"tresor"}, ""); err != nil {
			t.Fatal(err)
		}
		seqs := func() map[string]int64 {
			t.Helper()
			rs, err := p.st.ListReleases(ctx, prod.ID, "tresor")
			if err != nil {
				t.Fatal(err)
			}
			out := map[string]int64{}
			for _, r := range rs {
				out[r.PackageVersion+"@"+r.Slot] = r.Seq
			}
			return out
		}
		got := seqs()
		if _, made := got["1.0@v2.1.0"]; made || got["1.1@v2.1.0"] == 0 {
			t.Fatalf("after the race: %v", got)
		}
		release.SetBeforeInsert(p.rel, nil)
		p.pass(t, true)
		got = seqs()
		if seq, made := got["1.0@v2.1.0"]; !made || seq != 0 || got["1.1@v2.1.0"] == 0 {
			t.Fatalf("after the pass, 1.0 completed not current, 1.1 current: %v", got)
		}
	})
}
