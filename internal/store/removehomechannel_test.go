package store_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0066 (spec 0053 phase 4d) on a level-65 store holding an upstream with its home channel
// and a hold, a publisher with a hold, a held build, a follow's skip rows, rules without a mode and
// decisions: the home channel, the holds, the build's availability and the skip rows are gone; a rule
// without a mode becomes its follow's where the channel follows its source, manual otherwise; a
// channel's dismissal (of a follow's skip) goes, the tenant's and a skip stay; the rows are read and
// written without the dropped columns, and a level-65 binary no longer runs here (min_reader 66).
func TestMigrationRemoveHomeChannel(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 65); err != nil {
			t.Fatal(err)
		}
		now := store.TimeArg(s, time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))
		id := func(k string) string { return k + "0000000-0000-0000-0000-000000000000" }
		tid, prod, dev, pid, uid := id("t"), id("c"), id("d"), id("p"), id("u")
		up, pub := store.UpstreamSource(uid), store.PublisherSource(pid)
		for _, q := range [][]any{
			{"INSERT INTO tenants (id, name, display_name, state, created_at, version) VALUES (?, 'acme', '', 'active', ?, 1)", tid, now},
			{"INSERT INTO channels (id, tenant_id, name, kind, created_at, version, release_version) VALUES (?, ?, 'prod', 'signed', ?, 1, 1)", prod, tid, now},
			{"INSERT INTO channels (id, tenant_id, name, kind, created_at, version, release_version) VALUES (?, ?, 'dev', 'signed', ?, 1, 1)", dev, tid, now},
			{"INSERT INTO publishers (id, tenant_id, name, created_at, created_by, hold_seconds) VALUES (?, ?, 'ci', ?, 'os:1:t', 60)", pid, tid, now},
			{"INSERT INTO upstreams (id, tenant_id, name, kind, channel_id, mode, visibility, state, version, request_dry_run, created_at, " +
				"created_by, hold_seconds) VALUES (?, ?, 'core', 'duckdb-core', ?, 'mirror', 'public', 'active', 1, ?, ?, 'os:1:t', 60)",
				uid, tid, prod, false, now},
			{"INSERT INTO builds (id, tenant_id, source, name, package_version, platform, abi, duckdb_version, slot, body_hash, origin, " +
				"created_at, created_by, checked, available_at) VALUES (?, ?, ?, 'geo', '1.0', 'linux_amd64', 'cpp', 'v2.0.0', 'v2.0.0', ?, " +
				"'publication', ?, 'os:1:t', ?, ?)", id("b"), tid, pub, strings.Repeat("1", 64), now, true, now},
			{"INSERT INTO channel_follows (channel_id, source, mode, set_by, set_at) VALUES (?, ?, 'auto', 'os:1:t', ?)", prod, up, now},
			{"INSERT INTO follow_skips (channel_id, source, name, reason) VALUES (?, ?, 'acl', 'a rule of the channel names another source')", prod, up},
			// rules without a mode: of a source the channel follows, and of one it does not; a rule with one
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'json', ?, '', 'os:1:t', ?)", prod, up, now},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'acl', ?, '', 'os:1:t', ?)", prod, pub, now},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'geo', ?, '', 'os:1:t', ?)", dev, up, now},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'tile', ?, 'auto', 'os:1:t', ?)", dev, pub, now},
			// a channel's dismissal (of the follow's skip), the tenant's, and a skip
			{"INSERT INTO decisions (id, tenant_id, package_type, channel_id, kind, source, name, situation, version, decided_by, decided_at) " +
				"VALUES (?, ?, 'duckdb_extension', ?, 'dismiss', ?, 'acl', '\"x\"', 1, 'os:1:t', ?)", id("e"), tid, prod, up, now},
			{"INSERT INTO decisions (id, tenant_id, package_type, kind, source, name, situation, version, decided_by, decided_at) " +
				"VALUES (?, ?, 'duckdb_extension', 'dismiss', ?, 'geo', '[]', 1, 'os:1:t', ?)", id("f"), tid, pub, now},
			{"INSERT INTO decisions (id, tenant_id, package_type, channel_id, kind, source, name, package_version, version, decided_by, decided_at) " +
				"VALUES (?, ?, 'duckdb_extension', ?, 'skip', ?, 'geo', '1.0', 1, 'os:1:t', ?)", id("g"), tid, prod, pub, now},
		} {
			if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
				t.Fatalf("%s: %v", q[0], err)
			}
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 66 AND min_reader = 66"); err != nil || n != 1 {
			t.Fatalf("migration 0066 needs a reader at 66: %d %v", n, err)
		}
		if _, err := store.CountRaw(ctx, s, "follow_skips", "1 = 1"); err == nil {
			t.Error("follow_skips is still there")
		}
		for _, c := range [][2]string{{"upstreams", "channel_id"}, {"upstreams", "hold_seconds"}, {"publishers", "hold_seconds"}, {"builds", "available_at"}} {
			if _, err := store.CountRaw(ctx, s, c[0], c[1]+" IS NOT NULL"); err == nil {
				t.Errorf("%s.%s is still there", c[0], c[1])
			}
		}
		modes := map[[2]string]string{{prod, "json"}: store.RuleFollow, {prod, "acl"}: store.RuleManual, {dev, "geo"}: store.RuleManual,
			{dev, "tile"}: store.RuleAuto}
		for k, want := range modes {
			cs, err := s.ChannelSources(ctx, k[0], k[1])
			if err != nil || cs[k[1]].Mode != want {
				t.Errorf("%s's rule of %s: %+v %v, want %s", k[0][:1], k[1], cs[k[1]], err, want)
			}
		}
		if n, err := store.CountRaw(ctx, s, "channel_sources", "mode = ''"); err != nil || n != 0 {
			t.Errorf("rules without a mode left: %d %v", n, err)
		}
		for _, d := range []struct {
			id   string
			kept bool
		}{{id("e"), false}, {id("f"), true}, {id("g"), true}} {
			if n, err := store.CountRaw(ctx, s, "decisions", "id = ?", d.id); err != nil || (n == 1) != d.kept {
				t.Errorf("decision %s: %d %v, kept %v", d.id[:1], n, err, d.kept)
			}
		}
		// read and written without the dropped columns
		inTx(t, s, func(tx *store.Tx) error {
			if u, err := tx.GetUpstream(ctx, tid, "core"); err != nil || u.ID != uid {
				t.Errorf("the upstream: %+v %v", u, err)
			}
			if p, err := tx.GetPublisher(ctx, tid, "ci"); err != nil || p.ID != pid {
				t.Errorf("the publisher: %+v %v", p, err)
			}
			if b, err := tx.GetBuild(ctx, id("b")); err != nil || b.Source != pub {
				t.Errorf("the build: %+v %v", b, err)
			}
			if fs, err := tx.FollowsTx(ctx, prod); err != nil || len(fs) != 1 || fs[0].Source != up {
				t.Errorf("the follow: %+v %v", fs, err)
			}
			u := store.Upstream{TenantID: tid, Name: "repo", Kind: store.UpstreamRepo, Prefix: "https://r.example", Mode: store.ModeMirror,
				FetchMode: store.FetchEager, Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t"}
			if err := tx.InsertUpstream(ctx, &u); err != nil {
				return err
			}
			b := store.Build{TenantID: tid, Source: up, Name: "json", PackageVersion: "1.0", Platform: "linux_amd64", ABI: store.ABICPP,
				DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("2", 64), Origin: store.OriginUpstream, CreatedBy: "os:1:t"}
			return tx.FindOrInsertBuild(ctx, &b)
		})
		if err := store.CheckAs(ctx, s, 65); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-65 binary on a level-66 database: %v", err)
		}
	})
}
