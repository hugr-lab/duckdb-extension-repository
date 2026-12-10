package api_test

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bundle"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license/vectors"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/serve"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// The wire fixtures (spec 0046): testdata/wire/1 holds what kista 0.2 writes on each wire format
// another kista reads, as its real producers wrote it once: the serve handler's .well-known,
// -/names and -/revocations, a plan as kista admin bundle plan writes it, and the bundle an export
// made for that plan (files, a licence, a revocation, and the statements spec 0053 removed). They
// are never edited or regenerated; spec 0053 phase 3 removed the feed's fixtures with the feed.
//
// Every run of this test
//   - checks each file against the list of their SHA-256 written with them: a hand edit fails;
//   - gives the fixture's plan to an exporter (whose source's keys are not the plan's pins: only its
//     reading of the plan shows);
//   - makes the same things again with this binary's producers and fails if one no longer writes a
//     member a fixture has (a producer may add members, never drop one, but for the members spec
//     0053 removed with the feed);
//   - reads the fixtures with this binary's readers: a mirror's run over the dash routes and the
//     .well-known file (spec 0053 phase 5b-1: never -/revocations), an import of the bundle with its
//     licence (its revocation and its statements read through, never applied), and the index's files (spec 0050: a root, a part, an info and an icon, and a
//     suspended source's partial root and part, written by a later run with keys of its own) with
//     internal/info.
//
// KISTA_WRITE_WIRE=1 writes the files that are missing, once, with their lines of the checksums:
// when the directory is first made, and when a format gains a fixture.
const (
	wireDir    = "../../testdata/wire/1"
	wireSource = publicURL + "/acme/prod" // the source channel's prefix
	wirePath   = "/acme/prod"
	wireAPI    = "/api/v1/tenants/acme"
)

const wireSums = "SHA256SUMS"

func sha256hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var wireFiles = []string{"well-known.json", "names.json", "revocations.json", "plan.json", "bundle.kbundle",
	// the index (spec 0050), written by a later run than the files above, so with keys of its own:
	// the .well-known file of that run stands beside them
	wireIndexKeys, wireRoot, wirePart, wireInfo, wireIcon, wirePartialRoot, wireSuspendedPart}

// The index's fixtures (spec 0050 phase 2): the source's root, the part of its extension, the info
// of the build it serves, and the entry's icon, with the .well-known file whose key signed the root.
const (
	wireIndexKeys = "index-well-known.json"
	wireRoot      = "index.info.json"
	wirePart      = "part.info.json"
	wireInfo      = "build.info.json"
	wireIcon      = "icon.png"
	// the same source suspended, as a token holding install reads it: a root that says partial, and
	// the part of a name it holds, whose one row is a withdrawal with its reason
	wirePartialRoot   = "partial.info.json"
	wireSuspendedPart = "suspended-part.info.json"
)

// wireNet is the network between two kistas, without one: live, it calls the source kista's own
// handler and records what crossed; replaying, it answers with the fixtures' bytes.
type wireNet struct {
	h      http.Handler
	replay map[string][]byte // "GET <path>" or "POST <path>": the answer's bytes
	sent   map[string][]byte // "<path>": the first request body sent there
	got    map[string][]byte // "GET <path>": the last answer received
}

func (n *wireNet) do(method, raw string, hdr http.Header, body []byte) (int, http.Header, []byte) {
	u, err := url.Parse(raw)
	if err != nil {
		return 0, nil, nil
	}
	key := method + " " + u.Path
	if method == http.MethodPost {
		if _, ok := n.sent[u.Path]; !ok {
			n.sent[u.Path] = bytes.Clone(body)
		}
	}
	if n.h == nil {
		b, ok := n.replay[key]
		if !ok {
			return http.StatusNotFound, http.Header{}, nil
		}
		return http.StatusOK, http.Header{}, b
	}
	req := httptest.NewRequest(method, u.RequestURI(), bytes.NewReader(body))
	req.Host = u.Host
	for k, v := range hdr {
		req.Header[k] = v
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	n.h.ServeHTTP(rec, serve.WithHTTPS(req))
	if rec.Code == http.StatusOK {
		n.got[key] = bytes.Clone(rec.Body.Bytes())
	}
	return rec.Code, rec.Header(), rec.Body.Bytes()
}

func wireErr(status int) error {
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusNotFound:
		return egress.ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return &egress.AuthError{Status: status, Host: "kista.example"}
	}
	return &egress.StatusError{Status: status, Host: "kista.example"}
}

func (n *wireNet) Get(_ context.Context, raw string) ([]byte, http.Header, error) {
	status, hdr, body := n.do(http.MethodGet, raw, nil, nil)
	return body, hdr, wireErr(status)
}

func (n *wireNet) PostJSON(_ context.Context, raw string, hdr http.Header, body []byte, _ int64) ([]byte, error) {
	status, _, ans := n.do(http.MethodPost, raw, hdr, body)
	return ans, wireErr(status)
}

