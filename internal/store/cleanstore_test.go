package store_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 4a: migration 0064, the first that changes meaning, refuses a store that holds any
// upstream, publisher or build ("start from a fresh store") and applies nothing; a freshly
// bootstrapped store, its tenants, channels and keys, passes.
func TestMigrationCleanStore(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		for _, c := range []struct {
			what string
			seed func(s *store.Store, tn store.Tenant, ch store.Channel) error
		}{
			{"", nil},
			{"an upstream", func(s *store.Store, tn store.Tenant, ch store.Channel) error {
				// as the schema at that level has it (a home channel: until migration 0066)
				return store.ExecRaw(ctx, s, `INSERT INTO upstreams (id, tenant_id, name, kind, channel_id, mode, visibility, state, version,
					request_dry_run, created_at, created_by) VALUES ('u0000000-0000-0000-0000-000000000000', ?, 'core', 'duckdb-core', ?,
					'mirror', 'public', 'active', 1, ?, ?, 'os:1:t')`, tn.ID, ch.ID, false, store.TimeArg(s, time.Now()))
			}},
			{"a publisher", func(s *store.Store, tn store.Tenant, _ store.Channel) error {
				// as the schema at that level has it (publishers: until migration 0068)
				return store.ExecRaw(ctx, s, `INSERT INTO publishers (id, tenant_id, name, created_at, created_by)
					VALUES ('p0000000-0000-0000-0000-000000000000', ?, 'ci', ?, 'os:1:t')`, tn.ID, store.TimeArg(s, time.Now()))
			}},
			{"a build", func(s *store.Store, tn store.Tenant, _ store.Channel) error {
				// as the schema at that level has it (a build's tenant: until migration 0069)
				return store.ExecRaw(ctx, s, "INSERT INTO builds (id, tenant_id, source, name, package_version, platform, abi, duckdb_version, slot, "+
					"body_hash, origin, created_at, created_by, checked) VALUES ('b0000000-0000-0000-0000-000000000000', ?, ?, 'acl', '1.0', "+
					"'linux_amd64', 'cpp', 'v2.0.0', 'v2.0.0', ?, 'admin', ?, 'os:1:t', ?)", tn.ID, store.TenantSource(tn.ID),
					strings.Repeat("a", 64), store.TimeArg(s, time.Now()), false)
			}},
		} {
			s := e.Fresh(t, 1)[0]
			if err := store.MigrateTo(ctx, s, store.LastBeforeClean); err != nil {
				t.Fatal(err)
			}
			tn, ch := oldFixture(t, s)
			addKey(t, s, ch, "sha256:"+strings.Repeat("a", 64), store.KeyActive)
			if c.seed != nil {
				if err := c.seed(s, tn, ch); err != nil {
					t.Fatal(err)
				}
			}
			err := s.Migrate(ctx)
			if c.seed == nil {
				if err != nil {
					t.Fatalf("a bootstrapped store: %v", err)
				}
				if err := s.Check(ctx); err != nil {
					t.Fatalf("after the migrations: %v", err)
				}
				continue
			}
			if !errors.Is(err, store.ErrNotClean) || !strings.Contains(err.Error(), "migration 0064_rules_and_follows") ||
				!strings.Contains(err.Error(), "holds "+c.what) || !strings.HasSuffix(err.Error(), "start from a fresh store") {
				t.Fatalf("a store holding %s: %v", c.what, err)
			}
			if err := store.CheckAs(ctx, s, store.LastBeforeClean); err != nil {
				t.Fatalf("a store holding %s after the refusal: %v", c.what, err)
			}
			if err := s.Check(ctx); !errors.Is(err, store.ErrSchemaBehind) {
				t.Fatalf("a store holding %s applied migration 0064: %v", c.what, err)
			}
		}
	})
}
