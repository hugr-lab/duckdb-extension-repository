package release_test

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/symbols/symtest"
)

// built is an extension file whose binary exports the given entry points (an x86-64 ELF), so it
// passes spec 0008's checks for linux_amd64.
func built(t *testing.T, m extfile.Metadata, exports ...string) []byte {
	t.Helper()
	block, err := extfile.EncodeMetadata(m)
	if err != nil {
		t.Fatal(err)
	}
	b := append(symtest.ELF(exports...), extfile.MetadataPrefix...)
	b = append(b, block[:]...)
	return append(b, make([]byte, extfile.SignatureSize)...)
}

func publish(name, version, platform string) release.AddOptions {
	return release.AddOptions{Name: name, Publish: &release.Publication{Version: version, Platform: platform, Provenance: `{"run":"1"}`}}
}

func (en *env) addTo(t *testing.T, channel string, file []byte, o release.AddedOptions) (store.Release, bool, error) {
	t.Helper()
	return release.AddPlaced(ctx, en.rel, admin, "acme", channel, bytes.NewReader(file), o)
}

// Spec 0008's checks of a publication (spec 0053 phase 4d: into the catalogue only, the developer
// kit's route): the footer's version and platform as declared, the name's entry point alone, the
// ABI's entry; an administrator's upload is checked too.
func TestPublishChecks(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en)
		add := func(file []byte, o release.AddOptions) (store.Build, bool, error) {
			return p.pubs.AddToCatalogue(ctx, p.pub, "acme", bytes.NewReader(file), o)
		}
		good := built(t, cpp("1.0"), "tresor_duckdb_cpp_init")
		for name, tc := range map[string]struct {
			file []byte
			o    release.AddOptions
		}{
			"declared version":   {good, publish("tresor", "1.1", "linux_amd64")},
			"declared platform":  {good, publish("tresor", "1.0", "linux_arm64")},
			"another name":       {good, publish("acl", "1.0", "linux_amd64")},
			"two extensions":     {built(t, cpp("1.0"), "tresor_duckdb_cpp_init", "acl_init_c_api"), publish("tresor", "1.0", "linux_amd64")},
			"the C API v1 entry": {built(t, capi("1.0", "v1.2.0"), "tresor_duckdb_cpp_init"), publish("tresor", "1.0", "linux_amd64")},
			"not a binary":       {ext(t, 3000, 1, cpp("1.0")), publish("tresor", "1.0", "linux_amd64")},
		} {
			if _, _, err := add(tc.file, tc.o); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}
		// no metadata prefix
		noPrefix := bytes.Replace(good, extfile.MetadataPrefix, make([]byte, len(extfile.MetadataPrefix)), 1)
		if _, _, err := add(noPrefix, publish("tresor", "1.0", "linux_amd64")); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("no prefix: %v", err)
		}

		b, existed, err := add(good, publish("tresor", "1.0", "linux_amd64"))
		if err != nil || existed || b.Origin != store.OriginPublication || b.Provenance != `{"run":"1"}` || !b.Checked {
			t.Fatalf("publish: %+v %v %v", b, existed, err)
		}
		if again, existed, err := add(good, publish("tresor", "1.0", "linux_amd64")); err != nil || !existed || again.ID != b.ID {
			t.Fatalf("publish again: %v %v", existed, err)
		}
		c, err := built(t, capi("2.0", "v2.0.0"), "tresor_init_c_api_v2"), error(nil)
		if _, _, err = add(c, publish("tresor", "2.0", "linux_amd64")); err != nil {
			t.Fatalf("the C API v2 entry: %v", err)
		}
		// C API v1 (accepted by v2.0.0's v1.5.6 maximum) and C_STRUCT_UNSTABLE
		if _, _, err = add(built(t, capi("2.0", "v1.2.0"), "tresor_init_c_api"), publish("tresor", "2.0", "linux_amd64")); err != nil {
			t.Fatalf("the C API v1 entry: %v", err)
		}
		unstable := extfile.Metadata{Platform: "linux_amd64", DuckDBVersion: "v2.0.0", ExtensionVersion: "3.0", ABI: extfile.ABICStructUnstable}
		if _, _, err = add(built(t, unstable, "acl_init_c_api_v2"), publish("acl", "3.0", "linux_amd64")); err != nil {
			t.Fatalf("C_STRUCT_UNSTABLE: %v", err)
		}
		if _, _, err := add(built(t, cpp("1.0"), "tresor_init_c_api"), publish("tresor", "1.0", "linux_amd64")); err == nil ||
			!strings.Contains(err.Error(), "tresor_init_c_api") {
			t.Fatalf("the wrong ABI's entry: %v", err)
		}
		// an administrator's upload is checked too
		if _, _, err := en.rel.AddToCatalogue(ctx, admin, "acme", bytes.NewReader(ext(t, 3000, 3, cpp("3.0"))), release.AddOptions{Name: "tresor"}); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("an unchecked upload: %v", err)
		}
	})
}