func (n *wireNet) Download(_ context.Context, raw string, o egress.DownloadOptions, w io.Writer) (egress.Download, error) {
	hdr := o.Header.Clone()
	if hdr == nil {
		hdr = http.Header{}
	}
	if o.ETag != "" {
		hdr.Set("If-None-Match", o.ETag)
	}
	status, ans, body := n.do(http.MethodGet, raw, hdr, nil)
	if status == http.StatusNotModified {
		return egress.Download{NotModified: true, ETag: o.ETag}, nil
	}
	if err := wireErr(status); err != nil {
		return egress.Download{}, err
	}
	if o.MaxBytes > 0 && int64(len(body)) > o.MaxBytes {
		return egress.Download{}, egress.ErrTooLarge
	}
	_, err := w.Write(body)
	return egress.Download{ETag: ans.Get("ETag"), Size: int64(len(body))}, err
}

func (n *wireNet) PortAllowed(uint16) bool { return true }

// wireKista is a kista downstream of the source: a gateway (it mirrors, exports) or a reader of the
// fixtures (it mirrors, imports).
type wireKista struct {
	t   *testing.T
	m   *mgmt
	ups *upstream.Service
	lic *licenses.Service
}

func newWireKista(t *testing.T, net *wireNet, token string) *wireKista {
	t.Helper()
	m := newMgmt(t)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	creds, err := credential.New([]config.Credential{{Name: "src", Prefixes: []string{publicURL + "/"},
		Kind: "token_file", TokenFile: tokenFile}}, credential.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.DiscardHandler)
	rel := &release.Service{Store: m.st, Blob: m.blob, Signers: m.env.keys, Authz: authz.ServerAdmin{}}
	k := &wireKista{t: t, m: m}
	k.lic = &licenses.Service{Store: m.st, Authz: authz.ServerAdmin{}, Enabled: true, Fetch: net, Credentials: credential.Configured(creds), Log: quiet}
	k.ups = &upstream.Service{Store: m.st, Releases: rel, Blob: m.blob, Fetch: net, Authz: authz.ServerAdmin{}, MaxBody: 1 << 20, MaxIngests: 4,
		TempDir: t.TempDir(), Log: quiet, Licenses: k.lic, Credentials: credential.Configured(creds)}
	return k
}

// tenant makes a tenant with a signed channel prod serving DuckDB v2.0.0.
func (k *wireKista) tenant(name string) {
	k.t.Helper()
	ten := k.m.env.ten
	fail := func(err error) {
		k.t.Helper()
		if err != nil {
			k.t.Fatal(err)
		}
	}
	_, err := ten.CreateTenant(ctx, admin, name, "")
	fail(err)
	_, err = ten.CreateChannel(ctx, admin, name, "prod", store.ChannelSigned, "")
	fail(err)
	_, err = ten.SetChannelVersions(ctx, admin, name, "prod", []string{"v2.0.0"}, nil)
	fail(err)
	fail(signer.GenerateKeyFile(filepath.Join(k.m.dir, name+".pem")))
	_, err = k.m.env.keys.Add(ctx, admin, name, "prod", "file:"+name+".pem", true)
	fail(err)
}

// mirror adds the server's mirror src (spec 0053 phase 5b-6), followed in the tenant's prod.
func (k *wireKista) mirror(tenant string, keys []string, entries ...string) store.Upstream {
	k.t.Helper()
	sp := upstream.Spec{Name: "src", Kind: store.UpstreamRepo, Prefix: wireSource, Mode: store.ModeMirror,
		Visibility: store.Public, Keys: keys, Platforms: []string{"linux_amd64"}}
	for _, e := range entries {
		sp.Entries = append(sp.Entries, store.UpstreamEntry{Name: e})
	}
	return k.addIn(tenant, sp)
}

// addIn adds an upstream, the server's, followed in the tenant's prod.
func (k *wireKista) addIn(tenant string, sp upstream.Spec) store.Upstream {
	k.t.Helper()
	u, err := k.ups.Add(ctx, admin, sp)
	if err != nil {
		k.t.Fatalf("the upstream %s: %v", sp.Name, err)
	}
	if _, err := k.ups.Releases.SetFollow(ctx, admin, tenant, "prod", store.SourceUpstreamPrefix+u.Name, ""); err != nil {
		k.t.Fatalf("the follow of %s: %v", sp.Name, err)
	}
	return u
}

