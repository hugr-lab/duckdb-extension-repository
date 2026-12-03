package config

import (
	"strings"
	"testing"
)

// Spec 0050: the metadata block's defaults and ranges.
func TestMetadataConfig(t *testing.T) {
	cfg, err := Load(write(t, base), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := Metadata{SummaryMax: 160, IconMaxSize: 256 << 10, IconMinSide: 64, IconMaxSide: 512, LicenseMax: 100, URLMax: 400}
	if m := cfg.MetadataSettings(); m != want {
		t.Fatalf("defaults: %+v", m)
	}
	for name, c := range map[string]struct{ file, want string }{
		"summary over the column":  {"metadata: { summary_max: 1001 }\n", "metadata.summary_max"},
		"summary negative":         {"metadata: { summary_max: -1 }\n", "metadata.summary_max"},
		"licence over the column":  {"metadata: { license_max: 1001 }\n", "metadata.license_max"},
		"url short":                {"metadata: { url_max: 15 }\n", "metadata.url_max"},
		"url over the column":      {"metadata: { url_max: 2001 }\n", "metadata.url_max"},
		"icon small":               {"metadata: { icon_max_size: 1023 }\n", "metadata.icon_max_size"},
		"icon large":               {"metadata: { icon_max_size: 5MiB }\n", "metadata.icon_max_size"},
		"side small":               {"metadata: { icon_min_side: 15 }\n", "metadata.icon_min_side"},
		"side large":               {"metadata: { icon_max_side: 1025 }\n", "metadata.icon_max_side"},
		"least side over largest":  {"metadata: { icon_min_side: 128, icon_max_side: 96 }\n", "metadata.icon_min_side (128)"},
		"least side over default":  {"metadata: { icon_min_side: 600 }\n", "metadata.icon_min_side (600)"},
		"largest side under least": {"metadata: { icon_max_side: 32 }\n", "metadata.icon_max_side (32)"},
		"an unknown key":           {"metadata: { summary: 200 }\n", "summary"},
	} {
		if _, err := Load(write(t, base+c.file), nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	cfg, err = Load(write(t, base+"metadata: { summary_max: 300, icon_max_size: 1MiB, icon_min_side: 32, icon_max_side: 1024, "+
		"license_max: 1, url_max: 2000 }\n"), nil)
	want = Metadata{SummaryMax: 300, IconMaxSize: 1 << 20, IconMinSide: 32, IconMaxSide: 1024, LicenseMax: 1, URLMax: 2000}
	if err != nil || cfg.MetadataSettings() != want {
		t.Fatalf("set: %+v %v", cfg.MetadataSettings(), err)
	}
	// file-only, as the catalogue's bounds
	if _, err := Load(write(t, base), []string{"KISTA_METADATA__SUMMARY_MAX=300"}); err == nil {
		t.Error("metadata from the environment")
	}
}
