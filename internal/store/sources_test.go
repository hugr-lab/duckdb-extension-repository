package store_test

import (
	"errors"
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
		labels, err := s.SourceLabelsOf(ctx, "upstream:"+up, "upstream:gone", own, "tenant:gone")
		if err != nil {
			t.Fatal(err)
		}
		if len(labels) != 2 || store.Label(labels, "upstream:"+up) != "upstream:core" || store.Label(labels, "upstream:gone") != "upstream:(removed)" ||
			store.Label(labels, own) != "tenant:acme" || store.Label(labels, "tenant:gone") != "tenant:(removed)" {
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
