package config

import "time"

// Info bounds what a channel's index serves (spec 0050): the size a writer gives an info before it
// cuts documents, and the signed roots a replica keeps. The sizes of the files themselves (4 MiB a
// root, a part and an info) are the format's, the same for every reader and writer, and no setting.
type Info struct {
	// MaxSize is the size a writer fills an info to before it leaves documents out, oldest first
	// (default 1 MiB, 64 KiB..4 MiB: the format's size at most). Nothing reads it yet: an info
	// lists no document until the model of spec 0053 serves them.
	MaxSize ByteSize `yaml:"max_size"`
	// RootAge is how old a replica lets its signed copy of a root get before it signs it again, so
	// issued_at shows a live source (default 24h, 1m..720h).
	RootAge time.Duration `yaml:"root_age"`
	// RootCache is the memory a replica gives the signed roots it keeps, one per view; the least
	// used go first (default 64 MiB, 4 MiB..4 GiB: one root at least).
	RootCache ByteSize `yaml:"root_cache"`
	// IndexCache is the memory a replica gives the parts and infos it computed, by channel; the
	// least recently used channels' go first, and are computed again when asked for (default 256
	// MiB, 16 MiB..64 GiB). A channel's index larger than it is still kept while it is the last used.
	IndexCache ByteSize `yaml:"index_cache"`
}

// The info block's defaults.
const (
	DefaultInfoMaxSize    = ByteSize(1 << 20)
	DefaultInfoRootAge    = 24 * time.Hour
	DefaultInfoRootCache  = ByteSize(64 << 20)
	DefaultInfoIndexCache = ByteSize(256 << 20)
)

// The info block's ranges. An info is at most the format's 4 MiB, and a root too, so the cache
// holds one at least.
const (
	minInfoMaxSize    = ByteSize(64 << 10)
	maxInfoFile       = ByteSize(4 << 20) // info.MaxSize, the format's (a test ties the two)
	minInfoRootAge    = time.Minute
	maxInfoRootAge    = 720 * time.Hour
	maxInfoRootCache  = ByteSize(4 << 30)
	minInfoIndexCache = ByteSize(16 << 20)
	maxInfoIndexCache = ByteSize(64 << 30)
)

// InfoSettings returns info: with its defaults.
func (c Config) InfoSettings() Info {
	i := c.Info
	if i.MaxSize == 0 {
		i.MaxSize = DefaultInfoMaxSize
	}
	if i.RootAge == 0 {
		i.RootAge = DefaultInfoRootAge
	}
	if i.RootCache == 0 {
		i.RootCache = DefaultInfoRootCache
	}
	if i.IndexCache == 0 {
		i.IndexCache = DefaultInfoIndexCache
	}
	return i
}

func validateInfo(bad func(string, ...any), c Config) {
	i := c.Info
	if n := i.MaxSize; n != 0 && (n < minInfoMaxSize || n > maxInfoFile) {
		bad("info.max_size must be 0 (1 MiB) or within 64 KiB..4 MiB")
	}
	if d := i.RootAge; d != 0 && (d < minInfoRootAge || d > maxInfoRootAge) {
		bad("info.root_age must be 0 (24h) or within 1m..720h")
	}
	if n := i.RootCache; n != 0 && (n < maxInfoFile || n > maxInfoRootCache) {
		bad("info.root_cache must be 0 (64 MiB) or within 4 MiB..4 GiB")
	}
	if n := i.IndexCache; n != 0 && (n < minInfoIndexCache || n > maxInfoIndexCache) {
		bad("info.index_cache must be 0 (256 MiB) or within 16 MiB..64 GiB")
	}
}
