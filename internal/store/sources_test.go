package store_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0031: sources as answers name them, resolved from a caller's names, and a removed upstream;
// spec 0053 phase 5a-3: the tenant's own source is tenant:<id>, shown and named tenant:<its name>;
// phase 5b-5: resolved server-wide (another tenant's source, an upstream by its id), the labels read
// for the sources named only.
func TestChannelSources(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		tn, ch := fullTenant(t, s, "acme", "1")
		up := "1" + "0000000-0000-0000-0000-00000000000u"
		own := store.TenantSource(tn.ID)
		labels, err := s.SourceLabelsOf(ctx, "upstream:"+up, own)
		if err != nil {
			t.Fatal(err)
		}
		if len(labels) != 2 || store.Label(labels, "upstream:"+up) != "upstream:core" || store.Label(labels, own) != "tenant:acme" {
			t.Fatalf("labels %v", labels)
		}
		if l, err := s.SourceLabel(ctx, own); err != nil || l != "tenant:acme" {
			t.Fatalf("one label: %q %v", l, err)
		}
		other := store.Tenant{Name: "beta"}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateTenant(ctx, &other) })
		for label, want := range map[string]string{"upstream:core": "upstream:" + up, "tenant:acme": own, "upstream-id:" + up: "upstream:" + up,
			"tenant:beta": store.TenantSource(other.ID)} {
			if src, err := s.ResolveSource(ctx, label); err != nil || src != want {
				t.Fatalf("resolve %s: %q %v", label, src, err)
			}
		}
		for _, bad := range []string{"upstream:nope", "upstream-id:nope", "upstream-id:", "publisher:nope", "tenant:", "tenant", "core", ""} {
			if _, err := s.ResolveSource(ctx, bad); err != store.ErrNoSource {
				t.Errorf("%q: %v", bad, err)
			}
		}
		inTx(t, s, func(tx *store.Tx) error {
			// spec 0053 phase 4d: a new rule names its mode
			if _, err := tx.SetChannelRule(ctx, ch.ID, "acl", "upstream:"+up, store.RuleNone, "os:1:t"); !errors.Is(err, store.ErrInvalid) {
				t.Fatalf("a new rule without a mode: %v", err)
			}
			before, err := tx.SetChannelRule(ctx, ch.ID, "acl", "upstream:"+up, store.RuleAuto, "os:1:t")
			if err != nil || before.Source != "" {
				t.Fatalf("set: %q %v", before.Source, err)
			}
			// RuleNone keeps the rule's mode
			if before, err = tx.SetChannelRule(ctx, ch.ID, "acl", own, store.RuleNone, "os:1:t"); err != nil || before.Source != "upstream:"+up {
				t.Fatalf("switch: %q %v", before.Source, err)
			}
			if cur, _, err := tx.ChannelSourceOf(ctx, ch.ID, "acl"); err != nil || cur.Mode != store.RuleAuto {
				t.Fatalf("the mode kept: %+v %v", cur, err)
			}
			for _, bogus := range []string{"bogus", "tenant", "publisher:x", "tenant:"} {
				if _, err := tx.SetChannelRule(ctx, ch.ID, "acl", bogus, store.RuleManual, "os:1:t"); err == nil {
					t.Fatalf("a bogus source %q", bogus)
				}
			}
			if before, err := tx.ClearChannelSource(ctx, ch.ID, "acl"); err != nil || before != own {
				t.Fatalf("clear: %q %v", before, err)
			}
			return nil
		})
	})
}

