package bootstrap

import (
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Each field of an upstream that exists is compared with the section's (spec 0024); spec 0053 phase
// 5b-6 (P27, the coordinator's review): it is reused only when its spec is the section's, so more keys,
// platforms or allowlist entries than the section lists differ too. The channels following it are the
// administrators' (spec 0053 phase 4d: the section's channel is its follow, made with it).
func TestUpstreamDiff(t *testing.T) {
	want := config.BootstrapUpstream{Name: "v", Kind: store.UpstreamRepo, Prefix: "https://up.example/x", Keys: []string{"k1"},
		Channel: "prod", Mode: store.ModeMirror, Visibility: store.Private, Credential: "c", Platforms: []string{"linux_amd64"},
		Extensions: []config.BootstrapUpstreamEntry{{Name: "acl", Versions: []string{"1.0.0"}}}}
	cur := func() store.Upstream {
		return store.Upstream{Kind: store.UpstreamRepo, Prefix: "https://up.example/x", Mode: store.ModeMirror, FetchMode: store.FetchEager,
			Visibility: store.Private, Credential: "c", Keys: []string{"k1"}, Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "acl", Versions: []string{"1.0.0"}}}}
	}
	if d := upstreamDiff(cur(), want); d != "" {
		t.Fatalf("the same: %q", d)
	}
	for name, c := range map[string]struct {
		change func(*store.Upstream)
		want   string
	}{
		"kind":           {func(u *store.Upstream) { u.Kind = store.UpstreamCore }, "kind"},
		"prefix":         {func(u *store.Upstream) { u.Prefix += "/y" }, "prefix"},
		"mode":           {func(u *store.Upstream) { u.Mode = store.ModePullThrough }, "mode"},
		"fetch":          {func(u *store.Upstream) { u.FetchMode = store.FetchLazy }, "fetch"},
		"eager":          {func(u *store.Upstream) { u.Entries[0].Eager = true }, "allowlist entry acl"},
		"visibility":     {func(u *store.Upstream) { u.Visibility = store.Public }, "visibility"},
		"credential":     {func(u *store.Upstream) { u.Credential = "" }, "credential"},
		"a key":          {func(u *store.Upstream) { u.Keys = []string{"k2"} }, "keys"},
		"a platform":     {func(u *store.Upstream) { u.Platforms = []string{"osx_arm64"} }, "platforms"},
		"an entry":       {func(u *store.Upstream) { u.Entries = []store.UpstreamEntry{{Name: "more"}} }, "allowlist (acl"},
		"more keys":      {func(u *store.Upstream) { u.Keys = append(u.Keys, "k2") }, "keys"},
		"more platforms": {func(u *store.Upstream) { u.Platforms = append(u.Platforms, "osx_arm64") }, "platforms"},
		"more entries":   {func(u *store.Upstream) { u.Entries = append(u.Entries, store.UpstreamEntry{Name: "more"}) }, "allowlist"},
		"versions":       {func(u *store.Upstream) { u.Entries[0].Versions = nil }, "allowlist entry acl"},
	} {
		u := cur()
		c.change(&u)
		if d := upstreamDiff(u, want); !strings.HasPrefix(d, c.want) {
			t.Errorf("%s: %q", name, d)
		}
	}
}

// The fields a changed section names are compared over both sections' members: one the section no
// longer has (spec 0053 phase 5b-4: a section that dropped client_key) is a change too.
func TestChangedFields(t *testing.T) {
	for _, c := range []struct{ old, cur, want string }{
		{`{"tenant":{"name":"acme"},"client_key":"file:c.pem"}`, `{"tenant":{"name":"acme"}}`, "client_key"},
		{`{"tenant":{"name":"acme"}}`, `{"tenant":{"name":"acme"},"grants":[]}`, "grants"},
		{`{"tenant":{"name":"acme"}}`, `{"tenant":{"name":"beta"}}`, "tenant"},
		{`{"tenant":{"name":"acme"}}`, `{"tenant":{"name":"acme"}}`, "key versions only"},
	} {
		if got := changedFields(c.old, c.cur); got != c.want {
			t.Errorf("%s -> %s: %q, want %q", c.old, c.cur, got, c.want)
		}
	}
}
