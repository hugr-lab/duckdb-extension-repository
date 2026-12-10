package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Spec 0051 at the command line: a configuration that says nothing is single-tenant. migrate makes
// main on a fresh store (once), no other tenant is made, main is not deleted while it is the
// default, and no channel is named as a tenant; with serve.default_tenant the tenant is that one.
func TestAdminSingleTenant(t *testing.T) {
	dir := t.TempDir()
	write := func(name, serve string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("profile: dev\nstore: { kind: sqlite, sqlite: { path: "+filepath.Join(dir, "k.db")+" } }\n"+
			"tenants: { min_suspended: 0s }\n"+serve), 0o600)
		return p
	}
	single, acme := write("single.yaml", ""), write("acme.yaml", "serve: { default_tenant: acme }\n")
	run := func(cfg string, want int, args ...string) (string, string) {
		t.Helper()
		var out, errw bytes.Buffer
		if code := admin(append([]string{"-config", cfg}, args...), nil, &out, &errw); code != want {
			t.Fatalf("%v: exit %d, want %d\n%s", args, code, want, errw.String())
		}
		return out.String(), errw.String()
	}
	if out, errs := run(single, 0, "migrate"); out != "schema ok\n" || !strings.Contains(errs, "admin tenant create main") ||
		!strings.Contains(errs, "by system:bootstrap") {
		t.Fatalf("migrate on a fresh store: %q %q", out, errs)
	}
	if _, errs := run(single, 0, "migrate"); strings.Contains(errs, "tenant create") {
		t.Fatalf("migrate again: %q", errs)
	}
	if out, _ := run(single, 0, "tenant", "list"); !strings.Contains(out, "main") {
		t.Fatalf("tenant list: %q", out)
	}
	if _, errs := run(single, 1, "tenant", "create", "acme"); !strings.Contains(errs, "its one tenant is main (serve.default_tenant)") {
		t.Fatalf("a second tenant: %q", errs)
	}
	if _, errs := run(single, 1, "channel", "create", "main/main", "-kind", "signed"); !strings.Contains(errs, "the name is a tenant's") {
		t.Fatalf("a channel named as a tenant: %q", errs)
	}
	if _, errs := run(single, 1, "channel", "create", "main/assets", "-kind", "signed"); !strings.Contains(errs, "reserved") {
		t.Fatalf("a channel named as a root's word: %q", errs)
	}
	run(single, 0, "channel", "create", "main/prod", "-kind", "signed")
	run(single, 0, "tenant", "suspend", "main")
	if _, errs := run(single, 1, "tenant", "delete", "main", "-confirm", "main"); !strings.Contains(errs, "not deleted while it is the default") {
		t.Fatalf("the default tenant deleted: %q", errs)
	}
	// another default: its one tenant is acme (main, active, is for kista serve to refuse; kista
	// admin always runs)
	if _, errs := run(acme, 1, "tenant", "create", "beta"); !strings.Contains(errs, "its one tenant is acme") {
		t.Fatalf("a second tenant under acme: %q", errs)
	}
	if _, errs := run(acme, 0, "migrate"); strings.Contains(errs, "tenant create") {
		t.Fatalf("migrate on a store with tenants: %q", errs)
	}
}
