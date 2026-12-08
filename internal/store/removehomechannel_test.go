package store_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Migration 0066 (spec 0053 phase 4d) on a level-65 store holding an upstream (a lazy mirror) with its
// home channel and a hold, a publisher with a hold, a build held into the future, a follow's skip
// rows, rules without a mode (of a followed source, of a passthrough channel, of a publisher, of an
// upstream not followed, of a removed upstream, of the tenant), a release with a publisher's signed
// request, releases that came by promotion or placement, and decisions: the home channel, the holds,
// the build's availability, the skip rows and the signed request are gone; a rule without a mode
// becomes manual where it names a removed source or the channel's releases of the name from the
// source all came by promotion or a placement by hand (a promotion gate stays a gate), else its
// follow's where the channel follows its source, auto for a publisher or an upstream (the channel
// served what landed), manual for the tenant; rules replace no removed source (replaced ""); a
// channel's dismissal (of a follow's skip) goes, the tenant's and a skip stay; the rows are read and
// written without the dropped columns, the converted rules act (the pass's due rules, a lazy mirror
// asked for a followed name, a manual rule telling what waits), and a level-65 binary no longer runs
// here (min_reader 66).
func TestMigrationRemoveHomeChannel(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 65); err != nil {
			t.Fatal(err)
		}
		now := store.TimeArg(s, time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC))
		id := func(k string) string { return k + "0000000-0000-0000-0000-000000000000" }
		tid, prod, dev, core, pid, uid := id("t"), id("c"), id("d"), id("k"), id("p"), id("u")
		future := store.TimeArg(s, time.Now().Add(48*time.Hour))
		up, pub := store.UpstreamSource(uid), store.PublisherSource(pid)
		for _, q := range [][]any{
			{"INSERT INTO tenants (id, name, display_name, state, created_at, version) VALUES (?, 'acme', '', 'active', ?, 1)", tid, now},
			{"INSERT INTO channels (id, tenant_id, name, kind, created_at, version, release_version) VALUES (?, ?, 'prod', 'signed', ?, 1, 1)", prod, tid, now},
			{"INSERT INTO channels (id, tenant_id, name, kind, created_at, version, release_version) VALUES (?, ?, 'dev', 'signed', ?, 1, 1)", dev, tid, now},
			{"INSERT INTO channels (id, tenant_id, name, kind, created_at, version, release_version) VALUES (?, ?, 'core', 'passthrough', ?, 1, 1)", core, tid, now},
			{"INSERT INTO publishers (id, tenant_id, name, created_at, created_by, hold_seconds) VALUES (?, ?, 'ci', ?, 'os:1:t', 60)", pid, tid, now},
			{"INSERT INTO upstreams (id, tenant_id, name, kind, channel_id, mode, fetch_mode, visibility, state, version, request_dry_run, created_at, " +
				"created_by, hold_seconds) VALUES (?, ?, 'core', 'duckdb-core', ?, 'mirror', 'lazy', 'public', 'active', 1, ?, ?, 'os:1:t', 60)",
				uid, tid, prod, false, now},
			{"INSERT INTO upstream_platforms (upstream_id, platform) VALUES (?, 'linux_amd64')", uid},
			{"INSERT INTO upstream_entries (upstream_id, name, eager) VALUES (?, 'json', ?)", uid, false},
			{"INSERT INTO builds (id, tenant_id, source, name, package_version, platform, abi, duckdb_version, slot, body_hash, origin, " +
				"created_at, created_by, checked, available_at) VALUES (?, ?, ?, 'geo', '1.0', 'linux_amd64', 'cpp', 'v2.0.0', 'v2.0.0', ?, " +
				"'publication', ?, 'os:1:t', ?, ?)", id("b"), tid, pub, strings.Repeat("1", 64), now, true, future},
			{"INSERT INTO channel_follows (channel_id, source, mode, set_by, set_at) VALUES (?, ?, 'auto', 'os:1:t', ?)", prod, up, now},
			{"INSERT INTO channel_follows (channel_id, source, mode, set_by, set_at) VALUES (?, ?, 'auto', 'os:1:t', ?)", core, up, now},
			{"INSERT INTO follow_skips (channel_id, source, name, reason) VALUES (?, ?, 'acl', 'a rule of the channel names another source')", prod, up},
			// rules without a mode: of a source the channel follows, and of one it does not; a rule with one
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'json', ?, '', 'os:1:t', ?)", prod, up, now},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'acl', ?, '', 'os:1:t', ?)", prod, pub, now},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'geo', ?, '', 'os:1:t', ?)", dev, up, now},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'tile', ?, 'auto', 'os:1:t', ?)", dev, pub, now},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'json', ?, '', 'os:1:t', ?)", core, up, now},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'old', 'upstream:gone', '', 'os:1:t', ?)", dev, now},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'maps', 'tenant', '', 'os:1:t', ?)", dev, now},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'lost', 'publisher:gone', '', 'os:1:t', ?)", dev, now},
			// rules of names that came to prod by promotion: only (a gate), and with a publication too
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'gate', ?, '', 'os:1:t', ?)", prod, pub, now},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'both', ?, '', 'os:1:t', ?)", prod, pub, now},
			{"INSERT INTO releases (id, tenant_id, channel_id, build_id, name, package_version, platform, slot, state, visibility, seq, created_at, " +
				"created_by, state_changed_at, state_changed_by, version, origin, source) VALUES (?, ?, ?, ?, " +
				"'gate', '1.0', 'linux_amd64', 'v2.0.0', 'active', 'public', 1, ?, 'os:1:t', ?, 'os:1:t', 1, 'promotion', ?)",
				id("h"), tid, prod, id("b"), now, now, pub},
			{"INSERT INTO releases (id, tenant_id, channel_id, build_id, name, package_version, platform, slot, state, visibility, seq, created_at, " +
				"created_by, state_changed_at, state_changed_by, version, origin, source) VALUES (?, ?, ?, ?, " +
				"'both', '1.0', 'linux_amd64', 'v2.0.0', 'active', 'public', 2, ?, 'os:1:t', ?, 'os:1:t', 1, 'promotion', ?)",
				id("i"), tid, prod, id("b"), now, now, pub},
			{"INSERT INTO releases (id, tenant_id, channel_id, build_id, name, package_version, platform, slot, state, visibility, seq, created_at, " +
				"created_by, state_changed_at, state_changed_by, version, origin, source) VALUES (?, ?, ?, ?, " +
				"'both', '1.1', 'linux_amd64', 'v2.0.0', 'active', 'public', 3, ?, 'os:1:t', ?, 'os:1:t', 1, 'publication', ?)",
				id("j"), tid, prod, id("b"), now, now, pub},
			// a name placed by hand only, and one by a promotion and a placement: gates too
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'hand', ?, '', 'os:1:t', ?)", prod, pub, now},
			{"INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, 'mixed', ?, '', 'os:1:t', ?)", prod, pub, now},
			{"INSERT INTO releases (id, tenant_id, channel_id, build_id, name, package_version, platform, slot, state, visibility, seq, created_at, " +
				"created_by, state_changed_at, state_changed_by, version, origin, source) VALUES (?, ?, ?, ?, " +
				"'hand', '1.0', 'linux_amd64', 'v2.0.0', 'active', 'public', 4, ?, 'os:1:t', ?, 'os:1:t', 1, 'placement', ?)",
				id("l"), tid, prod, id("b"), now, now, pub},
			{"INSERT INTO releases (id, tenant_id, channel_id, build_id, name, package_version, platform, slot, state, visibility, seq, created_at, " +
				"created_by, state_changed_at, state_changed_by, version, origin, source) VALUES (?, ?, ?, ?, " +
				"'mixed', '1.0', 'linux_amd64', 'v2.0.0', 'active', 'public', 5, ?, 'os:1:t', ?, 'os:1:t', 1, 'promotion', ?)",
				id("m"), tid, prod, id("b"), now, now, pub},
			{"INSERT INTO releases (id, tenant_id, channel_id, build_id, name, package_version, platform, slot, state, visibility, seq, created_at, " +
				"created_by, state_changed_at, state_changed_by, version, origin, source) VALUES (?, ?, ?, ?, " +
				"'mixed', '1.1', 'linux_amd64', 'v2.0.0', 'active', 'public', 6, ?, 'os:1:t', ?, 'os:1:t', 1, 'placement', ?)",
				id("n"), tid, prod, id("b"), now, now, pub},
			{"INSERT INTO releases (id, tenant_id, channel_id, build_id, name, package_version, platform, slot, state, visibility, seq, created_at, " +
				"created_by, state_changed_at, state_changed_by, version, origin, source, publisher_statement, publisher_signature) VALUES (?, ?, ?, ?, " +
				"'geo', '1.0', 'linux_amd64', 'v2.0.0', 'active', 'public', 1, ?, 'os:1:t', ?, 'os:1:t', 1, 'publication', ?, 'kista-request v1', 'c2ln')",
				id("r"), tid, dev, id("b"), now, now, pub},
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
		for _, c := range [][2]string{{"upstreams", "channel_id"}, {"upstreams", "hold_seconds"}, {"publishers", "hold_seconds"}, {"builds", "available_at"},
			{"releases", "publisher_statement"}, {"releases", "publisher_signature"}} {
			if _, err := store.CountRaw(ctx, s, c[0], c[1]+" IS NOT NULL"); err == nil {
				t.Errorf("%s.%s is still there", c[0], c[1])
			}
		}
		modes := map[[2]string]string{{prod, "json"}: store.RuleFollow, {prod, "acl"}: store.RuleAuto, {dev, "geo"}: store.RuleAuto,
			{dev, "tile"}: store.RuleAuto, {core, "json"}: store.RuleFollow, {dev, "old"}: store.RuleManual, {dev, "maps"}: store.RuleManual,
			{dev, "lost"}: store.RuleManual, {prod, "gate"}: store.RuleManual, {prod, "both"}: store.RuleAuto, {prod, "hand"}: store.RuleManual,
			{prod, "mixed"}: store.RuleManual}
		for k, want := range modes {
			cs, err := s.ChannelSources(ctx, k[0], k[1])
			if err != nil || cs[k[1]].Mode != want {
				t.Errorf("%s's rule of %s: %+v %v, want %s", k[0][:1], k[1], cs[k[1]], err, want)
			}
		}
		if n, err := store.CountRaw(ctx, s, "channel_sources", "mode = ''"); err != nil || n != 0 {
			t.Errorf("rules without a mode left: %d %v", n, err)
		}
		if n, err := store.CountRaw(ctx, s, "channel_sources", "replaced <> ''"); err != nil || n != 0 {
			t.Errorf("rules replacing a removed source: %d %v", n, err)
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
		// the converted rules act: the pass looks at the auto and follow ones (not the tenant's), a miss of
		// prod's followed json is offered to the lazy mirror, and a manual rule tells what waits
		rules, err := s.DueRules(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		due := map[[2]string]string{}
		for _, r := range rules {
			due[[2]string{r.ChannelID, r.Name}] = r.Mode
		}
		if due[[2]string{dev, "geo"}] != store.RuleAuto || due[[2]string{prod, "json"}] != store.RuleFollow || due[[2]string{dev, "old"}] != store.RuleManual ||
			due[[2]string{prod, "gate"}] != store.RuleManual {
			t.Errorf("the due rules: %v", due)
		}
		if _, ok := due[[2]string{dev, "maps"}]; ok {
			t.Errorf("the tenant's rule is the pass's: %v", due)
		}
		pts, _, err := s.ChannelPullThrough(ctx, prod)
		if err != nil || len(pts) != 1 || pts[0].UpstreamID != uid || !pts[0].Asks || !pts[0].Ruled["json"] {
			t.Errorf("prod's pull-through: %+v %v", pts, err)
		}
		told, err := s.TellWaiting(ctx, store.DueRule{TenantID: tid, ChannelID: dev, Name: "maps", Source: store.SourceTenant, Mode: store.RuleManual},
			time.Now().Add(time.Minute), "1.0", func(*store.Tx) error { return nil })
		if err != nil || !told {
			t.Errorf("a manual rule's tell: %v %v", told, err)
		}
		if err := store.CheckAs(ctx, s, 65); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-65 binary on a level-66 database: %v", err)
		}
	})
}
