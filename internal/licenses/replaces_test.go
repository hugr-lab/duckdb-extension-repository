package licenses

import (
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0012's replacement rules with spec 0021's condition, within a server row's entry (spec 0053
// phase 5b-3: only the entry's upstream writes it, by its relay or a bundle; a tenant's import is a
// row of its own): a later or longer licence replaces the stored one, and anything replaces one past
// its grace or whose key counts nowhere.
func TestReplaces(t *testing.T) {
	const now = 1000
	stored := store.License{Source: store.LicenseUpstream, UpstreamID: "u", Key: "A", IssuedAt: 100, ExpiresAt: 2000, GraceUntil: 3000}
	brought := func(key string, iat, exp int64) store.License {
		return store.License{Source: store.LicenseUpstream, UpstreamID: "u", Key: key, IssuedAt: iat, ExpiresAt: exp}
	}
	for _, c := range []struct {
		name     string
		old, l   store.License
		replaces bool
	}{
		{"later iat", stored, brought("A", 200, 1500), true},
		{"a new key, later iat", stored, brought("B", 200, 1500), true},
		{"older, shorter", stored, brought("A", 50, 1500), false},
		{"the same iat, longer", stored, brought("A", 100, 2500), true},
		{"the same iat and end", stored, brought("A", 100, 2000), false},
		{"past its grace", store.License{Source: store.LicenseUpstream, Key: "A", GraceUntil: now}, brought("B", 50, 1500), true},
	} {
		if got := replaces(c.old, c.l, now, false); got != c.replaces {
			t.Errorf("%s: %v, want %v", c.name, got, c.replaces)
		}
	}
	// a stored licence whose key counts nowhere holds the name for nobody
	if !replaces(stored, brought("B", 50, 1500), now, true) {
		t.Error("a dead key's licence is not replaced")
	}
}
