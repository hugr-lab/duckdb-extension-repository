package config

import (
	"strings"
	"testing"
)

// Spec 0053 phase 5a: the trim's settings. catalogue.keep_landed replaces the constant KeepLanded
// (default 3); catalogue.max_entries is gone, so a file naming it is refused as any unknown key.
func TestCatalogueSettings(t *testing.T) {
	cfg, err := Load(write(t, base), nil)
	if err != nil {
		t.Fatal(err)
	}
	if g := cfg.CatalogueSettings(); g.KeepLanded != 3 || g.MaxBytes != 100<<30 {
		t.Fatalf("defaults: %+v", g)
	}
	cfg, err = Load(write(t, base+"catalogue: { keep_landed: 10, max_bytes: 2GiB }\n"), nil)
	if err != nil || cfg.CatalogueSettings().KeepLanded != 10 || cfg.CatalogueSettings().MaxBytes != 2<<30 {
		t.Fatalf("set: %+v %v", cfg.Catalogue, err)
	}
	for name, c := range map[string]struct{ file, want string }{
		"keep none":     {"catalogue: { keep_landed: -1 }\n", "catalogue.keep_landed must be 0 (3) or within 1..1000"},
		"keep too many": {"catalogue: { keep_landed: 1001 }\n", "catalogue.keep_landed"},
		"few bytes":     {"catalogue: { max_bytes: 1MiB }\n", "catalogue.max_bytes"},
		"max_entries":   {"catalogue: { max_entries: 100 }\n", "max_entries"},
	} {
		if _, err := Load(write(t, base+c.file), nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Load(write(t, base), []string{"KISTA_CATALOGUE__KEEP_LANDED=5"}); err == nil {
		t.Error("catalogue from the environment")
	}
}

// Spec 0053 phase 5b-1: publishers.tenant_keys is on unless the file sets it off; file-only.
func TestPublishersSettings(t *testing.T) {
	cfg, err := Load(write(t, base), nil)
	if err != nil || !cfg.Publishers.TenantKeysOn() {
		t.Fatalf("the default: %+v %v", cfg.Publishers, err)
	}
	cfg, err = Load(write(t, base+"publishers: { tenant_keys: false }\n"), nil)
	if err != nil || cfg.Publishers.TenantKeysOn() {
		t.Fatalf("off: %+v %v", cfg.Publishers, err)
	}
	if _, err := Load(write(t, base), []string{"KISTA_PUBLISHERS__TENANT_KEYS=false"}); err == nil {
		t.Error("publishers from the environment")
	}
}
