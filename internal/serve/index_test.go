package serve

import (
	"bytes"
	"context"
	"crypto/rsa"
	"errors"
	"image"
	"image/png"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/icon"
	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/statement"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

const (
	rootPath = "/acme/prod/-/index.info.json"
	partsAt  = "/acme/prod/-/index/"
)

// indexEnv is a channel with a public and a private name, a tenant that signs statements, and what
// reads its index.
type indexEnv struct {
	*env
	t   *testing.T
	att *attachment.Service
	dir string // the key files
}

func newIndexEnv(t *testing.T) (*indexEnv, *fakeIDP, *tenants.AuthAdmin) {
	t.Helper()
	en, idp, adm := authEnv(t, "https")
	x := &indexEnv{env: en, t: t, dir: en.keys.Signers.(signer.Resolver).FileDir}
	x.att = &attachment.Service{Store: en.st, Blob: en.h.blob, Authz: authz.ServerAdmin{}, Keys: en.keys, PublicURL: publicURL}
	x.attestationKey("att.pem", true)
	en.rel.Meta = release.MetaLimits{SummaryMax: 160, LicenseMax: 100, URLMax: 400, Icon: icon.Limits{MaxBytes: 256 << 10, MinSide: 64, MaxSide: 512}}
	return x, idp, adm
}

func (x *indexEnv) attestationKey(file string, active bool) store.Key {
	x.t.Helper()
	if err := signer.GenerateKeyFile(filepath.Join(x.dir, file)); err != nil {
		x.t.Fatal(err)
	}
	k, err := x.keys.AddAttestation(ctx, admin, "acme", "file:"+file, active)
	if err != nil {
		x.t.Fatal(err)
	}
	return k
}

// share attaches a document to a release's body and shares it.
func (x *indexEnv) share(r store.Release, kind, mediaType, content string) store.Attachment {
	x.t.Helper()
	a, err := x.att.Attach(ctx, admin, "acme", pkgtype.Of(r.Name), attachment.AttachInput{BodyHash: candidate(x.t, x.env, r).BodyHash, Kind: kind,
		MediaType: mediaType, Title: "A document", Content: []byte(content)})
	if err != nil {
		x.t.Fatal(err)
	}
	return x.flag(a, true)
}

func (x *indexEnv) flag(a store.Attachment, shared bool) store.Attachment {
	x.t.Helper()
	out, err := x.att.SetFlags(ctx, admin, "acme", pkgtype.Of(x.nameOf(a)), a.ID, nil, &shared, 0)
	if err != nil {
		x.t.Fatal(err)
	}
	return out
}

// nameOf is the name of the build a document is about.
func (x *indexEnv) nameOf(a store.Attachment) string {
	x.t.Helper()
	for _, name := range []string{"tresor", "acl", "hidden"} {
		rs, err := x.rel.List(ctx, admin, "acme", "prod", name)
		if err != nil {
			x.t.Fatal(err)
		}
		if slices.ContainsFunc(rs, func(c store.Candidate) bool { return c.BodyHash == a.BodyHash }) {
			return name
		}
	}
	x.t.Fatalf("no build with the body of %s", a.ID)
	return ""
}

func (x *indexEnv) pinned() map[string]*rsa.PublicKey {
	return map[string]*rsa.PublicKey{extfile.Fingerprint(x.pub): x.pub}
}

// root reads and verifies the root in a caller's view.
func (x *indexEnv) root(hdr map[string]string) (answer, info.Root) {
	x.t.Helper()
	a := x.do(x.t, "GET", rootPath, hdr)
	if a.status != 200 {
		x.t.Fatalf("the root: %d %s", a.status, a.body)
	}
	r, err := info.VerifyRoot(a.body, x.pinned())
	if err != nil {
		x.t.Fatalf("the root does not verify: %v", err)
	}
	return a, r
}

// part reads the part a root names, bound by its hash.
func (x *indexEnv) part(r info.Root, name string, hdr map[string]string) (answer, info.Part) {
	x.t.Helper()
	i := slices.IndexFunc(r.Names, func(n info.RootName) bool { return n.Name == name })
	if i < 0 {
		x.t.Fatalf("the root lists no %s: %+v", name, r.Names)
	}
	a := x.do(x.t, "GET", partsAt+name+".info.json", hdr)
	if a.status != 200 {
		x.t.Fatalf("the part of %s: %d", name, a.status)
	}
	p, err := info.DecodePart(a.body, r.Names[i])
	if err != nil || p.Skipped.Total() != 0 {
		x.t.Fatalf("the part of %s: %v %+v", name, err, p.Skipped)
	}
	return a, p
}

// buildInfo reads the info a part's build names, bound by its hash, at the href the part gives.
func (x *indexEnv) buildInfo(p info.Part, version string, hdr map[string]string) (answer, info.Info) {
	x.t.Helper()
	i := slices.IndexFunc(p.Builds, func(b info.Build) bool { return b.Version == version })
	if i < 0 || p.Builds[i].Href == "" {
		x.t.Fatalf("the part lists no info for %s %s: %+v", p.Name, version, p.Builds)
	}
	a := x.do(x.t, "GET", "/acme/prod/"+p.Builds[i].Href, hdr)
	if a.status != 200 {
		x.t.Fatalf("the info at %s: %d", p.Builds[i].Href, a.status)
	}
	in, err := info.DecodeInfo(a.body, p.Name, p.Builds[i])
	if err != nil || in.Skipped.Total() != 0 {
		x.t.Fatalf("the info of %s %s: %v %+v", p.Name, version, err, in.Skipped)
	}
	return a, in
}

func names(r info.Root) []string {
	var out []string
	for _, n := range r.Names {
		out = append(out, n.Name)
	}
	return out
}

func pngIcon(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for i := range img.Pix {
		img.Pix[i] = uint8(i)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Spec 0050: the root, the parts, the infos and the artifacts of a signed channel. A caller sees
// the public builds, and the private ones of the names it holds install on; a part has a public
// and a whole variant, and a root lists the hash of the caller's; a document shared is in its
// build's info with its issuer's signed statement, which verifies with the key the root gives; an
// info is answered as the binary at its path; an artifact goes to whoever is served a file that
// lists it, as a file never to be rendered.
func TestIndex(t *testing.T) {
	x, idp, adm := newIndexEnv(t)
	tok := bearerHdr(idp.token(t, nil))
	pub := x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	priv := x.add(t, ext(t, 2000, 2, cpp("1.1")), release.AddOptions{Unchecked: true, Name: "tresor", Private: true})
	x.add(t, ext(t, 2000, 3, cpp("2.0")), release.AddOptions{Unchecked: true, Name: "acl"})
	hidden := x.add(t, ext(t, 2000, 4, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "hidden", Private: true})
	summary, docs, icon := "A vault for secrets", "https://docs.example/tresor", pngIcon(t)
	if _, err := x.rel.SetEntryMeta(ctx, admin, "acme", "", "tenant", "tresor", release.MetaWrite{Summary: &summary, Docs: &docs,
		Icon: &release.IconInput{ContentType: "image/png", Data: icon}}); err != nil {
		t.Fatal(err)
	}
	notes := x.share(pub, store.KindNotes, attachment.Markdown, "# Notes\n")

	// anonymous: the public names, their public parts
	a, root := x.root(nil)
	if !slices.Equal(names(root), []string{"acl", "tresor"}) || root.PackageType != pkgtype.DuckDBExtension || root.Partial || !root.Complete() ||
		a.header.Get("Cache-Control") != "public, no-cache, no-transform" || a.header.Get("Vary") != "Authorization" ||
		a.header.Get("Content-Type") != "application/json" || a.header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("the public root: %+v %v", root, a.header)
	}
	if _, err := time.Parse(time.RFC3339, root.IssuedAt); err != nil || !strings.HasSuffix(root.IssuedAt, "Z") {
		t.Fatalf("issued_at: %q", root.IssuedAt)
	}
	etag := a.header.Get("ETag")
	if c := x.do(t, "GET", rootPath, map[string]string{"If-None-Match": etag}); c.status != 304 || etag == "" {
		t.Fatalf("the root, conditional: %d %q", c.status, etag)
	}
	if h := x.do(t, "HEAD", rootPath, nil); h.status != 200 || len(h.body) != 0 || h.header.Get("Content-Length") != itoa(len(a.body)) ||
		h.header.Get("ETag") != etag {
		t.Fatalf("the root, HEAD: %d %v", h.status, h.header)
	}
	pa, part := x.part(root, "tresor", nil)
	if len(part.Builds) != 1 || part.Builds[0].Version != "1.0" || part.Builds[0].BodyHash != candidate(t, x.env, pub).BodyHash ||
		part.Meta == nil || part.Meta.Summary != summary || part.Meta.Docs != docs || part.Icon == nil || part.Icon.Size != int64(len(icon)) ||
		part.Icon.Href != info.ArtifactPath("tresor", part.Icon.SHA256) || len(part.Revoked) != 0 ||
		pa.header.Get("Cache-Control") != "public, no-cache, no-transform" || pa.header.Get("ETag") == "" {
		t.Fatalf("the public part: %+v %v", part, pa.header)
	}
	if c := x.do(t, "GET", partsAt+"tresor.info.json", map[string]string{"If-None-Match": pa.header.Get("ETag")}); c.status != 304 {
		t.Fatalf("the part, conditional: %d", c.status)
	}
	if _, acl := x.part(root, "acl", nil); len(acl.Builds) != 1 || acl.Builds[0].Info != "" || acl.Builds[0].Href != "" || acl.Meta != nil {
		t.Fatalf("a build without an info: %+v", acl)
	}

	// the info: the same bytes at every path that serves the build, its document with the statement
	// the tenant signed, which the root's key verifies and which binds to the row
	ia, in := x.buildInfo(part, "1.0", nil)
	if part.Builds[0].Href != "tresor/1.0/v2.0.0/linux_amd64/tresor.info.json" || len(in.Artifacts) != 1 ||
		ia.header.Get("Cache-Control") != "public, no-cache, no-transform" {
		t.Fatalf("the info: %+v at %s %v", in, part.Builds[0].Href, ia.header)
	}
	if f := x.do(t, "GET", flat+"tresor.info.json", nil); f.status != 200 || !bytes.Equal(f.body, ia.body) {
		t.Fatalf("the info on the flat path: %d", f.status)
	}
	if len(root.Issuers) != 1 || root.Issuers[0].Issuer != attachment.Issuer(publicURL, "acme") {
		t.Fatalf("the root's issuers: %+v", root.Issuers)
	}
	keys, unread := root.Issuers[0].PublicKeys()
	doc := in.Artifacts[0]
	stmt, sig, err := doc.Signed()
	if err != nil || unread != 0 || len(keys) != 1 {
		t.Fatalf("the statement: %v, %d keys, %d unread", err, len(keys), unread)
	}
	st, err := statement.Verify(stmt, sig, keys)
	if err != nil || st.IssuerID != notes.ID {
		t.Fatalf("the statement does not verify with the root's key: %v %+v", err, st)
	}
	if w, err := doc.Bind(in, st); err != nil || w || doc.Kind != store.KindNotes || doc.MediaType != attachment.Markdown {
		t.Fatalf("the document does not bind: %v %+v", err, doc)
	}

	// the artifacts: sent as files, never rendered
	for href, want := range map[string]struct {
		mediaType string
		body      []byte
	}{doc.Href: {attachment.Markdown, []byte("# Notes\n")}, part.Icon.Href: {"image/png", icon}} {
		g := x.do(t, "GET", "/acme/prod/"+href, nil)
		if g.status != 200 || !bytes.Equal(g.body, want.body) || info.Sum(g.body) != href[strings.LastIndex(href, "/")+1:] ||
			g.header.Get("Content-Type") != want.mediaType || !strings.HasPrefix(g.header.Get("Content-Disposition"), "attachment") ||
			g.header.Get("X-Content-Type-Options") != "nosniff" || g.header.Get("Content-Security-Policy") != "sandbox" ||
			g.header.Get("Cache-Control") != "public, no-cache, no-transform" || g.header.Get("ETag") == "" {
			t.Fatalf("the artifact %s: %d %v", href, g.status, g.header)
		}
		if h := x.do(t, "HEAD", "/acme/prod/"+href, nil); h.status != 200 || len(h.body) != 0 || h.header.Get("Content-Length") != itoa(len(want.body)) {
			t.Fatalf("the artifact %s, HEAD: %d %v", href, h.status, h.header)
		}
		if c := x.do(t, "GET", "/acme/prod/"+href, map[string]string{"If-None-Match": g.header.Get("ETag")}); c.status != 304 {
			t.Fatalf("the artifact %s, conditional: %d", href, c.status)
		}
	}
	if g := x.do(t, "GET", "/acme/prod/"+info.ArtifactPath("tresor", strings.Repeat("0", 64)), nil); g.status != 404 {
		t.Fatalf("an artifact nothing lists: %d", g.status)
	}
	if g := x.do(t, "GET", "/acme/prod/"+info.ArtifactPath("acl", part.Icon.SHA256), nil); g.status != 404 {
		t.Fatalf("an artifact under another name: %d", g.status)
	}

	// a private change moves nothing of the public view: a private document, with a key of its own
	k2 := x.attestationKey("att2.pem", false)
	if _, err := x.keys.ActivateAttestation(ctx, admin, "acme", k2.ID, 0, true); err != nil {
		t.Fatal(err)
	}
	secret := x.share(priv, store.KindNotes, attachment.Markdown, "# Private notes\n")
	x.share(hidden, store.KindNotes, attachment.Markdown, "# Hidden notes\n")
	if c := x.do(t, "GET", rootPath, map[string]string{"If-None-Match": etag}); c.status != 304 {
		t.Fatalf("a private document moved the public root: %d", c.status)
	}
	if c := x.do(t, "GET", partsAt+"tresor.info.json", map[string]string{"If-None-Match": pa.header.Get("ETag")}); c.status != 304 {
		t.Fatalf("a private document moved the public part: %d", c.status)
	}
	privInfo := "/acme/prod/tresor/1.1/v2.0.0/linux_amd64/tresor.info.json"

	// an info's access is the binary's: for each caller, the same answer as the file beside it
	binary := func(p string) string { return strings.TrimSuffix(p, ".info.json") + ".duckdb_extension" }
	same := func(who string, hdr map[string]string) {
		t.Helper()
		for _, p := range []string{privInfo, "/acme/prod/tresor/1.0/v2.0.0/linux_amd64/tresor.info.json", flat + "tresor.info.json",
			"/acme/prod/hidden/1.0/v2.0.0/linux_amd64/hidden.info.json", "/acme/prod/tresor/9.9/v2.0.0/linux_amd64/tresor.info.json",
			flat + "nothing.info.json"} {
			if i, b := x.do(t, "GET", p, hdr), x.do(t, "GET", binary(p), hdr); i.status != b.status {
				t.Errorf("%s: %s answers %d, its binary %d", who, p, i.status, b.status)
			}
		}
	}
	same("anonymous", nil)
	same("a token without a grant", tok)
	if g := x.do(t, "GET", privInfo, nil); g.status != 401 {
		t.Fatalf("a private build's info, anonymous: %d", g.status)
	}
	if g := x.do(t, "GET", "/acme/prod/acl/2.0/v2.0.0/linux_amd64/acl.info.json", nil); g.status != 401 {
		t.Fatalf("the info of a build without one, as a missing path: %d", g.status)
	}
	if g := x.do(t, "GET", "/acme/prod/"+info.ArtifactPath("tresor", secret.ContentHash), tok); g.status != 404 {
		t.Fatalf("a private build's document, without install: %d", g.status)
	}

	// a token holding install on the name: the whole part, under another ETag, with its issuers
	if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Package: "tresor"}); err != nil {
		t.Fatal(err)
	}
	same("a token holding install", tok)
	ta, held := x.root(tok)
	if !slices.Equal(names(held), []string{"acl", "tresor"}) || ta.header.Get("ETag") == etag || len(held.Issuers) != 1 ||
		len(held.Issuers[0].Keys) != 2 || len(root.Issuers[0].Keys) != 1 || // the private document's key is the token's view's only
		ta.header.Get("Cache-Control") != "private, no-cache" || ta.header.Get("Vary") != "Authorization" {
		t.Fatalf("the root of a token holding install on tresor: %+v %v", held, ta.header)
	}
	wa, whole := x.part(held, "tresor", tok)
	if len(whole.Builds) != 2 || wa.header.Get("Cache-Control") != "private, no-cache" || wa.header.Get("ETag") == pa.header.Get("ETag") {
		t.Fatalf("the whole part: %+v %v", whole, wa.header)
	}
	if c := x.do(t, "GET", rootPath, map[string]string{"Authorization": tok["Authorization"], "If-None-Match": etag}); c.status != 200 {
		t.Fatalf("the token's view under the public ETag: %d", c.status)
	}
	pi, pin := x.buildInfo(whole, "1.1", tok)
	if len(pin.Artifacts) != 1 || pin.Artifacts[0].SHA256 != secret.ContentHash || pi.header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("a private build's info: %+v %v", pin, pi.header)
	}
	if g := x.do(t, "GET", "/acme/prod/"+pin.Artifacts[0].Href, tok); g.status != 200 || g.header.Get("Cache-Control") != "private, no-cache" ||
		string(g.body) != "# Private notes\n" {
		t.Fatalf("a private build's document: %d %v", g.status, g.header)
	}
	if g := x.do(t, "GET", "/acme/prod/"+pin.Artifacts[0].Href, nil); g.status != 404 {
		t.Fatalf("a private build's document, anonymous: %d", g.status)
	}
	if g := x.do(t, "GET", partsAt+"hidden.info.json", tok); g.status != 404 {
		t.Fatalf("a name with nothing in the caller's view: %d", g.status)
	}

	// a token presented and not accepted is 401 on the root and the parts, never the public view;
	// the info and the artifact answer it as the binary does (no token)
	bad := bearerHdr(idp.token(t, map[string]any{"aud": "https://other.example"}))
	for _, p := range []string{rootPath, partsAt + "tresor.info.json"} {
		if g := x.do(t, "GET", p, bad); g.status != 401 || g.header.Get("WWW-Authenticate") == "" {
			t.Fatalf("%s with a token not accepted: %d", p, g.status)
		}
	}
	if g := x.do(t, "GET", flat+"tresor.info.json", bad); g.status != 200 {
		t.Fatalf("an info with a token not accepted: %d", g.status)
	}
	// a server token and a retired API key are no token: the public view
	x.h.o.Server = &auth.Server{Audiences: []string{publicURL + "/server"}}
	for who, hdr := range map[string]map[string]string{
		"a server token":    bearerHdr(idp.token(t, map[string]any{"aud": publicURL + "/server"})),
		"a retired API key": bearerHdr("kista_" + strings.Repeat("a", 40)),
	} {
		if g := x.do(t, "GET", rootPath, hdr); g.status != 200 || g.header.Get("ETag") != etag {
			t.Fatalf("%s: %d %v", who, g.status, g.header)
		}
	}
	// a failed read of the tenant's grants is 503 on the root and the parts; an info is still served
	closed, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	auths := x.h.o.Auths
	x.h.o.Auths = &auth.TenantAuths{Store: closed}
	for _, p := range []string{rootPath, partsAt + "tresor.info.json"} {
		if g := x.do(t, "GET", p, tok); g.status != 503 {
			t.Fatalf("%s with the grants unread: %d", p, g.status)
		}
	}
	if g := x.do(t, "GET", flat+"tresor.info.json", tok); g.status != 200 {
		t.Fatalf("an info with the grants unread: %d", g.status)
	}
	x.h.o.Auths = auths

	// POST is not a method of these routes, and a query is no route
	if g := x.do(t, "POST", rootPath, nil); g.status != 405 {
		t.Fatalf("POST: %d", g.status)
	}
	if g := x.do(t, "GET", rootPath+"?x=1", nil); g.status != 404 {
		t.Fatalf("a query: %d", g.status)
	}
	// a passthrough channel, a channel without a key and a missing one answer as missing paths
	for _, p := range []string{"/acme/mirror", "/acme/empty", "/acme/nope"} {
		for _, rest := range []string{"/-/index.info.json", "/-/index/json.info.json", "/-/artifacts/json/" + strings.Repeat("0", 64),
			"/v2.0.0/linux_amd64/json.info.json"} {
			if g := x.do(t, "GET", p+rest, tok); g.status != 404 {
				t.Errorf("%s%s: %d", p, rest, g.status)
			}
		}
	}
}