// sync runs the mirror src, then one placement pass (spec 0053 phase 5b-6, P22: a run places at once
// in the passthrough channels only).
func (k *wireKista) sync() upstream.Result {
	k.t.Helper()
	u, err := k.ups.Sync(ctx, admin, "src", false)
	if err != nil {
		k.t.Fatal(err)
	}
	res, err := k.ups.RunUpstream(ctx, u.ID, func(context.Context) error { return nil })
	if err != nil {
		k.t.Fatalf("the mirror's run: %v", err)
	}
	(&release.Placer{Service: k.ups.Releases, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, true)
	return res
}

// wellKnownKeys are the fingerprints of the keys a .well-known file lists.
func wellKnownKeys(t *testing.T, data []byte) []string {
	t.Helper()
	var wk struct {
		Keys []string `json:"signature_keys"`
	}
	if err := json.Unmarshal(data, &wk); err != nil || len(wk.Keys) == 0 {
		t.Fatalf("the .well-known file: %s %v", data, err)
	}
	var out []string
	for _, k := range wk.Keys {
		pub, err := extfile.ParsePublicKey(k)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, extfile.Fingerprint(pub))
	}
	return out
}

// wireWorld is the source and the gateway wireProduce played, still live, and what crossed the wire.
type wireWorld struct {
	src   *mgmt
	gw    *wireKista
	files map[string][]byte
}

