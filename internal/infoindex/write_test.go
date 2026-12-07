package infoindex

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

var body = strings.Repeat("b", 64)

func hashOf(i int) string { return fmt.Sprintf("%064x", i) }

// Spec 0050, the writer's cut of a part: builds are left out when the part does not fit the
// format's size, those of the oldest versions first; revoked rows never: a part they do not fit in
// is refused.
func TestWritePartCut(t *testing.T) {
	p := info.Part{Name: "acl", Revoked: []info.Revoked{{Version: "0.1", Platform: "linux_amd64", BodyHash: body, State: "yanked"}},
		Meta: &info.Meta{Summary: "Access control"}}
	const n = 30000
	for i := range n {
		p.Builds = append(p.Builds, info.Build{Version: fmt.Sprintf("1.%d", i), Platform: "linux_amd64", BodyHash: hashOf(i), Info: hashOf(i),
			Href: fmt.Sprintf("acl/1.%d/v2.0.0/linux_amd64/acl.info.json", i)})
	}
	slices.Reverse(p.Builds)
	data, cut, err := writePart(p)
	if err != nil || cut == 0 || cut >= n || len(data) > info.MaxSize || len(data) < info.MaxSize-1000 {
		t.Fatalf("a part over the format's size: %d left out, %d bytes, %v", cut, len(data), err)
	}
	got, err := info.DecodePart(data, info.RootName{Name: "acl", SHA256: info.Sum(data)})
	if err != nil || got.Skipped.Total() != 0 || len(got.Revoked) != 1 || got.Meta == nil || len(got.Builds) != n-cut ||
		got.Builds[0].Version != fmt.Sprintf("1.%d", cut) || got.Builds[len(got.Builds)-1].Version != fmt.Sprintf("1.%d", n-1) {
		t.Fatalf("what a cut keeps: %v, %d builds from %s", err, len(got.Builds), got.Builds[0].Version)
	}
	// a part that fits is written whole, in the order of its versions
	p.Builds = p.Builds[:100]
	if data, cut, err = writePart(p); err != nil || cut != 0 || len(data) == 0 {
		t.Fatalf("a part that fits: %d %v", cut, err)
	}
	// revoked rows over the format's size: refused, with or without builds
	for range 5 {
		p.Revoked = append(p.Revoked, info.Revoked{Version: "0.2", Platform: "linux_amd64", BodyHash: body, State: "withdrawn", Reason: strings.Repeat("r", 1<<20)})
	}
	if _, _, err := writePart(p); !errors.Is(err, info.ErrSize) {
		t.Fatalf("revoked rows that do not fit: %v", err)
	}
	p.Builds = nil
	if _, _, err := writePart(p); !errors.Is(err, info.ErrSize) {
		t.Fatalf("revoked rows that do not fit, without builds: %v", err)
	}
}

