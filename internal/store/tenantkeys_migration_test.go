package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// level67 is a store at schema level 67 holding a bootstrapped tenant as raw rows: a tenant, a
// channel, an issuer, an issuer's role grant, an issuer-wide grant, an extension group and a grant on
// it (what a bootstrap without upstreams makes, spec 0053 phase 5a's liftClean passes).
func level67(t *testing.T, e storetest.Engine) (s *store.Store, at any, id func(string) string) {
	t.Helper()
	s = e.Fresh(t, 1)[0]
	if err := store.MigrateTo(ctx, s, 67); err != nil {
		t.Fatal(err)
	}
	at = store.TimeArg(s, time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))
	id = func(k string) string { return k + "0000000-0000-0000-0000-000000000000" }
	for _, q := range [][]any{
		{"INSERT INTO tenants (id, name, display_name, state, created_at, version) VALUES (?, 'acme', '', 'active', ?, 1)", id("t"), at},
		{"INSERT INTO channels (id, tenant_id, name, kind, created_at, version, release_version) VALUES (?, ?, 'prod', 'signed', ?, 1, 1)",
			id("c"), id("t"), at},
		{"INSERT INTO issuers (id, tenant_id, name, url, algorithms, required_claims, roles_claim, groups_claim, client_claim, max_token_lifetime, " +
			"created_at, created_by) VALUES (?, ?, 'corp', 'https://idp.example', 'RS256', '{}', '[]', '[]', '[]', 3600, ?, 'os:1:t')",
			id("i"), id("t"), at},
		{"INSERT INTO grants (id, tenant_id, issuer_id, kind, value, channel_id, package_type, verbs, created_at, created_by) " +
			"VALUES (?, ?, ?, 'role', 'admin', ?, '*', 'admin install', ?, 'os:1:t')", id("a"), id("t"), id("i"), id("c"), at},
		{"INSERT INTO grants (id, tenant_id, issuer_id, kind, value, package_type, verbs, created_at, created_by) " +
			"VALUES (?, ?, ?, 'issuer', '', '*', 'install', ?, 'os:1:t')", id("b"), id("t"), id("i"), at},
		{"INSERT INTO package_groups (id, tenant_id, name, description, version, created_at, created_by) VALUES (?, ?, 'g', '', 1, ?, 'os:1:t')",
			id("g"), id("t"), at},
		{"INSERT INTO package_group_grants (id, tenant_id, group_id, issuer_id, kind, value, channel_id, verbs, created_at, created_by) " +
			"VALUES (?, ?, ?, ?, 'group', 'dev', ?, 'install publish', ?, 'os:1:t')", id("d"), id("t"), id("g"), id("i"), id("c"), at},
	} {
		if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
			t.Fatalf("%s: %v", q[0], err)
		}
	}
	return s, at, id
}

