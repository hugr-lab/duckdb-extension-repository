package e2e

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// Spec 0033 phase C: the spec's end to end with the pinned DuckDB. A tenant's repository upstream
// (another kista) and a publisher both bring geo_tools (played by loadable_extension_demo: the pin
// builds no geo_tools, and kista's file checks need the name's entry point), each its own body.
// prod serves the upstream's by its home rule, nightly the publisher's by an auto rule once nightly's
// delay has passed (spec 0053: the one delay); prod's follow of the publisher takes its other name
// (kista_demo, the grants letting it publish every name) and lists geo_tools as skipped, prod's rule
// for it winning (spec 0053: a named rule wins over a follow); a withdrawal (a server
// administrator's, spec 0053) stops nightly's install at once, and a held version placed early is
// installed there.
func TestCatalogueSources(t *testing.T) {
	b := needBuild(t)
	ctx := context.Background()
	const geo = "loadable_extension_demo"
	src := startKista(t, b)
	src.release(geo, release.AddOptions{})
	k := startKista(t, b)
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

	// the upstream: prod its home channel, whose first release writes prod's rule
	_, port, _ := net.SplitHostPort(src.addr)
	eg, err := egress.New(egress.Config{AllowLoopbackHTTP: true, OwnHost: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	up := &upstream.Service{Store: k.st, Releases: k.rel, Blob: k.blob, Fetch: eg, Authz: authz.ServerAdmin{},
		MaxBody: 256 << 20, MaxIngests: 2, TempDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
	if _, err := up.Add(ctx, serveAdmin, "acme", upstream.Spec{Name: "org", Kind: store.UpstreamRepo, Prefix: "http://localhost:" + port + "/acme/prod",
		FollowIn: "prod", Keys: []string{src.activeKey(t).Fingerprint}, Platforms: []string{b.platform}, Visibility: store.Public,
		Entries: []store.UpstreamEntry{{Name: geo}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := up.Sync(ctx, serveAdmin, "acme", "org", false); err != nil {
		t.Fatal(err)
	}
	(&upstream.Runner{Service: up, Holder: "e2e", Log: slog.New(slog.DiscardHandler)}).Once(ctx)
	if cells, err := up.Cells(ctx, serveAdmin, "acme", "org", "", [3]string{}, 10); err != nil || len(cells) != 1 ||
		cells[0].Outcome != store.CellLanded {
		t.Fatalf("the mirror run: %+v %v", cells, err)
	}

	// a publisher publishing every name; nightly with a delay of the server's smallest unit
	adm := &tenants.AuthAdmin{Store: k.st, Authz: authz.ServerAdmin{}}
	if _, err := adm.AddPublisher(ctx, serveAdmin, "acme", "enterest-ci"); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, serveAdmin, "acme", "publisher:enterest-ci", []string{"publish"}, tenants.GrantOn{}); err != nil {
		t.Fatal(err)
	}
	key := publisherSigner(t)
	if _, err := adm.AddPublisherKey(ctx, serveAdmin, "acme", "enterest-ci", authorizedKey(key), time.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := k.rel.SetChannelHold(ctx, serveAdmin, "acme", "nightly", time.Second); err != nil {
		t.Fatal(err)
	}
	const pubSrc = "publisher:enterest-ci"
	if _, err := k.rel.SetSource(ctx, serveAdmin, "acme", "nightly", geo, pubSrc, store.RuleAuto); err != nil {
		t.Fatal(err)
	}
	if _, err := k.rel.SetFollow(ctx, serveAdmin, "acme", "prod", pubSrc, ""); err != nil {
		t.Fatal(err)
	}
	public := url.Values{"visibility": {"public"}}
	if st := k.publishTo(t, "catalogue/extensions/kista_demo/builds", "kista_demo", key, public); st != 201 {
		t.Fatalf("kista_demo into the catalogue: %d", st)
	}
	if st := k.publishFile(t, "catalogue/extensions/"+geo+"/builds", withVersion(t, b.extensions[geo], "e2e-pub"), key, public); st != 201 {
		t.Fatalf("geo_tools into the catalogue: %d", st)
	}
	// the pass reads the tenant's grants, as kista serve's does: a follow takes a name its publisher
	// may publish
	pass := *k.rel
	pass.Authz = authz.Grants{Store: k.st, Auths: &auth.TenantAuths{Store: k.st}}
	placer := &release.Placer{Service: &pass, Holder: "e2e", Log: slog.New(slog.DiscardHandler)}
	placed := func(channel, name string) bool {
		t.Helper()
		rs, err := k.rel.List(ctx, serveAdmin, "acme", channel, name)
		if err != nil {
			t.Fatal(err)
		}
		return len(rs) > 0
	}
	placer.Once(ctx, false)
	if placed("nightly", geo) { // published last: within nightly's delay still
		t.Fatal("the pass placed a build within nightly's delay")
	}
	for deadline := time.Now().Add(15 * time.Second); !placed("nightly", geo) || !placed("prod", "kista_demo"); {
		if time.Now().After(deadline) {
			t.Fatal("the pass did not place the builds when their delay ended")
		}
		time.Sleep(250 * time.Millisecond)
		placer.Once(ctx, false)
	}

	// the right body each: the upstream's in prod, the publisher's in nightly
	installed := func(channel string) any {
		t.Helper()
		res := newSession(t, b, nil).exec(
			createRepo("r", "http://"+k.addr+"/acme/"+channel, k.pem(t, activeKeyOf(t, k, channel))),
			"INSTALL "+geo+" FROM r",
			"LOAD "+geo+" FROM r",
			"SELECT extension_version FROM duckdb_extensions() WHERE extension_name = '"+geo+"'",
		)
		mustOK(t, res)
		return res[len(res)-1].Rows[0][0]
	}
	data, err := os.ReadFile(b.extensions[geo])
	if err != nil {
		t.Fatal(err)
	}
	ef, err := extfile.Open(bytes.NewReader(data), int64(len(data)), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	upstreams := ef.Metadata.ExtensionVersion // the upstream's body: the built file's own footer
	if got := installed("prod"); got != upstreams {
		t.Fatalf("prod serves %v, not the upstream's %s", got, upstreams)
	}
	if got := installed("nightly"); got != "e2e-pub" {
		t.Fatalf("nightly serves %v, not the publisher's", got)
	}
	// prod's follow took kista_demo, and lost the name prod's rule serves from its upstream, told once
	// (spec 0053 phase 4d: an event, not a row)
	tn, err := k.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	evs, err := k.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "follow.skip", Limit: 10})
	if err != nil || len(evs) != 1 || !strings.Contains(evs[0].Data, `"name":"`+geo+`"`) ||
		!strings.Contains(evs[0].Data, "a rule of the channel names another source") {
		t.Fatalf("prod's follow's loss: %+v %v", evs, err)
	}
	mustOK(t, newSession(t, b, nil).exec(createRepo("r", k.httpURL(), k.pem(t, k.activeKey(t))), "INSTALL kista_demo FROM r"))

	// withdrawn by a server administrator: nightly's install fails at once
	if w, err := k.rel.Withdraw(ctx, serveAdmin, "acme", "", pubSrc, geo, "e2e-pub", "CVE-2026-0001"); err != nil || len(w.Builds) != 1 {
		t.Fatalf("withdrawn: %+v %v", w, err)
	}
	res := newSession(t, b, nil).exec(createRepo("r", "http://"+k.addr+"/acme/nightly", k.pem(t, activeKeyOf(t, k, "nightly"))),
		"INSTALL "+geo+" FROM r")
	mustOK(t, res[:1])
	mustFail(t, res[1], "failed to download")
	if got := installed("prod"); got != upstreams { // the upstream's version of the name is not withdrawn
		t.Fatalf("prod serves %v after the withdrawal", got)
	}

	// placed by hand, not waiting for the channel's delay (spec 0053: the one delay, an automatic
	// placement's; phase 4d: a source's hold goes)
	if _, err := k.rel.SetChannelHold(ctx, serveAdmin, "acme", "nightly", time.Hour); err != nil {
		t.Fatal(err)
	}
	if st := k.publishFile(t, "catalogue/extensions/"+geo+"/builds", withVersion(t, b.extensions[geo], "e2e-pub-2"), key, public); st != 201 {
		t.Fatalf("the next geo_tools into the catalogue: %d", st)
	}
	if _, _, err := k.rel.Place(ctx, serveAdmin, "acme", "nightly", geo, release.PlaceOptions{Source: pubSrc, Version: "e2e-pub-2"}); err != nil {
		t.Fatalf("placed by hand: %v", err)
	}
	if got := installed("nightly"); got != "e2e-pub-2" {
		t.Fatalf("nightly serves %v after the placement by hand", got)
	}
}

// activeKeyOf is a channel's active key.
func activeKeyOf(t *testing.T, k *kista, channel string) store.Key {
	t.Helper()
	ks, err := k.keys.List(context.Background(), serveAdmin, "acme", channel)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range ks {
		if key.State == store.KeyActive {
			return key
		}
	}
	t.Fatalf("no active key in %s", channel)
	return store.Key{}
}