// Spec 0050: a name's parts and infos from a snapshot. A part's builds are those the channel serves
// at a path in the view, each with the info that names it; the effective metadata is the entry's
// own; a view's root names the parts, and no issuer.
func TestCompute(t *testing.T) {
	c := store.Channel{ID: "c", TenantID: "t", Kind: store.ChannelSigned, ServingKeyID: "k", PackageType: "duckdb_extension"}
	at := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	rel := func(id, version, state, visibility string, seq int64, hash string) store.Candidate {
		return store.Candidate{Release: store.Release{ID: id, Name: "acl", PackageVersion: version, Platform: "linux_amd64", State: state,
			Visibility: visibility, Seq: seq, CreatedAt: at}, ABI: store.ABICPP, DuckDBVersion: "v2.0.0", BodyHash: strings.Repeat(hash, 64)}
	}
	snap := release.NewSnapshot(c, []store.Candidate{
		rel("r1", "1.0", store.ReleaseDeprecated, store.Public, 1, "1"),
		rel("r2", "1.1", store.ReleaseActive, store.Public, 2, "2"),
		rel("r3", "1.2", store.ReleaseActive, store.Private, 3, "3"),
	}, map[string][]store.CAPI{"v2.0.0": nil, "v2.0.1": nil}, nil)
	snap.Revoked = []store.Candidate{rel("r0", "0.9", store.ReleaseYanked, store.Private, 0, "0")}
	in := &input{source: "tenant", meta: store.EntryMeta{Summary: "Access control", License: "Apache-2.0", IconSHA256: strings.Repeat("c", 64), IconBytes: 99}}
	revoked := []info.Revoked{{Version: "0.9", Platform: "linux_amd64", BodyHash: strings.Repeat("0", 64), State: "yanked"}}
	n, refused := compute(snap, "acl", in, revoked, nil, slog.New(slog.DiscardHandler))
	if len(refused) != 0 {
		t.Fatalf("refused: %+v", refused)
	}
	read := func(f *File) info.Part {
		t.Helper()
		p, err := info.DecodePart(f.Data, info.RootName{Name: "acl", SHA256: f.Sum})
		if err != nil || p.Skipped.Total() != 0 {
			t.Fatalf("a part does not read: %v %+v", err, p.Skipped)
		}
		return p
	}
	versions := func(p info.Part) (out []string) {
		for _, b := range p.Builds {
			out = append(out, b.Version)
		}
		return out
	}
	public, _ := n.Part(false, false)
	whole, _ := n.Part(true, false)
	suspended, _ := n.Part(true, true)
	pp, wp, sp := read(public), read(whole), read(suspended)
	if !slices.Equal(versions(pp), []string{"1.0", "1.1"}) || len(pp.Revoked) != 0 || pp.Meta == nil || pp.Meta.License != "Apache-2.0" ||
		pp.Icon == nil || pp.Icon.Href != "-/artifacts/acl/"+strings.Repeat("c", 64) || pp.Icon.Size != 99 {
		t.Fatalf("the public part: %+v", pp)
	}
	if !slices.Equal(versions(wp), []string{"1.0", "1.1", "1.2"}) || len(wp.Revoked) != 1 {
		t.Fatalf("the whole part: %+v", wp)
	}
	if len(sp.Builds) != 0 || sp.Meta != nil || sp.Icon != nil || len(sp.Revoked) != 1 {
		t.Fatalf("a suspended tenant's part: %+v", sp)
	}
	if f, _ := n.Part(false, true); f != nil {
		t.Fatal("a suspended tenant's part without install")
	}
	// every build served has an info that names it and lists nothing; the href is the versioned
	// path of the first DuckDB version
	for i, b := range wp.Builds {
		f := n.Info(&snap.Releases[i])
		if f == nil || b.Info != f.Sum || b.Href != "acl/"+b.Version+"/v2.0.0/linux_amd64/acl.info.json" {
			t.Fatalf("the info of %s: %+v", b.Version, b)
		}
		got, err := info.DecodeInfo(f.Data, "acl", b)
		if err != nil || len(got.Artifacts) != 0 || got.Skipped.Total() != 0 || strings.Contains(string(f.Data), "artifacts") {
			t.Fatalf("the info of %s: %v %s", b.Version, err, f.Data)
		}
	}
	if pp.Builds[1] != wp.Builds[1] {
		t.Fatalf("a build in two views: %+v %+v", pp.Builds[1], wp.Builds[1])
	}
	// the one artifact is the icon, to anyone: the name has a public part
	if a := n.Artifact(strings.Repeat("c", 64)); a == nil || *a != (Artifact{SHA256: strings.Repeat("c", 64), MediaType: IconMediaType, Size: 99, Public: true}) ||
		len(n.artifacts) != 1 {
		t.Fatalf("the artifacts: %+v", n.artifacts)
	}
	// the views
	x := &Index{Snap: snap, sorted: []string{"acl"}, names: map[string]*Name{"acl": n}}
	names, partial := x.content(func(string) bool { return false }, false)
	if partial || len(names) != 1 || names[0].SHA256 != public.Sum {
		t.Fatalf("the public view: %+v", names)
	}
	if names, partial = x.content(func(string) bool { return true }, false); partial || names[0].SHA256 != whole.Sum {
		t.Fatalf("the view of a caller holding install: %+v", names)
	}
	if names, partial = x.content(func(string) bool { return true }, true); !partial || names[0].SHA256 != suspended.Sum {
		t.Fatalf("a suspended tenant's view: %+v", names)
	}
	if names, partial = x.content(func(string) bool { return false }, true); !partial || len(names) != 0 {
		t.Fatalf("a suspended tenant's view without install: %+v", names)
	}
	if v := x.View(func(string) bool { return true }, false); v.Err != nil || len(v.Root.Issuers) != 0 {
		t.Fatalf("a root names no issuer: %+v", v.Root)
	}
	// every replica writes the same bytes
	again, _ := compute(snap, "acl", in, revoked, nil, slog.New(slog.DiscardHandler))
	if w, _ := again.Part(true, false); w.Sum != whole.Sum || again.Info(&snap.Releases[1]).Sum != n.Info(&snap.Releases[1]).Sum {
		t.Fatal("two computations of one name differ")
	}
	// a private name's icon is its install holders'
	snap = release.NewSnapshot(c, []store.Candidate{rel("r3", "1.2", store.ReleaseActive, store.Private, 3, "3")},
		map[string][]store.CAPI{"v2.0.0": nil}, nil)
	n, _ = compute(snap, "acl", in, nil, nil, slog.New(slog.DiscardHandler))
	if a := n.Artifact(strings.Repeat("c", 64)); a == nil || a.Public {
		t.Fatalf("a private name's icon: %+v", a)
	}
}