// Spec 0050: what moves the index. A document moves channels.info_version and not the snapshot; a
// revocation is a row of the name's part, in the view that saw the build; an un-shared document
// leaves the info without a withdrawal; a removed one's withdrawal is listed.
func TestIndexMoves(t *testing.T) {
	x, _, _ := newIndexEnv(t)
	r10 := x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	x.add(t, ext(t, 2000, 2, cpp("1.1")), release.AddOptions{Unchecked: true, Name: "tresor"})
	channel := func() store.Channel {
		t.Helper()
		c, err := x.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	a, root := x.root(nil)
	if len(root.Issuers) != 0 {
		t.Fatalf("issuers without a document: %+v", root.Issuers)
	}
	before := channel()
	snap, err := x.h.o.Snapshots.Get(ctx, before)
	if err != nil {
		t.Fatal(err)
	}
	notes := x.share(r10, store.KindNotes, attachment.Markdown, "# Notes\n")
	after := channel()
	if after.InfoVersion <= before.InfoVersion || after.Version != before.Version || after.ReleaseVersion != before.ReleaseVersion {
		t.Fatalf("a document shared: %+v, before %+v", after, before)
	}
	if again, err := x.h.o.Snapshots.Get(ctx, after); err != nil || again != snap {
		t.Fatalf("a document rebuilt the snapshot: %v", err)
	}
	b, moved := x.root(nil)
	if b.header.Get("ETag") == a.header.Get("ETag") || len(moved.Issuers) != 1 {
		t.Fatalf("a document shared did not move the root: %v %+v", b.header, moved)
	}
	_, part := x.part(moved, "tresor", nil)
	if _, in := x.buildInfo(part, "1.0", nil); len(in.Artifacts) != 1 || in.Artifacts[0].Kind != store.KindNotes {
		t.Fatalf("the info: %+v", in)
	}
	// metadata moves the part too
	summary := "A vault"
	if _, err := x.rel.SetEntryMeta(ctx, admin, "acme", "", "tenant", "tresor", release.MetaWrite{Summary: &summary}); err != nil {
		t.Fatal(err)
	}
	c, withMeta := x.root(nil)
	if _, p := x.part(withMeta, "tresor", nil); p.Meta == nil || p.Meta.Summary != summary || c.header.Get("ETag") == b.header.Get("ETag") {
		t.Fatalf("the metadata: %+v", p)
	}
	// un-shared: the info lists it no more, with no withdrawal (what a mirror took stays), and its
	// content is served no more
	href := "/acme/prod/" + info.ArtifactPath("tresor", notes.ContentHash)
	if g := x.do(t, "GET", href, nil); g.status != 200 {
		t.Fatalf("the document: %d", g.status)
	}
	x.flag(notes, false)
	_, unshared := x.root(nil)
	_, part = x.part(unshared, "tresor", nil)
	if len(unshared.Issuers) != 0 || part.Builds[0].Info != "" || part.Builds[0].Href != "" {
		t.Fatalf("after un-sharing: %+v %+v", unshared.Issuers, part.Builds)
	}
	for _, p := range []string{href, "/acme/prod/tresor/1.0/v2.0.0/linux_amd64/tresor.info.json"} {
		if g := x.do(t, "GET", p, nil); g.status == 200 {
			t.Fatalf("%s after un-sharing: %d", p, g.status)
		}
	}
	// shared again and removed: the removal is the withdrawal, listed while its statement is held
	notes = x.flag(notes, true)
	if err := x.att.Remove(ctx, admin, "acme", pkgtype.Of("tresor"), notes.ID); err != nil {
		t.Fatal(err)
	}
	_, withdrawn := x.root(nil)
	_, part = x.part(withdrawn, "tresor", nil)
	_, in := x.buildInfo(part, "1.0", nil)
	if len(in.Artifacts) != 1 || in.Artifacts[0].Kind != info.KindWithdrawal || in.Artifacts[0].Href != "" {
		t.Fatalf("the info after the removal: %+v", in)
	}
	keys, _ := withdrawn.Issuers[0].PublicKeys()
	stmt, sig, _ := in.Artifacts[0].Signed()
	if st, err := statement.Verify(stmt, sig, keys); err != nil || !st.Withdrawn {
		t.Fatalf("the withdrawal: %v %+v", err, st)
	} else if w, err := in.Artifacts[0].Bind(in, st); err != nil || !w {
		t.Fatalf("the withdrawal does not bind: %v", err)
	}
	if g := x.do(t, "GET", href, nil); g.status != 404 {
		t.Fatalf("a withdrawn document's content: %d", g.status)
	}
	// a yank: a revoked row, and the build leaves the builds
	if _, err := x.rel.Apply(ctx, admin, "acme", "prod", "tresor", r10.ID, release.Yank, 0); err != nil {
		t.Fatal(err)
	}
	_, yanked := x.root(nil)
	_, part = x.part(yanked, "tresor", nil)
	if len(part.Builds) != 1 || part.Builds[0].Version != "1.1" || len(part.Revoked) != 1 || part.Revoked[0].Version != "1.0" ||
		part.Revoked[0].State != store.RevokeYanked {
		t.Fatalf("the part after a yank: %+v", part)
	}
	if g := x.do(t, "GET", "/acme/prod/tresor/1.0/v2.0.0/linux_amd64/tresor.info.json", nil); g.status != 401 {
		t.Fatalf("the info of a build the channel took back: %d", g.status)
	}
}

// Spec 0050: a suspended tenant answers the index only to a token holding install on a name of the
// channel, with partial: true, the revoked rows of the names it holds and no builds; a deleting
// tenant answers nobody.
func TestIndexSuspended(t *testing.T) {
	x, idp, adm := newIndexEnv(t)
	tok := bearerHdr(idp.token(t, nil))
	r10 := x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	x.add(t, ext(t, 2000, 2, cpp("1.1")), release.AddOptions{Unchecked: true, Name: "tresor"})
	x.add(t, ext(t, 2000, 3, cpp("2.0")), release.AddOptions{Unchecked: true, Name: "acl"})
	x.share(r10, store.KindNotes, attachment.Markdown, "# Notes\n")
	if _, err := x.rel.Apply(ctx, admin, "acme", "prod", "tresor", r10.ID, release.Yank, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Package: "tresor"}); err != nil {
		t.Fatal(err)
	}
	ten := &tenants.Service{Store: x.st, Authz: authz.ServerAdmin{}}
	if _, err := ten.SetTenantState(ctx, admin, "acme", store.TenantSuspended, 0); err != nil {
		t.Fatal(err)
	}
	for who, hdr := range map[string]map[string]string{"anonymous": nil, "a token holding no install": bearerHdr(idp.token(t, map[string]any{"sub": "bob"}))} {
		for _, p := range []string{rootPath, partsAt + "tresor.info.json"} {
			if g := x.do(t, "GET", p, hdr); g.status != 404 {
				t.Fatalf("suspended, %s, %s: %d", who, p, g.status)
			}
		}
	}
	_, root := x.root(tok)
	if !root.Partial || root.Complete() || !slices.Equal(names(root), []string{"tresor"}) || len(root.Issuers) != 0 {
		t.Fatalf("a suspended tenant's root: %+v", root)
	}
	_, part := x.part(root, "tresor", tok)
	if len(part.Builds) != 0 || part.Meta != nil || len(part.Revoked) != 1 || part.Revoked[0].Version != "1.0" {
		t.Fatalf("a suspended tenant's part: %+v", part)
	}
	for _, p := range []string{partsAt + "acl.info.json", "/acme/prod/tresor/1.1/v2.0.0/linux_amd64/tresor.info.json",
		"/acme/prod/" + info.ArtifactPath("tresor", strings.Repeat("0", 64))} {
		if g := x.do(t, "GET", p, tok); g.status != 404 {
			t.Fatalf("suspended, %s: %d", p, g.status)
		}
	}
	// deleting: as a missing tenant
	if _, _, err := ten.Delete(ctx, admin, "acme", 0, 0); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{rootPath, partsAt + "tresor.info.json"} {
		if g := x.do(t, "GET", p, tok); g.status != 404 {
			t.Fatalf("deleting, %s: %d", p, g.status)
		}
	}
}

