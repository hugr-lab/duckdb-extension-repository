package infoindex

import (
	"encoding/base64"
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

var (
	body  = strings.Repeat("b", 64)
	build = info.Info{Name: "acl", Version: "1.0", Platform: "linux_amd64", BodyHash: body}
)

func hashOf(i int) string { return fmt.Sprintf("%064x", i) }

// statementOf is a statement's bytes of about n bytes, base64.
func statementOf(n int) string {
	return base64.StdEncoding.EncodeToString([]byte(`{"issuer":"https://kista.example/api/v1/tenants/acme","key":"sha256:k","pad":"` + strings.Repeat("s", n) + `"}`))
}

func doc(i int, superseded bool) document {
	return document{created: int64(i), id: fmt.Sprint(i), superseded: superseded, row: info.Artifact{Kind: "notes", MediaType: "text/markdown",
		Href: info.ArtifactPath("acl", hashOf(i)), SHA256: hashOf(i), Size: 10, Statement: statementOf(1000), Signature: "c2ln"}}
}

func withdrawal(n int) info.Artifact {
	return info.Artifact{Kind: info.KindWithdrawal, Statement: statementOf(n), Signature: "c2ln"}
}

func listed(t *testing.T, data []byte) (docs []string, withdrawals int) {
	t.Helper()
	in, err := info.DecodeInfo(data, "acl", info.Build{Version: "1.0", Platform: "linux_amd64", BodyHash: body, Info: info.Sum(data)})
	if err != nil || in.Skipped.Total() != 0 {
		t.Fatalf("the info does not read: %v %+v", err, in.Skipped)
	}
	for _, a := range in.Artifacts {
		if a.Kind == info.KindWithdrawal {
			withdrawals++
		} else {
			docs = append(docs, a.SHA256)
		}
	}
	return docs, withdrawals
}

// Spec 0050, the writer's cut of an info: documents are left out down to info.max_size, superseded
// ones first, then the oldest heads; withdrawals never, whatever the limit; an info whose
// withdrawals do not fit the format's size is refused.
func TestWriteInfoCut(t *testing.T) {
	var docs []document
	for i := range 10 {
		docs = append(docs, doc(i, i == 7 || i == 8)) // two superseded ones among the newest
	}
	ws := []info.Artifact{withdrawal(500), withdrawal(500)}
	all, cut, err := writeInfo(build, ws, docs, info.MaxSize)
	if err != nil || cut != 0 {
		t.Fatalf("everything fits: %d %v", cut, err)
	}
	if d, w := listed(t, all); len(d) != 10 || w != 2 || d[0] != hashOf(0) || d[9] != hashOf(9) {
		t.Fatalf("the whole info, the oldest first: %v %d", d, w)
	}
	per := (len(all) - 2000) / 10
	// room for six documents: the two superseded go first, then the two oldest heads
	data, cut, err := writeInfo(build, ws, docs, len(all)-4*per+per/2)
	if err != nil || cut != 4 || len(data) > len(all)-4*per+per/2 {
		t.Fatalf("a cut: %d left out, %d bytes, %v", cut, len(data), err)
	}
	if d, w := listed(t, data); w != 2 || !slices.Equal(d, []string{hashOf(2), hashOf(3), hashOf(4), hashOf(5), hashOf(6), hashOf(9)}) {
		t.Fatalf("what a cut keeps: %v, %d withdrawals", d, w)
	}
	// room for one more than the heads: the newest superseded one stays
	data, cut, _ = writeInfo(build, ws, docs, len(all)-per+per/2)
	if d, _ := listed(t, data); cut != 1 || slices.Contains(d, hashOf(7)) || !slices.Contains(d, hashOf(8)) {
		t.Fatalf("the oldest superseded document goes first: %v", d)
	}
	// a limit under the withdrawals: they are all written, and no document
	data, cut, err = writeInfo(build, ws, docs, 100)
	if d, w := listed(t, data); err != nil || cut != 10 || len(d) != 0 || w != 2 {
		t.Fatalf("a limit under the withdrawals: %v %d %d %v", d, w, cut, err)
	}
	// the same documents, the same bytes: a replica that read them in another order agrees
	slices.Reverse(docs)
	if again, _, _ := writeInfo(build, ws, docs, info.MaxSize); string(again) != string(all) {
		t.Fatal("the info depends on the order its documents were read in")
	}

	// withdrawals over the format's size: refused, never cut
	var many []info.Artifact
	for range info.MaxSize/(info.MaxStatement*4/3) + 2 {
		many = append(many, withdrawal(info.MaxStatement-200))
	}
	if _, _, err := writeInfo(build, many, docs, info.MaxSize); !errors.Is(err, info.ErrSize) {
		t.Fatalf("withdrawals that do not fit: %v", err)
	}
	// withdrawals that fit the format and not info.max_size, with documents the format has no room for
	fit := many[:len(many)-4]
	var large []document
	for i := range 40 {
		d := doc(i, false)
		d.row.Statement = statementOf(info.MaxStatement - 200)
		large = append(large, d)
	}
	data, cut, err = writeInfo(build, fit, large, info.MaxSize)
	if d, w := listed(t, data); err != nil || w != len(fit) || cut == 0 || cut == len(large) || len(d)+cut != len(large) || len(data) > info.MaxSize ||
		d[len(d)-1] != hashOf(39) {
		t.Fatalf("the format's size: %d documents, %d withdrawals, %d left out, %d bytes, %v", len(d), w, cut, len(data), err)
	}
}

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
// at a path in the view; a build's info lists the shared documents of its body with their last
// statements, and the withdrawals; the effective metadata is the entry's own; a view's root names
// the parts and the keys its infos' statements name.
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
	stmt := func(id string, seq int64, hash, key string, withdrawn bool) store.IssuedStatement {
		return store.IssuedStatement{TenantID: "t", Seq: seq, IssuerID: id, BodyHash: strings.Repeat(hash, 64), Withdrawn: withdrawn,
			Statement: []byte(`{"issuer":"https://kista.example/api/v1/tenants/acme","key":"` + key + `"}`), Signature: []byte("sig")}
	}
	att := func(id, hash, content string) store.Attachment {
		return store.Attachment{ID: id, IssuerID: id, BodyHash: strings.Repeat(hash, 64), Kind: "notes", MediaType: "text/markdown", Size: 5,
			ContentHash: strings.Repeat(content, 64), Feedable: true, CreatedAt: at}
	}
	in := &input{source: "tenant", meta: store.EntryMeta{Summary: "Access control", License: "Apache-2.0", IconSHA256: strings.Repeat("c", 64), IconBytes: 99},
		docs: &store.InfoDocuments{
			Shared: []store.Attachment{att("d1", "2", "a"), att("d3", "3", "e"), att("d4", "2", "f")},
			Latest: []store.IssuedStatement{stmt("d1", 1, "2", "sha256:k1", false), stmt("d2", 2, "2", "sha256:k1", true),
				stmt("d3", 3, "3", "sha256:k2", false), stmt("d4", 4, "2", "sha256:k1", true), stmt("d5", 5, "9", "sha256:k3", false)},
		}}
	revoked := []info.Revoked{{Version: "0.9", Platform: "linux_amd64", BodyHash: strings.Repeat("0", 64), State: "yanked"}}
	n, refused := compute(snap, "acl", in, revoked, nil, info.MaxSize, slog.New(slog.DiscardHandler))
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
	// 1.0 has no document and no info; 1.1 a document and two withdrawals; the hrefs are the
	// versioned path of the first DuckDB version
	if b := wp.Builds[0]; b.Info != "" || b.Href != "" {
		t.Fatalf("a build without an info: %+v", b)
	}
	b := wp.Builds[1]
	f := n.Info(&snap.Releases[1])
	if f == nil || b.Info != f.Sum || b.Href != "acl/1.1/v2.0.0/linux_amd64/acl.info.json" || pp.Builds[1] != b {
		t.Fatalf("the info of 1.1: %+v", b)
	}
	got, err := info.DecodeInfo(f.Data, "acl", b)
	if err != nil || len(got.Artifacts) != 3 || got.Artifacts[0].Kind != info.KindWithdrawal || got.Artifacts[1].Kind != info.KindWithdrawal ||
		got.Artifacts[2].SHA256 != strings.Repeat("a", 64) || got.Artifacts[2].Href != "-/artifacts/acl/"+strings.Repeat("a", 64) {
		t.Fatalf("the info of 1.1: %v %+v", err, got.Artifacts)
	}
	// the artifacts: the icon and the public build's document to anyone, the private build's to
	// install; a withdrawn document's content to nobody
	for sum, want := range map[string]*Artifact{
		strings.Repeat("c", 64): {MediaType: IconMediaType, Size: 99, Public: true},
		strings.Repeat("a", 64): {MediaType: "text/markdown", Size: 5, Public: true, AttachmentID: "d1"},
		strings.Repeat("e", 64): {MediaType: "text/markdown", Size: 5, AttachmentID: "d3"},
		strings.Repeat("f", 64): nil,
	} {
		a := n.Artifact(sum)
		if want != nil {
			want.SHA256 = sum
		}
		if (a == nil) != (want == nil) || a != nil && *a != *want {
			t.Errorf("the artifact %s: %+v, want %+v", sum[:4], a, want)
		}
	}
	// the views: the public root names the public part and the key of its statements only
	x := &Index{Snap: snap, sorted: []string{"acl"}, names: map[string]*Name{"acl": n},
		keys: map[string][]byte{"sha256:k1": []byte("one"), "sha256:k2": []byte("two"), "sha256:k3": []byte("three")}}
	key := func(s string) info.IssuerKey {
		return info.IssuerKey{PublicKey: base64.StdEncoding.EncodeToString([]byte(s))}
	}
	names, issuers, partial := x.content(func(string) bool { return false }, false)
	if partial || len(names) != 1 || names[0].SHA256 != public.Sum || len(issuers) != 1 || !slices.Equal(issuers[0].Keys, []info.IssuerKey{key("one")}) {
		t.Fatalf("the public view: %+v %+v", names, issuers)
	}
	names, issuers, partial = x.content(func(string) bool { return true }, false)
	if partial || names[0].SHA256 != whole.Sum || len(issuers) != 1 || !slices.Equal(issuers[0].Keys, []info.IssuerKey{key("one"), key("two")}) {
		t.Fatalf("the view of a caller holding install: %+v %+v", names, issuers)
	}
	names, issuers, partial = x.content(func(string) bool { return true }, true)
	if !partial || names[0].SHA256 != suspended.Sum || len(issuers) != 0 {
		t.Fatalf("a suspended tenant's view: %+v %+v", names, issuers)
	}
	if names, _, partial = x.content(func(string) bool { return false }, true); !partial || len(names) != 0 {
		t.Fatalf("a suspended tenant's view without install: %+v", names)
	}
	// every replica writes the same bytes
	again, _ := compute(snap, "acl", in, revoked, nil, info.MaxSize, slog.New(slog.DiscardHandler))
	if w, _ := again.Part(true, false); w.Sum != whole.Sum || again.Info(&snap.Releases[1]).Sum != f.Sum {
		t.Fatal("two computations of one name differ")
	}
	// an info that cannot be written leaves its build without one, and says why
	in.docs.Latest = nil
	for i := range info.MaxSize/(info.MaxStatement*4/3) + 2 {
		st := stmt(fmt.Sprint("w", i), int64(10+i), "2", "sha256:k1", true)
		st.Statement = []byte(`{"issuer":"i","key":"sha256:k1","pad":"` + strings.Repeat("s", info.MaxStatement-200) + `"}`)
		in.docs.Latest = append(in.docs.Latest, st)
	}
	n, refused = compute(snap, "acl", in, revoked, nil, info.MaxSize, slog.New(slog.DiscardHandler))
	whole, _ = n.Part(true, false)
	if len(refused) != 1 || refused[0].file != "acl/1.1/v2.0.0/linux_amd64/acl.info.json" || n.Info(&snap.Releases[1]) != nil ||
		read(whole).Builds[1].Info != "" {
		t.Fatalf("an info whose withdrawals do not fit: %+v", refused)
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
