package release_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// pastClock is a store clock half a day back: a test moves it forward by hours, and a blob commit's
// claim, which lasts until a deadline on the real clock, stays live.
func pastClock() time.Time { return time.Now().UTC().Add(-12 * time.Hour).Truncate(time.Second) }

// toCatalogue publishes a version of tresor into the catalogue only, with the tenant's key.
func (p placing) toCatalogue(t *testing.T, m extfile.Metadata) store.Build {
	t.Helper()
	b, _, err := p.pubs.AddToCatalogue(ctx, p.pub, "acme", bytes.NewReader(built(t, m, "tresor_duckdb_cpp_init")),
		publish("tresor", m.ExtensionVersion, m.Platform))
	if err != nil {
		t.Fatalf("publish %s into the catalogue: %v", m.ExtensionVersion, err)
	}
	return b
}

// Spec 0033 phase A2, spec 0053 (the one delay; phase 4d: a source's hold goes): an auto rule places
// a key's entry; the channel's delay is what automatic placements wait for (the pass wakes when
// it ends), an older version whose delay ends later does not overtake a newer one, and a placement by
// hand does not wait for it.
func TestPlaceHolds(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		clock := pastClock()
		en.st.Now = func() time.Time { return clock }
		p := newPlacing(t, en)
		p.toCatalogue(t, cpp("1.0"))
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "tresor", "tenant:acme", "auto"); err != nil {
			t.Fatal(err)
		}
		p.pass(t, false)
		if got := p.prod(t); got != "1.0@v2.0.0:active" {
			t.Fatalf("a held entry under an auto rule: %q", got)
		}
		// the channel's delay: an automatic placement waits for it
		if _, err := p.rel.SetChannelHold(ctx, admin, "acme", "prod", 3*time.Hour); err != nil {
			t.Fatal(err)
		}
		if d, err := p.rel.ChannelHold(ctx, admin, "acme", "prod"); err != nil || d != 3*time.Hour {
			t.Fatalf("the channel's hold: %s %v", d, err)
		}
		p.toCatalogue(t, cpp("1.2"))
		clock = clock.Add(time.Hour)
		p.toCatalogue(t, cpp("1.1")) // an older version, arrived later: its delay ends later
		p.pass(t, false)
		if got := p.prod(t); got != "1.0@v2.0.0:active" {
			t.Fatalf("placed within the channel's delay: %q", got)
		}
		clock = clock.Add(2*time.Hour + time.Minute)
		p.pass(t, false) // due: the delay it waited for ended
		if got := p.prod(t); got != "1.0@v2.0.0:active 1.2@v2.0.0:active" {
			t.Fatalf("after the channel's delay: %q", got)
		}
		clock = clock.Add(2 * time.Hour)
		p.pass(t, true)
		if got := p.prod(t); got != "1.0@v2.0.0:active 1.2@v2.0.0:active" {
			t.Fatalf("an older version whose delay ended later: %q", got)
		}
		if _, err := p.rel.SetChannelHold(ctx, admin, "acme", "mirror", time.Hour); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a passthrough channel's hold: %v", err)
		}
		// a placement by hand, within the channel's delay
		p.toCatalogue(t, cpp("1.3"))
		if rs, _, err := p.rel.Place(ctx, admin, "acme", "prod", "tresor", release.PlaceOptions{Source: "tenant:acme", Version: "1.3"}); err != nil || len(rs) != 1 {
			t.Fatalf("placed by hand within the channel's delay: %+v %v", rs, err)
		}
	})
}

// hookReader runs once before its first read: a change made while an upload is in flight.
type hookReader struct {
	r    io.Reader
	once func()
}

func (h *hookReader) Read(b []byte) (int, error) {
	if f := h.once; f != nil {
		h.once = nil
		f()
	}
	return h.r.Read(b)
}

