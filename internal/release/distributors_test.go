package release_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033 phase B part 1: a distributor's publisher publishes into the catalogue without grants,
// any name (spec 0052: DuckDB's httpfs too), and never on a channel's route; a follow of it takes
// its names (httpfs and one an upstream of the tenant lists too; one the tenant uses from another
// source skipped) though it holds no grant; a withdrawn version is served nowhere, placed by no rule, follow or hand, and the
// next version is placed as usual. Spec 0037: its entries are held for the tenant's minimum hold,
// whatever its own.
func TestDistributorFollowAndWithdraw(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.rel.Authz = publishes{} // no publisher holds a grant
		p := newPlacing(t, en)
		dist := store.Publisher{TenantID: p.ci.TenantID, Name: "enterest-ci", Distributor: "enterest"}
		must(t, func() error {
			return p.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &dist) })
		})
		pub := authzOf(dist)
		land := func(name, version string) error {
			_, _, err := p.rel.AddToCatalogue(ctx, pub, "acme", bytes.NewReader(built(t, cpp(version), name+"_duckdb_cpp_init")),
				publish(name, version, "linux_amd64"))
			return err
		}
		// held for the tenant's minimum (a day by default), its own hold being none
		slow, _, err := p.rel.AddToCatalogue(ctx, pub, "acme", bytes.NewReader(built(t, cpp("1.0"), "slow_duckdb_cpp_init")),
			publish("slow", "1.0", "linux_amd64"))
		if err != nil || !slow.AvailableAt.Equal(slow.CreatedAt.Add(24*time.Hour)) {
			t.Fatalf("held for the tenant's minimum: %+v %v", slow, err)
		}
		must(t, func() error {
			return p.st.InTx(ctx, "", func(tx *store.Tx) error { _, err := tx.SetDistributorHold(ctx, dist.TenantID, 0); return err })
		})
		// spec 0052: any name of the grammar, DuckDB's core and community names among them
		for _, n := range []string{"geo", "mine", "httpfs", "h3", "kista_listed", "kista_theirs"} {
			if err := land(n, "1.0"); err != nil {
				t.Fatalf("%s: %v", n, err)
			}
		}
		if err := land("Not-A-Name", "1.0"); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a name outside the grammar: %v", err)
		}
		// never on a channel's route, whatever its grants would say
		for _, n := range []string{"geo", "httpfs"} {
			if _, _, err := p.pubs.Add(ctx, pub, "acme", "prod", bytes.NewReader(built(t, cpp("0.9"), n+"_duckdb_cpp_init")),
				publish(n, "0.9", "linux_amd64")); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("a distributor's publisher on a channel's route, %s: %v", n, err)
			}
		}
		// a name the tenant uses from another source (its own publisher's, in staging) is skipped; one
		// an upstream of the tenant lists is not held for it before its first build (spec 0052)
		if _, _, err := p.pubs.Add(ctx, p.pub, "acme", "staging", bytes.NewReader(built(t, cpp("1.0"), "kista_theirs_duckdb_cpp_init")),
			publish("kista_theirs", "1.0", "linux_amd64")); err != nil {
			t.Fatal(err)
		}
		prodCh, err := p.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		must(t, func() error {
			return p.st.InTx(ctx, "", func(tx *store.Tx) error {
				return tx.InsertUpstream(ctx, &store.Upstream{TenantID: dist.TenantID, Name: "vendor", Kind: store.UpstreamRepo,
					ChannelID: prodCh.ID, Mode: store.ModeMirror, Visibility: store.Public, State: store.UpstreamActive,
					Entries: []store.UpstreamEntry{{Name: "kista_listed"}}})
			})
		})
		if _, err := p.rel.SetFollow(ctx, admin, "acme", "prod", "publisher:enterest-ci"); err != nil {
			t.Fatal(err)
		}
		p.pass(t, false)
		if got := p.names(t); got != "geo@1.0 h3@1.0 httpfs@1.0 kista_listed@1.0 mine@1.0" {
			t.Fatalf("the follow placed: %q", got)
		}
		v, err := p.rel.Follow(ctx, admin, "acme", "prod", "publisher:enterest-ci")
		if err != nil || len(v.Skips) != 1 || v.Skips["kista_theirs"] != "the tenant uses it from another source" {
			t.Fatalf("the follow's skips: %+v %v", v, err)
		}
		// withdrawn: a distribution admin's or a server administrator's only
		if _, err := p.rel.Withdraw(ctx, p.pub, "acme", "", "publisher:enterest-ci", "geo", "1.0", "CVE"); !errors.Is(err, authz.ErrDenied) {
			t.Fatalf("withdrawn by a publisher: %v", err)
		}
		if _, err := p.rel.Withdraw(ctx, admin, "acme", "", "publisher:ci", "geo", "1.0", "CVE"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the tenant's own publisher's: %v", err)
		}
		w, err := p.rel.Withdraw(ctx, admin, "acme", "", "publisher:enterest-ci", "geo", "1.0", "CVE-2026-0001")
		if err != nil || w.Already || len(w.Builds) != 1 || w.Tenant != "acme" {
			t.Fatalf("withdrawn: %+v %v", w, err)
		}
		prod, err := p.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		snap, err := (&release.Snapshots{Store: p.st}).Get(ctx, prod)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range snap.Releases {
			if r.Name == "geo" {
				t.Fatalf("served after its withdrawal: %+v", r)
			}
		}
		// placed by no one; the next version as usual
		if _, _, err := p.rel.Place(ctx, admin, "acme", "staging", "geo", release.PlaceOptions{Source: "publisher:enterest-ci", Version: "1.0",
			Early: true}); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("placed by hand: %v", err)
		}
		if err := land("geo", "1.0"); !errors.Is(err, store.ErrWithdrawn) {
			t.Fatalf("the body again: %v", err)
		}
		if err := land("geo", "1.1"); err != nil {
			t.Fatal(err)
		}
		p.pass(t, true)
		if got := p.names(t); got != "geo@1.0 h3@1.0 httpfs@1.0 kista_listed@1.0 mine@1.0 geo@1.1" {
			t.Fatalf("after the withdrawal: %q", got)
		}
		s, err := p.rel.Source(ctx, admin, "acme", "prod", "geo")
		if err != nil || s.Current != "1.1" || s.Newest != "1.1" {
			t.Fatalf("the rule's versions: %+v %v", s, err)
		}
	})
}

