package upstream_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// Spec 0052: "*" on a pull-through upstream takes any name, DuckDB's too, that is not an alias,
// that no other upstream of the channel lists, and that no other source holds in the channel.
func TestPullThroughAnyName(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		u, err := en.up.Add(ctx, admin, "acme", en.pullSpec(store.UpstreamEntry{Name: "*"}))
		if err != nil {
			t.Fatal(err)
		}
		second := en.spec(store.UpstreamEntry{Name: "listed"})
		second.Name = "second"
		if _, err := en.up.Add(ctx, admin, "acme", second); err != nil {
			t.Fatal(err)
		}
		if _, _, err := en.rel.Add(ctx, admin, "acme", "prod", bytes.NewReader(signed(t, nil, cpp("1.0", "v2.0.0"), 9, "own_duckdb_cpp_init")),
			release.AddOptions{Name: "own"}); err != nil {
			t.Fatal(err)
		}
		// "*" on a pull-through upstream of DuckDB's core repository, in a signed channel, as any other
		core, err := en.up.Add(ctx, admin, "acme", upstream.Spec{Name: "core-pull", Kind: store.UpstreamCore, Channel: "other",
			Mode: store.ModePullThrough, Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "*"}}})
		if err != nil {
			t.Fatalf("a pull-through * on a core upstream: %v", err)
		}
		if got := ptID(en.snapshot(t, "other").PullThroughFor("v2.0.0", "linux_amd64", "httpfs")); got != core.ID {
			t.Errorf("httpfs through the core upstream's *: %q", got)
		}
		snap := en.snapshot(t, "prod")
		for name, want := range map[string]string{
			"tresor": u.ID, "httpfs": u.ID, "h3": u.ID, // DuckDB's core and community names as any other
			"http":   "", // an alias
			"listed": "", // another upstream of the channel lists it
			"own":    "", // another source holds it in the channel
		} {
			if got := ptID(snap.PullThroughFor("v2.0.0", "linux_amd64", name)); got != want {
				t.Errorf("%s: taken by %q, want %q", name, got, want)
			}
		}
	})
}

// anyGrant allows everything: a publisher holding a wide publish.
type anyGrant struct{}

func (anyGrant) Allow(context.Context, authz.Actor, authz.Verb, authz.Resource) error { return nil }

// Spec 0052: an upstream's listed name is not held for it before its first build. A wide-grant
// publication under a name a lazy mirror lists lands and writes the rule, and the mirror's cell is
// then another source's; once the mirror's build has landed, the name's rule is the upstream's, and
// the publication is refused whatever the grant. In another channel the name is free.
func TestListedNameAndPublication(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		for _, n := range []string{"httpfs", "tresor"} {
			en.repo.put("v2.0.0", "linux_amd64", n, signed(t, en.key, cpp("1.0", "v2.0.0"), len(n), n+"_duckdb_cpp_init"))
		}
		sp := en.spec(store.UpstreamEntry{Name: "httpfs"}, store.UpstreamEntry{Name: "tresor"})
		sp.FetchMode = store.FetchLazy
		u, err := en.up.Add(ctx, admin, "acme", sp)
		if err != nil {
			t.Fatalf("httpfs listed on a repository upstream: %v", err)
		}
		rel := *en.rel
		rel.Authz = anyGrant{}
		publish := func(channel, name string) error {
			file := signed(t, en.key, cpp("2.0", "v2.0.0"), 5, name+"_duckdb_cpp_init")
			_, _, err := rel.Add(ctx, admin, "acme", channel, bytes.NewReader(file),
				release.AddOptions{Name: name, Publish: &release.Publication{Version: "2.0", Platform: "linux_amd64"}})
			return err
		}
		ask := func(name string) {
			p := en.puller()
			p.Offer(release.Miss{TenantID: u.TenantID, UpstreamID: u.ID, DuckDBVersion: "v2.0.0", Platform: "linux_amd64", Name: name,
				Principal: "user:alice", Lazy: true})
			p.Drain(ctx)
		}
		// before the mirror's first build of httpfs: the publication lands and writes the rule
		if err := publish("prod", "httpfs"); err != nil {
			t.Fatalf("a listed name nobody asked for yet: %v", err)
		}
		if v, err := en.rel.Source(ctx, admin, "acme", "prod", "httpfs"); err != nil || v.Source != "tenant" {
			t.Fatalf("the rule the arrival wrote: %+v %v", v, err)
		}
		ask("httpfs")
		if rs := en.releases(t, "httpfs"); len(rs) != 1 || rs[0].PackageVersion != "2.0" {
			t.Fatalf("the mirror's httpfs beside the publication: %+v", rs)
		}
		// after the mirror's first build of tresor: the rule is the upstream's
		ask("tresor")
		if rs := en.releases(t, "tresor"); len(rs) != 1 || rs[0].PackageVersion != "1.0" {
			t.Fatalf("the mirror's tresor: %+v", rs)
		}
		if err := publish("prod", "tresor"); !errors.Is(err, release.ErrOtherSource) || !strings.Contains(err.Error(), "upstream:acme-repo") {
			t.Fatalf("a publication under the upstream's name: %v", err)
		}
		// the name is the upstream's in its channel only
		if err := publish("other", "tresor"); err != nil {
			t.Fatalf("the name in another channel: %v", err)
		}
	})
}