// Spec 0050: when the root is signed. A replica signs a view's content on the first request and
// keeps it; once its copy is older than info.root_age it signs again, with a newer issued_at and
// the same ETag; a rotated serving key signs its own; the kept roots take info.root_cache bytes,
// the least used dropped; a signer that is down answers an error and keeps nothing broken.
func TestIndexRootSigning(t *testing.T) {
	x, idp, adm := newIndexEnv(t)
	x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	x.add(t, ext(t, 2000, 2, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "acl", Private: true})
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	x.st.Now = func() time.Time { return now }
	first, r1 := x.root(nil)
	if r1.IssuedAt != "2026-12-03T10:00:00Z" {
		t.Fatalf("issued_at: %s", r1.IssuedAt)
	}
	now = now.Add(23 * time.Hour)
	if again, _ := x.root(nil); !bytes.Equal(again.body, first.body) {
		t.Fatal("a root younger than info.root_age was signed again")
	}
	now = now.Add(2 * time.Hour)
	later, r2 := x.root(nil)
	if r2.IssuedAt != "2026-12-04T11:00:00Z" || later.header.Get("ETag") != first.header.Get("ETag") || bytes.Equal(later.body, first.body) {
		t.Fatalf("a root older than info.root_age: issued_at %s, ETag %s (was %s)", r2.IssuedAt, later.header.Get("ETag"), first.header.Get("ETag"))
	}
	if c := x.do(t, "GET", rootPath, map[string]string{"If-None-Match": first.header.Get("ETag")}); c.status != 304 {
		t.Fatalf("signing again moved the ETag: %d", c.status)
	}

	// a signer that is down: an error, the next request signs
	signers := x.keys.Signers
	x.keys.Signers = downSigners{}
	now = now.Add(25 * time.Hour)
	if g := x.do(t, "GET", rootPath, nil); g.status != 503 || g.header.Get("ETag") != "" {
		t.Fatalf("a signer that is down: %d %v", g.status, g.header)
	}
	if c := x.do(t, "GET", rootPath, map[string]string{"If-None-Match": first.header.Get("ETag")}); c.status != 304 {
		t.Fatalf("a mirror that holds the root, while the signer is down: %d", c.status)
	}
	if g := x.do(t, "GET", partsAt+"tresor.info.json", nil); g.status != 200 {
		t.Fatalf("a part while the signer is down: %d", g.status)
	}
	x.keys.Signers = signers
	if _, r := x.root(nil); r.IssuedAt != "2026-12-05T12:00:00Z" {
		t.Fatalf("after the signer came back: %s", r.IssuedAt)
	}

	// a serving key rotated: the root is signed by the new key under a new ETag, so that a mirror
	// that holds the old root reads this one and sees the key it does not pin
	if err := signer.GenerateKeyFile(filepath.Join(x.dir, "b.pem")); err != nil {
		t.Fatal(err)
	}
	k2, err := x.keys.Add(ctx, admin, "acme", "prod", "file:b.pem", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.keys.Activate(ctx, admin, "acme", "prod", k2.ID, 0, true); err != nil {
		t.Fatal(err)
	}
	ch, err := x.st.GetChannel(ctx, "acme", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if _, moved, err := x.rel.Resign(ctx, ch.ID, nil); err != nil || !moved {
		t.Fatalf("the serving key did not move: %v", err)
	}
	g := x.do(t, "GET", rootPath, nil)
	if _, err := info.VerifyRoot(g.body, x.pinned()); g.status != 200 || !errors.Is(err, info.ErrSignature) {
		t.Fatalf("the root after a rotation, against the old key: %d %v", g.status, err)
	}
	var unpinned *info.UnpinnedError
	if _, err := info.VerifyRoot(g.body, x.pinned()); !errors.As(err, &unpinned) || unpinned.Key != k2.Fingerprint ||
		g.header.Get("ETag") == first.header.Get("ETag") {
		t.Fatalf("the root after a rotation: %v, ETag %s", err, g.header.Get("ETag"))
	}
	if c := x.do(t, "GET", rootPath, map[string]string{"If-None-Match": first.header.Get("ETag")}); c.status != 200 {
		t.Fatalf("a mirror that holds the root of the old key: %d", c.status)
	}

	// info.root_cache full: of two tokens' views the least recently used goes, and is signed again
	// when asked; the public view's root is kept with the channel's index, outside that cache
	x.add(t, ext(t, 2000, 3, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "hidden", Private: true})
	for who, name := range map[string]string{"alice": "acl", "bob": "hidden"} {
		if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|"+who, []string{"install"}, tenants.GrantOn{Package: name}); err != nil {
			t.Fatal(err)
		}
	}
	alice, bob := bearerHdr(idp.token(t, nil)), bearerHdr(idp.token(t, map[string]any{"sub": "bob"}))
	public := x.do(t, "GET", rootPath, nil)
	first = x.do(t, "GET", rootPath, alice)
	x.h.roots = newRootCache(int64(len(first.body)) + 300) // either token's root, not both
	first = x.do(t, "GET", rootPath, alice)
	now = now.Add(time.Hour)
	if b := x.do(t, "GET", rootPath, bob); b.status != 200 || b.header.Get("ETag") == first.header.Get("ETag") || x.h.roots.order.Len() != 1 ||
		x.h.roots.size > x.h.roots.max {
		t.Fatalf("the cache after a second view: %d, %d roots, %d bytes of %d", b.status, x.h.roots.order.Len(), x.h.roots.size, x.h.roots.max)
	}
	if again := x.do(t, "GET", rootPath, alice); again.status != 200 || bytes.Equal(again.body, first.body) ||
		again.header.Get("ETag") != first.header.Get("ETag") {
		t.Fatalf("a view dropped from the cache: %d", again.status)
	}
	if again := x.do(t, "GET", rootPath, nil); !bytes.Equal(again.body, public.body) {
		t.Fatal("the public root was signed again: it is kept with the index, not in info.root_cache")
	}
	// a token that holds nothing of the channel reads the public root's signature
	if carol := x.do(t, "GET", rootPath, bearerHdr(idp.token(t, map[string]any{"sub": "carol"}))); !bytes.Equal(carol.body, public.body) ||
		carol.header.Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("a token without a grant: %d %v", carol.status, carol.header)
	}
}