// wireProduce plays the source and its gateway with this binary and answers what crossed the wire:
// the fixtures' files, as they would be written today.
func wireProduce(t *testing.T) wireWorld {
	t.Helper()
	fail := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	// the source: tenant acme at publicURL, serving an extension that declares a licence key
	src := newMgmt(t)
	pemKey, err := extfile.MarshalPublicKeyPEM(&src.licKey.PublicKey)
	fail("the licence key", err)
	block, err := extfile.EncodeLicenseKeys(pemKey)
	fail("the licence key block", err)
	add := func(version string) store.Release {
		t.Helper()
		r, err := placeOwn(t, src.rel, "prod", keyed(t, version, block, "wire_duckdb_cpp_init"), "wire", false, false)
		fail("wire "+version, err)
		return r
	}
	first := add("1.0")
	token := src.keys.sign(t, idpURL, map[string]any{"sub": "feeder", "aud": publicURL + "/acme"})

	// the gateway: it mirrors the source's channel (spec 0053 phase 5b-1: never its revocations), and
	// holds a licence of the extension
	net := &wireNet{h: src.h, sent: map[string][]byte{}, got: map[string][]byte{}}
	gw := newWireKista(t, net, token)
	gw.tenant("gw")
	wk, _, err := net.Get(ctx, wireSource+"/.well-known/duckdb-extension-repo.json")
	fail("the .well-known file", err)
	keys := wellKnownKeys(t, wk)
	gw.mirror("gw", keys, "wire")
	if res := gw.sync(); res.Counts[store.CellLanded] != 1 || res.Error != "" {
		t.Fatalf("the gateway's first run: %+v", res)
	}
	// the site: a tenant with a bundle-mode upstream (a version filter on its entry). Its first plan
	// and bundle are not fixtures: they leave it holding wire 1.0, so that its next plan names a held
	// cell
	gw.tenant("site")
	gw.addIn("site", upstream.Spec{Name: "air", Kind: store.UpstreamRepo, Prefix: wireSource,
		Mode: store.ModeBundle, Visibility: store.Public, Keys: keys, Platforms: []string{"linux_amd64"},
		Entries: []store.UpstreamEntry{{Name: "wire", Versions: []string{"1.0", "1.1"}}}})
	keyPEM, fp, err := bundle.GenerateKey()
	fail("the bundle key", err)
	priv, err := bundle.ParsePrivateKey(keyPEM)
	fail("the bundle key", err)
	planOf := func() []byte {
		t.Helper()
		plan, err := gw.ups.Plan(ctx, admin, upstream.PlanTargets{Licenses: true}, []string{fp})
		fail("the plan", err)
		data, err := json.MarshalIndent(plan, "", "  ") // as kista admin bundle plan writes it
		fail("the plan", err)
		return append(data, '\n')
	}
	export := func(plan []byte) (upstream.ExportResult, []byte) {
		t.Helper()
		var out bytes.Buffer
		res, err := gw.ups.Export(ctx, admin, &out, upstream.ExportOptions{Plan: plan, Key: priv, Licenses: true,
			PublicURL: "https://gw.example", Version: "kista v0.2.0"})
		fail("the export", err)
		return res, out.Bytes()
	}
	_, firstBundle := export(planOf())
	imp, err := gw.ups.Import(ctx, admin, bytes.NewReader(firstBundle), upstream.ImportOptions{BundleKeys: []string{fp}, Holder: "test"})
	if err != nil || imp.Problem != "" || len(imp.Targets) != 1 {
		t.Fatalf("the site's first import: %+v %v", imp, err)
	}

	// the source releases 1.1 and yanks 1.0: the gateway takes the new one (spec 0053 phase 5b-1: the
	// yank is the source's alone)
	add("1.1")
	_, err = src.rel.Apply(ctx, admin, "acme", "prod", "", first.ID, release.Yank, 0)
	fail("the yank", err)
	if res := gw.sync(); res.Counts[store.CellLanded] != 1 || res.Error != "" {
		t.Fatalf("the gateway's second run: %+v", res)
	}
	// a licence, as its issuer signs it (kista issues none): the gateway holds it for the mirror's
	// entry, a server row (spec 0053 phase 5b-6: an export of an upstream's source carries the server
	// rows, as the relay or a bundle writes them)
	now := time.Now().Unix()
	lic := vectors.Sign(src.licKey, vectors.Header(src.licKey), `{"v":1,"iss":"https://issuer.example","jti":"lic-wire-1","sub":"acme",`+
		`"holder":"Acme","ext":"wire","plan":"pro","iat":`+itoa(now-60)+`,"exp":4102444800}`)
	tok, err := license.Parse(lic)
	fail("the gateway's licence", err)
	fail("the gateway's licence", gw.m.st.InTx(ctx, "", func(tx *store.Tx) error {
		srcUp, err := tx.GetUpstream(ctx, "src")
		if err != nil {
			return err
		}
		l := store.License{PackageType: pkgtype.DuckDBExtension, Name: tok.Extension, Entry: store.UpstreamSource(srcUp.ID), LicenseID: tok.ID,
			Issuer: tok.Issuer, HolderID: tok.HolderID, Holder: tok.Holder, Plan: tok.Plan, Token: lic, Key: tok.Key, IssuedAt: tok.IssuedAt,
			ExpiresAt: tok.ExpiresAt, GraceUntil: tok.GraceUntil(), Visibility: store.Private, Actor: "system:licenses"}
		return tx.PutLicense(ctx, &l, 0)
	}))

	// the dash routes and the .well-known file, as anyone reads them
	for _, p := range []string{"/-/names", "/-/revocations"} {
		_, _, err := net.Get(ctx, wireSource+p)
		fail(p, err)
	}

	// the site's next plan, and the gateway's export for it: the fixtures
	planData := planOf()
	res, bundleData := export(planData)
	// spec 0053 phase 5b-1: a bundle carries no revocations
	if res.Failed() || len(res.Sources) != 1 || res.Sources[0].Counts[bundle.Fetched] != 1 || len(res.Sources[0].Licenses) != 1 ||
		res.Sources[0].Counts["revocations"] != 0 {
		t.Fatalf("the export: %+v", res.Sources)
	}
	if p := readBundle(t, bundleData, nil); len(p.m.Sources) != 1 || p.m.Format != bundle.ManifestFormat ||
		strings.Contains(string(p.manifest), "revocations") {
		t.Fatalf("the export's revocations: %s", p.manifest)
	}
	// the source's index (spec 0050), as anyone reads it: the entry given its metadata and an icon,
	// then the root, the part it names, the info of the build the part lists, and the icon
	if r := src.call(t, "PUT", wireAPI+"/catalogue/tenant:acme/extensions/wire/meta", src.toks["tenant admin"],
		`{"docs":"https://docs.example/wire","homepage":"https://wire.example","repository":"https://github.com/acme/wire","license":"Apache-2.0",`+
			iconBody("A wire fixture", pngIcon(t, 64))[1:]); r.status != 200 {
		t.Fatalf("the entry's metadata: %d %s", r.status, r.body)
	}
	index := func(rest string) []byte {
		t.Helper()
		b, _, err := net.Get(ctx, wireSource+"/"+rest)
		fail(rest, err)
		return b
	}
	rootFile := index(info.RootPath)
	partFile := index(info.PartPath("wire"))
	var part info.Part
	fail("the part", json.Unmarshal(partFile, &part))
	if len(part.Builds) != 1 || part.Builds[0].Href == "" || part.Icon == nil {
		t.Fatalf("the source's part: %s", partFile)
	}
	infoFile, iconFile := index(part.Builds[0].Href), index(part.Icon.Href)
	// a key's version (spec 0053 phase 5a-3: the tenant's own source) placed and withdrawn with a
	// reason, then the tenant suspended: what it still says to a token holding install on that name
	sa := src.toks["server admin"]
	must := func(what string, want int, r resp) {
		t.Helper()
		if r.status != want {
			t.Fatalf("%s: %d %s", what, r.status, r.body)
		}
	}
	must("its build", 201, src.upload(t, wireAPI+"/catalogue/extensions/geo_tools/builds?version=1.0&platform=linux_amd64",
		src.addKey(t, sa, "acme"), built(t, "1.0", "geo_tools_duckdb_cpp_init")))
	must("its placement", 201, src.call(t, "POST", wireAPI+"/channels/prod/extensions/geo_tools/releases/place", sa,
		`{"source":"tenant:acme","version":"1.0"}`))
	must("its take-back", 200, src.call(t, "POST", wireAPI+"/catalogue/extensions/geo_tools/versions/1.0/take-back", sa,
		`{"reason":"CVE-2026-0001"}`))
	_, err = src.env.adm.AddGrant(ctx, admin, "acme", "subject:corp|feeder", []string{"install"}, tenants.GrantOn{Package: "geo_tools"})
	fail("the install grant", err)
	_, err = src.ten.SetTenantState(ctx, admin, "acme", store.TenantSuspended, 0)
	fail("suspending the source", err)
	held := func(rest string) []byte {
		t.Helper()
		status, _, b := net.do(http.MethodGet, wireSource+"/"+rest, http.Header{"Authorization": {"Bearer " + token}}, nil)
		if status != http.StatusOK {
			t.Fatalf("the suspended source's %s: %d", rest, status)
		}
		return b
	}
	partialFile, suspendedFile := held(info.RootPath), held(info.PartPath("geo_tools"))
	_, err = src.ten.SetTenantState(ctx, admin, "acme", store.TenantActive, 0)
	fail("resuming the source", err)
	return wireWorld{src: src, gw: gw, files: map[string][]byte{
		wireIndexKeys: wk, wirePartialRoot: partialFile, wireSuspendedPart: suspendedFile, wireRoot: rootFile, wirePart: partFile, wireInfo: infoFile, wireIcon: iconFile,
		"well-known.json":  wk,
		"names.json":       net.got["GET "+wirePath+"/-/names"],
		"revocations.json": net.got["GET "+wirePath+"/-/revocations"],
		"plan.json":        planData,
		"bundle.kbundle":   bundleData,
	}}
}

