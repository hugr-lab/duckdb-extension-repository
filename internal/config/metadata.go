package config

// Metadata bounds a catalogue entry's metadata (spec 0050, replacing spec 0036's constants): the
// summary, the licence text, the links and the icon. The bounds hold for an administrator's and a
// publisher's write.
type Metadata struct {
	// SummaryMax is a summary's length in code points, after NFC (default 160, 1..1000).
	SummaryMax int `yaml:"summary_max"`
	// IconMaxSize is the largest icon (default 256 KiB, 1 KiB..4 MiB).
	IconMaxSize ByteSize `yaml:"icon_max_size"`
	// IconMinSide and IconMaxSide bound an icon's side in pixels (defaults 64 and 512, 16..1024,
	// the least at most the largest).
	IconMinSide int `yaml:"icon_min_side"`
	IconMaxSide int `yaml:"icon_max_side"`
	// LicenseMax is the licence text's length in code points, after NFC (default 100, 1..1000).
	LicenseMax int `yaml:"license_max"`
	// URLMax is the length of docs, homepage and repository in bytes (default 400, 16..2000).
	URLMax int `yaml:"url_max"`
}

// The metadata block's defaults.
const (
	DefaultSummaryMax  = 160
	DefaultIconMaxSize = ByteSize(256 << 10)
	DefaultIconMinSide = 64
	DefaultIconMaxSide = 512
	DefaultLicenseMax  = 100
	DefaultURLMax      = 400
)

// The metadata block's ranges: what the entry_meta columns and an icon's decode are sized for.
const (
	maxMetaText    = 1000
	minMetaURL     = 16
	maxMetaURL     = 2000
	minIconMaxSize = ByteSize(1 << 10)
	maxIconMaxSize = ByteSize(4 << 20)
	minIconSide    = 16
	maxIconSide    = 1024
)

// MetadataSettings returns metadata: with its defaults.
func (c Config) MetadataSettings() Metadata {
	m := c.Metadata
	if m.SummaryMax == 0 {
		m.SummaryMax = DefaultSummaryMax
	}
	if m.IconMaxSize == 0 {
		m.IconMaxSize = DefaultIconMaxSize
	}
	if m.IconMinSide == 0 {
		m.IconMinSide = DefaultIconMinSide
	}
	if m.IconMaxSide == 0 {
		m.IconMaxSide = DefaultIconMaxSide
	}
	if m.LicenseMax == 0 {
		m.LicenseMax = DefaultLicenseMax
	}
	if m.URLMax == 0 {
		m.URLMax = DefaultURLMax
	}
	return m
}

func validateMetadata(bad func(string, ...any), c Config) {
	m := c.Metadata
	if n := m.SummaryMax; n != 0 && (n < 1 || n > maxMetaText) {
		bad("metadata.summary_max must be 0 (160) or within 1..1000")
	}
	if n := m.LicenseMax; n != 0 && (n < 1 || n > maxMetaText) {
		bad("metadata.license_max must be 0 (100) or within 1..1000")
	}
	if n := m.URLMax; n != 0 && (n < minMetaURL || n > maxMetaURL) {
		bad("metadata.url_max must be 0 (400) or within 16..2000")
	}
	if n := m.IconMaxSize; n != 0 && (n < minIconMaxSize || n > maxIconMaxSize) {
		bad("metadata.icon_max_size must be 0 (256 KiB) or within 1 KiB..4 MiB")
	}
	if n := m.IconMinSide; n != 0 && (n < minIconSide || n > maxIconSide) {
		bad("metadata.icon_min_side must be 0 (64) or within 16..1024")
	}
	if n := m.IconMaxSide; n != 0 && (n < minIconSide || n > maxIconSide) {
		bad("metadata.icon_max_side must be 0 (512) or within 16..1024")
	}
	if s := c.MetadataSettings(); s.IconMinSide > s.IconMaxSide {
		bad("metadata.icon_min_side (%d) must be at most metadata.icon_max_side (%d)", s.IconMinSide, s.IconMaxSide)
	}
}