// Migration 0068 (spec 0053 phase 5a-3) on a bootstrapped level-67 store: publishers go, a publisher
// key is the tenant's (publisher_keys without publisher_id, a fingerprint unique per tenant), a grant
// names an issuer's principal only (the kind publisher and publisher_id gone, issuer_id required)
// with the issuer and group grants kept as they were, a licence key record's source is the tenant or
// an upstream, and the tenant's own source is immutable per version (ux_builds_slot covers it). A
// level-67 binary no longer runs here (min_reader 68).
func TestMigrationTenantKeys(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s, at, id := level67(t, e)
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckAs(ctx, s, 67); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-67 binary: %v", err)
		}
		tables, err := store.Tables(ctx, s)
		if err != nil || slices.Contains(tables, "publishers") {
			t.Fatalf("publishers stays: %v %v", tables, err)
		}
		for _, c := range [][2]string{{"grants", "publisher_id"}, {"package_group_grants", "publisher_id"}, {"publisher_keys", "publisher_id"}} {
			if _, err := store.CountRaw(ctx, s, c[0], c[1]+" IS NOT NULL"); err == nil {
				t.Errorf("%s.%s stays", c[0], c[1])
			}
		}
		// the grants as they were, read through today's code
		ta, err := s.GetTenantAuth(ctx, id("t"))
		if err != nil || len(ta.Grants) != 2 || len(ta.GroupGrants) != 1 {
			t.Fatalf("the grants: %+v %v", ta, err)
		}
		for _, g := range ta.Grants {
			switch g.ID {
			case id("a"):
				if g.Principal() != "role:corp|admin" || g.ChannelName != "prod" || strings.Join(g.Verbs, " ") != "admin install" {
					t.Errorf("the role grant: %+v", g)
				}
			case id("b"):
				if g.Principal() != "issuer:corp" || strings.Join(g.Verbs, " ") != "install" {
					t.Errorf("the issuer-wide grant: %+v", g)
				}
			default:
				t.Errorf("a grant: %+v", g)
			}
		}
		if g := ta.GroupGrants[0]; g.ID != id("d") || g.Principal() != "group:corp|dev" || g.PackageGroupName != "g" || g.ChannelName != "prod" {
			t.Errorf("the group grant: %+v", g)
		}
		// refused by the schema: a publisher grant, a grant without an issuer; a key record of a publisher
		for what, q := range map[string][]any{
			"a publisher grant": {"INSERT INTO grants (id, tenant_id, issuer_id, kind, value, package_type, verbs, created_at, created_by) " +
				"VALUES (?, ?, ?, 'publisher', 'p', '*', 'publish', ?, 'os:1:t')", id("x"), id("t"), id("i"), at},
			"a grant without an issuer": {"INSERT INTO grants (id, tenant_id, kind, value, package_type, verbs, created_at, created_by) " +
				"VALUES (?, ?, 'role', 'x', '*', 'install', ?, 'os:1:t')", id("y"), id("t"), at},
			"a group grant without an issuer": {"INSERT INTO package_group_grants (id, tenant_id, group_id, kind, value, verbs, created_at, created_by) " +
				"VALUES (?, ?, ?, 'role', 'x', 'install', ?, 'os:1:t')", id("z"), id("t"), id("g"), at},
		} {
			if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err == nil {
				t.Errorf("%s stored", what)
			}
		}
		// the tenant's keys, through today's code
		k := testKey(id("t"), 1)
		inTx(t, s, func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &k) })
		// the tenant's own source: licensable, and one body a version
		own := store.TenantSource(id("t"))
		b := store.Build{Source: own, Name: "acl", PackageVersion: "1.0", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("1", 64), Origin: store.OriginPublication, CreatedBy: "publisher:acme"}
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, id("t"), &b) })
		inTx(t, s, func(tx *store.Tx) error {
			_, err := tx.RecordLicenseKeys(ctx, b.ID, store.KeySourceTenant, id("t"), []store.LicenseKey{{Kid: "sha256:" + strings.Repeat("a", 64), PEM: "pem"}})
			return err
		})
		if err := store.ExecRaw(ctx, s, "INSERT INTO build_license_keys (build_id, kid, pem, source_kind, source_id, recorded_at) "+
			"VALUES (?, 'k', 'pem', 'publisher', 'p', ?)", b.ID, at); err == nil {
			t.Error("a publisher's key record stored")
		}
		if err := store.ExecRaw(ctx, s, "INSERT INTO builds (id, source, name, package_version, platform, abi, duckdb_version, slot, "+
			"body_hash, origin, created_at, created_by, checked) VALUES (?, ?, 'acl', '1.0', 'linux_amd64', 'cpp', 'v2.0.0', ?, ?, 'admin', ?, 'os:1:t', ?)",
			id("e"), own, b.Slot(), strings.Repeat("2", 64), at, true); err == nil {
			t.Error("a second body of the tenant's version stored")
		}
	})
}