// wireIndex reads the index's fixtures with this binary's readers (spec 0050): the root verifies
// with the key of the .well-known file written with it and lists every name; the part is the one
// its hash names, with the entry's metadata, its icon, the build served and the one taken back; the
// info is the one the part names, of that build, listing nothing (documents are not served by this
// phase); the icon is the bytes the part names.
func wireIndex(t *testing.T, fix map[string][]byte) {
	t.Helper()
	var wk struct {
		Keys []string `json:"signature_keys"`
	}
	if err := json.Unmarshal(fix[wireIndexKeys], &wk); err != nil || len(wk.Keys) == 0 {
		t.Fatalf("%s: %v", wireIndexKeys, err)
	}
	pinned := map[string]*rsa.PublicKey{}
	for _, k := range wk.Keys {
		pub, err := extfile.ParsePublicKey(k)
		if err != nil {
			t.Fatal(err)
		}
		pinned[extfile.Fingerprint(pub)] = pub
	}
	root, err := info.VerifyRoot(fix[wireRoot], pinned)
	if err != nil || !root.Complete() || root.Skipped.Total() != 0 || root.PackageType != pkgtype.DuckDBExtension || root.IssuedAt == "" {
		t.Fatalf("%s: %v %+v", wireRoot, err, root)
	}
	at := slices.IndexFunc(root.Names, func(n info.RootName) bool { return n.Name == "wire" })
	if at < 0 {
		t.Fatalf("%s lists no wire: %+v", wireRoot, root.Names)
	}
	part, err := info.DecodePart(fix[wirePart], root.Names[at])
	if err != nil || part.Skipped.Total() != 0 || part.Meta == nil || part.Meta.Summary != "A wire fixture" || part.Meta.Docs == "" ||
		part.Meta.Homepage == "" || part.Meta.Repository == "" || part.Meta.License != "Apache-2.0" || part.Icon == nil ||
		len(part.Builds) != 1 || part.Builds[0].Version != "1.1" || part.Builds[0].Info == "" ||
		len(part.Revoked) != 1 || part.Revoked[0].Version != "1.0" || part.Revoked[0].State != store.RevokeYanked {
		t.Fatalf("%s: %v %+v", wirePart, err, part)
	}
	if b := fix[wireIcon]; info.Sum(b) != part.Icon.SHA256 || int64(len(b)) != part.Icon.Size || info.CheckArtifactHref(part.Icon.Href) != nil {
		t.Fatalf("%s is not the icon the part names: %+v", wireIcon, part.Icon)
	}
	in, err := info.DecodeInfo(fix[wireInfo], "wire", part.Builds[0])
	if err != nil || in.Version != "1.1" || in.BodyHash != part.Builds[0].BodyHash {
		t.Fatalf("%s: %v %+v", wireInfo, err, in)
	}
	// a suspended source: a root that lists not all of its names, and removes none at its reader;
	// a part that only takes away, its row with the withdrawal's reason
	partial, err := info.VerifyRoot(fix[wirePartialRoot], pinned)
	if err != nil || !partial.Partial || partial.Complete() || partial.Skipped.Total() != 0 || len(partial.Names) != 1 ||
		partial.Names[0].Name != "geo_tools" {
		t.Fatalf("%s: %v %+v", wirePartialRoot, err, partial)
	}
	sp, err := info.DecodePart(fix[wireSuspendedPart], partial.Names[0])
	if err != nil || sp.Skipped.Total() != 0 || len(sp.Builds) != 0 || sp.Meta != nil || sp.Icon != nil || len(sp.Revoked) != 1 ||
		sp.Revoked[0].Version != "1.0" || sp.Revoked[0].State != store.RevokeWithdrawn || sp.Revoked[0].Reason != "CVE-2026-0001" {
		t.Fatalf("%s: %v %+v", wireSuspendedPart, err, sp)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

// members lists a JSON document's member paths ("a.b[].c"); a string that is itself a base64 JSON
// object (a root's payload) is walked too.
func members(t *testing.T, data []byte) []string {
	t.Helper()
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("not JSON: %v\n%.200s", err, data)
	}
	set := map[string]bool{}
	var walk func(v any, at string)
	walk = func(v any, at string) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				p := at + "." + k
				set[p] = true
				walk(e, p)
			}
		case []any:
			for _, e := range x {
				walk(e, at+"[]")
			}
		case string:
			if raw, err := base64.StdEncoding.DecodeString(x); err == nil && len(raw) > 1 && raw[0] == '{' {
				var inner any
				if json.Unmarshal(raw, &inner) == nil {
					walk(inner, at+"{}")
				}
			}
		}
	}
	walk(v, "")
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// bundleParts reads a bundle whole: its manifest, and its entries' bytes by what they are (the
// statements a bundle carried before spec 0053 are read through).
type bundleParts struct {
	manifest  []byte
	wellKnown []byte
	files     map[string][]byte // by cell name: the gzip entry
	m         *bundle.Manifest
}

