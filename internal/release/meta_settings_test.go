package release_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/icon"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0050: an entry's metadata is bounded by the metadata block's settings, not by constants: a
// write refused under the defaults passes under wider ones, and the reverse.
func TestEntryMetaSettings(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		metaEnv(t, en)
		rel := en.rel
		long, small := strings.Repeat("x", 161), newIcon(t, 32)
		write := func(w release.MetaWrite) error {
			_, err := rel.SetEntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl", w)
			return err
		}
		if err := write(release.MetaWrite{Summary: &long}); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "at most 160") {
			t.Fatalf("161 characters under the default: %v", err)
		}
		if err := write(release.MetaWrite{Icon: small}); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "64 to 512 pixels") {
			t.Fatalf("32 pixels under the default: %v", err)
		}
		rel.Meta = release.MetaLimits{SummaryMax: 1000, LicenseMax: 100, URLMax: 400,
			Icon: icon.Limits{MaxBytes: int64(len(small.Data)), MinSide: 16, MaxSide: 48}}
		longest := strings.Repeat("\U0001F30D", 1000) // the columns take the setting's largest value, beyond the BMP too
		if err := write(release.MetaWrite{Summary: &longest, Icon: small}); err != nil {
			t.Fatalf("under wider limits: %v", err)
		}
		v, err := rel.EntryMeta(ctx, admin, "acme", "", "tenant:acme", "acl")
		if err != nil || v.Summary != longest || v.IconWidth != 32 {
			t.Fatalf("read back: %d characters, %dx%d, %v", len([]rune(v.Summary)), v.IconWidth, v.IconHeight, err)
		}
		if err := write(release.MetaWrite{Icon: newIcon(t, 64)}); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("64 pixels over the largest side, or over the size: %v", err)
		}
		rel.Meta.Icon.MaxSide = 64
		if err := write(release.MetaWrite{Icon: newIcon(t, 64)}); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "the icon is at most") {
			t.Fatalf("over the size: %v", err)
		}
		// the zero limits take no metadata
		rel.Meta = release.MetaLimits{}
		if err := write(release.MetaWrite{Summary: str("x")}); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("zero limits: %v", err)
		}
	})
}
