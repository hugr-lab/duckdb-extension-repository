package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"image"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/symbols/symtest"
)

// TestAdminCLI drives kista admin end to end on SQLite.

// publisherKeyLine is a publisher key's public key (spec 0023's vectors).
const publisherKeyLine = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIIvmAKxjbOkVN7MhsYLLHONcPMZXvhAR+JPGbBHEmWgz ci ed25519"

// credentialRowInUse writes a credential row and an upstream, the server's (spec 0053 phase 5b-6),
// that names it, straight in the store (spec 0053 phase 5b-4: the CLI writes no credential row, and
// an upstream's add reads its source).
func credentialRowInUse(t *testing.T, db string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.InTx(ctx, store.CredentialLock(), func(tx *store.Tx) error {
		c := store.Credential{Name: "enterest", TokenURL: "https://idp.example:8443/oauth2/token", ClientID: "client-1",
			Prefix: "https://source.example/acme"}
		if err := tx.InsertCredential(ctx, &c, "os:1:t"); err != nil {
			return err
		}
		u := store.Upstream{Name: "private-mirror", Kind: store.UpstreamRepo, Prefix: "https://source.example/acme/prod",
			Mode: store.ModeMirror, Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t", Credential: "enterest"}
		return tx.InsertUpstream(ctx, &u)
	}); err != nil {
		t.Fatal(err)
	}
}

// withdrawable lands a build of a name's version from a tenant's own source (spec 0053 phase 5a-3) in
// its catalogue, as a publication would, straight in the store (a publication needs a server and a
// signed request).
func withdrawable(t *testing.T, db, tenant, name, version string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tn, err := st.GetTenant(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InTx(ctx, "", func(tx *store.Tx) error {
		b := store.Build{Source: store.TenantSource(tn.ID), Name: name, PackageVersion: version, Platform: "linux_amd64",
			ABI: store.ABICPP, DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat("d", 64), Origin: store.OriginPublication, Checked: true,
			CreatedBy: "os:1:t"}
		return tx.FindOrInsertBuild(ctx, tn.ID, &b)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAdminCLI(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.Mkdir(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"a.pem", "b.pem", "c.pem"} {
		if err := signer.GenerateKeyFile(filepath.Join(keys, k)); err != nil {
			t.Fatal(err)
		}
	}
	// an IdP on loopback TLS serving a JWKS, reached through egress (allowlisted, its CA trusted)
	idpKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "k1",
			"n": base64.RawURLEncoding.EncodeToString(idpKey.N.Bytes()), "e": "AQAB"}}})
	}))
	defer idp.Close()
	caFile := filepath.Join(dir, "idp-ca.pem")
	os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.Certificate().Raw}), 0o600)
	idpPort := idp.Listener.Addr().(*net.TCPAddr).Port
	cfg := filepath.Join(dir, "kista.yaml")
	os.WriteFile(cfg, []byte("profile: dev\nstore: { kind: sqlite, sqlite: { path: "+filepath.Join(dir, "k.db")+" } }\n"+
		"rotation: { min_trusted: 0s, min_demoted: 0s }\nsigners: { file_dir: "+keys+" }\n"+
		"serve: { public_url: 'https://kista.example', multi_tenant: true }\n"+
		"egress: { ca_file: "+caFile+", allow: [{ cidr: 127.0.0.1/32, ports: ["+strconv.Itoa(idpPort)+"] }] }\n"+
		"upstreams: { credentials: [{ name: src, prefixes: ['"+idp.URL+"/'], kind: token_file, token_file: "+
		filepath.Join(dir, "token")+" }] }\n"), 0o600)
	jwks := idp.URL + "/keys"

	run := func(want int, args ...string) string {
		t.Helper()
		var out, errw bytes.Buffer
		if code := admin(append([]string{"-config", cfg}, args...), nil, &out, &errw); code != want {
			t.Fatalf("%v: exit %d, want %d\n%s", args, code, want, errw.String())
		}
		return out.String()
	}
	// runErr is run answering what was written on the error stream
	runErr := func(want int, args ...string) string {
		t.Helper()
		var out, errw bytes.Buffer
		if code := admin(append([]string{"-config", cfg}, args...), nil, &out, &errw); code != want {
			t.Fatalf("%v: exit %d, want %d\n%s", args, code, want, errw.String())
		}
		return errw.String()
	}
	run(0, "migrate")
	run(0, "check")
	run(0, "tenant", "create", "acme", "-display-name", "Acme")
	run(2, "tenant", "create", "acme-cn", "-domain", "default") // spec 0053 phase 5a-2: one storage domain
	if got := run(0, "tenant", "list"); !strings.Contains(got, "acme") || strings.Contains(got, "DOMAIN") || strings.Contains(got, "acme-cn") {
		t.Fatalf("tenant list: %q", got)
	}
	// spec 0052: a version is registered with its kind and its C APIs; the commands and flags of
	// reserved names, a version's core extensions and tenant shadows are unknown
	run(0, "version", "add", "eb0d9df48e", "-kind", "dev")
	run(0, "version", "add", "v2.0.0", "-kind", "release", "-c-api", "v1.5.6")
	run(2, "version", "add", "v2.1.0", "-kind", "release", "-core-extensions", "-")
	run(2, "version", "add", "v2.1.0", "-kind", "release", "-force")
	run(2, "version", "core-extensions", "v2.0.0")
	run(2, "reserved", "list")
	run(2, "reserved", "add", "kista_cli_a", "-kind", "community")
	run(2, "reserved", "remove", "kista_cli_a")
	run(2, "shadow", "list", "acme")
	run(2, "shadow", "remove", "acme", "httpfs")
	if got := run(0, "version", "list"); strings.Contains(got, "v2.1.0") {
		t.Fatalf("a refused version was registered: %q", got)
	}
	// spec 0037: tenant reservations are gone
	run(2, "tenant-reserved", "list", "acme")
	// spec 0038: the tenant's limit, read and set; an empty value refused; spec 0053 phase 5a-2:
	// channels is the one limit
	if got := run(0, "tenant", "limits", "acme"); !strings.Contains(got, "channels  default  1000") || strings.Contains(got, "bytes") {
		t.Fatalf("the limits: %q", got)
	}
	run(0, "tenant", "limits", "acme", "-channels", "20")
	run(0, "tenant", "limits", "acme", "-channels", "unlimited")
	if got := run(0, "tenant", "limits", "acme"); !strings.Contains(got, "channels  unlimited  1000") {
		t.Fatalf("the limits set: %q", got)
	}
	run(2, "tenant", "limits", "acme", "-channels", "")
	run(1, "tenant", "limits", "acme", "-channels", "1001") // past the ceiling
	run(2, "tenant", "limits", "acme", "-bytes", "1GiB")
	run(2, "tenant", "limits", "acme", "-upstreams", "3")
	run(0, "tenant", "limits", "acme", "-channels", "default")
	run(0, "version", "c-api", "v2.0.0", "-c-api", "v2.0.0")
	run(1, "version", "c-api", "v2.0.0", "-c-api", "v2.1.0") // a major is never changed
	if got := run(0, "version", "list"); !strings.Contains(got, "v1.5.6 v2.0.0") {
		t.Fatalf("version list: %q", got)
	}
	run(0, "channel", "create", "acme/prod", "-kind", "signed")
	if got := run(0, "channel", "versions", "acme/prod", "-add", "eb0d9df48e", "-add", "v2.0.0"); !strings.Contains(got, "v2.0.0") {
		t.Fatalf("versions %q", got)
	}
	a := strings.Fields(run(0, "key", "add", "acme/prod", "-signer", "file:a.pem", "-active"))
	b := strings.Fields(run(0, "key", "add", "acme/prod", "-signer", "file:b.pem"))
	var doc struct {
		SignatureKeys []string `json:"signature_keys"`
	}
	if err := json.Unmarshal([]byte(run(0, "wellknown", "acme/prod")), &doc); err != nil || len(doc.SignatureKeys) != 2 {
		t.Fatalf("wellknown: %v %d", err, len(doc.SignatureKeys))
	}
	run(0, "key", "activate", "acme/prod", b[1])
	run(1, "key", "retire", "acme/prod", b[0]) // the active key
	run(0, "key", "retire", "acme/prod", a[0])
	if got := run(0, "key", "list", "acme/prod"); !strings.Contains(got, "retired") || !strings.Contains(got, "PROTECTION") ||
		!strings.Contains(got, "file:a.pem  file ") {
		t.Fatalf("key list: %q", got)
	}
	if n := strings.Count(run(0, "key", "events", "acme/prod"), "os:"); n != 5 {
		t.Fatalf("%d events", n)
	}
	if got := run(0, "key", "check", "-signer", "file:a.pem"); !strings.HasPrefix(got, "file:a.pem sha256:") || !strings.HasSuffix(got, " protection=file\n") {
		t.Fatalf("key check: %q", got)
	}
	run(1, "key", "check", "-signer", "nope:x")
	// releases (spec 0053 phase 4d): an upload into the catalogue, placed by hand; listed, changed; key
	// resign after an activation
	file := filepath.Join(dir, "tresor.duckdb_extension")
	block, err := extfile.EncodeMetadata(extfile.Metadata{Platform: "linux_amd64", DuckDBVersion: "v2.0.0", ExtensionVersion: "1.0", ABI: extfile.ABICPP})
	if err != nil {
		t.Fatal(err)
	}
	body := append(append(symtest.ELF("tresor_duckdb_cpp_init"), extfile.MetadataPrefix...), block[:]...)
	if err := os.WriteFile(file, append(body, make([]byte, extfile.SignatureSize)...), 0o600); err != nil {
		t.Fatal(err)
	}
	junk := filepath.Join(dir, "junk.duckdb_extension")
	junkBody := append(append(bytes.Repeat([]byte{1}, 5000), extfile.MetadataPrefix...), block[:]...)
	if err := os.WriteFile(junk, append(junkBody, make([]byte, extfile.SignatureSize)...), 0o600); err != nil {
		t.Fatal(err)
	}
	// the removed commands and flags name their replacements (spec 0053 phase 4d)
	for args, want := range map[string]string{
		"release add acme/prod x -name tresor":                   "catalogue add",
		"release promote acme/prod -name tresor":                 "release place",
		"upstream hold acme core 2d":                             "channel hold",
		"publisher hold acme ci 2d":                              "channel hold",
		"publisher add acme ci":                                  "tenant publisher-key",
		"publisher key add acme ci ci.pub":                       "tenant publisher-key",
		"publisher list acme":                                    "tenant publisher-key",
		"release place acme/prod -name tresor -early":            "never waits",
		"upstream add acme core -kind duckdb-core -channel prod": "channel follow",
	} {
		var out, errw bytes.Buffer
		if code := admin(append([]string{"-config", cfg}, strings.Fields(args)...), nil, &out, &errw); code != 2 ||
			!strings.Contains(strings.SplitN(errw.String(), "usage: kista admin", 2)[0], want) {
			t.Fatalf("%s: %d %q", args, code, errw.String())
		}
	}
	run(2, "release", "add", "acme/prod", file, "-name", "tresor")                                      // removed: catalogue add, then release place
	run(2, "release", "promote", "acme/prod", "-name", "tresor", "-from", "staging", "-version", "1.0") // removed: release place
	run(1, "catalogue", "add", "acme", junk, "-name", "tresor")                                         // not a binary: spec 0008's checks refuse it
	bid := strings.TrimSpace(run(0, "catalogue", "add", "acme", file, "-name", "tresor"))
	if again := strings.TrimSpace(run(0, "catalogue", "add", "acme", file, "-name", "tresor")); again != bid {
		t.Fatalf("re-add: %q vs %q", again, bid)
	}
	run(1, "catalogue", "add", "acme", file, "-name", "postgres") // an alias DuckDB never requests
	rid := strings.TrimSpace(run(0, "release", "place", "acme/prod", "-name", "tresor", "-source", "tenant:acme", "-version", "1.0"))
	if again := strings.TrimSpace(run(0, "release", "place", "acme/prod", "-name", "tresor", "-source", "tenant:acme", "-version", "1.0")); again != rid {
		t.Fatalf("placed again: %q vs %q", again, rid)
	}
	// spec 0031: the placement set tresor's source (spec 0053: the manual rule); set, shown, cleared
	if got := run(0, "channel", "source", "acme/prod"); !strings.Contains(got, "tresor") || !strings.Contains(got, "tenant:acme=1") {
		t.Fatalf("channel source: %q", got)
	}
	run(1, "channel", "source", "acme/prod", "tresor", "-set", "upstream:nope")
	run(2, "channel", "source", "acme/prod", "tresor", "-set", "tenant:acme", "-clear")
	run(2, "channel", "source", "acme/prod", "-clear")
	if got := run(0, "channel", "source", "acme/prod", "tresor", "-set", "tenant:acme"); !strings.Contains(got, "os:") {
		t.Fatalf("channel source -set: %q", got)
	}
	run(0, "channel", "source", "acme/prod", "tresor", "-clear")
	if got := run(0, "channel", "source", "acme/prod", "tresor"); !strings.Contains(got, "tresor  -") {
		t.Fatalf("channel source after -clear: %q", got)
	}
	run(0, "channel", "source", "acme/prod", "tresor", "-set", "tenant:acme")
	// spec 0033: a rule's mode (spec 0053 phase 5a-3: the tenant's own source's may be auto), the
	// catalogue, placing by hand
	if got := run(0, "channel", "source", "acme/prod", "tresor", "-mode", "auto"); !strings.Contains(got, "auto") {
		t.Fatalf("channel source -mode auto: %q", got)
	}
	if got := run(0, "channel", "source", "acme/prod", "tresor", "-mode", "manual"); !strings.Contains(got, "manual") {
		t.Fatalf("channel source -mode: %q", got)
	}
	run(1, "channel", "source", "acme/prod", "nothere", "-mode", "manual") // no source to keep
	if got := run(0, "catalogue", "list", "acme"); !strings.Contains(got, "tresor") || !strings.Contains(got, "prod=manual") {
		t.Fatalf("catalogue list: %q", got)
	}
	// spec 0053 phase 5b-5 (P24): the sources the tenant reads, its own marked
	if got := run(0, "catalogue", "sources", "acme"); !strings.Contains(got, "tenant:acme") || !strings.Contains(got, "true") {
		t.Fatalf("catalogue sources: %q", got)
	}
	run(2, "catalogue", "sources", "acme", "-name", "tresor") // no flag: every source
	if got := run(0, "catalogue", "show", "acme", "tenant:acme", "tresor"); !strings.Contains(got, "prod(active)") ||
		!strings.HasSuffix(strings.SplitN(got, "\n", 2)[0], "TAKEN BACK  REASON  ID") { // the build's id, for catalogue purge

		t.Fatalf("catalogue show: %q", got)
	}
	// spec 0036: an entry's metadata, each flag keeping the field it does not name
	if got := run(0, "catalogue", "meta", "acme", "tenant:acme", "tresor"); !strings.Contains(got, "summary: -") || !strings.Contains(got, "icon: -") {
		t.Fatalf("catalogue meta: %q", got)
	}
	iconFile := filepath.Join(t.TempDir(), "icon.png")
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(iconFile, pngBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(pngBuf.Bytes())
	iconLine := "icon: " + hex.EncodeToString(sum[:]) + " 64x64"
	if got := run(0, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-icon", iconFile); !strings.Contains(got, iconLine) {
		t.Fatalf("catalogue meta -icon: %q", got)
	}
	if got := run(0, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-summary", "Secrets"); !strings.Contains(got, "summary: Secrets") ||
		!strings.Contains(got, iconLine) {
		t.Fatalf("catalogue meta -summary keeps the icon: %q", got)
	}
	if got := run(0, "catalogue", "show", "acme", "tenant:acme", "tresor"); !strings.Contains(got, "summary: Secrets\n"+iconLine+"\n") {
		t.Fatalf("catalogue show with the summary and the icon: %q", got)
	}
	run(2, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-icon", "") // an empty file name
	if got := run(0, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-clear-icon"); !strings.Contains(got, "summary: Secrets") ||
		!strings.Contains(got, "icon: -") {
		t.Fatalf("catalogue meta -clear-icon keeps the summary: %q", got)
	}
	if got := run(0, "catalogue", "show", "acme", "tenant:acme", "tresor"); !strings.Contains(got, "summary: Secrets") {
		t.Fatalf("catalogue show with the summary: %q", got)
	}
	if got := run(0, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-clear-summary"); !strings.Contains(got, "summary: -") {
		t.Fatalf("catalogue meta -clear-summary: %q", got)
	}
	// spec 0050: the links and the licence text, each flag keeping the members it does not name
	if got := run(0, "catalogue", "meta", "acme", "tenant:acme", "tresor"); !strings.Contains(got, "docs: -\nhomepage: -\nrepository: -\nlicense: -\n") {
		t.Fatalf("catalogue meta without links: %q", got)
	}
	if got := run(0, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-docs", "https://docs.example/tresor", "-license", "Apache-2.0",
		"-summary", "Secrets"); !strings.Contains(got, "summary: Secrets\nicon: -\ndocs: https://docs.example/tresor\nhomepage: -\nrepository: -\nlicense: Apache-2.0\n") {
		t.Fatalf("catalogue meta -docs -license: %q", got)
	}
	if got := run(0, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-homepage", "https://tresor.example", "-repository",
		"https://github.com/hugr-lab/tresor", "-clear-docs"); !strings.Contains(got,
		"summary: Secrets\nicon: -\ndocs: -\nhomepage: https://tresor.example\nrepository: https://github.com/hugr-lab/tresor\nlicense: Apache-2.0\n") {
		t.Fatalf("catalogue meta -homepage -repository -clear-docs keeps the rest: %q", got)
	}
	if got := run(0, "catalogue", "show", "acme", "tenant:acme", "tresor"); !strings.Contains(got, "homepage: https://tresor.example\n") {
		t.Fatalf("catalogue show with the links: %q", got)
	}
	// without a tenant: the server's route, any source (spec 0053 phase 5b-6, the coordinator's review)
	if got := run(0, "catalogue", "meta", "tenant:acme", "tresor"); !strings.Contains(got, "homepage: https://tresor.example\n") {
		t.Fatalf("catalogue meta without a tenant reads: %q", got)
	}
	if got := run(0, "catalogue", "meta", "tenant:acme", "tresor", "-summary", "Secrets kept"); !strings.Contains(got, "summary: Secrets kept\n") {
		t.Fatalf("catalogue meta without a tenant writes: %q", got)
	}
	run(0, "catalogue", "meta", "tenant:acme", "tresor", "-summary", "Secrets")
	run(2, "catalogue", "meta", "tresor")                                                        // a source and a name, at least
	run(1, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-docs", "http://docs.example") // not https
	run(1, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-license", "two\nlines")
	run(2, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-homepage", "https://x.example", "-clear-homepage") // contradicting flags
	run(2, "catalogue", "list", "acme", "-clear-license")                                                             // meta's flag
	if got := run(0, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-clear-homepage", "-clear-repository", "-clear-license",
		"-clear-summary"); !strings.Contains(got, "summary: -\nicon: -\ndocs: -\nhomepage: -\nrepository: -\nlicense: -\n") {
		t.Fatalf("catalogue meta cleared: %q", got)
	}
	run(2, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-summary", "x", "-clear-summary") // contradicting flags
	run(2, "catalogue", "list", "acme", "-summary", "x")                                            // meta's flag
	run(1, "catalogue", "meta", "acme", "tenant:acme", "nothere")
	run(1, "catalogue", "meta", "acme", "tenant:acme", "tresor", "-summary", "two\nlines")
	run(2, "catalogue", "add", "acme", file) // no -name
	// spec 0053 phase 5b-1: the server's purge, a build's id naming it server-wide (the tenant's form is
	// gone: TestRemovedCommandValues)
	run(1, "catalogue", "purge", "nothere")
	run(2, "catalogue", "purge", "acme", bid)
	run(2, "catalogue", "purge", bid, "-reason", "x")
	run(1, "catalogue", "purge", bid)                   // a release holds it
	run(1, "catalogue", "purge", bid, "-drop-releases") // not taken back: its releases are live
	// -early goes with a source's hold (spec 0053 phase 4d)
	run(2, "release", "place", "acme/prod", "-name", "tresor", "-source", "tenant:acme", "-version", "1.0", "-early")

	run(1, "channel", "follow", "acme/prod", "tenant") // malformed: tenant:<the tenant's name>
	if got := run(0, "channel", "follow", "acme/prod"); !strings.Contains(got, "SOURCE") {
		t.Fatalf("channel follow: %q", got)
	}
	run(1, "channel", "unfollow", "acme/prod", "upstream:nope")
	run(2, "channel", "unfollow", "acme/prod")
	// a channel's hold (spec 0033 phase A2)
	run(0, "channel", "hold", "acme/prod", "90m")
	if got := run(0, "channel", "hold", "acme/prod"); strings.TrimSpace(got) != "1h30m0s" {
		t.Fatalf("channel hold: %q", got)
	}
	run(2, "channel", "hold", "acme/prod", "x")
	run(0, "channel", "hold", "acme/prod", "0")
	run(2, "release", "list", "acme/prod", "-type", "duckdb_extension") // -type is place's
	run(2, "release", "place", "acme/prod", "-name", "tresor", "-source", "tenant:acme")
	if got := run(0, "release", "list", "acme/prod"); !strings.Contains(got, rid) || !strings.Contains(got, "public") {
		t.Fatalf("release list: %q", got)
	}
	run(0, "release", "private", "acme/prod", rid)
	run(0, "release", "current", "acme/prod", rid)
	run(0, "key", "resign", "acme/prod")
	// attachments (spec 0011): a document about tresor's body, listed, shown, made readers-visible, removed
	bodyHash, _, err := extfile.HashBody(bytes.NewReader(body), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	sbom := filepath.Join(dir, "sbom.json")
	os.WriteFile(sbom, []byte(`{"bomFormat":"CycloneDX","specVersion":"1.6","components":[{"type":"library"}]}`), 0o600)
	addAtt := func(want int, file, kind string) string {
		return strings.TrimSpace(run(want, "attachment", "add", "acme", "tresor", file, "-body-hash", bodyHash.String(), "-kind", kind,
			"-media-type", "application/vnd.cyclonedx+json", "-title", "SBOM"))
	}
	addAtt(1, sbom, "review")                                            // a CycloneDX document is not a review
	addAtt(1, filepath.Join(dir, "k.db"), "sbom")                        // not JSON
	run(2, "attachment", "add", "acme", "tresor", sbom, "-kind", "sbom") // no -body-hash
	aid := addAtt(0, sbom, "sbom")
	// spec 0053 phase 5b-2: the CLI acts as the OS, so its documents are the server's, about the
	// tenant's own source's build
	if got := run(0, "attachment", "list", "acme", "tresor"); !strings.Contains(got, aid) || !strings.Contains(got, `"components":1`) ||
		!strings.Contains(got, "administrators") || !strings.Contains(got, "tenant:acme") || !strings.Contains(got, "server") {
		t.Fatalf("attachment list: %q", got)
	}
	if got := run(0, "attachment", "show", "acme", "tresor", aid, "-content"); !strings.Contains(got, "CycloneDX") {
		t.Fatalf("attachment content: %q", got)
	}
	run(0, "attachment", "readers", "acme", "tresor", aid)
	if got := run(0, "attachment", "show", "acme", "tresor", aid); !strings.Contains(got, "readers") {
		t.Fatalf("attachment show: %q", got)
	}
	// spec 0053: the feed, its offer and attestation keys are gone
	run(2, "attachment", "feedable", "acme", "tresor", aid)
	run(2, "attachment", "unfeedable", "acme", "tresor", aid)
	run(2, "attestation-key", "list", "acme")
	run(2, "feed", "list", "acme")
	// spec 0053 phase 5b-4: the client key is the server's setting; the command is gone, naming it
	for _, args := range [][]string{{"client-key", "add", "acme", "file:client.pem"}, {"client-key", "list", "acme"},
		{"client-key", "retire", "acme", "x"}, {"client-key"}} {
		if got := runErr(2, args...); !strings.Contains(got, "upstreams.client_key") {
			t.Errorf("%v: %q", args, got)
		}
	}
	run(0, "attachment", "remove", "acme", "tresor", aid)
	run(1, "attachment", "show", "acme", "tresor", aid)
	run(0, "release", "yank", "acme/prod", rid)
	run(1, "release", "yank", "acme/prod", rid)
	// blocks
	f, err := extfile.Open(bytes.NewReader(append(body, make([]byte, extfile.SignatureSize)...)), int64(len(body)+extfile.SignatureSize), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	run(2, "block", "add", "acme", f.Hash.String()) // no -reason
	run(0, "block", "add", "acme", f.Hash.String(), "-reason", "CVE-1")
	// spec 0041: what the body is
	if got := run(0, "block", "list", "acme"); !strings.Contains(got, f.Hash.String()) || !strings.Contains(got, "CVE-1") ||
		!strings.Contains(got, "WHAT") || !strings.Contains(got, "tenant:acme tresor ") {
		t.Fatalf("block list: %q", got)
	}
	run(0, "channel", "create", "acme/staging", "-kind", "signed")
	run(0, "channel", "versions", "acme/staging", "-add", "v2.0.0")
	run(0, "key", "add", "acme/staging", "-signer", "file:c.pem", "-active")
	// spec 0043: the channels' order, set as a chain, printed, refused, cleared
	run(0, "channel", "order", "acme", "staging", "prod")
	if got := run(0, "channel", "order", "acme"); !strings.HasPrefix(got, "staging -> prod\n") {
		t.Fatalf("channel order: %q", got)
	}
	run(1, "channel", "order", "acme", "prod", "staging", "prod")   // a chain through a channel twice
	run(2, "channel", "order", "acme", "prod")                      // one channel is no chain
	run(2, "channel", "order", "acme", "staging", "prod", "-clear") // a chain or -clear
	run(0, "channel", "order", "acme", "-clear")
	if got := run(0, "channel", "order", "acme"); strings.Contains(got, "->") {
		t.Fatalf("a cleared order: %q", got)
	}
	run(1, "release", "place", "acme/staging", "-name", "tresor", "-source", "tenant:acme", "-version", "1.0") // blocked
	// spec 0016 phase 2: a yanked release purged; its slot stays taken
	run(1, "release", "purge", "acme/prod", rid) // gc.interval 0: replicas may not all keep purged slots
	run(0, "release", "purge", "acme/prod", rid, "-force")
	run(1, "release", "purge", "acme/prod", rid, "-force")
	run(0, "block", "remove", "acme", f.Hash.String())
	run(1, "release", "place", "acme/prod", "-name", "tresor", "-source", "tenant:acme", "-version", "1.0") // unblocked: the purged slot refuses it
	// upstreams (spec 0009; spec 0053 phase 4d: made without a channel, which follows it; phase 5b-6:
	// the server's, the commands naming no tenant: the tenant's form exits 2, naming the new one)
	if got := runErr(2, "upstream", "add", "acme", "core", "-kind", "duckdb-core", "-platforms", "linux_amd64", "-extensions", "json"); !strings.Contains(got,
		"upstream add takes no tenant (spec 0053 phase 5b-6") {
		t.Fatalf("upstream add with a tenant: %q", got)
	}
	run(2, "upstream", "add", "core", "-kind", "duckdb-core", "-channel", "staging", "-platforms", "linux_amd64",
		"-extensions", "json,parquet") // -channel removed: channel follow
	run(0, "upstream", "add", "core", "-kind", "duckdb-core", "-platforms", "linux_amd64,osx_arm64", "-extensions", "json,parquet")
	run(0, "channel", "follow", "acme/staging", "upstream:core")
	run(1, "upstream", "add", "bad", "-kind", "duckdb-core", "-platforms", "linux_amd64", "-extensions", "postgres")
	run(1, "upstream", "add", "bad", "-kind", "repository", "-platforms", "linux_amd64")
	run(0, "upstream", "extension", "add", "core", "httpfs", "-versions", "abc,def")
	run(2, "upstream", "platform", "add", "core", "linux_arm64", "-versions", "x")
	run(0, "upstream", "platform", "remove", "core", "osx_arm64")
	run(1, "upstream", "key", "add", "core", "sha256:"+strings.Repeat("a", 64))
	if got := run(0, "upstream", "show", "core"); !strings.Contains(got, "extension: httpfs abc,def") || strings.Contains(got, "osx_arm64") {
		t.Fatalf("upstream show: %q", got)
	}
	run(0, "upstream", "sync", "core", "-dry-run")
	if got := run(0, "upstream", "show", "core"); !strings.Contains(got, "run: requested") {
		t.Fatalf("a requested run: %q", got)
	}
	run(0, "upstream", "pause", "core")
	run(1, "upstream", "sync", "core")
	if got := run(0, "upstream", "list"); !strings.Contains(got, "paused") {
		t.Fatalf("upstream list: %q", got)
	}
	run(0, "upstream", "cells", "core")
	run(0, "upstream", "cells", "core", "-outcome", "landed")
	run(2, "upstream", "cells", "core", "-outcome", "released")   // spec 0053 phase 4c: no cell records it
	run(2, "upstream", "cells", "core", "-outcome", "would_land") // a dry run's count
	run(1, "upstream", "cells", "nope")                           // an unknown upstream fails, before any table
	for _, args := range [][]string{{"upstream", "cells", "acme", "core"}, {"upstream", "show", "acme", "core"}, {"upstream", "list", "acme"},
		{"upstream", "extension", "add", "acme", "core", "httpfs"}, {"upstream", "fetch", "acme", "core", "lazy"}} {
		if got := runErr(2, args...); !strings.Contains(got, "takes no tenant") {
			t.Fatalf("%v: %q", args, got)
		}
	}
	run(2, "upstream", "hold", "acme", "core", "2d") // removed: the channel's hold (spec 0053 phase 4d)
	// the server's credentials (spec 0053 phase 5b-4): the file's entries, then the rows, each with the
	// upstreams that name it
	if got := run(0, "upstream", "credentials"); !strings.Contains(got, "NAME") || strings.Contains(got, "TOKEN HOST") {
		t.Fatalf("upstream credentials without a row: %q", got)
	}
	credentialRowInUse(t, filepath.Join(dir, "k.db"))
	listed := run(0, "upstream", "credentials")
	var line []string
	for _, l := range strings.Split(listed, "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[0] == "enterest" {
			line = f
		}
	}
	if !strings.Contains(listed, "ROW") || !strings.Contains(listed, "TOKEN HOST") || !strings.Contains(listed, "USED BY") ||
		strings.Join(line, " ") != "enterest https://source.example/acme idp.example:8443 false private-mirror" ||
		strings.Contains(listed, "client-1") || strings.Contains(listed, "/oauth2/token") {
		t.Fatalf("upstream credentials: %q", listed)
	}
	// its own DuckDB versions (spec 0053 phase 4b): registered ones; - for the server's
	run(1, "upstream", "duckdb-versions", "core", "v9.9.9")
	run(0, "upstream", "duckdb-versions", "core", "v2.0.0")
	if got := run(0, "upstream", "show", "core"); !strings.Contains(got, "duckdb versions: v2.0.0") {
		t.Fatalf("upstream show with its own versions: %q", got)
	}
	run(0, "upstream", "duckdb-versions", "core", "-")
	if got := run(0, "upstream", "show", "core"); strings.Contains(got, "duckdb versions") {
		t.Fatalf("upstream show with the server's versions: %q", got)
	}
	// lazy mirrors (spec 0032)
	run(0, "upstream", "fetch", "core", "lazy")
	run(1, "upstream", "fetch", "core", "sometimes")
	run(0, "upstream", "extension", "add", "core", "json", "-eager")
	run(2, "upstream", "extension", "add", "core", "icu", "-allow-reserved") // spec 0052: an unknown flag
	if got := run(0, "upstream", "show", "core"); !strings.Contains(got, "fetch: lazy") || !strings.Contains(got, "extension: json  (eager)") {
		t.Fatalf("a lazy upstream: %q", got)
	}
	if got := run(0, "upstream", "list"); !strings.Contains(got, "mirror (lazy)") {
		t.Fatalf("upstream list: %q", got)
	}
	// spec 0053 phase 5b-1: the upstream's id, the form the server's catalogue routes name its source by
	lines := strings.Split(strings.TrimSpace(run(0, "upstream", "list")), "\n")
	if !strings.HasSuffix(lines[0], " ID") || len(lines) < 2 || !strings.HasPrefix(lines[1], "core ") {
		t.Fatalf("upstream list's id: %q", lines)
	}
	if fields := strings.Fields(lines[1]); len(fields[len(fields)-1]) != 36 {
		t.Fatalf("upstream list's id: %q", lines[1])
	} else if got := run(0, "upstream", "show", "core"); !strings.Contains(got, "id: "+fields[len(fields)-1]+"\n") {
		t.Fatalf("upstream show's id: %q", got)
	}
	if got := run(0, "upstream", "cells", "core", "-outcome", "not_asked"); !strings.Contains(got, "parquet") || strings.Contains(got, "json") {
		t.Fatalf("not_asked: %q", got)
	}
	run(1, "upstream", "add", "lazypt", "-kind", "duckdb-community", "-platforms", "linux_amd64",
		"-extensions", "h3", "-mode", "pull-through", "-fetch", "lazy")
	// events (spec 0010; spec 0053 phase 5b-6: an upstream's are the server's)
	if got := run(0, "events", "list", "-server", "-subject", "upstream:co"); !strings.Contains(got, "upstream.add") || strings.Contains(got, "block.add") {
		t.Fatalf("events list: %q", got)
	}
	if got := run(0, "events", "list", "acme", "-subject", "upstream:co"); strings.Contains(got, "upstream.add") {
		t.Fatalf("a server's upstream's events in the tenant: %q", got)
	}
	if got := run(0, "events", "list", "-server", "-format", "jsonl", "-limit", "1"); !strings.Contains(got, `"kind":"`) {
		t.Fatalf("server events: %q", got)
	}
	run(2, "events", "list")
	run(2, "events", "list", "-server", "acme")
	run(1, "events", "list", "nope")
	run(0, "upstream", "add", "pull", "-kind", "duckdb-community", "-platforms", "linux_amd64",
		"-extensions", "*", "-mode", "pull-through")
	run(1, "upstream", "sync", "pull")
	run(0, "upstream", "remove", "core")
	run(1, "upstream", "show", "core")
	// spec 0053 phase 4c: a passthrough channel created following an existing duckdb-core upstream:
	// public, eager or bundle-mode; -upstream is a passthrough channel's
	run(0, "upstream", "add", "pcore", "-kind", "duckdb-core", "-platforms", "linux_amd64",
		"-extensions", "json", "-mode", "bundle")
	run(1, "channel", "create", "acme/autoload", "-kind", "passthrough", "-upstream", "pcore") // private
	run(1, "channel", "create", "acme/autoload", "-kind", "passthrough", "-upstream", "nope")
	run(2, "channel", "create", "acme/autoload", "-kind", "signed", "-upstream", "pcore")
	run(0, "upstream", "public", "pcore")
	run(0, "channel", "create", "acme/autoload", "-kind", "passthrough", "-upstream", "pcore")
	run(2, "channel", "create", "acme/autoload3", "-kind", "passthrough", "-upstream", "pcore", "-type", "test_package")
	run(0, "channel", "create", "acme/autoload2", "-kind", "passthrough", "-upstream", "pcore", "-type", "duckdb_extension")
	run(2, "channel", "list", "acme", "-upstream", "pcore") // create's flag
	if got := run(0, "channel", "follow", "acme/autoload"); !strings.Contains(got, "upstream:pcore  auto") {
		t.Fatalf("the passthrough channel's follow: %q", got)
	}
	run(1, "channel", "follow", "acme/autoload", "upstream:pcore", "-mode", "manual") // its follow is the upstream's
	// spec 0053 phase 5b-6 (P25): the server administrator's change proceeds; the passthrough channel
	// keeps its follow, serves nothing while the upstream is unfit, and its tenant is told
	run(0, "upstream", "private", "pcore")
	if got := run(0, "events", "list", "acme", "-kind", "follow.unfit"); !strings.Contains(got, "follow.unfit") {
		t.Fatalf("follow.unfit: %q", got)
	}
	if got := run(0, "channel", "follow", "acme/autoload"); !strings.Contains(got, "upstream:pcore  auto") {
		t.Fatalf("the passthrough channel's follow kept: %q", got)
	}
	run(0, "upstream", "public", "pcore")
	if got := run(0, "events", "list", "acme", "-kind", "follow.fit"); !strings.Contains(got, "follow.fit") {
		t.Fatalf("follow.fit: %q", got)
	}
	run(0, "upstream", "remove", "pcore")
	if got := run(0, "channel", "follow", "acme/autoload"); strings.Contains(got, "pcore") {
		t.Fatalf("a removed upstream's follow: %q", got)
	}
	// without its upstream, it follows another public core upstream again; then its follow is fixed
	run(0, "upstream", "add", "pcore2", "-kind", "duckdb-core", "-platforms", "linux_amd64",
		"-extensions", "json", "-mode", "bundle", "-public")
	if got := run(0, "channel", "follow", "acme/autoload", "upstream:pcore2"); !strings.Contains(got, "upstream:pcore2  auto") {
		t.Fatalf("the passthrough channel follows again: %q", got)
	}
	run(1, "channel", "follow", "acme/autoload", "upstream:pcore2")
	run(0, "upstream", "remove", "pcore2")
	run(1, "block", "remove", "acme", f.Hash.String())
	// issuers, audiences, grants (an explicit JWKS URI: no discovery from the test)
	run(0, "issuer", "add", "acme", "-name", "corp", "-url", "https://login.example/t1/v2.0",
		"-jwks-uri", jwks, "-require", "tid=t1", "-roles-claim", `["https://x/roles"]`, "-alg", "RS256", "-alg", "RS256")
	// the console's client at an issuer (spec 0015)
	run(0, "issuer", "console", "acme", "corp", "-client-id", "kista-console", "-scopes", "openid,offline_access")
	run(1, "issuer", "console", "acme", "corp", "-client-id", "x", "-scopes", "profile") // no openid
	run(2, "issuer", "console", "acme", "corp", "-remove", "-client-id", "x")
	run(0, "issuer", "console", "acme", "corp", "-remove")
	run(1, "issuer", "console", "acme", "corp", "-remove") // none left
	run(1, "issuer", "add", "acme", "-name", "corp2", "-url", "http://login.example", "-jwks-uri", jwks)
	run(1, "issuer", "add", "acme", "-name", "corp3", "-url", "https://login.example/b", "-jwks-uri", jwks, "-alg", "HS256")
	run(1, "issuer", "add", "acme", "-name", "corp4", "-url", "https://login.example/c", "-jwks-uri", "https://127.0.0.2:1/keys") // unreachable JWKS
	run(2, "issuer", "add", "acme", "-name", "corp5", "-url", "https://login.example/d", "-jwks-uri", jwks, "-roles-claim", "a..b")
	if got := run(0, "issuer", "list", "acme"); !strings.Contains(got, "corp") || !strings.Contains(got, "tid=t1") {
		t.Fatalf("issuer list: %q", got)
	}
	gid := strings.TrimSpace(run(0, "grant", "add", "acme", "-principal", "subject:corp|alice", "-verb", "install", "-channel", "prod", "-extension", "tresor"))
	run(1, "grant", "add", "acme", "-principal", "subject:corp|alice", "-verb", "install", "-channel", "prod", "-extension", "tresor") // the same grant
	run(0, "grant", "add", "acme", "-principal", "issuer:corp", "-verb", "install")
	run(1, "grant", "add", "acme", "-principal", "subject:nope|alice", "-verb", "install")
	run(1, "grant", "add", "acme", "-principal", "server:corp|alice", "-verb", "install")
	run(1, "grant", "add", "acme", "-principal", "subject:corp|alice", "-verb", "read")
	run(1, "grant", "add", "acme", "-principal", "issuer:corp", "-verb", "publish") // never issuer-wide (spec 0008)
	// spec 0053 phase 5b-1: publish is no grant verb, whoever the principal and wherever the grant
	for _, on := range [][]string{nil, {"-channel", "prod", "-extension", "tresor"}} {
		var out, errw bytes.Buffer
		args := append([]string{"-config", cfg, "grant", "add", "acme", "-principal", "subject:corp|alice", "-verb", "install", "-verb", "publish"}, on...)
		if code := admin(args, nil, &out, &errw); code != 1 || !strings.Contains(errw.String(), "publish is no grant verb") {
			t.Fatalf("a publish grant %v: %d %q", on, code, errw.String())
		}
	}
	// spec 0053 phase 5a-3: a grant names an issuer's principal; a publisher key holds none
	run(1, "grant", "add", "acme", "-principal", "publisher:acl-ci", "-verb", "publish", "-channel", "prod", "-extension", "acl")
	// the tenant's publisher keys (spec 0023; spec 0053 phase 5a-3), publish only
	pub := filepath.Join(t.TempDir(), "ci.pub")
	if err := os.WriteFile(pub, []byte(publisherKeyLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	keyID := strings.TrimSpace(run(0, "tenant", "publisher-key", "add", "acme", pub, "-expires", "90d"))
	run(1, "tenant", "publisher-key", "add", "acme", pub) // the same key
	run(2, "tenant", "publisher-key", "add", "acme")
	run(2, "tenant", "publisher-key")
	run(2, "tenant", "publisher-key", "add", "acme", pub, "-expires", "400d")
	run(1, "tenant", "publisher-key", "add", "acme", pub, "-expires", "2001-01-01T00:00:00Z")
	run(2, "tenant", "publisher-key", "list", "acme", "-expires", "9d")
	run(2, "tenant", "publisher-key", "add", "acme", pub, "-expires", "soon")
	run(1, "tenant", "publisher-key", "add", "acme", filepath.Join(t.TempDir(), "missing.pub"))
	run(1, "tenant", "publisher-key", "list", "nobody")
	got := run(0, "tenant", "publisher-key", "list", "acme")
	if !strings.Contains(got, keyID) || !strings.Contains(got, "ssh-ed25519") || !strings.Contains(got, "ci ed25519") {
		t.Fatalf("key list: %q", got)
	}
	// a key removed with -take-back-since takes back what it published since then (spec 0053 phase
	// 5b-1); -purge-held is gone, naming it
	run(2, "tenant", "publisher-key", "list", "acme", "-take-back-since", "2026-12-01T00:00:00Z")
	run(2, "tenant", "publisher-key", "remove", "acme", keyID, "-purge-held") // its message: TestRemovedCommandValues
	run(2, "tenant", "publisher-key", "remove", "acme", keyID, "-take-back-since", "yesterday")
	if got := run(0, "tenant", "publisher-key", "remove", "acme", keyID, "-take-back-since", "2026-12-01T00:00:00Z"); !strings.Contains(got, "TYPE") ||
		strings.Contains(got, "duckdb_extension") {
		t.Fatalf("a key removed with -take-back-since: %q", got)
	}
	run(1, "tenant", "publisher-key", "remove", "acme", keyID)
	if got := run(0, "tenant", "publisher-key", "list", "acme"); strings.Contains(got, keyID) {
		t.Fatalf("a removed key: %q", got)
	}
	// spec 0053 phase 4c: a follow's mode, set with its source, shown, changed; never on unfollow (spec
	// 0053 phase 5a-3: the tenant's own source is followed as any source)
	if got := run(0, "channel", "follow", "acme/staging", "tenant:acme", "-mode", "manual"); !strings.Contains(got, "MODE") ||
		!strings.Contains(got, "tenant:acme  manual") {
		t.Fatalf("channel follow -mode manual: %q", got)
	}
	if got := run(0, "channel", "follow", "acme/staging", "tenant:acme"); !strings.Contains(got, "tenant:acme  manual") {
		t.Fatalf("channel follow without -mode keeps it: %q", got)
	}
	run(0, "channel", "follow", "acme/staging", "tenant:acme", "-mode", "auto")
	if got := run(0, "channel", "follow", "acme/staging"); !strings.Contains(got, "tenant:acme  auto") {
		t.Fatalf("channel follow list: %q", got)
	}
	// an administrator's add arrives in the tenant's own source and is placed at once where it is
	// followed (spec 0053 phase 5a-3)
	file12 := filepath.Join(dir, "tresor-1.2.duckdb_extension")
	block12, err := extfile.EncodeMetadata(extfile.Metadata{Platform: "linux_amd64", DuckDBVersion: "v2.0.0", ExtensionVersion: "1.2", ABI: extfile.ABICPP})
	if err != nil {
		t.Fatal(err)
	}
	body12 := append(append(symtest.ELF("tresor_duckdb_cpp_init", "v1_2"), extfile.MetadataPrefix...), block12[:]...)
	if err := os.WriteFile(file12, append(body12, make([]byte, extfile.SignatureSize)...), 0o600); err != nil {
		t.Fatal(err)
	}
	var addOut, addErr bytes.Buffer
	if code := admin([]string{"-config", cfg, "catalogue", "add", "acme", file12, "-name", "tresor"}, nil, &addOut, &addErr); code != 0 ||
		!strings.Contains(addErr.String(), "placed in staging (active)") || strings.Contains(addErr.String(), "placed in prod") {
		t.Fatalf("an add placed where followed: %d %q", code, addErr.String())
	}
	run(1, "channel", "follow", "acme/staging", "tenant:acme", "-mode", "follow")
	run(1, "channel", "follow", "acme/staging", "tenant:beta")
	run(2, "channel", "follow", "acme/staging", "-mode", "manual")                  // a mode without a source
	run(2, "channel", "unfollow", "acme/staging", "tenant:acme", "-mode", "manual") // unfollow takes none
	run(0, "channel", "unfollow", "acme/staging", "tenant:acme")
	// spec 0053 phase 5b-1: a server administrator (the OS actor) takes back a version of any source,
	// lists the take-backs and lifts them; catalogue withdraw names its replacement
	withdrawable(t, filepath.Join(dir, "k.db"), "acme", "geo", "1.0")
	run(2, "catalogue", "withdraw", "acme", "tenant:acme", "geo", "1.0", "-reason", "CVE")
	run(2, "catalogue", "take-back", "tenant:acme", "geo", "1.0")                                   // no -reason
	run(2, "catalogue", "list", "acme", "-reason", "x")                                             // -reason is take-back's
	run(2, "catalogue", "take-back", "tenant:acme", "geo", "1.0", "-reason", "CVE", "-name", "geo") // list's flag
	run(2, "catalogue", "take-back", "tenant:acme", "geo", "1.0", "-reason", "CVE", "-private")
	run(2, "catalogue", "take-back", "acme", "tenant:acme", "geo", "1.0", "-reason", "CVE") // no tenant: a source
	run(0, "catalogue", "take-back", "tenant:acme", "geo", "9.9", "-reason", "CVE")         // not arrived: its row all the same
	run(1, "catalogue", "take-back", "tenant", "geo", "1.0", "-reason", "CVE")              // malformed: tenant:<name>, upstream:<name> or upstream-id:<id>
	run(1, "catalogue", "take-back", "upstream:core", "geo", "1.0", "-reason", "CVE")       // no upstream of the name on the server
	run(1, "catalogue", "take-back", "tenant:nope", "geo", "1.0", "-reason", "CVE")
	run(0, "catalogue", "take-back", "tenant:acme", "geo", "1.0", "-reason", "CVE-2026-0001")
	// taken back already: the same reason changes nothing, a new one is the rows' from then on
	for _, c := range [][2]string{{"CVE-2026-0001", "taken back already, with this reason"}, {"CVE-2026-0002", "again, its rows taking this reason (2 rows)"}} {
		var out, errw bytes.Buffer
		if code := admin([]string{"-config", cfg, "catalogue", "take-back", "tenant:acme", "geo", "1.0", "-reason", c[0]}, nil, &out, &errw); code != 0 ||
			!strings.Contains(errw.String(), c[1]) {
			t.Fatalf("taken back again (%s): %d %q", c[0], code, errw.String())
		}
	}
	if got := run(0, "catalogue", "list", "acme", "-name", "geo"); !strings.Contains(got, "TAKEN BACK") || !strings.Contains(got, "tenant:acme") {
		t.Fatalf("catalogue list with a taken-back version: %q", got)
	}
	if got := run(0, "catalogue", "show", "acme", "tenant:acme", "geo"); !strings.Contains(got, "CVE-2026-0002") {
		t.Fatalf("catalogue show with a taken-back version's reason: %q", got)
	}
	if got := run(0, "catalogue", "take-backs", "-name", "geo"); !strings.Contains(got, "CVE-2026-0002") || !strings.Contains(got, "tenant:acme") ||
		strings.Contains(got, "CVE-2026-0001") || strings.Contains(got, "WRITTEN") || strings.Count(got, "\n") != 4 { // the header, 9.9's row, 1.0's two
		t.Fatalf("catalogue take-backs: %q", got)
	}
	if got := run(0, "catalogue", "take-backs", "-source", "tenant:acme", "-type", "duckdb_extension"); strings.Count(got, "\n") != 4 {
		t.Fatalf("catalogue take-backs of a source: %q", got)
	}
	run(2, "catalogue", "take-backs", "-private")
	{ // a purge by build id takes no package type: a usage error saying the id names the build
		var out, errw bytes.Buffer
		if code := admin([]string{"-config", cfg, "catalogue", "purge", "b", "-type", "duckdb_extension"}, nil, &out, &errw); code != 2 ||
			!strings.Contains(errw.String(), "the id names the build") {
			t.Fatalf("catalogue purge -type: %d %q", code, errw.String())
		}
	}
	run(2, "catalogue", "lift", "tenant:acme", "geo")                      // no version
	run(2, "catalogue", "lift", "tenant:acme", "geo", "9.9", "-name", "x") // list's flag
	run(0, "catalogue", "lift", "tenant:acme", "geo", "9.9")
	run(1, "catalogue", "lift", "tenant:acme", "geo", "9.9") // nothing left to lift
	if got := run(0, "catalogue", "take-backs"); strings.Contains(got, "9.9") {
		t.Fatalf("lifted: %q", got)
	}
	// spec 0053 phase 4d: no held version (no source's hold)
	withdrawable(t, filepath.Join(dir, "k.db"), "acme", "tiles", "0.5")
	if got := run(0, "catalogue", "list", "acme", "-name", "tiles"); strings.Contains(got, "HELD") || !strings.Contains(got, "0.5") {
		t.Fatalf("catalogue list: %q", got)
	}
	if got := run(0, "grant", "list", "acme"); !strings.Contains(got, "subject:corp|alice") || !strings.Contains(got, "issuer:corp") {
		t.Fatalf("grant list: %q", got)
	}
	run(0, "grant", "remove", "acme", gid)
	// extension groups (spec 0017): members in batches, grants on a group, removal refused while granted
	run(0, "extension-group", "add", "acme", "platform", "-description", "hugr")
	run(1, "extension-group", "add", "acme", "platform")
	run(1, "extension-group", "add", "acme", "Platform")
	var many []string
	for i := range 150 {
		many = append(many, fmt.Sprintf("x%03d", i))
	}
	run(0, "extension-group", "members", "acme", "platform", "-add", "tresor,acl,"+strings.Join(many, ","))
	run(1, "extension-group", "members", "acme", "platform", "-add", "ok_name,Bad") // checked before any batch
	run(0, "extension-group", "members", "acme", "platform", "-remove", strings.Join(many, ","))
	if got := run(0, "extension-group", "members", "acme", "platform"); !strings.Contains(got, "tresor") || strings.Contains(got, "x001") ||
		strings.Contains(got, "ok_name") {
		t.Fatalf("members: %q", got)
	}
	run(0, "grant", "add", "acme", "-principal", "role:corp|team", "-verb", "install", "-extension-group", "platform")
	run(1, "grant", "add", "acme", "-principal", "role:corp|team", "-verb", "install", "-extension-group", "platform", "-extension", "acl")
	run(1, "grant", "add", "acme", "-principal", "role:corp|team", "-verb", "install", "-extension-group", "nope")
	if got := run(0, "grant", "list", "acme", "-extension", "acl"); !strings.Contains(got, "extension-group:platform") || strings.Contains(got, "subject:corp|alice") {
		t.Fatalf("grants reaching acl: %q", got)
	}
	if got := run(0, "grant", "list", "acme", "-extension-group", "platform"); !strings.Contains(got, "role:corp|team") || strings.Contains(got, "issuer:corp") {
		t.Fatalf("grants on platform: %q", got)
	}
	run(1, "grant", "list", "acme", "-extension", "Bad")
	if got := run(0, "extension-group", "show", "acme", "platform"); !strings.Contains(got, "members (2)") || !strings.Contains(got, "role:corp|team") {
		t.Fatalf("show: %q", got)
	}
	if got := run(0, "extension-group", "list", "acme"); !strings.Contains(got, "platform") || !strings.Contains(got, "hugr") {
		t.Fatalf("list: %q", got)
	}
	run(0, "extension-group", "description", "acme", "platform", "the hugr platform")
	run(1, "extension-group", "remove", "acme", "platform") // a grant names it
	run(0, "tenant", "audience", "add", "acme", "api://kista-acme")
	run(1, "tenant", "audience", "add", "acme", "api://kista-acme")
	run(1, "tenant", "audience", "add", "acme", "https://kista.example/beta") // another tenant's canonical audience
	run(1, "tenant", "audience", "add", "acme", "https://kista.example")      // the server's
	if got := run(0, "tenant", "audience", "list", "acme"); !strings.Contains(got, "api://kista-acme") {
		t.Fatalf("audience list: %q", got)
	}
	run(0, "issuer", "remove", "acme", "corp")
	if got := run(0, "grant", "list", "acme"); strings.Contains(got, "corp") {
		t.Fatalf("grants survived their issuer: %q", got)
	}
	run(0, "extension-group", "remove", "acme", "platform") // its grant went with the issuer
	if got := run(0, "extension-group", "list", "acme"); strings.Contains(got, "platform") {
		t.Fatalf("a removed group: %q", got)
	}
	run(0, "backup", filepath.Join(dir, "backup.db"))
	if got := run(0, "blob", "check"); !strings.Contains(got, "domain default ok") {
		t.Fatalf("blob check: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "blobs", "kista-domain.json")); err != nil {
		t.Fatalf("blob check wrote no marker beside the dev database: %v", err)
	}
	// storage GC (spec 0016): a dry run by default; -apply needs -force while gc.interval is 0
	if got := run(0, "blob", "gc"); !strings.Contains(got, "a dry run") {
		t.Fatalf("blob gc: %q", got)
	}
	run(1, "blob", "gc", "-apply")
	run(0, "blob", "gc", "-apply", "-force")
	run(2, "blob", "gc", "-domain", "default")
	// verifying stored bodies (spec 0018): clean, then an object gone, found and marked
	if got := run(0, "blob", "verify", "-full"); !strings.Contains(got, "DOMAIN") || !strings.Contains(got, "default") {
		t.Fatalf("blob verify: %q", got)
	}
	streams, err := filepath.Glob(filepath.Join(dir, "blobs", "streams", "*"))
	if err != nil || len(streams) == 0 {
		t.Fatalf("no stored streams: %v", err)
	}
	if err := os.Remove(streams[0]); err != nil {
		t.Fatal(err)
	}
	if got := run(1, "blob", "verify", "-full", "-mark"); !strings.Contains(got, "\tmissing\t") || !strings.Contains(got, "(marked)") {
		t.Fatalf("blob verify after a loss: %q", got)
	}
	if got := run(1, "blob", "verify"); !strings.Contains(got, "(marked before: served 503)") {
		t.Fatalf("a second pass: %q", got)
	}
	run(2, "blob", "verify", "-mark")             // marks come from a full read only
	run(2, "blob", "verify", "-concurrency", "0") // 1 to 32
	if got := run(0, "events", "list", "-server", "-kind", "storage.verify"); !strings.Contains(got, "storage.verify") {
		t.Fatalf("no storage.verify event: %q", got)
	}
	run(2, "blob", "verify", "-domain", "default")
	run(2, "blob", "verify", "extra")
	run(1, "key", "add", "acme/prod", "-signer", "file:../escape.pem")
	run(2, "nonsense")
	run(2, "key", "add", "acme")
}

// Spec 0019 from the CLI: a suspended tenant is deleted with its name given twice, its rows reaped
// here with -force, and its tombstone listed and shown.
func TestAdminTenantDelete(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.Mkdir(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(keys, "a.pem")); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "kista.yaml")
	os.WriteFile(cfg, []byte("profile: dev\nstore: { kind: sqlite, sqlite: { path: "+filepath.Join(dir, "k.db")+" } }\n"+
		"signers: { file_dir: "+keys+" }\ntenants: { min_suspended: 0s }\nserve: { multi_tenant: true }\n"), 0o600)
	run := func(want int, args ...string) string {
		t.Helper()
		var out, errw bytes.Buffer
		if code := admin(append([]string{"-config", cfg}, args...), nil, &out, &errw); code != want {
			t.Fatalf("%v: exit %d, want %d\n%s%s", args, code, want, out.String(), errw.String())
		}
		return out.String() + errw.String()
	}
	run(0, "migrate")
	run(0, "tenant", "create", "gone")
	run(0, "channel", "create", "gone/prod", "-kind", "signed")
	run(0, "key", "add", "gone/prod", "-signer", "file:a.pem", "-active")
	if got := run(1, "tenant", "delete", "gone", "-confirm", "gone"); !strings.Contains(got, "suspend it first") {
		t.Errorf("an active tenant: %q", got)
	}
	run(0, "tenant", "suspend", "gone")
	run(2, "tenant", "delete", "gone")
	run(2, "tenant", "delete", "gone", "-confirm", "other")
	got := run(0, "tenant", "delete", "gone", "-confirm", "gone")
	if !strings.Contains(got, "being deleted") || !strings.Contains(got, "file:a.pem") || !strings.Contains(got, "gc.interval is 0") {
		t.Errorf("delete: %q", got)
	}
	if got := run(1, "channel", "list", "gone"); !strings.Contains(got, "being deleted") {
		t.Errorf("a deleting tenant's channels: %q", got)
	}
	if got := run(0, "tenant", "show", "gone"); !strings.Contains(got, "deleting") || !strings.Contains(got, "file:a.pem") {
		t.Errorf("show: %q", got)
	}
	if got := run(1, "tenant", "reap", "gone"); !strings.Contains(got, "settle") {
		t.Errorf("reap before the settle period: %q", got)
	}
	if got := run(0, "tenant", "reap", "gone", "-force"); !strings.Contains(got, "tenant gone deleted") {
		t.Errorf("reap: %q", got)
	}
	if got := run(0, "tenant", "list"); strings.Contains(got, "gone") {
		t.Errorf("a tombstone in the default list: %q", got)
	}
	if got := run(0, "tenant", "list", "-state", "deleted"); !strings.Contains(got, "gone") {
		t.Errorf("list -state deleted: %q", got)
	}
	if got := run(0, "events", "list", "gone"); !strings.Contains(got, "tenant.purge") || !strings.Contains(got, "tenant.delete") ||
		!strings.Contains(got, `"min_suspended":"0s"`) {
		t.Errorf("a tombstone's events: %q", got)
	}
	if got := run(1, "tenant", "create", "gone"); !strings.Contains(got, "never reused") {
		t.Errorf("the name again: %q", got)
	}
}

// Spec 0019, amended 2026-10-31: outside profile dev a lowered tenants.min_suspended_floor admits a
// minimum of seconds. "deletable from" follows the minimum, and the delete is refused until then (a
// 30s minimum: nothing a loaded runner reaches) and taken from then (a 1s minimum, polled, no fixed
// sleep); the event records the minimum applied, and each run warns of the lowered floor.
func TestAdminTenantDeleteShortMinimum(t *testing.T) {
	dir := t.TempDir()
	config := func(minimum string) string {
		p := filepath.Join(dir, "kista-"+minimum+".yaml")
		os.WriteFile(p, []byte("profile: prod\nstore: { kind: sqlite, sqlite: { path: "+filepath.Join(dir, "k.db")+" } }\n"+
			"tenants: { min_suspended_floor: 1s, min_suspended: "+minimum+" }\nserve: { multi_tenant: true }\n"), 0o600)
		return p
	}
	long, short := config("30s"), config("1s")
	exec := func(cfg string, args ...string) (int, string) {
		var out, errw bytes.Buffer
		code := admin(append([]string{"-config", cfg}, args...), nil, &out, &errw)
		return code, out.String() + errw.String()
	}
	run := func(cfg string, want int, args ...string) string {
		t.Helper()
		code, got := exec(cfg, args...)
		if code != want {
			t.Fatalf("%v: exit %d, want %d\n%s", args, code, want, got)
		}
		return got
	}
	if got := run(long, 0, "migrate"); !strings.Contains(got, "WARNING: tenants.min_suspended_floor is 1s, below its default 24h") {
		t.Errorf("no warning of the lowered floor: %q", got)
	}
	run(long, 0, "tenant", "create", "brief")
	run(long, 0, "tenant", "suspend", "brief")
	field := func(out, name string) time.Time {
		t.Helper()
		for _, l := range strings.Split(out, "\n") {
			if v, ok := strings.CutPrefix(l, name+":"); ok {
				at, err := time.Parse(time.RFC3339, strings.TrimSpace(v))
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				return at
			}
		}
		t.Fatalf("no %s in %q", name, out)
		return time.Time{}
	}
	show := run(long, 0, "tenant", "show", "brief")
	if s, d := field(show, "suspended"), field(show, "deletable from"); d.Sub(s) != 30*time.Second {
		t.Fatalf("deletable from %s, suspended %s: want 30s apart", d, s)
	}
	if got := run(long, 1, "tenant", "delete", "brief", "-confirm", "brief"); !strings.Contains(got, "may be deleted from") {
		t.Fatalf("a delete before the minimum: %q", got)
	}
	// the 1s minimum: polled until the second has passed
	deadline := time.Now().Add(20 * time.Second)
	for {
		code, got := exec(short, "tenant", "delete", "brief", "-confirm", "brief")
		if code == 0 && strings.Contains(got, "being deleted") {
			break
		}
		if !strings.Contains(got, "may be deleted from") || time.Now().After(deadline) {
			t.Fatalf("a delete after a 1s minimum: exit %d %q", code, got)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got := run(short, 0, "events", "list", "brief"); !strings.Contains(got, "tenant.delete") || !strings.Contains(got, `"min_suspended":"1s"`) {
		t.Errorf("tenant.delete records the minimum applied: %q", got)
	}
}

// Spec 0053 phase 5b-6: upstreams and bundles are the server's: each upstream and bundle command
// given the tenant it took before (one positional more than its form, a flag's value no positional)
// is a usage error naming its form; the server's form is no removed command; bundle import's
// -any-tenant is gone.
func TestTenantFormRemoved(t *testing.T) {
	for _, c := range []struct{ old, now []string }{
		{[]string{"upstream", "add", "acme", "core", "-kind", "duckdb-core", "-platforms", "linux_amd64"},
			[]string{"upstream", "add", "core", "-kind", "duckdb-core", "-platforms", "linux_amd64"}},
		{[]string{"upstream", "list", "acme"}, []string{"upstream", "list"}},
		{[]string{"upstream", "show", "acme", "core"}, []string{"upstream", "show", "core"}},
		{[]string{"upstream", "remove", "acme", "core"}, []string{"upstream", "remove", "core"}},
		{[]string{"upstream", "pause", "acme", "core"}, []string{"upstream", "pause", "core"}},
		{[]string{"upstream", "public", "acme", "core"}, []string{"upstream", "public", "core"}},
		{[]string{"upstream", "sync", "acme", "core", "-dry-run"}, []string{"upstream", "sync", "core", "-dry-run"}},
		{[]string{"upstream", "cells", "acme", "core", "-outcome", "landed"}, []string{"upstream", "cells", "core", "-outcome", "landed"}},
		{[]string{"upstream", "licenses", "acme", "core", "-sync"}, []string{"upstream", "licenses", "core", "-sync"}},
		{[]string{"upstream", "names", "acme", "core"}, []string{"upstream", "names", "core"}},
		{[]string{"upstream", "credential", "acme", "core", "-"}, []string{"upstream", "credential", "core", "-"}},
		{[]string{"upstream", "fetch", "acme", "core", "lazy"}, []string{"upstream", "fetch", "core", "lazy"}},
		{[]string{"upstream", "duckdb-versions", "acme", "core", "v2.0.0"}, []string{"upstream", "duckdb-versions", "core", "v2.0.0"}},
		{[]string{"upstream", "extension", "add", "acme", "core", "json", "-versions", "1.0"}, []string{"upstream", "extension", "add", "core", "json", "-versions", "1.0"}},
		{[]string{"upstream", "platform", "remove", "acme", "core", "osx_arm64"}, []string{"upstream", "platform", "remove", "core", "osx_arm64"}},
		{[]string{"upstream", "key", "add", "acme", "r", "sha256:x"}, []string{"upstream", "key", "add", "r", "sha256:x"}},
		{[]string{"bundle", "plan", "acme", "-o", "p.json"}, []string{"bundle", "plan", "-o", "p.json"}},
		{[]string{"bundle", "import", "acme", "b.kbundle", "-upstream", "air"}, []string{"bundle", "import", "b.kbundle", "-upstream", "air"}},
		{[]string{"bundle", "export", "acme", "-plan", "p.json", "-unsigned", "-o", "o"}, []string{"bundle", "export", "-plan", "p.json", "-unsigned", "-o", "o"}},
		{[]string{"bundle", "list", "acme", "-limit", "5"}, []string{"bundle", "list", "-limit", "5"}},
		{[]string{"bundle", "show", "acme", "id"}, []string{"bundle", "show", "id"}},
		{[]string{"bundle", "reset", "acme", "air"}, []string{"bundle", "reset", "air"}},
	} {
		if why := removedCommand(c.old); !strings.Contains(why, c.old[0]+" "+c.old[1]+" takes no tenant (spec 0053 phase 5b-6") {
			t.Errorf("%v: %q", c.old, why)
		}
		if why := removedCommand(c.now); why != "" {
			t.Errorf("%v refused as removed: %s", c.now, why)
		}
	}
	for _, args := range [][]string{{"bundle", "import", "b.kbundle", "-any-tenant"}, {"bundle", "import", "acme", "b.kbundle", "--any-tenant"}} {
		if why := removedCommand(args); !strings.Contains(why, "-any-tenant was removed") {
			t.Errorf("%v: %q", args, why)
		}
	}
	// upstream credentials takes no argument, as before
	if why := removedCommand([]string{"upstream", "credentials"}); why != "" {
		t.Errorf("upstream credentials: %q", why)
	}
}

// Spec 0053 phase 4d (post-PR review): a removed flag is an argument that starts with "-"; a value
// named like one is no flag.
func TestRemovedCommandValues(t *testing.T) {
	for _, args := range [][]string{
		{"release", "place", "acme/prod", "-name", "early", "-source", "tenant:acme", "-version", "1.0"},
		{"upstream", "add", "channel", "-kind", "duckdb-core", "-platforms", "linux_amd64"},
		{"catalogue", "purge", "b"}, {"catalogue", "purge", "b", "-drop-releases"}, // spec 0053 phase 5b-1: the server's form
		// a flag's value is no argument (the purge's usage error is the command's own)
		{"catalogue", "purge", "b", "-type", "duckdb_extension"}, {"catalogue", "purge", "-type", "duckdb_extension", "b"},
		{"catalogue", "purge", "b", "--type=duckdb_extension", "-drop-releases"},
	} {
		if why := removedCommand(args); why != "" {
			t.Errorf("%v refused as removed: %s", args, why)
		}
	}
	for _, args := range [][]string{{"release", "place", "acme/prod", "--early"}, {"upstream", "add", "acme", "x", "-channel=prod"},
		{"upstream", "add", "x", "-channel=prod"},
		{"publisher", "add", "acme", "ci"}, {"publisher", "key", "list", "acme", "ci"}, {"publisher", "show", "acme", "ci"},
		{"tenant", "create", "acme", "-domain", "default"}, {"blob", "gc", "-domain=default"}, {"blob", "verify", "--domain", "default"},
		{"tenant", "limits", "acme", "-bytes", "1GiB"}, {"tenant", "limits", "acme", "-publishers=1"},
		{"catalogue", "withdraw", "acme", "tenant:acme", "geo", "1.0", "-reason", "x"},
		// spec 0053 phase 5b-1
		{"catalogue", "purge", "acme", "b"}, {"catalogue", "purge", "acme", "b", "-drop-releases"},
		{"catalogue", "purge", "acme", "-type", "duckdb_extension", "b"},
		{"upstream", "revocations", "acme", "core"}, {"upstream", "revocation", "lift", "acme", "core", "b"},
		{"upstream", "add", "acme", "x", "-revocations"}, {"tenant", "publisher-key", "remove", "acme", "k", "-purge-held"}} {
		if removedCommand(args) == "" {
			t.Errorf("%v not refused", args)
		}
	}
	// spec 0053 phase 5a-3: publisher, with or without a subcommand, names the tenant's keys
	for _, args := range [][]string{{"publisher"}, {"publisher", "list", "acme"}} {
		if why := removedCommand(args); !strings.Contains(why, "tenant publisher-key add|list|remove") {
			t.Errorf("%v: %q", args, why)
		}
	}
	// spec 0053 phase 5b-1: catalogue withdraw names the take-back and its lift; so do the upstream's
	// revocations, which are never read or applied; -purge-held names -take-back-since
	for _, args := range [][]string{{"catalogue", "withdraw"}, {"upstream", "revocations"}, {"upstream", "revocation", "lift"}} {
		if why := removedCommand(args); !strings.Contains(why, "catalogue take-back <source> <name> <version>") ||
			!strings.Contains(why, "catalogue lift") {
			t.Errorf("%v: %q", args, why)
		}
	}
	if why := removedCommand([]string{"tenant", "publisher-key", "remove", "acme", "k", "--purge-held"}); !strings.Contains(why, "-take-back-since") {
		t.Errorf("-purge-held: %q", why)
	}
	// the removed limits name what replaces them
	if why := removedCommand([]string{"tenant", "limits", "acme", "-upstreams", "3"}); !strings.Contains(why, "catalogue.max_bytes") ||
		!strings.Contains(why, "limits.ceilings.upstreams") || !strings.Contains(why, "limits.ceilings.publisher_keys") {
		t.Errorf("the replacements of the removed limits: %s", why)
	}
}