// key adds a publisher key to the tenant and returns its id.
func (p placing) key(t *testing.T, n int) string {
	t.Helper()
	k := store.PublisherKey{TenantID: p.tenantID, Type: "ssh-ed25519", PublicKey: fmt.Sprintf("ssh-ed25519 AAAA%d", n),
		Fingerprint: "SHA256:" + strings.Repeat(strconv.Itoa(n%10), 43)}
	must(t, func() error {
		return p.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertPublisherKey(ctx, &k) })
	})
	return k.ID
}

// removeTakingBack does what removing one of the tenant's keys with take_back_since does (spec 0053
// phase 5b-1), under the locks the tenant's administration takes, and returns what it took back.
func (p placing) removeTakingBack(t *testing.T, keyID string, since time.Time) []release.TakeBack {
	t.Helper()
	var taken []release.TakeBack
	tn, err := p.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	must(t, func() error {
		return p.st.InTenantTx(ctx, p.tenantID, []string{store.TenantUpstreamLock(p.tenantID), store.PublisherAuthLock(p.tenantID)}, func(tx *store.Tx) error {
			k, err := tx.DeletePublisherKey(ctx, p.tenantID, keyID)
			if err != nil {
				return err
			}
			taken, err = release.TakeBackKey(ctx, tx, admin, tn, keyID, k.Fingerprint, since)
			return err
		})
	})
	return taken
}

// Spec 0033 phase A2: an upload in flight when its key is removed, with take_back_since or without,
// lands nothing and reaches no channel (the build's transaction checks the key under the lock the
// removal takes; spec 0053 phase 5a-3: on the key's id).
func TestHeldIntakeRevoked(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		clock := pastClock()
		en.st.Now = func() time.Time { return clock }
		p := newPlacing(t, en)
		if _, err := p.rel.SetSource(ctx, admin, "acme", "prod", "tresor", "tenant:acme", "auto"); err != nil {
			t.Fatal(err)
		}
		entries := func() int {
			bs, err := p.st.SourceBuilds(ctx, p.tenantID, "duckdb_extension", p.own, "tresor")
			if err != nil {
				t.Fatal(err)
			}
			return len(bs)
		}
		// the key removed with take_back_since while the upload is in flight
		k2 := p.key(t, 2)
		o := publish("tresor", "1.0", "linux_amd64")
		o.Publish.KeyID = k2
		hr := &hookReader{r: bytes.NewReader(built(t, cpp("1.0"), "tresor_duckdb_cpp_init")), once: func() {
			if taken := p.removeTakingBack(t, k2, clock.Add(-time.Hour)); len(taken) != 0 {
				t.Errorf("taken back before the upload landed: %+v", taken)
			}
		}}
		if _, _, err := p.pubs.AddToCatalogue(ctx, p.pub, "acme", hr, o); !errors.Is(err, store.ErrSourceGone) {
			t.Fatalf("the catalogue, the key removed in flight: %v", err)
		}
		if n := entries(); n != 0 {
			t.Fatalf("entries after a removed key's upload: %d", n)
		}
		// the key removed without take_back_since in flight
		k3 := p.key(t, 3)
		o.Publish.KeyID = k3
		hr = &hookReader{r: bytes.NewReader(built(t, cpp("1.0"), "tresor_duckdb_cpp_init")), once: func() {
			must(t, func() error {
				return p.st.InTxLocks(ctx, []string{store.PublisherAuthLock(p.tenantID)}, func(tx *store.Tx) error {
					_, err := tx.DeletePublisherKey(ctx, p.tenantID, k3)
					return err
				})
			})
		}}
		if _, _, err := p.pubs.AddToCatalogue(ctx, p.pub, "acme", hr, o); !errors.Is(err, store.ErrSourceGone) {
			t.Fatalf("the catalogue, the key removed in flight: %v", err)
		}
		clock = clock.Add(25 * time.Hour)
		p.pass(t, true)
		if n, got := entries(), p.prod(t); n != 0 || got != "" {
			t.Fatalf("after a sweep: %d entries, prod %q", n, got)
		}
	})
}
