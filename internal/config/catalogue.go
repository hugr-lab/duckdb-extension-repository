package config

import "github.com/hugr-lab/duckdb-extension-repository/internal/release"

// Catalogue is what the catalogue keeps of one source (spec 0033; spec 0053 phase 5a: the trim's
// settings; phase 5b-1: the trim takes upstream sources only).
type Catalogue struct {
	// KeepLanded is how many versions of a name, platform and slot from an upstream the trim keeps
	// landed, the newest in the upstream's order, beside those its cells hold and a placing channel's
	// delay keeps; default 3 (release.DefaultKeepLanded). A tenant source's builds stay landed until
	// purged.
	KeepLanded int `yaml:"keep_landed"`
	// MaxBytes bounds a source's backlog, the bodies of its builds stored (landed, or not collected
	// yet; a purged build's tombstone counts nothing) and its entries' icons: an intake beyond it
	// first evicts the source's least recently used builds neither landed nor released, then is
	// refused until builds are purged; default 100 GiB.
	MaxBytes ByteSize `yaml:"max_bytes"`
	// PlacementWorkers is how many channels the placement pass looks at at once on a replica (spec
	// 0053 phase 5b-6, the coordinator's review: an upstream's arrival reaches every tenant's channel
	// that follows it); default 4 (release.DefaultPlacementWorkers). Each takes a database connection
	// or two from store.max_open_conns' pool.
	PlacementWorkers int `yaml:"placement_workers"`
}

// Catalogue defaults.
const (
	DefaultCatalogueKeepLanded = release.DefaultKeepLanded
	DefaultCatalogueBytes      = ByteSize(100 << 30)
	DefaultPlacementWorkers    = release.DefaultPlacementWorkers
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
	if g.PlacementWorkers == 0 {
		g.PlacementWorkers = DefaultPlacementWorkers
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
	if n := c.Catalogue.PlacementWorkers; n != 0 && (n < 1 || n > 256) {
		bad("catalogue.placement_workers must be 0 (%d) or within 1..256", DefaultPlacementWorkers)
	}
}
