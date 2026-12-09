package api_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license/vectors"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/symbols/symtest"
)

// keyed is built with a key block after its code (spec 0021).
func keyed(t *testing.T, version string, keyBlock []byte, exports ...string) []byte {
	t.Helper()
	block, err := extfile.EncodeMetadata(extfile.Metadata{Platform: "linux_amd64", DuckDBVersion: "v2.0.0",
		ExtensionVersion: version, ABI: extfile.ABICPP})
	if err != nil {
		t.Fatal(err)
	}
	b := append(symtest.ELF(exports...), keyBlock...)
	b = append(b, extfile.MetadataPrefix...)
	b = append(b, block[:]...)
	return append(b, make([]byte, extfile.SignatureSize)...)
}

// Spec 0021, spec 0053 phase 2: every publication records its build's licence keys, with no mark;
// spec 0053 phase 5a-3: for the tenant's own source, a key's publication and an administrator's upload
// alike (a malformed block refused either way), the records the tenant's, kept when the key that
// published goes; a key is its tenant administrators' to remove, and no grant's.
func TestLicenseKeySources(t *testing.T) {
	m := newMgmt(t)
	sa, ta := m.toks["server admin"], m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	pemKey, err := extfile.MarshalPublicKeyPEM(&m.licKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	block, err := extfile.EncodeLicenseKeys(pemKey)
	if err != nil {
		t.Fatal(err)
	}
	kid := vectors.Kid(&m.licKey.PublicKey)
	keys := func() string {
		t.Helper()
		r := m.call(t, "GET", T+"/license-keys", ta, "")
		if r.status != 200 {
			t.Fatalf("license keys: %d %s", r.status, r.body)
		}
		return fmt.Sprint(r.json(t)["names"])
	}
	const P = T + "/catalogue/extensions/" // spec 0053 phase 4d: the one publication route
	issuer := m.addKey(t, ta, "acme")

	// the mark is no more: its route is unknown, and no answer names it
	for _, method := range []string{"POST", "DELETE"} {
		if r := m.call(t, method, T+"/publishers/issuer-ci/license-keys", sa, ""); r.status != 404 {
			t.Fatalf("%s the mark: %d", method, r.status)
		}
	}
	if r := m.call(t, "GET", T+"/publisher-keys", ta, ""); strings.Contains(string(r.body), "license_keys") {
		t.Fatalf("the mark shown: %s", r.body)
	}

	// a malformed block is refused; a sound one records the key
	twoBlocks := append(append([]byte{}, block...), append([]byte("x"), block[:len(block)-12]...)...)
	if r := m.upload(t, P+"newext/builds?version=1.1&platform=linux_amd64", issuer, keyed(t, "1.1", twoBlocks, "newext_duckdb_cpp_init")); r.status != 400 ||
		!strings.Contains(string(r.body), "license_keys") {
		t.Fatalf("a malformed block: %d %s", r.status, r.body)
	}
	if _, _, err := m.apiRel.AddToCatalogue(ctx, admin, "acme", bytes.NewReader(keyed(t, "1.1", twoBlocks, "newext_duckdb_cpp_init")),
		release.AddOptions{Name: "newext"}); !errors.Is(err, release.ErrLicenseKeys) {
		t.Fatalf("an administrator's upload of a malformed block: %v", err)
	}
	// a keyed body that is not the signed one records nothing, and releases nothing
	if r := m.uploadSignedFor(t, P+"newext/builds?version=1.2&platform=linux_amd64", issuer, keyed(t, "1.2", nil, "newext_duckdb_cpp_init"),
		keyed(t, "1.2", block, "newext_duckdb_cpp_init")); r.status != 400 || !strings.Contains(string(r.body), "not the signed one") {
		t.Fatalf("a body that is not the signed one: %d %s", r.status, r.body)
	}
	if got := keys(); got != "[]" {
		t.Fatalf("keys from a body that is not the signed one: %s", got)
	}
	if r := m.upload(t, P+"newext/builds?version=1.0&platform=linux_amd64", issuer, keyed(t, "1.0", block, "newext_duckdb_cpp_init")); r.status != 201 {
		t.Fatalf("a publication: %d %s", r.status, r.body)
	}
	// spec 0053 phase 4d: a build in the catalogue alone counts for nothing; released in prod, it does
	if got := keys(); got != "[]" {
		t.Fatalf("keys of a build in the catalogue only: %s", got)
	}
	if r := m.call(t, "POST", T+"/channels/prod/extensions/newext/releases/place", sa, `{"source":"tenant:acme","version":"1.0"}`); r.status != 201 {
		t.Fatalf("placed: %d %s", r.status, r.body)
	}
	if got := keys(); !strings.Contains(got, "newext") || !strings.Contains(got, kid) || !strings.Contains(got, "builds:1 kind:tenant name:acme") {
		t.Fatalf("keys after the placement: %s", got)
	}
	// an administrator's upload records its keys too, the same entry's
	if _, _, err := m.apiRel.AddToCatalogue(ctx, admin, "acme", bytes.NewReader(keyed(t, "2.0", block, "newext_duckdb_cpp_init")),
		release.AddOptions{Name: "newext"}); err != nil {
		t.Fatal(err)
	}
	if r := m.call(t, "POST", T+"/channels/prod/extensions/newext/releases/place", sa, `{"source":"tenant:acme","version":"2.0"}`); r.status != 201 {
		t.Fatalf("2.0 placed: %d %s", r.status, r.body)
	}
	if got := keys(); !strings.Contains(got, "builds:2 kind:tenant name:acme") {
		t.Fatalf("keys after the administrator's upload: %s", got)
	}
	if r := m.call(t, "POST", T+"/licenses?source=tenant:acme", ta, m.licence("newext", "pro")); r.status != 201 {
		t.Fatalf("an import against the recorded key: %d %s", r.status, r.body)
	}

	// a key is the tenant administrators' to remove, and no grant's
	spare := m.addKey(t, ta, "acme")
	if r := m.call(t, "DELETE", T+"/publisher-keys/"+m.signers[spare].id, ta, ""); r.status != 204 {
		t.Fatalf("a tenant administrator removes a key: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", T+"/grants", ta, `{"principal":"publisher:issuer-ci","verbs":["publish"],"channel":"staging"}`); r.status != 400 {
		t.Fatalf("a grant to a publisher: %d %s", r.status, r.body)
	}
	// the key that published goes: the keys it brought stay, the tenant's own source's
	if r := m.call(t, "DELETE", T+"/publisher-keys/"+m.signers[issuer].id, ta, ""); r.status != 204 {
		t.Fatalf("a tenant administrator removes the publishing key: %d %s", r.status, r.body)
	}
	if got := keys(); !strings.Contains(got, kid) {
		t.Fatalf("keys after removing the key that published: %s", got)
	}
}
