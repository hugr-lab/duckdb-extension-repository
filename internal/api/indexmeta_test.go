package api_test

import (
	"bytes"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
)

// Spec 0050: the index answer of an extension carries the entry's effective metadata, as the name's
// part of the channel's index does: its summary, links and licence text, and its icon by the path
// the channel serves it at. Only beside rows: a private name answers an anonymous caller as an
// unknown one, without its metadata.
func TestIndexMeta(t *testing.T) {
	m := newMgmt(t)
	ta := m.toks["tenant admin"]
	const T = "/api/v1/tenants/acme"
	for name, private := range map[string]bool{"shown": false, "hidden": true} {
		if _, _, err := m.rel.Add(ctx, admin, "acme", "prod", bytes.NewReader(built(t, "1.0", name+"_duckdb_cpp_init")),
			release.AddOptions{Name: name, Private: private}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name, tok string) map[string]any {
		t.Helper()
		r := m.call(t, "GET", T+"/channels/prod/extensions/"+name, tok, "")
		if r.status != 200 {
			t.Fatalf("%s: %d %s", name, r.status, r.body)
		}
		return r.json(t)
	}
	if got := read("shown", ""); got["meta"] != nil || got["icon"] != nil {
		t.Fatalf("an entry without metadata: %v", got)
	}
	ic := pngIcon(t, 64)
	body := `{"summary":"Shown to all","docs":"https://docs.example/shown","homepage":"https://shown.example","repository":"https://github.com/acme/shown",` +
		`"license":"Apache-2.0",` + iconBody("", ic)[len(`{"summary":"",`):]
	for _, name := range []string{"shown", "hidden"} {
		if r := m.call(t, "PUT", T+"/catalogue/tenant/extensions/"+name+"/meta", ta, body); r.status != 200 {
			t.Fatalf("the metadata of %s: %d %s", name, r.status, r.body)
		}
	}
	got := read("shown", "")
	meta, _ := got["meta"].(map[string]any)
	icon, _ := got["icon"].(map[string]any)
	if len(meta) != 5 || meta["summary"] != "Shown to all" || meta["docs"] != "https://docs.example/shown" || meta["homepage"] != "https://shown.example" ||
		meta["repository"] != "https://github.com/acme/shown" || meta["license"] != "Apache-2.0" {
		t.Fatalf("meta: %v", got["meta"])
	}
	sum := info.Sum(ic)
	if len(icon) != 3 || icon["sha256"] != sum || icon["size"] != float64(len(ic)) || icon["href"] != info.ArtifactPath("shown", sum) {
		t.Fatalf("icon: %v", got["icon"])
	}
	// the channel serves the icon at that path
	if r := m.call(t, "GET", "/acme/prod/"+icon["href"].(string), "", ""); r.status != 200 || !bytes.Equal([]byte(r.body), ic) {
		t.Fatalf("the icon at its href: %d", r.status)
	}
	if got := read("hidden", ""); got["meta"] != nil || got["icon"] != nil || len(got["releases"].([]any)) != 0 {
		t.Fatalf("a private name, anonymous: %v", got)
	}
	if got := read("hidden", ta); got["meta"] == nil || got["icon"] == nil {
		t.Fatalf("a private name, to a caller who sees it: %v", got)
	}
	if got := read("nothing", ta); got["meta"] != nil {
		t.Fatalf("an unknown name: %v", got)
	}
}
