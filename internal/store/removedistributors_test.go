package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0062 (spec 0053 phase 2) on a level-61 database that holds a tenant with an expected
// holder and a minimum hold, a marked distributor's publisher and a removed one, distributor
// weeks, usage received, an upstream that forwards no usage and its forwarding run: the five tables
// and the five columns are gone, the tenant, the publisher and the upstream are read and written
// without them, and a level-61 binary no longer runs here (min_reader 62).
func TestMigrationRemoveDistributors(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 61); err != nil {
			t.Fatal(err)
		}
		now := store.TimeArg(s, time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
		const tid, cid, pid, uid = "t0000000-0000-0000-0000-000000000000", "c0000000-0000-0000-0000-000000000000",
			"p0000000-0000-0000-0000-000000000000", "u0000000-0000-0000-0000-000000000000"
		for _, q := range [][]any{
			{"INSERT INTO tenants (id, name, display_name, state, created_at, version, holder_id, distributor_hold_seconds) " +
				"VALUES (?, 'acme', '', 'active', ?, 1, 'org-1', 3600)", tid, now},
			{"INSERT INTO channels (id, tenant_id, name, kind, created_at, version, release_version) VALUES (?, ?, 'prod', 'signed', ?, 1, 1)", cid, tid, now},
			{"INSERT INTO publishers (id, tenant_id, name, created_at, created_by, hold_seconds, distributor, license_keys) " +
				"VALUES (?, ?, 'enterest-ci', ?, 'os:1:t', 60, 'enterest', ?)", pid, tid, now, true},
			{"INSERT INTO removed_distributor_publishers (tenant_id, publisher_id, name, distributor, removed_at, removed_by) " +
				"VALUES (?, 'd0000000-0000-0000-0000-000000000000', 'old-ci', 'enterest', ?, 'os:1:t')", tid, now},
			{"INSERT INTO distributor_weeks (distributor, package_type, week, name, downloads, public_downloads, withheld) " +
				"VALUES ('enterest', 'duckdb_extension', '2026-11-30', 'geo', 9, 2, ?)", false},
			{"INSERT INTO distributor_weeks_done (week, min_tenants, done_at) VALUES ('2026-11-30', 3, ?)", now},
			{"INSERT INTO upstreams (id, tenant_id, name, kind, prefix, channel_id, mode, visibility, state, version, request_dry_run, created_at, created_by, usage) " +
				"VALUES (?, ?, 'repo', 'repository', 'https://r.example', ?, 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t', 'off')", uid, tid, cid, false, now},
			{"INSERT INTO usage_forwards (upstream_id, tenant_id, last_run_at, last_result) VALUES (?, ?, ?, '{}')", uid, tid, now},
			{"INSERT INTO usage_received (tenant_id, channel_id, sender, day, name, package_version, event, counter, users, value) " +
				"VALUES (?, ?, 'x', '2026-12-06', 'geo', '1.0', 'load', '', 0, 4)", tid, cid},
		} {
			if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
				t.Fatalf("%s: %v", q[0], err)
			}
		}
		if err := store.MigrateTo(ctx, s, store.LastBeforeClean); err != nil {
			t.Fatal(err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 62 AND min_reader = 62"); err != nil || n != 1 {
			t.Fatalf("migration 0062 needs a reader at 62: %d %v", n, err)
		}
		for _, table := range []string{"removed_distributor_publishers", "distributor_weeks", "distributor_weeks_done", "usage_received", "usage_forwards"} {
			if _, err := store.CountRaw(ctx, s, table, "1 = 1"); err == nil {
				t.Errorf("%s is still there", table)
			}
		}
		for _, c := range [][2]string{{"tenants", "holder_id"}, {"tenants", "distributor_hold_seconds"}, {"publishers", "distributor"},
			{"publishers", "license_keys"}, {"upstreams", "usage"}} {
			if _, err := store.CountRaw(ctx, s, c[0], c[1]+" IS NOT NULL"); err == nil {
				t.Errorf("%s.%s is still there", c[0], c[1])
			}
		}
		if tn, err := s.GetTenant(ctx, "acme"); err != nil || tn.ID != tid {
			t.Fatalf("the tenant: %+v %v", tn, err)
		}
		// the publisher and the upstream from before, the publisher's hold kept; a publisher written since
		inTx(t, s, func(tx *store.Tx) error {
			if u, err := tx.GetUpstreamAt63(ctx, tid, "repo"); err != nil || u.ID != uid {
				t.Errorf("the upstream from before: %+v %v", u, err)
			}
			p, err := tx.GetPublisher(ctx, tid, "enterest-ci")
			if err == nil && (p.ID != pid || p.Hold != time.Minute) {
				t.Errorf("the publisher from before: %+v", p)
			}
			if err != nil {
				return err
			}
			return tx.InsertPublisher(ctx, &store.Publisher{TenantID: tid, Name: "ci", CreatedBy: "os:1:t"})
		})
		if ta, err := s.GetTenantAuth(ctx, tid); err != nil || len(ta.Publishers) != 2 {
			t.Fatalf("the tenant's publishers: %+v %v", ta.Publishers, err)
		}
		if hold, err := s.SourceHold(ctx, store.PublisherSource(pid)); err != nil || hold != time.Minute {
			t.Fatalf("its hold, without the tenant's minimum: %s %v", hold, err)
		}
		if err := store.CheckAs(ctx, s, 61); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-61 binary on a level-62 database: %v", err)
		}
	})
}