// downSigners is a key source that is down.
type downSigners struct{}

func (downSigners) Open(context.Context, string) (signer.Signer, error) {
	return nil, errors.New("the key source is down")
}

// Spec 0050, the writer's cut as the server shows it: an info is filled to info.max_size, the
// oldest documents left out; a part whose revoked rows do not fit the format's size is not served,
// its name leaves the root, which says partial, and the tenant's administrators are told why once.
func TestIndexCut(t *testing.T) {
	x, _, _ := newIndexEnv(t)
	ev := &fakeEvents{}
	x.h.o.Events = ev
	r10 := x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	x.add(t, ext(t, 2000, 3, cpp("2.0")), release.AddOptions{Unchecked: true, Name: "acl"})
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	x.st.Now = func() time.Time { return now }
	var docs []store.Attachment
	for i := range 4 {
		now = now.Add(time.Minute)
		docs = append(docs, x.share(r10, store.KindNotes, attachment.Markdown, "# Notes "+itoa(i)+"\n"))
	}
	_, root := x.root(nil)
	_, part := x.part(root, "tresor", nil)
	full, in := x.buildInfo(part, "1.0", nil)
	if len(in.Artifacts) != 4 {
		t.Fatalf("the info: %d documents", len(in.Artifacts))
	}
	// a limit that takes two documents: the two newest stay, and the content of the others is no artifact
	x.h.idx.MaxInfo = len(full.body) - len(full.body)/3
	now = now.Add(time.Minute)
	last := x.share(r10, store.KindNotes, attachment.Markdown, "# The last notes\n")
	_, root = x.root(nil)
	_, part = x.part(root, "tresor", nil)
	cut, in := x.buildInfo(part, "1.0", nil)
	if len(cut.body) > x.h.idx.MaxInfo || len(in.Artifacts) < 2 || len(in.Artifacts) > 3 || in.Artifacts[len(in.Artifacts)-1].SHA256 != last.ContentHash ||
		slices.ContainsFunc(in.Artifacts, func(a info.Artifact) bool { return a.SHA256 == docs[0].ContentHash }) {
		t.Fatalf("the info cut to %d bytes: %d bytes, %d documents", x.h.idx.MaxInfo, len(cut.body), len(in.Artifacts))
	}
	if g := x.do(t, "GET", "/acme/prod/"+info.ArtifactPath("tresor", docs[0].ContentHash), nil); g.status != 404 {
		t.Fatalf("the content of a document left out: %d", g.status)
	}
	if len(ev.events) != 0 {
		t.Fatalf("a cut is no refusal: %+v", ev.events)
	}

	// revoked rows that cannot fit. Reasons of a megabyte are not something this kista writes, so
	// the index is given a copy of the snapshot with such rows
	var huge []store.Candidate
	for i := range 5 {
		huge = append(huge, store.Candidate{Release: store.Release{ID: "w" + itoa(i), Name: "tresor", PackageVersion: "0." + itoa(i),
			Platform: "linux_amd64", State: store.ReleaseYanked, Visibility: store.Public}, BodyHash: strings.Repeat("a", 64),
			Withdrawn: true, WithdrawnReason: strings.Repeat("r", 1<<20)})
	}
	x.h.idx.Snapshots = &snapshotsWith{real: x.h.o.Snapshots, revoked: huge}
	_, root = x.root(nil)
	if !root.Partial || root.Complete() || !slices.Equal(names(root), []string{"acl"}) {
		t.Fatalf("the root beside a part that is not served: %+v", root)
	}
	if g := x.do(t, "GET", partsAt+"tresor.info.json", nil); g.status != 503 {
		t.Fatalf("a part that is not served: %d", g.status)
	}
	// the info beside it is still served: it is bound by nothing now, and takes nothing away
	if g := x.do(t, "GET", flat+"tresor.info.json", nil); g.status != 200 {
		t.Fatalf("the info beside a part that is not served: %d", g.status)
	}
	x.root(nil)
	x.share(r10, store.KindNotes, attachment.Markdown, "# One more\n") // the name is computed again: told no second time
	x.root(nil)
	ev.mu.Lock()
	defer ev.mu.Unlock()
	told := 0
	for i, e := range ev.events {
		if strings.HasPrefix(e, "index.refused ") {
			told++
			if e != "index.refused "+indexActor+" index:prod/ext:tresor" || ev.data[i]["file"] != info.PartPath("tresor") ||
				!strings.Contains(ev.data[i]["reason"].(string), "size") {
				t.Fatalf("the refusal: %s %+v", e, ev.data[i])
			}
		}
	}
	if told != 1 {
		t.Fatalf("the refusal was told %d times: %v", told, ev.events)
	}
}
