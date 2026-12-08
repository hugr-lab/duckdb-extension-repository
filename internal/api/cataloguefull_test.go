package api_test

import (
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0037: a source's full catalogue answers 429 catalogue-full, without Retry-After: it clears
// only when the source's builds are placed, purged or trimmed, so a client stops. Spec 0053 phase
// 5a-3: a key publishes into the tenant's own source, whose backlog counts the env's builds too.
func TestCatalogueFull(t *testing.T) {
	m := newMgmt(t)
	const T = "/api/v1/tenants/acme"
	ta := m.toks["tenant admin"]
	key := m.addKey(t, ta, "acme")
	first := built(t, "1.0", "geo_tools_duckdb_cpp_init")
	used, err := m.st.SourceUsage(ctx, m.tenantID(t), store.TenantSource(m.tenantID(t)))
	if err != nil {
		t.Fatal(err)
	}
	m.apiRel.MaxBytes = used + int64(len(first)) // room for the first build's body only (catalogue.max_bytes)
	if r := m.upload(t, T+"/catalogue/extensions/geo_tools/builds?version=1.0&platform=linux_amd64", key, first); r.status != 201 {
		t.Fatalf("the first build: %d %s", r.status, r.body)
	}
	r := m.upload(t, T+"/catalogue/extensions/geo_tools/builds?version=1.1&platform=linux_amd64", key, built(t, "1.1", "geo_tools_duckdb_cpp_init"))
	if r.status != 429 || r.json(t)["type"] != "urn:kista:problem:catalogue-full" || r.header.Get("Retry-After") != "" || r.json(t)["detail"] == nil {
		t.Fatalf("a full catalogue: %d %v %s", r.status, r.header, r.body)
	}
}
