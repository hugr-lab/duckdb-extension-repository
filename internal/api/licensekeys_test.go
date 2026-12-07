package api_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license/vectors"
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

// Spec 0021, spec 0053 phase 2: every publisher's publications record their builds' licence keys,
// with no mark; a publisher's credentials and grants are its tenant administrators'.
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
	publisher := func(name string) {
		t.Helper()
		if r := m.call(t, "POST", T+"/publishers", ta, `{"name":"`+name+`"}`); r.status != 201 {
			t.Fatalf("publisher %s: %d %s", name, r.status, r.body)
		}
		if r := m.call(t, "POST", T+"/grants", ta, `{"principal":"publisher:`+name+`","verbs":["publish"],"channel":"prod"}`); r.status != 201 {
			t.Fatalf("grant: %d %s", r.status, r.body)
		}
	}
	keys := func() string {
		t.Helper()
		r := m.call(t, "GET", T+"/license-keys", ta, "")
		if r.status != 200 {
			t.Fatalf("license keys: %d %s", r.status, r.body)
		}
		return fmt.Sprint(r.json(t)["names"])
	}
	const P = T + "/channels/prod/extensions/"
	publisher("issuer-ci")
	issuer := m.addKey(t, ta, "acme", "issuer-ci")

	// the mark is no more: its route is unknown, and no answer names it
	for _, method := range []string{"POST", "DELETE"} {
		if r := m.call(t, method, T+"/publishers/issuer-ci/license-keys", sa, ""); r.status != 404 {
			t.Fatalf("%s the mark: %d", method, r.status)
		}
	}
	if r := m.call(t, "GET", T+"/publishers/issuer-ci", ta, ""); strings.Contains(string(r.body), "license_keys") {
		t.Fatalf("the mark shown: %s", r.body)
	}

	// a malformed block is refused; a sound one records the key
	twoBlocks := append(append([]byte{}, block...), append([]byte("x"), block[:len(block)-12]...)...)
	if r := m.upload(t, P+"newext/releases?version=1.1&platform=linux_amd64", issuer, keyed(t, "1.1", twoBlocks, "newext_duckdb_cpp_init")); r.status != 400 ||
		!strings.Contains(string(r.body), "license_keys") {
		t.Fatalf("a malformed block: %d %s", r.status, r.body)
	}
	// on the catalogue's route too
	if r := m.call(t, "POST", T+"/grants", ta, `{"principal":"publisher:issuer-ci","verbs":["publish"],"extension":"newext"}`); r.status != 201 {
		t.Fatalf("grant on the name: %d %s", r.status, r.body)
	}
	if r := m.upload(t, T+"/catalogue/extensions/newext/builds?version=1.1&platform=linux_amd64", issuer,
		keyed(t, "1.1", twoBlocks, "newext_duckdb_cpp_init")); r.status != 400 || !strings.Contains(string(r.body), "license_keys") {
		t.Fatalf("a malformed block into the catalogue: %d %s", r.status, r.body)
	}
	// a keyed body that is not the signed one records nothing, and releases nothing
	if r := m.uploadSignedFor(t, P+"newext/releases?version=1.2&platform=linux_amd64", issuer, keyed(t, "1.2", nil, "newext_duckdb_cpp_init"),
		keyed(t, "1.2", block, "newext_duckdb_cpp_init")); r.status != 400 || !strings.Contains(string(r.body), "not the signed one") {
		t.Fatalf("a body that is not the signed one: %d %s", r.status, r.body)
	}
	if got := keys(); got != "[]" {
		t.Fatalf("keys from a body that is not the signed one: %s", got)
	}
	if r := m.upload(t, P+"newext/releases?version=1.0&platform=linux_amd64", issuer, keyed(t, "1.0", block, "newext_duckdb_cpp_init")); r.status != 201 {
		t.Fatalf("a publication: %d %s", r.status, r.body)
	}
	if got := keys(); !strings.Contains(got, "newext") || !strings.Contains(got, kid) || !strings.Contains(got, "issuer-ci") {
		t.Fatalf("keys after the publication: %s", got)
	}
	if r := m.call(t, "POST", T+"/licenses?source=publisher:issuer-ci", ta, m.licence("newext", "pro")); r.status != 201 {
		t.Fatalf("an import against the recorded key: %d %s", r.status, r.body)
	}

	// its credentials and grants are the tenant administrators'
	spare := m.addKey(t, ta, "acme", "issuer-ci")
	if r := m.call(t, "DELETE", T+"/publishers/issuer-ci/keys/"+m.signers[spare].id, ta, ""); r.status != 204 {
		t.Fatalf("a tenant administrator removes the publisher's key: %d %s", r.status, r.body)
	}
	if r := m.call(t, "POST", T+"/grants", ta, `{"principal":"publisher:issuer-ci","verbs":["publish"],"channel":"staging"}`); r.status != 201 {
		t.Fatalf("a tenant administrator's grant to the publisher: %d %s", r.status, r.body)
	}

	// removing the publisher drops the keys it brought
	if r := m.call(t, "DELETE", T+"/publishers/issuer-ci", ta, ""); r.status != 200 {
		t.Fatalf("a tenant administrator removes the publisher: %d %s", r.status, r.body)
	}
	if got := keys(); got != "[]" {
		t.Fatalf("keys after removing the publisher: %s", got)
	}
}
