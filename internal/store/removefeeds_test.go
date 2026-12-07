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

// Migration 0063 (spec 0053 phase 3) on a level-62 database that holds a tenant's attestation key,
// its statements and counter, a feed with its keys, channels, cursors, refusals, what it kept and a
// run's lease, a document a feed brought and one of the tenant's own, grants that hold feed, and
// bundle uploads that name feeds: the nine tables are gone, the feed's document and lease go, the
// tenant's document stays and is read and a new one is written without the statement's columns,
// feed leaves every grant (one with no other verb goes, and one that became the same as an older
// one), every upload not yet imported that names feeds (a failed one too) is aborted and never
// completed again, the attestation key's fingerprint stays registered, and a level-62 binary no
// longer runs here (min_reader 63).
func TestMigrationRemoveFeeds(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Fresh(t, 1)[0]
		if err := store.MigrateTo(ctx, s, 62); err != nil {
			t.Fatal(err)
		}
		at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
		now, later := store.TimeArg(s, at), store.TimeArg(s, at.Add(time.Hour))
		id := func(k string) string { return k + "0000000-0000-0000-0000-000000000000" }
		tid, cid, iid, gid, fid, kid := id("t"), id("c"), id("i"), id("g"), id("f"), id("k")
		hash := func(c string) string { return strings.Repeat(c, 64) }
		fp := "sha256:" + hash("f")
		grant := func(n, kind, value, verbs string, at any) []any {
			return []any{"INSERT INTO grants (id, tenant_id, issuer_id, kind, value, package_type, verbs, created_at, created_by) " +
				"VALUES (?, ?, ?, ?, ?, '*', ?, ?, 'os:1:t')", id(n), tid, iid, kind, value, verbs, at}
		}
		groupGrant := func(n, value, verbs string, at any) []any {
			return []any{"INSERT INTO package_group_grants (id, tenant_id, group_id, issuer_id, kind, value, verbs, created_at, created_by) " +
				"VALUES (?, ?, ?, ?, 'role', ?, ?, ?, 'os:1:t')", id(n), tid, gid, iid, value, verbs, at}
		}
		upload := func(n, state, options string) []any {
			return []any{"INSERT INTO bundle_uploads (id, tenant_id, size, chunk_size, options, state, attempts, created_by, created_at, updated_at) " +
				"VALUES (?, ?, 10, 10, ?, ?, 0, 'os:1:t', ?, ?)", id(n), tid, options, state, now, now}
		}
		attachment := func(n, origin, issuer string) []any {
			return []any{"INSERT INTO attachments (id, tenant_id, body_hash, kind, media_type, title, size, content_hash, summary, origin, " +
				"attached_by, visibility, feedable, version, created_at, issuer, issuer_id, issued_at) VALUES (?, ?, ?, 'notes', 'text/markdown', " +
				"'Notes', 5, ?, '{}', ?, 'os:1:t', 'readers', ?, 1, ?, ?, ?, ?)", id(n), tid, hash("a"), hash("b"), origin, origin == "tenant", now,
				issuer, id(n), now}
		}
		for _, q := range [][]any{
			{"INSERT INTO tenants (id, name, display_name, state, created_at, version) VALUES (?, 'acme', '', 'active', ?, 1)", tid, now},
			{"INSERT INTO channels (id, tenant_id, name, kind, created_at, version, release_version) VALUES (?, ?, 'prod', 'signed', ?, 1, 1)", cid, tid, now},
			{"INSERT INTO issuers (id, tenant_id, name, url, algorithms, required_claims, roles_claim, groups_claim, client_claim, max_token_lifetime, " +
				"created_at, created_by) VALUES (?, ?, 'corp', 'https://idp.example', '[]', '{}', '[]', '[]', '[]', 3600, ?, 'os:1:t')", iid, tid, now},
			{"INSERT INTO package_groups (id, tenant_id, name, description, version, created_at, created_by) VALUES (?, ?, 'platform', '', 1, ?, 'os:1:t')",
				gid, tid, now},
			// the tenant's attestation key, its counter and a statement
			{"INSERT INTO key_fingerprints (fingerprint, key_id) VALUES (?, ?)", fp, kid},
			{"INSERT INTO attestation_keys (id, tenant_id, fingerprint, signer_ref, public_key, state, trusted_since, state_changed_at, created_at, " +
				"created_by, state_changed_by, version) VALUES (?, ?, ?, 'file:/k.pem', ?, 'active', ?, ?, ?, 'os:1:t', 'os:1:t', 1)", kid, tid, fp,
				[]byte{1, 2, 3}, now, now, now},
			{"INSERT INTO statement_counters (tenant_id, seq) VALUES (?, 7)", tid},
			{"INSERT INTO statements (tenant_id, seq, issuer_id, body_hash, withdrawn, statement, signature, issued_at) VALUES (?, 7, ?, ?, ?, '{}', 'AA==', ?)",
				tid, id("1"), hash("a"), false, now},
			// a feed and what it holds
			{"INSERT INTO feeds (id, tenant_id, name, url, kinds, readers, offer, state, version, status, created_at, created_by) " +
				"VALUES (?, ?, 'enterest', 'https://enterest.example/api/v1/tenants/acme', 'report', ?, 'upstreams', 'active', 1, 'ok', ?, 'os:1:t')",
				fid, tid, true, now},
			{"INSERT INTO feed_keys (feed_id, fingerprint) VALUES (?, ?)", fid, "sha256:" + hash("e")},
			{"INSERT INTO feed_channels (feed_id, channel_id) VALUES (?, ?)", fid, cid},
			{"INSERT INTO feed_cursors (feed_id, body_hash, seq) VALUES (?, ?, 3)", fid, hash("a")},
			{"INSERT INTO feed_refusals (feed_id, body_hash, seq, reason, statement, signature, refused_at) VALUES (?, ?, 2, 'statement', '{}', 'AA==', ?)",
				fid, hash("a"), now},
			{"INSERT INTO feed_kept (tenant_id, issuer, issuer_id, body_hash, seq, statement, signature, kept_at) VALUES (?, 'https://e.example', 'd1', ?, 1, '{}', 'AA==', ?)",
				tid, hash("a"), now},
			{"INSERT INTO leases (name, holder, expires_at, version) VALUES (?, 'a run', ?, 1)", "kista/feed/" + fid, later},
			{"INSERT INTO leases (name, holder, expires_at, version) VALUES ('kista/upstream/u1', 'a run', ?, 1)", later},
			// a document a feed brought, and the tenant's own
			attachment("1", "tenant", ""),
			attachment("2", "feed", "https://enterest.example/api/v1/tenants/acme"),
			// grants: feed alone, first, in the middle and last, feed making a newer grant the same
			// as an older one, a grant without feed; and the same on a group
			grant("3", "role", "a", "feed", now),
			grant("4", "role", "b", "feed install", now),
			grant("5", "role", "c", "admin install", now),
			grant("6", "role", "c", "admin feed install", later),
			grant("7", "subject", "c", "admin feed install", later),
			grant("a", "role", "f", "admin feed", now),
			grant("b", "role", "g", "audit feed", now),
			groupGrant("8", "d", "feed", now),
			groupGrant("9", "e", "feed install", now),
			groupGrant("c", "h", "install feed", later),
			groupGrant("d", "h", "install", now),
			// uploads: not yet imported with feeds (alone, beside upstreams), without feeds, imported
			upload("p", "queued", `{"feeds":["air"]}`),
			upload("q", "uploading", `{"upstreams":["core"],"feeds":["air"]}`),
			upload("r", "importing", `{"dry_run":true,"feeds":["air"]}`),
			upload("s", "queued", `{"upstreams":["core"]}`),
			upload("u", "imported", `{"feeds":["air"]}`),
			upload("v", "failed", `{"feeds":["air"]}`),
		} {
			if err := store.ExecRaw(ctx, s, q[0].(string), q[1:]...); err != nil {
				t.Fatalf("%s: %v", q[0], err)
			}
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if n, err := store.CountRaw(ctx, s, "schema_migrations", "version = 63 AND min_reader = 63"); err != nil || n != 1 {
			t.Fatalf("migration 0063 needs a reader at 63: %d %v", n, err)
		}
		for _, table := range []string{"feeds", "feed_keys", "feed_channels", "feed_cursors", "feed_refusals", "feed_kept", "statements",
			"statement_counters", "attestation_keys"} {
			if _, err := store.CountRaw(ctx, s, table, "1 = 1"); err == nil {
				t.Errorf("%s is still there", table)
			}
		}
		if n, err := store.CountRaw(ctx, s, "key_fingerprints", "fingerprint = ?", fp); err != nil || n != 1 {
			t.Fatalf("the attestation key's fingerprint stays registered: %d %v", n, err)
		}
		if n, err := store.CountRaw(ctx, s, "leases", "name LIKE 'kista/feed/%'"); err != nil || n != 0 {
			t.Fatalf("the feed's lease: %d %v", n, err)
		}
		if n, err := store.CountRaw(ctx, s, "leases", "name = 'kista/upstream/u1'"); err != nil || n != 1 {
			t.Fatalf("another lease: %d %v", n, err)
		}
		const removed = "feeds are removed (spec 0053): upload again"
		for n, want := range map[string]string{"p": "aborted", "q": "aborted", "r": "aborted", "s": "queued", "u": "imported", "v": "aborted"} {
			var u store.BundleUpload
			err := s.InTx(ctx, "", func(tx *store.Tx) (err error) { u, err = tx.GetBundleUpload(ctx, tid, id(n)); return err })
			if err != nil || u.State != want || (want == "aborted") != (u.Error == removed) {
				t.Errorf("upload %s: %s %q %v, want %s", n, u.State, u.Error, err, want)
			}
		}
		// an aborted upload is not completed again, one that was queued or failed alike
		for _, n := range []string{"p", "v"} {
			err := s.InTx(ctx, "", func(tx *store.Tx) error {
				u, err := tx.GetBundleUpload(ctx, tid, id(n))
				if err != nil {
					return err
				}
				_, err = tx.CompleteUpload(ctx, u, "os:1:t")
				return err
			})
			if !errors.Is(err, store.ErrUploadState) {
				t.Fatalf("upload %s, aborted, completed again: %v", n, err)
			}
		}
		// the tenant's document stays and is read; the feed's goes
		if a, err := s.GetAttachment(ctx, tid, id("1")); err != nil || a.ID != id("1") || a.Origin != store.AttachedByTenant {
			t.Fatalf("the tenant's document: %+v %v", a, err)
		}
		if _, err := s.GetAttachment(ctx, tid, id("2")); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the feed's document: %v", err)
		}
		// a new version of the tenant's document is written and read without the statement's columns
		next := store.Attachment{TenantID: tid, BodyHash: hash("a"), Kind: "notes", MediaType: "text/markdown", Title: "Notes 2", Size: 5,
			ContentHash: hash("b"), Summary: "{}", Origin: store.AttachedByTenant, AttachedBy: "os:1:t", Visibility: store.VisibleReaders,
			Supersedes: id("1")}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &next) }); err != nil {
			t.Fatal(err)
		}
		if a, err := s.GetAttachment(ctx, tid, next.ID); err != nil || a.Supersedes != id("1") || a.Title != "Notes 2" || a.CreatedAt.IsZero() {
			t.Fatalf("the new version: %+v %v", a, err)
		}
		if n, err := store.CountRaw(ctx, s, "attachments", "id = ? AND issuer_id = id AND issuer = '' AND issued_at = created_at", next.ID); err != nil || n != 1 {
			t.Fatalf("the columns phase 5b drops are written with their empty values: %d %v", n, err)
		}
		ta, err := s.GetTenantAuth(ctx, tid)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, g := range slices.Concat(ta.Grants, ta.GroupGrants) {
			got[g.ID] = strings.Join(g.Verbs, " ")
			if slices.Contains(g.Verbs, "feed") {
				t.Errorf("grant %s still holds feed: %v", g.ID, g.Verbs)
			}
		}
		want := map[string]string{id("4"): "install", id("5"): "admin install", id("7"): "admin install", id("a"): "admin",
			id("b"): "audit", id("9"): "install", id("d"): "install"}
		if len(got) != len(want) {
			t.Fatalf("the grants: %v, want %v", got, want)
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("grant %s: %q, want %q", k, got[k], v)
			}
		}
		if err := store.CheckAs(ctx, s, 62); !errors.Is(err, store.ErrSchemaTooNew) {
			t.Fatalf("a level-62 binary on a level-63 database: %v", err)
		}
	})
}