// Effective metadata (spec 0050): the entry's own write, member by member; an entry without any has
// no meta and no icon.
func TestEffective(t *testing.T) {
	if m, icon := Effective("acl", store.EntryMeta{}); m != nil || icon != nil {
		t.Fatalf("no metadata: %+v %+v", m, icon)
	}
	m, icon := Effective("acl", store.EntryMeta{Summary: "s", Docs: "https://d.example", Homepage: "https://h.example",
		Repository: "https://r.example", License: "MIT"})
	if icon != nil || *m != (info.Meta{Summary: "s", Docs: "https://d.example", Homepage: "https://h.example", Repository: "https://r.example", License: "MIT"}) {
		t.Fatalf("the members: %+v %+v", m, icon)
	}
	if m, icon := Effective("acl", store.EntryMeta{IconSHA256: hashOf(1), IconBytes: 7}); m != nil || icon == nil ||
		*icon != (info.Ref{Href: "-/artifacts/acl/" + hashOf(1), SHA256: hashOf(1), Size: 7}) {
		t.Fatalf("an icon alone: %+v %+v", m, icon)
	}
}

// A root is refused before it is signed when its names do not fit the format's size: as a payload,
// or as the file the payload is wrapped in (base64 takes a third more). Its ETag names the content
// and the serving key, without issued_at.
func TestViewSize(t *testing.T) {
	index := func(n int, key string) *Index {
		x := &Index{Snap: &release.Snapshot{Channel: store.Channel{PackageType: "duckdb_extension"}, ServingKey: key}, names: map[string]*Name{}}
		for i := range n {
			name := fmt.Sprintf("n%063d", i)
			x.sorted = append(x.sorted, name)
			x.names[name] = &Name{public: &File{Sum: hashOf(i)}}
		}
		return x
	}
	nobody := func(string) bool { return false }
	small := index(10, "sha256:a").View(nobody, false)
	if small.Err != nil || len(small.Root.Names) != 10 || small.Root.IssuedAt != RootEpoch || small.Root.Partial {
		t.Fatalf("a small root: %+v", small)
	}
	if again := index(10, "sha256:a").View(nobody, false); again.ETag != small.ETag {
		t.Fatal("two replicas name one content differently")
	}
	if rotated := index(10, "sha256:b").View(nobody, false); rotated.ETag == small.ETag {
		t.Fatal("a rotated serving key keeps the ETag")
	}
	if other := index(11, "sha256:a").View(nobody, false); other.ETag == small.ETag {
		t.Fatal("another content keeps the ETag")
	}
	// about 150 bytes a name: 22,000 are a payload of 3.3 MiB, whose file is 4.4 MiB; 28,000 are a
	// payload over 4 MiB
	for what, n := range map[string]int{"a payload that fits, in a file that does not": 22000, "a payload that does not fit": 28000} {
		v := index(n, "sha256:a").View(nobody, false)
		if !errors.Is(v.Err, info.ErrSize) || v.ETag == "" || v.ETag == small.ETag {
			t.Errorf("%s: %v", what, v.Err)
		}
		if payload, err := v.Root.Payload(); (err == nil) != (n == 22000) || err == nil && info.RootFits(payload) {
			t.Errorf("%s: its payload %v", what, err)
		}
		if again := index(n, "sha256:a").View(nobody, false); again.ETag != v.ETag {
			t.Errorf("%s: its refusal is not named by its content", what)
		}
	}
	if payload, _ := small.Root.Payload(); !info.RootFits(payload) {
		t.Fatal("a small root does not fit")
	}
}