// Spec 0033 phase B: a distributor's publication is checked again in its landing transaction. The
// tenant suspended while the upload is in flight lands nothing (authz.ErrDenied, as for a missing
// grant); resumed, the same publication lands.
func TestDistributorLandingSuspended(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		dist := store.Publisher{TenantID: p.ci.TenantID, Name: "enterest-ci", Distributor: "enterest"}
		must(t, func() error {
			return p.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &dist) })
		})
		state := func(s string) {
			must(t, func() error { _, err := en.ten.SetTenantState(ctx, admin, "acme", s, 0); return err })
		}
		file := built(t, cpp("1.0"), "geo_duckdb_cpp_init")
		hr := &hookReader{r: bytes.NewReader(file), once: func() { state(store.TenantSuspended) }}
		if _, _, err := p.rel.AddToCatalogue(ctx, authzOf(dist), "acme", hr, publish("geo", "1.0", "linux_amd64")); !errors.Is(err, authz.ErrDenied) {
			t.Fatalf("the tenant suspended during the upload: %v", err)
		}
		entries := func() int {
			bs, err := p.st.SourceBuilds(ctx, dist.TenantID, "duckdb_extension", store.PublisherSource(dist.ID), "geo")
			if err != nil {
				t.Fatal(err)
			}
			return len(bs)
		}
		if n := entries(); n != 0 {
			t.Fatalf("entries after the refusal: %d", n)
		}
		state(store.TenantActive)
		if _, _, err := p.rel.AddToCatalogue(ctx, authzOf(dist), "acme", bytes.NewReader(file), publish("geo", "1.0", "linux_amd64")); err != nil {
			t.Fatalf("resumed: %v", err)
		}
		if n := entries(); n != 1 {
			t.Fatalf("entries once resumed: %d", n)
		}
	})
}
