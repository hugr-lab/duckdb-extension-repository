package store_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 5c-2 (P33): the server's read of downloads by source, across tenants, aggregated in
// SQL by each dimension: the sources named or every one, a channel grouped with its tenant, the
// package type, the days, installers summed and none by DuckDB version, a deleting tenant left out,
// the sources read in chunks and merged, and the row bound on the aggregated rows.
func TestSourceDownloads(t *testing.T) {
	defer pkgtype.RegisterForTest("test_package")()
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tenant := func(name string) store.Tenant {
			t.Helper()
			tn := store.Tenant{Name: name}
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.CreateTenant(ctx, &tn) }); err != nil {
				t.Fatal(err)
			}
			return tn
		}
		channel := func(tn store.Tenant, name, typ string) store.Channel {
			t.Helper()
			ch := store.Channel{TenantID: tn.ID, Name: name, Kind: store.ChannelSigned, PackageType: typ}
			if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.CreateChannel(ctx, &ch) }); err != nil {
				t.Fatal(err)
			}
			return ch
		}
		acme, other, gone := tenant("acme"), tenant("other"), tenant("gone")
		prod, drivers, oprod, gprod := channel(acme, "prod", ""), channel(acme, "drivers", "test_package"), channel(other, "prod", ""),
			channel(gone, "prod", "")
		up, own := "upstream:u1", store.TenantSource(acme.ID)
		rawSource(t, s, "u1", "core") // every stored source has its row: the read of every source names them
		k := func(ch store.Channel, src, name, version, platform, duckdb, day string, auth bool) store.DownloadKey {
			return store.DownloadKey{TenantID: ch.TenantID, ChannelID: ch.ID, Source: src, Name: name, PackageVersion: version,
				Platform: platform, DuckDBVersion: duckdb, Day: day, Authenticated: auth}
		}
		if _, err := s.AddDownloadCounts(ctx, map[store.DownloadKey]int64{
			k(prod, up, "json", "1.0", "linux_amd64", "v2.0.0", "2026-10-20", true):   3,
			k(prod, up, "json", "1.0", "linux_amd64", "v2.0.0", "2026-10-20", false):  2,
			k(prod, up, "json", "1.1", "osx_arm64", "v2.0.1", "2026-10-21", false):    5,
			k(oprod, up, "json", "1.0", "linux_amd64", "v2.0.0", "2026-10-20", true):  7,
			k(oprod, own, "acl", "2.0", "linux_amd64", "v2.0.0", "2026-10-21", false): 11,
			k(prod, own, "acl", "2.0", "linux_amd64", "v2.0.0", "2026-10-21", true):   13,
			k(gprod, up, "json", "1.0", "linux_amd64", "v2.0.0", "2026-10-20", false): 100,
			k(drivers, own, "drv", "1.0", "linux_amd64", "", "2026-10-20", false):     1000,
			// a count without its source, as no store since 4a holds: no source names it, and the read
			// of every source leaves it out, named or not
			k(prod, "", "json", "0.9", "linux_amd64", "v2.0.0", "2026-10-20", false): 17,
			k(prod, up, "json", "1.0", "linux_amd64", "v2.0.0", "2026-09-01", false): 10000,
		}); err != nil {
			t.Fatal(err)
		}
		ik := func(ch store.Channel, src, name, version, day string) store.InstallerKey {
			return store.InstallerKey{TenantID: ch.TenantID, ChannelID: ch.ID, Source: src, Name: name, PackageVersion: version,
				Platform: "linux_amd64", Day: day}
		}
		for day, ins := range map[string]map[store.InstallerKey]int64{
			"2026-10-20": {ik(prod, up, "json", "1.0", "2026-10-20"): 2, ik(oprod, up, "json", "1.0", "2026-10-20"): 4,
				ik(gprod, up, "json", "1.0", "2026-10-20"): 50},
			"2026-10-21": {ik(oprod, own, "acl", "2.0", "2026-10-21"): 1, ik(prod, up, "json", "1.0", "2026-10-21"): 8},
		} {
			if err := s.PutDaily(ctx, day, store.Daily{Installers: ins}); err != nil {
				t.Fatal(err)
			}
		}
		// spec 0019: a tenant whose deletion started counts for nothing
		if err := store.ExecRaw(ctx, s, "UPDATE tenants SET deleting_at = ? WHERE id = ?", store.TimeArg(s, time.Now().UTC()), gone.ID); err != nil {
			t.Fatal(err)
		}

		read := func(q store.SourceStatsQuery) []string {
			t.Helper()
			q.From, q.To = "2026-10-01", "2026-10-31"
			switch q.PackageType {
			case "-": // every type
				q.PackageType = ""
			case "":
				q.PackageType = pkgtype.DuckDBExtension
			}
			if q.Limit == 0 {
				q.Limit = 100
			}
			rows, err := s.SourceDownloads(ctx, q)
			if err != nil {
				t.Fatalf("%+v: %v", q, err)
			}
			var out []string
			for _, r := range rows {
				out = append(out, fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s %d/%d/%d", r.Day, r.Tenant, r.Channel, r.Source, r.Name,
					r.PackageVersion, r.Platform, r.DuckDBVersion, r.Count, r.Authenticated, r.Installers))
			}
			return out
		}
		check := func(name string, q store.SourceStatsQuery, want ...string) {
			t.Helper()
			if got := read(q); !slices.Equal(got, want) {
				t.Errorf("%s:\n got %q\nwant %q", name, got, want)
			}
		}
		check("every source, by source", store.SourceStatsQuery{Group: []string{"source"}},
			"|||"+own+"|||| 24/13/1", "|||"+up+"|||| 17/10/14")
		check("one source by tenant", store.SourceStatsQuery{Sources: []string{up}, Group: []string{"tenant"}},
			"|acme|||||| 10/3/10", "|other|||||| 7/7/4")
		check("a channel with its tenant", store.SourceStatsQuery{Sources: []string{up}, Group: []string{"channel"}},
			"|acme|prod||||| 10/3/10", "|other|prod||||| 7/7/4")
		check("two sources by day", store.SourceStatsQuery{Sources: []string{up, own, up}, Group: []string{"day"}},
			"2026-10-20||||||| 12/10/6", "2026-10-21||||||| 29/13/9")
		check("by version", store.SourceStatsQuery{Sources: []string{up}, Group: []string{"extension", "version"}},
			"||||json|1.0|| 12/10/14", "||||json|1.1|| 5/0/0")
		check("by platform", store.SourceStatsQuery{Sources: []string{up}, Group: []string{"platform"}},
			"||||||linux_amd64| 12/10/14", "||||||osx_arm64| 5/0/0")
		check("by DuckDB version: no installers", store.SourceStatsQuery{Sources: []string{up}, Group: []string{"duckdb_version"}},
			"|||||||v2.0.0 12/10/0", "|||||||v2.0.1 5/0/0")
		check("every type", store.SourceStatsQuery{Sources: []string{own}, Group: []string{"tenant"}, PackageType: "-"},
			"|acme|||||| 1013/13/0", "|other|||||| 11/0/1")
		check("another type", store.SourceStatsQuery{Sources: []string{own}, Group: []string{"extension"}, PackageType: "test_package"},
			"||||drv||| 1000/0/0")
		check("a source with none", store.SourceStatsQuery{Sources: []string{"upstream:none"}, Group: []string{"day"}})
		// past MaxNamesIn sources, read in chunks: a key two chunks bring is summed (the downloads and the
		// installers of 2026-10-21: the tenant's source is in the first chunk, the upstream's in the
		// last); more sources than SQL Server's 2,100 parameters, which one query could not name
		many := []string{up, own}
		for i := range 2100 {
			many = append(many, fmt.Sprintf("upstream:a%04d", i))
		}
		check("sources in chunks", store.SourceStatsQuery{Sources: many, Group: []string{"day"}},
			"2026-10-20||||||| 12/10/6", "2026-10-21||||||| 29/13/9")
		// chunks of two: a source named twice is read once, though its two names would fall into two
		// chunks; every source, its four rows past one chunk, read without a source condition
		restore := store.SetSourceStatsChunk(2)
		check("a source twice across a chunk's end", store.SourceStatsQuery{Sources: []string{up, own, up}, Group: []string{"day"}},
			"2026-10-20||||||| 12/10/6", "2026-10-21||||||| 29/13/9")
		check("every source past one chunk", store.SourceStatsQuery{Group: []string{"source"}},
			"|||"+own+"|||| 24/13/1", "|||"+up+"|||| 17/10/14")
		restore()
		// the bound is on the rows answered: more stored rows than it, aggregated under it, answer
		check("aggregated under the bound", store.SourceStatsQuery{Group: []string{"source"}, Limit: 2},
			"|||"+own+"|||| 24/13/1", "|||"+up+"|||| 17/10/14")
		for _, q := range []store.SourceStatsQuery{
			{Group: []string{"source"}, Limit: 1},
			{Group: []string{"nope"}},
			{},
		} {
			q.From, q.To = "2026-10-01", "2026-10-31"
			if q.Limit == 0 {
				q.Limit = 100
			}
			if _, err := s.SourceDownloads(ctx, q); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%+v: %v, want ErrInvalid", q, err)
			}
		}
	})
}