// Spec 0053 phase 5c-1 (Q13, P30): one label for a source, the form that reaches it, in every answer
// and event: a live upstream upstream:<name>, a removed one upstream-id:<id> (its name taken by a live
// upstream since), a tenant's source tenant:<name>, a deleted tenant's too (a tenant's name is never
// reused); SourceLabelsOf reads removed rows and marks them Removed, and SourceLabel names one source
// so, in a transaction or not. Every label resolves back to its source (ResolveAnySource); a deleted
// tenant resolves by ResolveSource never, and by ResolveListedSource while a build of it, not purged,
// is in the catalogue (the sources list names it).
func TestSourceLabels(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		acme, _ := fixture(t, s)
		old := testUpstream(t, s, acme, "core")
		removeUpstream(t, s, old)
		live := testUpstream(t, s, acme, "core") // the removed one's name, taken again
		gone := store.Tenant{Name: "gone", DisplayName: "Gone"}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateTenant(ctx, &gone) })
		b := store.Build{Source: store.TenantSource(gone.ID), Name: "geo", PackageVersion: "1.0", Platform: "linux_amd64", ABI: store.ABICPP,
			DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("a", 64), Origin: store.OriginPublication, CreatedBy: "os:1:t", Checked: true,
			Visibility: store.Public}
		inTx(t, s, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, gone.ID, &b) })
		suspended(t, s, "gone")
		if err := startDeletion(s, "gone", nil, nil); err != nil {
			t.Fatal(err)
		}

		want := map[string]store.SourceName{
			store.TenantSource(acme.ID):   {Label: "tenant:acme"},
			store.TenantSource(gone.ID):   {Label: "tenant:gone", Removed: true},
			store.UpstreamSource(old.ID):  {Label: "upstream-id:" + old.ID, Removed: true},
			store.UpstreamSource(live.ID): {Label: "upstream:core"},
		}
		sources := append(slices.Collect(maps.Keys(want)), store.TenantSource(acme.ID)) // a source named twice: one entry
		labels, err := s.SourceLabelsOf(ctx, sources...)
		if err != nil || !maps.Equal(labels, want) {
			t.Fatalf("labels: %v %v, want %v", labels, err, want)
		}
		inTx(t, s, func(tx *store.Tx) error {
			if in, err := tx.SourceLabelsOf(ctx, sources...); err != nil || !maps.Equal(in, want) {
				t.Errorf("labels in a transaction: %v %v", in, err)
			}
			return nil
		})
		for src, n := range want {
			if l, err := s.SourceLabel(ctx, src); err != nil || l != n.Label {
				t.Errorf("%s labelled %q %v, want %q", src, l, err, n.Label)
			}
			inTx(t, s, func(tx *store.Tx) error {
				if l, err := tx.SourceLabel(ctx, src); err != nil || l != n.Label {
					t.Errorf("%s labelled in a transaction %q %v, want %q", src, l, err, n.Label)
				}
				return nil
			})
			if got, err := s.ResolveAnySource(ctx, n.Label); err != nil || got != src {
				t.Errorf("%s resolves to %q %v, want %s", n.Label, got, err, src)
			}
		}
		// a source with no row (none is stored without one): no label, and removed (the coordinator's
		// review: one fallback; an event omits its source)
		for _, src := range []string{"upstream:nope", "tenant:nope"} {
			if l := store.Label(labels, src); l != "" || !store.Removed(labels, src) {
				t.Errorf("%s without a row: %q removed %v", src, l, store.Removed(labels, src))
			}
		}
		// a deleted tenant: never by ResolveSource; listed while its build is in the catalogue
		if _, err := s.ResolveSource(ctx, "tenant:gone"); !errors.Is(err, store.ErrNoSource) {
			t.Errorf("a deleted tenant by ResolveSource: %v", err)
		}
		if got, err := s.ResolveListedSource(ctx, "tenant:gone"); err != nil || got != store.TenantSource(gone.ID) {
			t.Errorf("a deleted tenant listed: %q %v", got, err)
		}
		for _, l := range []string{"tenant:acme", "upstream:core", "upstream-id:" + old.ID} {
			if got, err := s.ResolveListedSource(ctx, l); err != nil || got == "" {
				t.Errorf("%s by ResolveListedSource: %q %v", l, got, err)
			}
		}
		inTx(t, s, func(tx *store.Tx) error {
			_, err := tx.PurgeBuild(ctx, "", b.ID)
			return err
		})
		if _, err := s.ResolveListedSource(ctx, "tenant:gone"); !errors.Is(err, store.ErrNoSource) {
			t.Errorf("a deleted tenant whose builds are purged: %v", err)
		}
		if got, err := s.ResolveAnySource(ctx, "tenant:gone"); err != nil || got != store.TenantSource(gone.ID) {
			t.Errorf("a deleted tenant by ResolveAnySource: %q %v", got, err)
		}
	})
}