func readBundle(t *testing.T, data []byte, pinned []string) bundleParts {
	t.Helper()
	b, err := bundle.Open(bytes.NewReader(data), time.Now(), func(fp string) bool { return pinned == nil || slices.Contains(pinned, fp) })
	if err != nil || !b.Signed {
		t.Fatalf("the bundle: %v", err)
	}
	p := bundleParts{manifest: b.ManifestBytes, files: map[string][]byte{}, m: b.Manifest}
	byFile := b.Manifest.CellsByFile()
	for {
		it, err := b.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("the bundle: %v", err)
		}
		switch {
		case it.WellKnown != nil:
			p.wellKnown = it.Data
		case it.R != nil:
			raw, err := io.ReadAll(it.R)
			if err != nil {
				t.Fatal(err)
			}
			for _, ref := range byFile[it.File] {
				p.files[ref.Cell.Name] = raw
			}
		}
	}
	if missing := b.Missing(); len(missing) != 0 {
		t.Fatalf("the bundle misses %v", missing)
	}
	return p
}

// wireMembers are a fixture's member paths, by part for the bundle.
func wireMembers(t *testing.T, name string, data []byte) map[string][]string {
	t.Helper()
	if name == wireIcon {
		return nil // an image: bound by its hash in the part
	}
	if name != "bundle.kbundle" {
		return map[string][]string{name: members(t, data)}
	}
	p := readBundle(t, data, nil)
	return map[string][]string{"bundle manifest": members(t, p.manifest), "bundle .well-known": members(t, p.wellKnown)}
}

// wireRemoved are the members spec 0053 removed, by part: no producer writes them, and no reader
// acts on them: phase 3's feeds, and phase 5b-1's revocations (a site accepts none, an export
// carries none, the manifest has no member for them), each ignored as an unknown member; and phase
// 5b-6's plan tenant (a plan and an import are the server's: a plan names no tenant, and an earlier
// plan's, read through, informs only).
var wireRemoved = map[string][]string{"plan.json": {".feeds", ".accepts_revocations", ".tenant"},
	"bundle manifest": {".feeds", ".sources[].revocations", ".plan.tenant"}}

