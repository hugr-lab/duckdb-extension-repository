package e2e

import (
	"bytes"
	"context"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0033 phase A2, spec 0053 (the one delay; phase 4d: a source's hold and a channel's publication
// route go): a publisher publishes into the catalogue only; prod's delay holds an automatic placement:
// DuckDB at the pin installs its build from prod only once prod's delay has passed and the placement
// pass, woken by the delay's end, placed it by prod's auto rule; a build a channel administrator
// places by hand within the delay is installed at once.
func TestChannelDelay(t *testing.T) {
	b := needBuild(t)
	k := startKista(t, b)
	ctx := context.Background()
	adm := &tenants.AuthAdmin{Store: k.st, Authz: authz.ServerAdmin{}}
	key := k.publisherKey(t, "held-ci")
	// publish on its names tenant-wide: what the catalogue's route takes
	if _, err := adm.AddGrant(ctx, serveAdmin, "acme", "publisher:held-ci", []string{"publish"}, tenants.GrantOn{}); err != nil {
		t.Fatal(err)
	}
	if _, err := k.rel.SetChannelHold(ctx, serveAdmin, "acme", "prod", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	const demo = "loadable_extension_demo"
	if st := k.publish(t, demo, key); st != 405 {
		t.Fatalf("a publication on prod's route: %d", st)
	}
	public := url.Values{"visibility": {"public"}}
	if st := k.publishTo(t, "catalogue/extensions/"+demo+"/builds", demo, key, public); st != 201 {
		t.Fatalf("into the catalogue: %d", st)
	}
	if _, err := k.rel.SetSource(ctx, serveAdmin, "acme", "prod", demo, "publisher:held-ci", store.RuleAuto); err != nil {
		t.Fatal(err)
	}
	placer := &release.Placer{Service: k.rel, Holder: "e2e", Log: slog.New(slog.DiscardHandler)}
	pem := k.pem(t, k.activeKey(t))
	placed := func(name string) bool {
		rs, err := k.rel.List(ctx, serveAdmin, "acme", "prod", name)
		if err != nil {
			t.Fatal(err)
		}
		return len(rs) > 0
	}
	placer.Once(ctx, false)
	if placed(demo) {
		t.Fatal("the pass placed a build within prod's delay")
	}
	if res := newSession(t, b, nil).exec(createRepo("r", k.httpURL(), pem), "INSTALL "+demo+" FROM r"); res[1].OK {
		t.Fatal("installed a build within prod's delay")
	}
	for deadline := time.Now().Add(15 * time.Second); !placed(demo); {
		if time.Now().After(deadline) {
			t.Fatal("the pass did not place the build when prod's delay ended")
		}
		time.Sleep(250 * time.Millisecond)
		placer.Once(ctx, false) // the due work only: the rule waits for the delay's end
	}
	mustOK(t, newSession(t, b, nil).exec(createRepo("r", k.httpURL(), pem),
		"INSTALL "+demo+" FROM r", "LOAD "+demo+" FROM r", "SELECT test_alias_hello()"))

	// within prod's delay, placed by hand by a channel administrator: installed at once
	if st := k.publishTo(t, "catalogue/extensions/kista_demo/builds", "kista_demo", key, public); st != 201 {
		t.Fatalf("kista_demo into the catalogue: %d", st)
	}
	data, err := os.ReadFile(k.b.extensions["kista_demo"])
	if err != nil {
		t.Fatal(err)
	}
	ef, err := extfile.Open(bytes.NewReader(data), int64(len(data)), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	o := release.PlaceOptions{Source: "publisher:held-ci", Version: ef.Metadata.ExtensionVersion}
	if _, _, err := k.rel.Place(ctx, serveAdmin, "acme", "prod", "kista_demo", o); err != nil {
		t.Fatalf("placed by hand within prod's delay: %v", err)
	}
	mustOK(t, newSession(t, b, nil).exec(createRepo("r", k.httpURL(), pem), "INSTALL kista_demo FROM r"))
}
