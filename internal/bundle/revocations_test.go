package bundle_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/bundle"
)

// Spec 0053 phase 5b-1 (the owner's: a remote's revocations are never read or applied): the
// manifest has no revocations member any more; a v2 manifest an earlier kista wrote with them, and
// a plan that accepts them, are read, those members ignored as unknown ones, whatever they hold.
func TestManifestRevocationsIgnored(t *testing.T) {
	f := newFixture(t)
	var m map[string]any
	if err := json.Unmarshal(f.manifest(t), &m); err != nil {
		t.Fatal(err)
	}
	m["format"] = bundle.ManifestFormatV2
	m["sources"].([]any)[1].(map[string]any)["revocations"] = []any{
		map[string]any{"name": "httpfs", "version": "../1", "platform": "x", "body_hash": "x", "state": "", "reason": strings.Repeat("r", 5000)},
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var got bundle.Manifest
	if err := bundle.Decode(data, &got); err != nil || got.Validate(t0) != nil || got.Format != bundle.ManifestFormatV2 || len(got.Sources) != 2 {
		t.Fatalf("a v2 manifest with revocations: %v %v %+v", err, got.Validate(t0), got)
	}
	if again, err := json.Marshal(got); err != nil || strings.Contains(string(again), "revocations") {
		t.Fatalf("the manifest keeps a revocations member: %s %v", again, err)
	}
	var plan bundle.Plan
	pdata := []byte(`{"format":"kista-bundle-plan/v1","created_at":"2026-12-01T00:00:00Z","tenant":"acme","bundle_keys":["sha256:` +
		strings.Repeat("1", 64) + `"],"sources":[],"accepts_revocations":true}`)
	if err := bundle.Decode(pdata, &plan); err != nil || plan.Validate() != nil {
		t.Fatalf("a plan accepting revocations: %v %v", err, plan.Validate())
	}
	if again, _ := json.Marshal(plan); strings.Contains(string(again), "revocations") {
		t.Fatalf("the plan keeps accepts_revocations: %s", again)
	}
}