// staging is a second signed channel serving v2.0.0, with a key.
func (en *env) staging(t *testing.T) {
	t.Helper()
	must(t, func() error {
		_, err := en.ten.CreateChannel(ctx, admin, "acme", "staging", store.ChannelSigned, "")
		return err
	})
	must(t, func() error {
		_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "staging", []string{"v2.0.0"}, nil)
		return err
	})
	en.addKey(t, "staging", "s.pem", true)
}

func TestBlock(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.staging(t)
		file := built(t, cpp("1.0"), "tresor_duckdb_cpp_init")
		f, err := extfile.Open(bytes.NewReader(file), int64(len(file)), 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		hash := f.Hash.String()
		for _, ch := range []string{"prod", "staging"} {
			if _, _, err := en.addTo(t, ch, file, release.AddedOptions{Name: "tresor"}); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := en.rel.Block(ctx, admin, "acme", "nothex", "x"); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a bad hash: %v", err)
		}
		b, existed, err := en.rel.Block(ctx, admin, "acme", hash, "CVE-1")
		if err != nil || existed || b.Reason != "CVE-1" {
			t.Fatalf("block: %+v %v %v", b, existed, err)
		}
		for _, ch := range []string{"prod", "staging"} {
			rs, err := en.rel.List(ctx, admin, "acme", ch, "tresor")
			if err != nil || len(rs) != 1 || rs[0].State != store.ReleaseYanked {
				t.Fatalf("%s after the block: %+v %v", ch, rs, err)
			}
		}
		// blocked: not published or placed again, anywhere in the tenant
		en.addKey(t, "empty", "e.pem", true)
		if _, _, err := en.rel.AddToCatalogue(ctx, admin, "acme", bytes.NewReader(file), release.AddOptions{Name: "tresor"}); !errors.Is(err, release.ErrBlocked) {
			t.Fatalf("a blocked body uploaded: %v", err)
		}
		must(t, func() error {
			_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "empty", []string{"v2.0.0"}, nil)
			return err
		})
		if _, _, err := en.rel.Place(ctx, admin, "acme", "empty", "tresor", release.PlaceOptions{Source: "tenant", Version: "1.0"}); !errors.Is(err, release.ErrBlocked) {
			t.Fatalf("a blocked body placed: %v", err)
		}
		if _, existed, _ := en.rel.Block(ctx, admin, "acme", hash, "again"); !existed {
			t.Fatal("blocking twice: not reported as existing")
		}
		if bs, err := en.rel.ListBlocks(ctx, admin, "acme"); err != nil || len(bs) != 1 {
			t.Fatalf("blocks: %v %v", bs, err)
		}
		if err := en.rel.Unblock(ctx, admin, "acme", hash); err != nil {
			t.Fatal(err)
		}
		if err := en.rel.Unblock(ctx, admin, "acme", hash); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("unblock twice: %v", err)
		}
		// a pre-emptive block of a body nobody holds
		if _, _, err := en.rel.Block(ctx, admin, "acme", "00"+hash[2:], "ahead"); err != nil {
			t.Fatal(err)
		}
	})
}

