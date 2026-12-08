package e2e

import (
	"context"
	"log/slog"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// promoteOnly allows promote and nothing else: a promote holder who administers no channel.
type promoteOnly struct{}

func (promoteOnly) Allow(_ context.Context, _ authz.Actor, v authz.Verb, _ authz.Resource) error {
	if v == authz.VerbPromote {
		return nil
	}
	return authz.ErrDenied
}

// Spec 0053 phase 4a with the pinned DuckDB: nightly follows a publisher in manual mode, which takes
// its name and places nothing (DuckDB finds nothing to install) until the follow is made auto and the
// pass places the build; then, nightly being prod's previous channel in the order (spec 0043), a
// promote holder places what nightly serves into prod by hand (the manual rule, none set before),
// and DuckDB installs it from prod.
func TestRulesAndFollows(t *testing.T) {
	b := needBuild(t)
	k := startKista(t, b)
	ctx := context.Background()
	const demo = "loadable_extension_demo"
	if _, err := k.ten.CreateChannel(ctx, serveAdmin, "acme", "nightly", store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := k.ten.SetChannelVersions(ctx, serveAdmin, "acme", "nightly", []string{b.versionDir}, nil); err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(k.keyDir, "n.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := k.keys.Add(ctx, serveAdmin, "acme", "nightly", "file:n.pem", true); err != nil {
		t.Fatal(err)
	}
	key := k.publisherKey(t, "ci")
	adm := &tenants.AuthAdmin{Store: k.st, Authz: authz.ServerAdmin{}}
	if _, err := adm.AddGrant(ctx, serveAdmin, "acme", "publisher:ci", []string{"publish"}, tenants.GrantOn{}); err != nil {
		t.Fatal(err)
	}
	if _, err := k.rel.SetFollow(ctx, serveAdmin, "acme", "nightly", "publisher:ci", store.RuleManual); err != nil {
		t.Fatal(err)
	}
	if st := k.publishTo(t, "catalogue/extensions/"+demo+"/builds", demo, key, url.Values{"visibility": {"public"}}); st != 201 {
		t.Fatalf("into the catalogue: %d", st)
	}
	// the pass reads the tenant's grants, as kista serve's does: a follow takes a name its publisher
	// may publish
	pass := *k.rel
	pass.Authz = authz.Grants{Store: k.st, Auths: &auth.TenantAuths{Store: k.st}}
	placer := &release.Placer{Service: &pass, Holder: "e2e", Log: slog.New(slog.DiscardHandler)}
	install := func(channel string) []result {
		t.Helper()
		return newSession(t, b, nil).exec(createRepo("r", "http://"+k.addr+"/acme/"+channel, k.pem(t, activeKeyOf(t, k, channel))),
			"INSTALL "+demo+" FROM r", "LOAD "+demo+" FROM r", "SELECT test_alias_hello()")
	}

	// manual: the follow takes the name, its version waits for an administrator
	placer.Once(ctx, true)
	v, err := k.rel.Source(ctx, serveAdmin, "acme", "nightly", demo)
	if err != nil || v.Mode != store.RuleFollow || v.Waiting == "" {
		t.Fatalf("the name a manual follow took: %+v %v", v, err)
	}
	if res := install("nightly"); res[1].OK {
		t.Fatal("installed what a manual follow left waiting")
	}

	// auto: the pass places it
	if _, err := k.rel.SetFollow(ctx, serveAdmin, "acme", "nightly", "publisher:ci", store.RuleAuto); err != nil {
		t.Fatal(err)
	}
	placer.Once(ctx, false)
	mustOK(t, install("nightly"))

	// a promote holder places what nightly serves into prod, the next channel
	if _, err := k.ten.SetChannelOrder(ctx, serveAdmin, "acme", "", []store.OrderEdge{{Channel: "nightly", Next: "prod"}}, ""); err != nil {
		t.Fatal(err)
	}
	holder := *k.rel
	holder.Authz = promoteOnly{}
	rs, _, err := holder.Place(ctx, serveAdmin, "acme", "prod", demo, release.PlaceOptions{Source: "publisher:ci", Version: v.Waiting})
	if err != nil || len(rs) != 1 {
		t.Fatalf("placed by a promote holder: %+v %v", rs, err)
	}
	if v, err := k.rel.Source(ctx, serveAdmin, "acme", "prod", demo); err != nil || v.Mode != store.RuleManual {
		t.Fatalf("prod's rule, the placement's: %+v %v", v, err)
	}
	mustOK(t, install("prod"))
}

// Spec 0053 phase 4c with the pinned DuckDB: the developer kit's route. A publisher, granted publish
// on its name tenant-wide, publishes into the catalogue with a signed request, naming no channel;
// lab, which follows the publisher, places the build at its arrival (no placement pass runs here),
// and DuckDB installs it from lab. prod, which neither follows the publisher nor has a rule for the
// name, serves nothing of it.
func TestKitCatalogueRoute(t *testing.T) {
	b := needBuild(t)
	k := startKista(t, b)
	ctx := context.Background()
	const demo = "loadable_extension_demo"
	labPEM := k.channel(t, "lab")
	adm := &tenants.AuthAdmin{Store: k.st, Authz: authz.ServerAdmin{}}
	if _, err := adm.AddPublisher(ctx, serveAdmin, "acme", "kit-ci"); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, serveAdmin, "acme", "publisher:kit-ci", []string{"publish"}, tenants.GrantOn{Package: demo}); err != nil {
		t.Fatal(err)
	}
	key := publisherSigner(t)
	if _, err := adm.AddPublisherKey(ctx, serveAdmin, "acme", "kit-ci", authorizedKey(key), time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := k.rel.SetFollow(ctx, serveAdmin, "acme", "lab", "publisher:kit-ci", ""); err != nil {
		t.Fatal(err)
	}
	if st := k.publishTo(t, "catalogue/extensions/"+demo+"/builds", demo, key, url.Values{"visibility": {"public"}}); st != 201 {
		t.Fatalf("into the catalogue: %d", st)
	}
	rs, err := k.rel.List(ctx, serveAdmin, "acme", "lab", demo)
	if err != nil || len(rs) != 1 || !strings.HasPrefix(rs[0].Source, store.SourcePublisherPrefix) {
		t.Fatalf("lab's release at the arrival: %+v %v", rs, err)
	}
	mustOK(t, newSession(t, b, nil).exec(createRepo("r", "http://"+k.addr+"/acme/lab", labPEM),
		"INSTALL "+demo+" FROM r", "LOAD "+demo+" FROM r", "SELECT test_alias_hello()"))
	res := newSession(t, b, nil).exec(createRepo("r", k.httpURL(), k.pem(t, k.activeKey(t))), "INSTALL "+demo+" FROM r")
	mustOK(t, res[:1])
	mustFail(t, res[1], "failed to download") // prod, following nothing, serves nothing of it
}
