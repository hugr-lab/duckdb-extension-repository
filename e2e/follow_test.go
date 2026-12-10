package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"log/slog"
	"net"
	"net/netip"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bundle"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// channel makes another signed channel of acme, serving the build's DuckDB version, with an active
// key; it answers the key's PEM.
func (k *kista) channel(t *testing.T, name string) string {
	t.Helper()
	ctx := context.Background()
	if _, err := k.ten.CreateChannel(ctx, serveAdmin, "acme", name, store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := k.ten.SetChannelVersions(ctx, serveAdmin, "acme", name, []string{k.b.versionDir}, nil); err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(k.keyDir, name+".pem")); err != nil {
		t.Fatal(err)
	}
	key, err := k.keys.Add(ctx, serveAdmin, "acme", name, "file:"+name+".pem", true)
	if err != nil {
		t.Fatal(err)
	}
	return k.pem(t, key)
}

// Spec 0053 phase 4b: a lazy mirror fills the catalogue, and a channel takes it by a follow. kista
// dst mirrors src lazily; prod, the channel it was made in, stops following it, and lab follows it
// instead. DuckDB at the pin installs from lab on its first INSTALL: lab's follow names the lazy
// upstream, so the request is an ask, answered 503 while the build is fetched into the catalogue
// and placed in lab, then served. prod, which follows it no more, serves nothing of it.
func TestUpstreamLazyFollow(t *testing.T) {
	b := needBuild(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const demo = "loadable_extension_demo"
	src := startKista(t, b)
	src.release(demo, release.AddOptions{})

	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	idp := &e2eIDP{key: key}
	dst := startKistaWith(t, b, &auth.Verifier{Fetch: idp})
	adm := &tenants.AuthAdmin{Store: dst.st, Authz: authz.ServerAdmin{}, Fetch: idp, PublicURL: "https://" + dst.addr}
	if _, err := adm.AddIssuer(ctx, serveAdmin, "acme", store.Issuer{Name: "corp", URL: e2eIssuer}); err != nil {
		t.Fatal(err)
	}
	if err := adm.AddAudience(ctx, serveAdmin, "acme", "api://kista-dst"); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, serveAdmin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{}); err != nil {
		t.Fatal(err)
	}
	dst.release("httpfs", release.AddOptions{})
	labPEM := dst.channel(t, "lab")

	_, srcPort, _ := net.SplitHostPort(src.addr)
	eg, err := egress.New(egress.Config{AllowLoopbackHTTP: true, OwnHost: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	up := &upstream.Service{Store: dst.st, Releases: dst.rel, Blob: dst.blob, Fetch: eg, Authz: authz.ServerAdmin{},
		MaxBody: 256 << 20, MaxIngests: 2, TempDir: t.TempDir(), Log: slog.New(slog.DiscardHandler),
		Config: upstream.Config{Interval: 6 * time.Hour}}
	if _, err := addUpstream(ctx, dst, up, upstream.Spec{Name: "src", Kind: store.UpstreamRepo, Prefix: "http://localhost:" + srcPort + "/acme/prod",
		Keys: []string{src.activeKey(t).Fingerprint}, Platforms: []string{b.platform}, Visibility: store.Private,
		FetchMode: store.FetchLazy, Entries: []store.UpstreamEntry{{Name: demo}}}, "prod"); err != nil {
		t.Fatal(err)
	}
	// the upstream is the catalogue's: prod follows it no more, lab does
	if err := dst.rel.RemoveFollow(ctx, serveAdmin, "acme", "prod", "upstream:src"); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.rel.SetFollow(ctx, serveAdmin, "acme", "lab", "upstream:src", ""); err != nil {
		t.Fatal(err)
	}
	puller := &upstream.Puller{Service: up, Holder: "dst", Log: slog.New(slog.DiscardHandler)}
	dst.puller.p.Store(puller)
	running := make(chan struct{})
	go func() { puller.Run(ctx); close(running) }()
	t.Cleanup(func() { cancel(); <-running })

	bootPEM := dst.pem(t, dst.activeKey(t))
	tok := idp.token(t, "alice", "api://kista-dst")
	session := func(channel, pemKey string, stmts ...string) []result {
		url := "https://" + dst.addr + "/acme/" + channel
		return newSession(t, b, nil).exec(append([]string{
			createRepo("boot", dst.httpURL(), bootPEM),
			"INSTALL httpfs FROM boot",
			"LOAD httpfs FROM boot",
			"SET ca_cert_file = " + sqlString(testCA(t).caFile),
			createRepo("m", url, pemKey),
			"CREATE SECRET s (TYPE http, BEARER_TOKEN " + sqlString(tok) + ", SCOPE " + sqlString(url+"/") + ")",
		}, stmts...)...)
	}
	mustOK(t, session("lab", labPEM, "INSTALL "+demo+" FROM m", "LOAD "+demo+" FROM m"))
	got, _ := puller.Asks(ctx)
	if got[upstream.Ask503] < 1 || got[upstream.AskFetched] != 1 {
		t.Fatalf("lab's first INSTALL was not answered 503, then fetched: %v", got)
	}
	labCh, err := dst.st.GetChannel(ctx, "acme", "lab")
	if err != nil {
		t.Fatal(err)
	}
	if rs, err := dst.st.ListReleases(ctx, labCh.ID, demo); err != nil || len(rs) != 1 || rs[0].Origin != store.OriginUpstream {
		t.Fatalf("lab's release: %+v %v", rs, err)
	}
	prod, err := dst.st.GetChannel(ctx, "acme", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if rs, err := dst.st.ListReleases(ctx, prod.ID, demo); err != nil || len(rs) != 0 {
		t.Fatalf("prod, which follows the upstream no more: %+v %v", rs, err)
	}
}

// Spec 0053 phase 4b: a bundle import fills the catalogue, and a channel takes it by a follow. A
// site imports a bundle into its bundle-mode upstream air, which prod follows; edge follows air too, and
// DuckDB at the pin installs and loads the extension from edge.
func TestBundleFollow(t *testing.T) {
	b := needBuild(t)
	ctx := context.Background()
	const name = "loadable_extension_demo"
	src := startKista(t, b)
	src.release(name, release.AddOptions{})
	_, port, _ := net.SplitHostPort(src.addr)
	prefix := "https://localhost:" + port + "/acme/prod" // a bundle-mode upstream's prefix is https
	srcFP := src.activeKey(t).Fingerprint

	gw := startKista(t, b)
	p, _ := strconv.Atoi(port)
	eg, err := egress.New(egress.Config{OwnHost: "127.0.0.1", CAFile: testCA(t).caFile,
		Allow: []egress.Allow{{Prefix: netip.MustParsePrefix("127.0.0.1/32"), Ports: []uint16{uint16(p)}},
			{Prefix: netip.MustParsePrefix("::1/128"), Ports: []uint16{uint16(p)}}}})
	if err != nil {
		t.Fatal(err)
	}
	gwUp := &upstream.Service{Store: gw.st, Releases: gw.rel, Blob: gw.blob, Fetch: eg, Authz: authz.ServerAdmin{},
		MaxBody: 256 << 20, MaxIngests: 2, TempDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
	if _, err := addUpstream(ctx, gw, gwUp, upstream.Spec{Name: "src", Kind: store.UpstreamRepo, Prefix: prefix,
		Keys: []string{srcFP}, Platforms: []string{b.platform}, Visibility: store.Public, Entries: []store.UpstreamEntry{{Name: name}}}, "prod"); err != nil {
		t.Fatal(err)
	}

	site := startKista(t, b)
	edgePEM := site.channel(t, "edge")
	none, err := egress.New(egress.Config{})
	if err != nil {
		t.Fatal(err)
	}
	siteUp := &upstream.Service{Store: site.st, Releases: site.rel, Blob: site.blob, Fetch: none, Authz: authz.ServerAdmin{},
		MaxBody: 256 << 20, MaxIngests: 2, TempDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
	if _, err := addUpstream(ctx, site, siteUp, upstream.Spec{Name: "air", Kind: store.UpstreamRepo, Prefix: prefix,
		Mode: store.ModeBundle, Keys: []string{srcFP}, Platforms: []string{b.platform}, Visibility: store.Public,
		Entries: []store.UpstreamEntry{{Name: name}}}, "prod"); err != nil {
		t.Fatal(err)
	}
	if _, err := site.rel.SetFollow(ctx, serveAdmin, "acme", "edge", "upstream:air", ""); err != nil {
		t.Fatal(err)
	}
	pemKey, bundleFP, err := bundle.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	bundleKey, err := bundle.ParsePrivateKey(pemKey)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := siteUp.Plan(ctx, serveAdmin, upstream.PlanTargets{}, []string{bundleFP})
	if err != nil {
		t.Fatal(err)
	}
	pd, _ := json.Marshal(plan)
	var buf bytes.Buffer
	res, err := gwUp.Export(ctx, serveAdmin, &buf, upstream.ExportOptions{Plan: pd, Key: bundleKey, Sync: true, Holder: "e2e",
		PublicURL: "https://" + gw.addr, Version: "kista e2e"})
	if err != nil || res.Failed() {
		t.Fatalf("export: %+v %v", res, err)
	}
	ir, err := siteUp.Import(ctx, serveAdmin, &buf, upstream.ImportOptions{BundleKeys: []string{bundleFP}, Holder: "e2e"})
	if err != nil || len(ir.Targets) != 1 || ir.Targets[0].Result.Counts[store.CellLanded] != 1 {
		t.Fatalf("import: %+v %v", ir, err)
	}
	site.place(ctx) // an import places in the passthrough channels only; edge by the pass (spec 0053 phase 5b-6, P22)
	mustOK(t, newSession(t, b, nil).exec(
		createRepo("edge", "http://"+site.addr+"/acme/edge", edgePEM),
		"INSTALL "+name+" FROM edge",
		"LOAD "+name+" FROM edge",
	))
}