// A block and publications racing: whatever the order, the body is not left served.
func TestBlockRace(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.staging(t)
		for i := range 4 {
			ver := []string{"1.0", "1.1", "1.2", "1.3"}[i]
			file := built(t, cpp(ver), "tresor_duckdb_cpp_init")
			f, _ := extfile.Open(bytes.NewReader(file), int64(len(file)), 1<<30)
			var wg sync.WaitGroup
			wg.Add(3)
			errs := make(chan error, 3)
			go func() {
				defer wg.Done()
				_, _, err := en.addTo(t, "prod", file, release.AddedOptions{Name: "tresor"})
				errs <- err
			}()
			go func() {
				defer wg.Done()
				_, _, err := en.addTo(t, "staging", file, release.AddedOptions{Name: "tresor"})
				errs <- err
			}()
			go func() {
				defer wg.Done()
				_, _, err := en.rel.Block(ctx, admin, "acme", f.Hash.String(), "race")
				errs <- err
			}()
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil && !errors.Is(err, release.ErrBlocked) {
					t.Fatalf("an error other than blocked: %v", err)
				}
			}
			for _, ch := range []string{"prod", "staging"} {
				rs, err := en.rel.List(ctx, admin, "acme", ch, "tresor")
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range rs {
					if r.PackageVersion == ver && r.State != store.ReleaseYanked {
						t.Fatalf("%s %s is %s after a block", ch, ver, r.State)
					}
				}
			}
		}
	})
}

// Spec 0052: the channel's rule alone holds a name. With every call allowed (the authorizer's reach
// of httpfs is authz's TestCovers and the API's TestPublication), a publication under httpfs lands in
// the catalogue (spec 0053 phase 4d: the one publication), and placing it where the name has no rule
// writes the rule naming its publisher; with a rule for another source a placement is refused,
// whatever the grant (a name a lazy mirror lists: upstream's TestListedNameAndPublication).
func TestPublishAnyName(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		p := newPlacing(t, en) // p.pubs allows every call: publishers holding a wide publish and promote
		second := store.Publisher{TenantID: p.ci.TenantID, Name: "second"}
		must(t, func() error {
			return en.st.InTx(ctx, "", func(tx *store.Tx) error { return tx.InsertPublisher(ctx, &second) })
		})
		pub := func(a authz.Actor, channel, version string) error {
			if _, _, err := p.pubs.AddToCatalogue(ctx, a, "acme", bytes.NewReader(built(t, cpp(version), "httpfs_duckdb_cpp_init")),
				publish("httpfs", version, "linux_amd64")); err != nil {
				return err
			}
			label := "publisher:" + strings.TrimPrefix(a.ID, "acme/")
			_, _, err := p.pubs.Place(ctx, a, "acme", channel, "httpfs", release.PlaceOptions{Source: label, Version: version})
			return err
		}
		rule := func(channel string) string {
			t.Helper()
			v, err := en.rel.Source(ctx, admin, "acme", channel, "httpfs")
			if err != nil {
				t.Fatal(err)
			}
			return v.Source + "/" + v.Mode
		}
		if err := pub(p.pub, "prod", "1.0"); err != nil {
			t.Fatalf("a wide-grant publication under httpfs, placed: %v", err)
		}
		if got := rule("prod"); got != "publisher:ci/manual" {
			t.Fatalf("the rule the placement wrote: %q", got)
		}
		// another source under the name: refused by the channel's rule, whatever the grant
		if err := pub(authzOf(second), "prod", "1.1"); !errors.Is(err, release.ErrOtherSource) || !strings.Contains(err.Error(), "publisher:ci") {
			t.Fatalf("a second publisher under the name: %v", err)
		}
		if _, _, err := en.addTo(t, "prod", built(t, cpp("1.2"), "httpfs_duckdb_cpp_init"), release.AddedOptions{Name: "httpfs"}); !errors.Is(err, release.ErrOtherSource) {
			t.Fatalf("an administrator's upload placed under the name: %v", err)
		}
		if rs, _ := en.rel.List(ctx, admin, "acme", "prod", "httpfs"); len(rs) != 1 || rs[0].PackageVersion != "1.0" {
			t.Fatalf("released: %+v", rs)
		}
		// its own next version is placed
		if err := pub(p.pub, "prod", "2.0"); err != nil {
			t.Fatalf("the rule's source, its next version: %v", err)
		}
	})
}
