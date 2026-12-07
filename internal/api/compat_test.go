package api_test

import (
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0046 in the management API's records: an upstream says what its last run met of a source
// newer than this kista, as a member of its own, not as a text to match.
func TestOlderThanSourceRecords(t *testing.T) {
	m := newMgmt(t)
	const T = "/api/v1/tenants/acme"
	tom := m.toks["tenant admin"]
	tn, _ := m.st.GetTenant(ctx, "acme")
	// an upstream
	const U = T + "/upstreams"
	if r := m.call(t, "POST", U, tom, `{"name":"core","kind":"duckdb-core","channel":"staging","platforms":["linux_amd64"],"extensions":[{"name":"json"}]}`); r.status != 201 ||
		r.json(t)["older_than_source"] != nil {
		t.Fatalf("add an upstream: %d %s", r.status, r.body)
	}
	finish := func(result string) map[string]any {
		t.Helper()
		if err := m.st.InTx(ctx, "", func(tx *store.Tx) error {
			u, err := tx.GetUpstream(ctx, tn.ID, "core")
			if err != nil {
				return err
			}
			return tx.FinishUpstreamRun(ctx, u.ID, result, false, time.Now(), time.Time{})
		}); err != nil {
			t.Fatal(err)
		}
		return m.call(t, "GET", U+"/core", tom, "").json(t)
	}
	if rec := finish(`{"started":"2026-11-17T00:00:00Z","ended":"2026-11-17T00:00:01Z","counts":{"released":1}}`); rec["older_than_source"] != nil {
		t.Fatalf("a plain run: %v", rec["older_than_source"])
	}
	// the member is the run's own, as the run settled it: neither a count nor an error's text is
	// read for it here
	rec := finish(`{"started":"2026-11-17T00:00:00Z","ended":"2026-11-17T00:00:01Z","counts":{"revocations_unknown":2},"error":"an api newer than this kista reads"}`)
	if rec["older_than_source"] != nil {
		t.Fatalf("a count or an error's text read as the member: %v", rec["older_than_source"])
	}
	rec = finish(`{"started":"2026-11-17T00:00:00Z","ended":"2026-11-17T00:00:01Z","counts":{},"older_than_source":{"revocations_unknown":2}}`)
	if a, _ := rec["older_than_source"].(map[string]any); a["revocations_unknown"] != float64(2) || a["api"] != nil {
		t.Fatalf("revocations in an unknown state: %v", rec["older_than_source"])
	}
	rec = finish(`{"started":"2026-11-17T00:00:00Z","ended":"2026-11-17T00:00:01Z","counts":{},"error":"the run failed","older_than_source":{"api":true}}`)
	if a, _ := rec["older_than_source"].(map[string]any); a["api"] != true {
		t.Fatalf("a newer api: %v", rec["older_than_source"])
	}
}