func TestWireFixtures(t *testing.T) {
	// the producer check has teeth: a member dropped anywhere, in a root's payload too, is a path gone
	inner := base64.StdEncoding.EncodeToString([]byte(`{"seq":1,"summary":{"x":1}}`))
	if got := members(t, []byte(`{"a":{"b":[{"c":1}]},"payload":"`+inner+`"}`)); !slices.Equal(got,
		[]string{".a", ".a.b", ".a.b[].c", ".payload", ".payload{}.seq", ".payload{}.summary", ".payload{}.summary.x"}) {
		t.Fatalf("member paths: %v", got)
	}
	world := wireProduce(t)
	fresh := world.files
	for _, name := range wireFiles {
		if len(fresh[name]) == 0 {
			t.Fatalf("the producers wrote no %s", name)
		}
	}
	if os.Getenv("KISTA_WRITE_WIRE") == "1" {
		if err := os.MkdirAll(wireDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range wireFiles {
			p := filepath.Join(wireDir, name)
			if _, err := os.Stat(p); err == nil {
				continue // a wire fixture is never rewritten
			}
			if err := os.WriteFile(p, fresh[name], 0o644); err != nil {
				t.Fatal(err)
			}
		}
		// a file's line is written once, with the file: a later format's fixtures are added to the
		// list, and no line of it is ever written again
		sums, _ := os.ReadFile(filepath.Join(wireDir, wireSums))
		for _, name := range wireFiles {
			if strings.Contains(string(sums), "  "+name+"\n") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(wireDir, name))
			if err != nil {
				t.Fatal(err)
			}
			sums = append(sums, sha256hex(b)+"  "+name+"\n"...)
		}
		if err := os.WriteFile(filepath.Join(wireDir, wireSums), sums, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fix := map[string][]byte{}
	for _, name := range wireFiles {
		b, err := os.ReadFile(filepath.Join(wireDir, name))
		if err != nil {
			t.Fatalf("a wire fixture is missing (they are committed, never regenerated): %v", err)
		}
		fix[name] = b
	}
	// never edited: each file is the one written then
	sums, err := os.ReadFile(filepath.Join(wireDir, wireSums))
	if err != nil {
		t.Fatalf("the fixtures' checksums are missing: %v", err)
	}
	for _, name := range wireFiles {
		if !strings.Contains(string(sums), sha256hex(fix[name])+"  "+name+"\n") {
			t.Errorf("%s is not the file that was written with the fixtures (%s): a wire fixture is never edited", name, wireSums)
		}
	}
	if n := strings.Count(string(sums), "\n"); n != len(wireFiles) {
		t.Errorf("%s lists %d files, the fixtures are %d", wireSums, n, len(wireFiles))
	}

	// this release's exporter reads the fixture's plan: its request is taken (the source, its cell
	// and versions; its feed, which spec 0053 removed, ignored). The plan pins the source's keys that
	// were made with the fixtures and thrown away, so against today's source the export answers that
	// its .well-known file lists none of them, and carries nothing of the source (when the fixtures
	// are first written the keys are the same, and it carries everything)
	var answer bytes.Buffer
	xres, err := world.gw.ups.Export(ctx, admin, &answer, upstream.ExportOptions{Plan: fix["plan.json"], Licenses: true,
		PublicURL: "https://gw.example", Version: "kista v0.2.0"})
	if err != nil || xres.PlanSHA256 != sha256hex(fix["plan.json"]) || len(xres.Sources) != 1 || xres.Sources[0].Prefix != wireSource {
		t.Errorf("an export for plan.json: %+v %v", xres, err)
	} else if written := os.Getenv("KISTA_WRITE_WIRE") == "1" && xres.Sources[0].Error == ""; !written &&
		!strings.Contains(xres.Sources[0].Error, "lists none of the plan's keys") {
		t.Errorf("an export for plan.json, against other keys: %+v", xres)
	}

	// the producers: what this binary writes today has every member the fixtures have
	for _, name := range wireFiles {
		was, is := wireMembers(t, name, fix[name]), wireMembers(t, name, fresh[name])
		for part, paths := range was {
			for _, p := range paths {
				if slices.ContainsFunc(wireRemoved[part], func(gone string) bool {
					return p == gone || strings.HasPrefix(p, gone+".") || strings.HasPrefix(p, gone+"[]")
				}) {
					continue
				}
				if !slices.Contains(is[part], p) {
					t.Errorf("%s: this release's producer no longer writes %s", part, p)
				}
			}
		}
	}

	wireIndex(t, fix)

	// the readers: a kista of this binary downstream of the fixtures
	var plan bundle.Plan
	// (its accepts_revocations, spec 0053 phase 5b-1, a member no kista reads any more; its tenant,
	// phase 5b-6, read through and valid, informing only)
	if err := bundle.Decode(fix["plan.json"], &plan); err != nil || plan.Validate() != nil || len(plan.Sources) != 1 ||
		!plan.Licenses || !strings.Contains(string(fix["plan.json"]), `"accepts_revocations": true`) || plan.Tenant != "site" {
		t.Fatalf("plan.json: %v %v %+v", err, plan.Validate(), plan)
	}
	// a cell the site held when it planned (its etag and body, its entry's versions)
	if c := plan.Sources[0].Cells; len(c) != 1 || c[0].ETag == "" || c[0].BodyHash == "" || len(c[0].Versions) != 2 {
		t.Fatalf("plan.json's cell: %+v", c)
	}
	parts := readBundle(t, fix["bundle.kbundle"], plan.BundleKeys)
	// the revocations an earlier kista's export carried (spec 0053 phase 5b-1: no member of this
	// binary's manifest; read here from the fixture as written)
	var carried struct {
		Sources []struct {
			Revocations []struct {
				Name     string `json:"name"`
				Version  string `json:"version"`
				Platform string `json:"platform"`
				BodyHash string `json:"body_hash"`
			} `json:"revocations"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(parts.manifest, &carried); err != nil || len(carried.Sources) != 1 || len(carried.Sources[0].Revocations) != 1 {
		t.Fatalf("bundle.kbundle's revocations: %+v %v", carried, err)
	}
	if parts.m.Format != bundle.ManifestFormatV2 || len(parts.m.Sources) != 1 || len(parts.m.Sources[0].Licenses) != 1 ||
		len(parts.files["wire"]) == 0 {
		t.Fatalf("bundle.kbundle's manifest: %+v", parts.m)
	}
	net := &wireNet{sent: map[string][]byte{}, got: map[string][]byte{}, replay: map[string][]byte{
		"GET " + wirePath + "/.well-known/duckdb-extension-repo.json":      fix["well-known.json"],
		"GET " + wirePath + "/-/names":                                     fix["names.json"],
		"GET " + wirePath + "/-/revocations":                               fix["revocations.json"],
		"GET " + wirePath + "/v2.0.0/linux_amd64/wire.duckdb_extension.gz": parts.files["wire"], // the file the bundle carries
	}}
	r := newWireKista(t, net, "T")
	keys := wellKnownKeys(t, fix["well-known.json"])
	revoked := carried.Sources[0].Revocations[0]
	// the revoked build is one a downstream held before the source revoked it (a revoked release is
	// served and exported no more): each upstream here is given it, as its record only
	hold := func(tenant string, u store.Upstream) store.Build {
		t.Helper()
		b := store.Build{Source: store.UpstreamSource(u.ID), Name: revoked.Name, PackageVersion: revoked.Version,
			Platform: revoked.Platform, ABI: store.ABICPP, DuckDBVersion: "v2.0.0", BodyHash: revoked.BodyHash, Origin: store.OriginUpstream,
			CreatedBy: "test"}
		if err := r.m.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, "", &b) }); err != nil {
			t.Fatal(err)
		}
		return b
	}
	// spec 0053 phase 5b-1 (the owner's): a remote's revocations are never applied: the held build
	// stays unmarked, and nothing is taken back
	untouched := func(what string, b store.Build) {
		t.Helper()
		if err := r.m.st.InTx(ctx, "", func(tx *store.Tx) error {
			got, err := tx.GetBuild(ctx, b.ID)
			if err == nil && got.Withdrawn() {
				err = fmt.Errorf("%s: the held build is marked", what)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if n, err := store.CountRaw(ctx, r.m.st, "taken_back", "source = ?", b.Source); err != nil || n != 0 {
			t.Fatalf("%s: %d take-backs %v", what, n, err)
		}
	}

	// online: a mirror reads the .well-known file and -/names ("*"), never -/revocations
	r.tenant("gw")
	u := r.mirror("gw", keys, "*")
	held := hold("gw", u)
	res := r.sync()
	var names struct {
		Names []string `json:"names"`
	}
	_ = json.Unmarshal(fix["names.json"], &names)
	got, err := r.ups.Get(ctx, admin, "src")
	if err != nil || res.Error != "" || !got.RemoteKista || res.Counts[store.CellLanded] != 1 || !slices.Contains(got.Discovered, "wire") ||
		!slices.Contains(names.Names, "wire") {
		t.Fatalf("the mirror's run over the fixtures: %+v, discovered %v, names.json %v, %v", res, got.Discovered, names.Names, err)
	}
	for _, p := range res.Problems {
		if p.Outcome == "names" {
			t.Fatalf("the mirror could not read a dash route's fixture: %+v", p)
		}
	}
	if b, read := net.got["GET "+wirePath+"/-/revocations"]; read {
		t.Fatalf("the mirror read -/revocations: %s", b)
	}
	untouched("the mirror", held)

	// offline: an import of the bundle, into an upstream made before the plan was
	r.tenant("site")
	clock := r.m.st.Now
	r.m.st.Now = func() time.Time { return plan.CreatedAt.Add(-time.Hour) }
	air := r.addIn("site", upstream.Spec{Name: "air", Kind: store.UpstreamRepo, Prefix: plan.Sources[0].Prefix,
		Mode: store.ModeBundle, Visibility: store.Public, Keys: plan.Sources[0].Keys, Platforms: []string{"linux_amd64"},
		Entries: []store.UpstreamEntry{{Name: "wire"}}})
	r.m.st.Now = clock
	heldAir := hold("site", air)
	imp, err := r.ups.Import(ctx, admin, bytes.NewReader(fix["bundle.kbundle"]), upstream.ImportOptions{BundleKeys: plan.BundleKeys, Holder: "test"})
	// the statements the bundle carries are read through (spec 0053: a bundle carries no documents)
	if err != nil || imp.Problem != "" || len(imp.Targets) != 1 || len(imp.LeftOut) != 0 || imp.Skipped == 0 {
		t.Fatalf("the import: %+v %v", imp, err)
	}
	if tg := imp.Targets[0]; tg.Status != upstream.TargetImported || tg.Upstream != "air" || tg.Result.Counts[store.CellLanded] != 1 ||
		len(tg.Result.Problems) != 0 {
		t.Fatalf("the upstream's import: %+v", tg)
	}
	if imp.Licenses == nil || imp.Licenses.Counts["stored"] != 1 || len(imp.Licenses.Refused) != 0 {
		t.Fatalf("the bundle's licence: %+v", imp.Licenses)
	}
	untouched("the bundle's import", heldAir)
	if n, err := store.CountRaw(ctx, r.m.st, "attachments", "1 = 1"); err != nil || n != 0 { // spec 0053 phase 5b-2: documents name no tenant
		t.Fatalf("the bundle's statements brought documents: %d %v", n, err)
	}
}
