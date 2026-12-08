package config

import "github.com/hugr-lab/duckdb-extension-repository/internal/release"

// Catalogue is what the catalogue keeps of one source (spec 0033; spec 0053 phase 5a: the trim's
// settings).
type Catalogue struct {
	// KeepLanded is how many versions of a name from a publisher or the tenant the catalogue keeps
	// landed (placed nowhere), the newest; default 3 (release.DefaultKeepLanded). A mirror's landed
	// builds follow its cells.
	KeepLanded int `yaml:"keep_landed"`
	// MaxBytes bounds the bodies of a source's builds placed nowhere: an intake beyond it is refused
	// until some are placed or purged; default 100 GiB.
	MaxBytes ByteSize `yaml:"max_bytes"`
}

// Catalogue defaults.
const (
	DefaultCatalogueKeepLanded = release.DefaultKeepLanded
	DefaultCatalogueBytes      = ByteSize(100 << 30)
)

// CatalogueSettings returns catalogue: with its defaults.
func (c Config) CatalogueSettings() Catalogue {
	g := c.Catalogue
	if g.KeepLanded == 0 {
		g.KeepLanded = DefaultCatalogueKeepLanded
	}
	if g.MaxBytes == 0 {
		g.MaxBytes = DefaultCatalogueBytes
	}
	return g
}

func validateCatalogue(bad func(string, ...any), c Config) {
	if n := c.Catalogue.KeepLanded; n != 0 && (n < 1 || n > 1000) {
		bad("catalogue.keep_landed must be 0 (%d) or within 1..1000", DefaultCatalogueKeepLanded)
	}
	if n := c.Catalogue.MaxBytes; n != 0 && (n < 1<<30 || n > 1<<50) {
		bad("catalogue.max_bytes must be 0 (100 GiB) or within 1 GiB..1 PiB")
	}
}
