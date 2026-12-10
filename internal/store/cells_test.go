package store_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 5b-1 (post-PR review): a build's body leaving the catalogue (the trim's unland, the
// collector's deletion past its cutoff, an eviction, a purge) clears the ETags of its upstream's
// cells that hold it (landed, unchanged, failed keeping it), so their next run fetches it again; a
// refusal's record naming it (taken_back, conflict, blocked, rejected) keeps its ETag, so a refused
// body is not downloaded again while the source answers the same.
func TestForgetCells(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return clock }
		tn, _ := fixture(t, s)
		u := testUpstream(t, s, tn, "core")
		outcomes := []string{store.CellLanded, store.CellUnchanged, store.CellFailed, store.CellTakenBack, store.CellConflict,
			store.CellBlocked, store.CellRejected}
		holds := map[string]bool{store.CellLanded: true, store.CellUnchanged: true, store.CellFailed: true}
		for i, c := range []struct {
			what string
			gone func(t *testing.T, b store.Build)
		}{
			{"the trim's unland", func(t *testing.T, b store.Build) {
				inTx(t, s, func(tx *store.Tx) error { return tx.SetLanded(ctx, b.ID) })
				if n, err := s.Unland(ctx, []string{b.ID}); err != nil || n != 1 {
					t.Fatalf("unlanded: %d %v", n, err)
				}
			}},
			{"the collector", func(t *testing.T, b store.Build) {
				if ok, err := s.DeleteBuild(ctx, b.ID, clock.Add(time.Hour)); err != nil || !ok {
					t.Fatalf("collected: %v %v", ok, err)
				}
			}},
			{"an eviction", func(t *testing.T, b store.Build) {
				if ok, err := s.EvictBuild(ctx, b.ID); err != nil || !ok {
					t.Fatalf("evicted: %v %v", ok, err)
				}
			}},
			{"a purge", func(t *testing.T, b store.Build) {
				inTx(t, s, func(tx *store.Tx) error { _, err := tx.PurgeBuild(ctx, "", b.ID); return err })
			}},
		} {
			t.Run(c.what, func(t *testing.T) {
				name := fmt.Sprintf("geo%d", i)
				b := cppBuild(tn, name, "1.0", fmt.Sprint(i))
				b.Source, b.Origin = store.UpstreamSource(u.ID), store.OriginUpstream
				inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) })
				for j, o := range outcomes {
					inTx(t, s, func(tx *store.Tx) error {
						return tx.PutCell(ctx, store.UpstreamCell{UpstreamID: u.ID, DuckDBVersion: fmt.Sprintf("v2.0.%d", j), Platform: "linux_amd64",
							Name: name, ETag: `"e"`, BodyHash: b.BodyHash, Outcome: o, Detail: "x", FetchedAt: clock})
					})
				}
				// another body's cell of the name keeps its ETag
				inTx(t, s, func(tx *store.Tx) error {
					return tx.PutCell(ctx, store.UpstreamCell{UpstreamID: u.ID, DuckDBVersion: "v2.1.0", Platform: "linux_amd64", Name: name,
						ETag: `"o"`, BodyHash: cppBuild(tn, name, "2.0", "f").BodyHash, Outcome: store.CellLanded, FetchedAt: clock})
				})
				c.gone(t, b)
				for j, o := range outcomes {
					n, err := store.CountRaw(ctx, s, "upstream_cells", "upstream_id = ? AND name = ? AND duckdb_version = ? AND etag IS NOT NULL",
						u.ID, name, fmt.Sprintf("v2.0.%d", j))
					if err != nil || (n == 1) == holds[o] {
						t.Errorf("%s's cell keeps its ETag: %v (%v)", o, n == 1, err)
					}
				}
				if n, err := store.CountRaw(ctx, s, "upstream_cells", "upstream_id = ? AND name = ? AND duckdb_version = 'v2.1.0' AND etag IS NOT NULL",
					u.ID, name); err != nil || n != 1 {
					t.Errorf("another body's cell lost its ETag: %d %v", n, err)
				}
			})
		}
	})
}

// Spec 0053 phase 5b-1 (post-PR review): a fetch writes its record of a cell over the record it
// started from, a compare-and-set on the ETag: the same ETag (none: NULL-safe) is written over; one
// cleared or changed meanwhile, a record gone, or a record where there was none leaves the stored
// record as it is.
func TestPutCellOver(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		clock := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		tn, _ := fixture(t, s)
		u := testUpstream(t, s, tn, "core")
		cell := func(etag, outcome string) store.UpstreamCell {
			return store.UpstreamCell{UpstreamID: u.ID, DuckDBVersion: "v2.0.0", Platform: "linux_amd64", Name: "geo", ETag: etag,
				BodyHash: cppBuild(tn, "geo", "1.0", "a").BodyHash, Outcome: outcome, FetchedAt: clock}
		}
		over := func(c, prev store.UpstreamCell) bool {
			t.Helper()
			var ok bool
			inTx(t, s, func(tx *store.Tx) error {
				var err error
				ok, err = tx.PutCellOver(ctx, c, prev)
				return err
			})
			return ok
		}
		stored := func() store.UpstreamCell {
			t.Helper()
			var c store.UpstreamCell
			inTx(t, s, func(tx *store.Tx) error {
				var err error
				c, err = tx.GetCell(ctx, u.ID, "v2.0.0", "linux_amd64", "geo")
				return err
			})
			return c
		}
		// none before: inserted; a record where the fetch saw none: left
		if !over(cell(`"1"`, store.CellTakenBack), store.UpstreamCell{}) || stored().ETag != `"1"` {
			t.Fatalf("a first record: %+v", stored())
		}
		if over(cell(`"2"`, store.CellLanded), store.UpstreamCell{}) || stored().ETag != `"1"` {
			t.Fatalf("a record written over one the fetch did not see: %+v", stored())
		}
		// the same ETag: written over
		prev := stored()
		if !over(cell(`"2"`, store.CellTakenBack), prev) || stored().ETag != `"2"` {
			t.Fatalf("over the same ETag: %+v", stored())
		}
		// cleared meanwhile (a lift): the 304's record with the old ETag is not written back
		prev = stored()
		noErr(t, store.ExecRaw(ctx, s, "UPDATE upstream_cells SET etag = NULL WHERE upstream_id = ?", u.ID))
		if over(prev, prev) || stored().ETag != "" {
			t.Fatalf("an ETag cleared meanwhile restored: %+v", stored())
		}
		// none stored and none started from: written over (NULL-safe)
		prev = stored()
		if !over(cell(`"3"`, store.CellLanded), prev) || stored().ETag != `"3"` || stored().Outcome != store.CellLanded {
			t.Fatalf("over a record without an ETag: %+v", stored())
		}
		// changed meanwhile (another fetch): left
		if over(cell("", store.CellFailed), prev) || stored().ETag != `"3"` {
			t.Fatalf("over a record another fetch wrote: %+v", stored())
		}
		// gone meanwhile (the cell left the matrix): nothing written
		prev = stored()
		inTx(t, s, func(tx *store.Tx) error { return tx.DeleteCell(ctx, u.ID, "v2.0.0", "linux_amd64", "geo") })
		if over(cell(`"4"`, store.CellLanded), prev) {
			t.Fatal("a record written over a cell gone")
		}
		if n, _ := store.CountRaw(ctx, s, "upstream_cells", "upstream_id = ?", u.ID); n != 0 {
			t.Fatalf("cells: %d", n)
		}
	})
}