// Spec 0053 phases 5a and 5b-1: liftClean refuses a store migrations 0068, 0069 and 0070 cannot lift,
// naming the first thing it holds ("start from a fresh store"), with nothing applied: an upstream, a
// publisher (0068's: the table goes with it), a build, or a row naming a source; download statistics
// without a source, and a bootstrapped store, pass.
func TestMigrationLiftClean(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		for _, level := range []int{67, 68, 69} {
			migration := map[int]string{67: "migration 0068_tenant_keys", 68: "migration 0069_sources", 69: "migration 0070_taken_back"}[level]
			// 0069 took tenant_id from builds and entry_meta
			build := "INSERT INTO builds (id, tenant_id, source, name, package_version, platform, abi, duckdb_version, slot, body_hash, " +
				"origin, created_at, created_by, checked) VALUES ('b0000000-0000-0000-0000-000000000000', 't0000000-0000-0000-0000-000000000000', " +
				"'tenant', 'acl', '1.0', 'linux_amd64', 'cpp', 'v2.0.0', 'v2.0.0', '" + strings.Repeat("1", 64) + "', 'admin', ?, 'os:1:t', ?)"
			meta := "INSERT INTO entry_meta (tenant_id, package_type, source, name, summary, set_by, set_at) " +
				"VALUES ('t0000000-0000-0000-0000-000000000000', 'duckdb_extension', 'tenant', 'acl', 'x', 'os:1:t', ?)"
			if level >= 69 {
				build = "INSERT INTO builds (id, source, name, package_version, platform, abi, duckdb_version, slot, body_hash, " +
					"origin, created_at, created_by, checked) VALUES ('b0000000-0000-0000-0000-000000000000', 'tenant:t0000000-0000-0000-0000-000000000000', " +
					"'acl', '1.0', 'linux_amd64', 'cpp', 'v2.0.0', 'v2.0.0', '" + strings.Repeat("1", 64) + "', 'admin', ?, 'os:1:t', ?)"
				meta = "INSERT INTO entry_meta (package_type, source, name, summary, set_by, set_at) " +
					"VALUES ('duckdb_extension', 'tenant:t0000000-0000-0000-0000-000000000000', 'acl', 'x', 'os:1:t', ?)"
			}
			for _, c := range []struct {
				what string
				seed []any
			}{
				{"an upstream", []any{"INSERT INTO upstreams (id, tenant_id, name, kind, mode, visibility, state, version, request_dry_run, created_at, " +
					"created_by) VALUES ('u0000000-0000-0000-0000-000000000000', 't0000000-0000-0000-0000-000000000000', 'core', 'duckdb-core', " +
					"'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')", false, nil}},
				{"a publisher", []any{"INSERT INTO publishers (id, tenant_id, name, created_at, created_by) " +
					"VALUES ('p0000000-0000-0000-0000-000000000000', 't0000000-0000-0000-0000-000000000000', 'ci', ?, 'os:1:t')", nil}},
				{"a build", []any{build, nil, true}},
				{"a channel's rule", []any{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) " +
					"VALUES ('c0000000-0000-0000-0000-000000000000', 'acl', 'tenant', 'manual', 'os:1:t', ?)", nil}},
				{"a channel's follow", []any{"INSERT INTO channel_follows (channel_id, source, set_by, set_at) " +
					"VALUES ('c0000000-0000-0000-0000-000000000000', 'upstream:x', 'os:1:t', ?)", nil}},
				{"a decision", []any{"INSERT INTO decisions (id, tenant_id, package_type, kind, source, name, situation, version, decided_by, decided_at) " +
					"VALUES ('w0000000-0000-0000-0000-000000000000', 't0000000-0000-0000-0000-000000000000', 'duckdb_extension', 'dismiss', " +
					"'tenant', 'acl', '[]', 1, 'os:1:t', ?)", nil}},
				{"a purged slot", []any{"INSERT INTO purged_slots (channel_id, source, name, package_version, platform, slot, abi, body_hash, seq, " +
					"release_id, purged_at) VALUES ('c0000000-0000-0000-0000-000000000000', 'tenant', 'acl', '1.0', 'linux_amd64', 'v2.0.0', 'cpp', '" +
					strings.Repeat("1", 64) + "', 1, 'r', ?)", nil}},
				{"an entry's metadata", []any{meta, nil}},
				{"a licence", []any{"INSERT INTO licenses (tenant_id, name, entry_source, license_id, issuer, holder_id, holder, plan_name, token, key_fp, " +
					"issued_at, expires_at, grace_until, source, visibility, actor, updated_at, version) VALUES ('t0000000-0000-0000-0000-000000000000', " +
					"'acl', 'publisher:p', 'l1', 'https://i.example', 'acme', '', 'pro', 't', 'k', 1, 2, 3, 'import', 'private', 'os:1:t', ?, 1)", nil}},
				{"a withdrawn version", []any{"INSERT INTO withdrawn_versions (tenant_id, package_type, source, name, package_version, reason, " +
					"withdrawn_by, withdrawn_at) VALUES ('t0000000-0000-0000-0000-000000000000', 'duckdb_extension', 'publisher:p', 'acl', '1.0', " +
					"'CVE', 'os:1:t', ?)", nil}},
				{"download counts of a source", []any{"INSERT INTO download_counts (tenant_id, channel_id, source, name, package_version, platform, " +
					"duckdb_version, day, authenticated, count) VALUES ('t0000000-0000-0000-0000-000000000000', 'c0000000-0000-0000-0000-000000000000', " +
					"'tenant', 'acl', '1.0', 'linux_amd64', 'v2.0.0', '2026-12-08', ?, 1)", false}},
				{"download installers of a source", []any{"INSERT INTO download_installers (tenant_id, channel_id, source, name, package_version, " +
					"platform, day, installers) VALUES ('t0000000-0000-0000-0000-000000000000', 'c0000000-0000-0000-0000-000000000000', 'tenant', " +
					"'acl', '1.0', 'linux_amd64', '2026-12-08', 1)"}},
				{"", []any{"INSERT INTO download_counts (tenant_id, channel_id, name, package_version, platform, duckdb_version, day, authenticated, " +
					"count) VALUES ('t0000000-0000-0000-0000-000000000000', 'c0000000-0000-0000-0000-000000000000', 'acl', '1.0', 'linux_amd64', " +
					"'v2.0.0', '2026-12-08', ?, 1)", false}},
			} {
				if level >= 68 && c.what == "a publisher" {
					continue // 0068 dropped publishers
				}
				s, at, _ := level67(t, e)
				if err := store.MigrateTo(ctx, s, level); err != nil {
					t.Fatal(err)
				}
				args := slices.Clone(c.seed[1:])
				for i, a := range args {
					if a == nil {
						args[i] = at
					}
				}
				if err := store.ExecRaw(ctx, s, c.seed[0].(string), args...); err != nil {
					t.Fatalf("%s: %v", c.what, err)
				}
				err := s.Migrate(ctx)
				if c.what == "" {
					if err != nil {
						t.Fatalf("download counts without a source: %v", err)
					}
					continue
				}
				if !errors.Is(err, store.ErrNotClean) || !strings.Contains(err.Error(), migration) ||
					!strings.Contains(err.Error(), "holds "+c.what+",") || !strings.HasSuffix(err.Error(), "start from a fresh store") {
					t.Fatalf("a level-%d store holding %s: %v", level, c.what, err)
				}
				if err := store.CheckAs(ctx, s, level); err != nil {
					t.Fatalf("level %d, %s: applied: %v", level, c.what, err)
				}
			}
		}
	})
}
