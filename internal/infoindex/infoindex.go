// Package infoindex computes what a signed channel serves as its index (spec 0050): a part per name
// and an info per build, in the formats of internal/info. Nothing of it is stored and nothing is
// signed per build: a name's part and infos are a function of the channel's snapshot and the
// entry's effective metadata, written as canonical JSON, so every replica computes the same bytes
// and hashes. The root, which names the parts by their hashes in a caller's view and is the one
// signed file, is the server's (internal/serve); View gives it its names.
//
// An info names its build and lists nothing yet: the documents about a build come with spec 0053's
// phase 6a, and are not served here.
//
// A Builder keeps each channel's index in memory. A release, a yank, a block or a selection moves
// the snapshot, and everything is then read and computed again; an entry's metadata moves
// channels.info_version and marks its name (store.InfoNamesSince), and between two snapshots only
// the marked names are read and computed again.
package infoindex

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// IconMediaType is an icon's media type: a PNG (spec 0036).
const IconMediaType = "image/png"

// File is a part or an info as served: its bytes and the hash its parent names it by.
type File struct {
	Data []byte
	Sum  string
}

// Artifact is what <prefix>/-/artifacts/<name>/<sha256> serves: an entry's icon.
type Artifact struct {
	SHA256 string
	Size   int64
	// Public: a part that lists it is served to anyone; else to a caller holding install on the name.
	Public bool
}

// Name is a name's part, in each view, with its builds' infos and what they list.
type Name struct {
	// public is the part of a caller without install on the name, whole the part of one with it,
	// suspended what a suspended tenant still says to a caller holding install: the revoked rows
	// alone. nil: that view has nothing of the name.
	public, whole, suspended *File
	// a part that could not be written (the writer's cut): the view has the name, and no file
	refusedPublic, refusedWhole, refusedSuspended bool
	infos                                         map[buildKey]*File
	artifacts                                     map[string]*Artifact
}

// buildKey names a build in a name: its version, platform and body.
type buildKey struct{ version, platform, body string }

// Part is the name's part for a caller: of a suspended tenant or not, holding install on the name
// or not. refused says the view has the name and its part could not be written; nil without it
// says the view has nothing of the name.
func (n *Name) Part(held, suspended bool) (f *File, refused bool) {
	switch {
	case suspended && held:
		return n.suspended, n.refusedSuspended
	case suspended:
		return nil, false
	case held:
		return n.whole, n.refusedWhole
	}
	return n.public, n.refusedPublic
}

// Info is the info of a build of the name the channel serves at a path, or nil.
func (n *Name) Info(c *store.Candidate) *File {
	return n.infos[buildKey{c.PackageVersion, c.Platform, c.BodyHash}]
}

// Artifact is the icon a part of the name lists, by its hash, or nil.
func (n *Name) Artifact(sha256 string) *Artifact { return n.artifacts[sha256] }

// Index is a channel's index at one snapshot and one count of its other changes. It is not changed
// once made.
type Index struct {
	Snap   *release.Snapshot
	sorted []string
	names  map[string]*Name
	// public is the root's content for a caller without a token, computed once: most requests ask
	// for it. PublicRoot is where its signer keeps it, with the index and for as long as the content
	// stands (an index computed again with the same public content takes it over).
	public     *View
	PublicRoot *Signed
	cost       int64
}

// Name is a name's part and infos, or nil for a name the channel has nothing of.
func (x *Index) Name(name string) *Name { return x.names[name] }

// Signed is a view's root as its signer keeps it: the file and when it was signed, or no file and
// when it was refused; and the signing in flight, which the requests that find it wait for. The signer
// (internal/serve) owns its fields, under Mu.
type Signed struct {
	Mu     sync.Mutex
	File   []byte // nil at At: refused then
	At     time.Time
	Flight *Flight // nil for none
}

// Flight is one signing of a root, shared by the requests that arrived while it ran: Done is closed
// when it ends, and File is then what it signed, or nil.
type Flight struct {
	Done chan struct{}
	File []byte
}

// RootEpoch stands for issued_at in a root's content before it is signed.
const RootEpoch = "1970-01-01T00:00:00Z"

// View is a root's content in a caller's view, before it is signed: the names the caller sees, each
// with the hash of its part in its view.
type View struct {
	// Root is the root to sign, its issued_at at RootEpoch. Partial: the names are not all of them,
	// for a suspended tenant, or because a part of the view could not be written (a reader then
	// removes no name it knows).
	Root info.Root
	// ETag names the content and the serving key that signs it, without issued_at: every replica
	// computes the same one, signing again does not move it, and a key rotation does, so that a
	// mirror reads the root its new key signed.
	ETag string
	// Err is why the root is not served: it does not fit the format's size (info.ErrSize).
	Err  error
	size int // of the payload
}

// Public is the root's content for a caller without a token.
func (x *Index) Public() *View { return x.public }

// View is the root's content for a caller: installs says whether it holds install on a name.
func (x *Index) View(installs func(name string) bool, suspended bool) *View {
	v := &View{Root: info.Root{V: info.Major, PackageType: x.Snap.Channel.PackageType, IssuedAt: RootEpoch}}
	v.Root.Names, v.Root.Partial = x.content(installs, suspended)
	sum := sha256.New()
	sum.Write([]byte(x.Snap.ServingKey + "\x00"))
	payload, err := v.Root.Payload()
	if err == nil && !info.RootFits(payload) {
		err = fmt.Errorf("%w: the root's file would be over %d bytes", info.ErrSize, info.MaxSize)
	}
	if err != nil {
		// no payload to name the content by: the names and their hashes do
		v.Err = err
		for _, n := range v.Root.Names {
			sum.Write([]byte(n.Name + "\x00" + n.SHA256 + "\x00"))
		}
	} else {
		sum.Write(payload)
		v.size = len(payload)
	}
	v.ETag = `"` + hex.EncodeToString(sum.Sum(nil)[:16]) + `"`
	return v
}

// content is a view's names and whether they are not all of them.
func (x *Index) content(installs func(name string) bool, suspended bool) (names []info.RootName, partial bool) {
	partial = suspended
	for _, name := range x.sorted {
		f, refused := x.names[name].Part(installs(name), suspended)
		if refused {
			partial = true
		}
		if f != nil {
			names = append(names, info.RootName{Name: name, SHA256: f.Sum})
		}
	}
	return names, partial
}

// Effective is an entry's effective metadata as a part carries it (spec 0050): member by member,
// the administrator's own write on the entry (entry_meta). What a source's index sent (phase 4)
// and what is derived from DuckDB's sources (phase 6) join here, each under the own write; until
// then an entry has its own metadata or none.
func Effective(name string, own store.EntryMeta) (*info.Meta, *info.Ref) {
	meta := info.Meta{Summary: own.Summary, Docs: own.Docs, Homepage: own.Homepage, Repository: own.Repository, License: own.License}
	var icon *info.Ref
	if own.IconSHA256 != "" {
		icon = &info.Ref{Href: info.ArtifactPath(name, own.IconSHA256), SHA256: own.IconSHA256, Size: own.IconBytes}
	}
	if meta == (info.Meta{}) {
		return nil, icon
	}
	return &meta, icon
}

// servingOf are the sources a channel serves names from (spec 0053 phase 5b-5: their metadata read
// by source and name).
func servingOf(snap *release.Snapshot, names []string) []string {
	var out []string
	for _, n := range names {
		if src := snap.Serving[n]; src != "" {
			out = append(out, src)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(out)))
}

// EffectiveOf reads the effective metadata of a name in a channel: of the source the channel
// serves it from (Snapshot.Serving).
func EffectiveOf(ctx context.Context, st *store.Store, snap *release.Snapshot, name string) (*info.Meta, *info.Ref, error) {
	source := snap.Serving[name]
	if source == "" {
		return nil, nil, nil
	}
	own, _, err := st.EntryMeta(ctx, snap.Channel.PackageType, source, name)
	if err != nil {
		return nil, nil, err
	}
	meta, icon := Effective(name, own)
	return meta, icon, nil
}

// input is what the database says about a name: read once, and again when the name is marked or
// the channel selects another source for it.
type input struct {
	source string // the source the metadata is of
	meta   store.EntryMeta
}

// refusal is a file the writer does not serve, and why.
type refusal struct{ file, reason string }

// served is a build the channel serves at a path, and where its info is.
type served struct {
	c    *store.Candidate
	href string
}

// servedBuilds lists the builds of a name the channel serves at a path in a view, each once, with
// the path its part names for its info: of every path that serves the build, the one every writer
// chooses (info.ChooseHref).
func servedBuilds(snap *release.Snapshot, name string, vis release.Visible) []served {
	var out []served
	at := map[buildKey]int{}
	hrefs := map[buildKey][]string{}
	add := func(c *store.Candidate, href string) {
		k := buildKey{c.PackageVersion, c.Platform, c.BodyHash}
		if _, seen := at[k]; !seen {
			at[k] = len(out)
			out = append(out, served{c: c})
		}
		hrefs[k] = append(hrefs[k], href)
	}
	versions := snap.Versions()
	for _, platform := range snap.Platforms(name) {
		var exts []string
		for _, c := range snap.Group(name, platform) {
			if !slices.Contains(exts, c.PackageVersion) {
				exts = append(exts, c.PackageVersion)
			}
		}
		for _, v := range versions {
			for _, ev := range exts {
				if c := snap.Versioned(v, platform, name, ev, vis); c != nil {
					add(c, name+"/"+ev+"/"+v+"/"+platform+"/"+name+info.Suffix)
				}
			}
			if c := snap.Flat(v, platform, name, vis); c != nil {
				add(c, v+"/"+platform+"/"+name+info.Suffix)
			}
		}
	}
	for k, i := range at {
		out[i].href = info.ChooseHref(hrefs[k])
	}
	return out
}

// compute writes a name's parts and infos. revoked and publicRevoked are the name's revoked rows
// in the two views.
func compute(snap *release.Snapshot, name string, in *input, revoked, publicRevoked []info.Revoked, log *slog.Logger) (*Name, []refusal) {
	n := &Name{infos: map[buildKey]*File{}, artifacts: map[string]*Artifact{}}
	var refused []refusal
	refuse := func(file string, err error) {
		refused = append(refused, refusal{file, err.Error()})
	}
	all, public := servedBuilds(snap, name, release.Everything), servedBuilds(snap, name, release.PublicOnly)

	// the infos: of every build either view serves, each naming its build and nothing more
	for _, b := range slices.Concat(all, public) {
		k := buildKey{b.c.PackageVersion, b.c.Platform, b.c.BodyHash}
		if n.infos[k] != nil {
			continue
		}
		data, err := info.Info{V: info.Major, Name: name, Version: k.version, Platform: k.platform, BodyHash: k.body}.Encode()
		if err != nil {
			refuse(b.href, err)
			continue
		}
		n.infos[k] = &File{Data: data, Sum: info.Sum(data)}
	}

	// the parts
	meta, icon := Effective(name, in.meta)
	part := func(builds []served, rows []info.Revoked, withMeta bool) (*File, bool) {
		if len(builds)+len(rows) == 0 {
			return nil, false
		}
		p := info.Part{Name: name, Revoked: rows}
		file := info.PartPath(name)
		if withMeta {
			p.Meta, p.Icon = meta, icon
			for _, b := range builds {
				k := buildKey{b.c.PackageVersion, b.c.Platform, b.c.BodyHash}
				row := info.Build{Version: k.version, Platform: k.platform, BodyHash: k.body}
				if f := n.infos[k]; f != nil {
					row.Info, row.Href = f.Sum, b.href
				}
				p.Builds = append(p.Builds, row)
			}
		}
		data, cut, err := writePart(p)
		if err != nil {
			refuse(file, err)
			return nil, true
		}
		if cut > 0 {
			log.Warn("index: a part lists fewer builds than the channel serves (the format's size)", "channel", snap.Channel.ID, "file", file, "left_out", cut)
		}
		return &File{Data: data, Sum: info.Sum(data)}, false
	}
	n.whole, n.refusedWhole = part(all, revoked, true)
	n.public, n.refusedPublic = part(public, publicRevoked, true)
	n.suspended, n.refusedSuspended = part(nil, revoked, false)
	if icon != nil && (n.whole != nil || n.public != nil) {
		n.artifacts[icon.SHA256] = &Artifact{SHA256: icon.SHA256, Size: icon.Size, Public: n.public != nil}
	}
	return n, refused
}

// Snapshots gives a channel's snapshot for the counters read with its row (release.Snapshots).
type Snapshots interface {
	Get(ctx context.Context, c store.Channel) (*release.Snapshot, error)
}

// Builder computes and keeps the indexes of the channels asked for, in at most MaxBytes of memory:
// the least recently used channels' go first, and are computed again when asked for.
type Builder struct {
	Store     *store.Store
	Snapshots Snapshots
	// MaxBytes bounds the indexes kept (info.index_cache): their files and what they were computed
	// from, counted approximately. The index just computed is kept whatever its size.
	MaxBytes int64
	// Refused tells the channel's administrators that a file is not served, and why; nil: only the
	// log says so. It is told once per file and reason, and again after the file was served.
	Refused func(ctx context.Context, c store.Channel, name, file, reason string)
	Log     *slog.Logger

	mu    sync.Mutex
	chans map[string]*entry            // by channel id: the newest index, built or being built
	order *list.List                   // of *entry: the built ones, the most recently used first
	size  int64                        // of the built ones
	told  map[string]map[string]string // by channel id, by name and file: the refusal told
}

// entry is a channel's index for one snapshot and count, and what it was computed from. As
// release.Snapshots' entry: built once however many requests ask at the same time, each waiting no
// longer than its own context.
type entry struct {
	channel     string
	snap        *release.Snapshot
	infoVersion int64
	done        chan struct{}
	idx         *Index
	in          map[string]*input
	err         error
	el          *list.Element // in Builder.order, once built and while kept
}

// covers reports whether the entry is for the snapshot and for a count at least the caller's.
func (e *entry) covers(snap *release.Snapshot, c store.Channel) bool {
	return e.snap == snap && e.infoVersion >= c.InfoVersion
}

// Get answers a signed channel's index for the counters the caller read with the channel row.
func (b *Builder) Get(ctx context.Context, c store.Channel) (*Index, error) {
	snap, err := b.Snapshots.Get(ctx, c)
	if err != nil {
		return nil, err
	}
	for {
		b.mu.Lock()
		if b.chans == nil {
			b.chans, b.order, b.told = map[string]*entry{}, list.New(), map[string]map[string]string{}
		}
		prev := b.chans[c.ID]
		if prev != nil {
			select {
			case <-prev.done:
			default:
				// being built: for these counters it is the answer, for newer ones the base of the next
				covers := prev.covers(snap, c)
				b.mu.Unlock()
				select {
				case <-prev.done:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				if covers {
					return prev.idx, prev.err
				}
				continue
			}
			if prev.covers(snap, c) {
				if prev.el != nil {
					b.order.MoveToFront(prev.el)
				}
				b.mu.Unlock()
				return prev.idx, nil
			}
		}
		e := &entry{channel: c.ID, snap: snap, infoVersion: c.InfoVersion, done: make(chan struct{})}
		b.chans[c.ID] = e
		b.mu.Unlock()
		b.run(ctx, e, prev, c, snap)
		return e.idx, e.err
	}
}

// errBuild answers the requests that waited for a build that did not end.
var errBuild = errors.New("infoindex: the index was not built")

// run builds an entry and keeps it, or puts back what was served; whatever happens, a panic too,
// the requests waiting for it are answered.
func (b *Builder) run(ctx context.Context, e, prev *entry, c store.Channel, snap *release.Snapshot) {
	built := false
	defer func() {
		if !built {
			e.idx, e.err = nil, errBuild
		}
		b.mu.Lock()
		switch {
		case e.err == nil:
			if prev != nil && prev.el != nil {
				b.drop(prev)
			}
			e.el = b.order.PushFront(e)
			b.size += e.idx.cost
			for b.size > b.MaxBytes && b.order.Len() > 1 { // the one just built stays
				old := b.order.Back().Value.(*entry)
				b.drop(old)
				if b.chans[old.channel] == old {
					delete(b.chans, old.channel)
					delete(b.told, old.channel) // what is told of it is kept no longer than it
				}
			}
		case b.chans[c.ID] != e:
		case prev != nil && prev.el != nil:
			b.chans[c.ID] = prev // what was served stands until a build succeeds
		default:
			delete(b.chans, c.ID)
		}
		b.mu.Unlock()
		close(e.done)
	}()
	// one caller's cancellation must not fail the others waiting for the same index, and a read
	// that hangs must not keep them for ever
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), release.BuildTimeout)
	defer cancel()
	e.idx, e.in, e.err = b.build(bctx, prev, c, snap)
	built = true
}

// drop takes a built entry out of what is kept.
func (b *Builder) drop(e *entry) {
	b.order.Remove(e.el)
	e.el = nil
	b.size -= e.idx.cost
}

func (b *Builder) log() *slog.Logger {
	if b.Log != nil {
		return b.Log
	}
	return slog.Default()
}

// tell says which files of a name are not served, once per file and reason: a file served again is
// told anew the next time. The two variants of a part are one file.
func (b *Builder) tell(ctx context.Context, c store.Channel, name string, refused []refusal) {
	b.mu.Lock()
	told := b.told[c.ID]
	now := map[string]string{}
	var news []refusal
	for _, r := range refused {
		key := name + "\x00" + r.file
		if _, again := now[key]; again {
			continue // the part's other variant: one file, told by its first reason
		}
		if now[key] = r.reason; told[key] != r.reason {
			news = append(news, r)
		}
	}
	for key := range told {
		if strings.HasPrefix(key, name+"\x00") {
			delete(told, key)
		}
	}
	if len(now) > 0 {
		if told == nil {
			told = map[string]string{}
			b.told[c.ID] = told
		}
		maps.Copy(told, now)
	}
	b.mu.Unlock()
	for _, r := range news {
		b.log().Error("index: a file is not served", "channel", c.ID, "name", name, "file", r.file, "reason", r.reason)
		if b.Refused != nil {
			b.Refused(ctx, c, name, r.file, r.reason)
		}
	}
}

// build computes a channel's index. When the snapshot moved, or nothing is held, everything is read
// again and every name computed: a change no replica marked (an older one's, during a rolling
// upgrade) is seen then. Between two
// snapshots only the names marked since the count held are read and computed again.
func (b *Builder) build(ctx context.Context, prev *entry, c store.Channel, snap *release.Snapshot) (*Index, map[string]*input, error) {
	// the channel's names: those it has a release of, live or revoked
	var names []string
	seen := map[string]bool{}
	for _, list := range [][]store.Candidate{snap.Releases, snap.Revoked} {
		for i := range list {
			if n := list[i].Name; !seen[n] && info.ValidName(n) {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	slices.Sort(names)
	rows := snap.RevokedIndex()
	revoked, publicRevoked := map[string][]info.Revoked{}, map[string][]info.Revoked{}
	for _, r := range rows.All {
		row := info.Revoked{Version: r.Version, Platform: r.Platform, BodyHash: r.BodyHash, State: r.State, Reason: r.Reason}
		revoked[r.Name] = append(revoked[r.Name], row)
		if p, ok := rows.Public[r.Key()]; ok {
			row.State, row.Reason = p.State, p.Reason
			publicRevoked[r.Name] = append(publicRevoked[r.Name], row)
		}
	}

	idx := &Index{Snap: snap, sorted: names, names: make(map[string]*Name, len(names))}
	in := make(map[string]*input, len(names))
	again := names // the names to compute
	if prev == nil || prev.err != nil || prev.snap != snap {
		// everything, in one read (of the channel's names: spec 0053 phase 5b-5, the catalogue's
		// metadata is every source's)
		var metas map[[2]string]store.EntryMeta
		if srcs := servingOf(snap, names); len(srcs) > 0 {
			var err error
			if metas, err = b.Store.EntryMetas(ctx, c.PackageType, srcs, names); err != nil {
				return nil, nil, err
			}
		}
		for _, n := range names {
			src := snap.Serving[n]
			in[n] = &input{source: src, meta: metas[[2]string{src, n}]}
		}
	} else {
		marked, err := b.Store.InfoNamesSince(ctx, c.ID, prev.infoVersion)
		if err != nil {
			return nil, nil, err
		}
		again = nil
		for _, n := range names {
			if slices.Contains(marked, n) {
				again = append(again, n)
			} else {
				in[n], idx.names[n] = prev.in[n], prev.idx.names[n]
			}
		}
		// one name is one row; more are read with the type's, in one statement (by their sources and
		// names: spec 0053 phase 5b-5)
		var metas map[[2]string]store.EntryMeta
		if srcs := servingOf(snap, again); len(again) > 1 && len(srcs) > 0 {
			if metas, err = b.Store.EntryMetas(ctx, c.PackageType, srcs, again); err != nil {
				return nil, nil, err
			}
		}
		for _, n := range again {
			x := &input{source: snap.Serving[n], meta: metas[[2]string{snap.Serving[n], n}]}
			if metas == nil && x.source != "" {
				if x.meta, _, err = b.Store.EntryMeta(ctx, c.PackageType, x.source, n); err != nil {
					return nil, nil, err
				}
			}
			in[n] = x
		}
	}
	for _, n := range again {
		nm, refused := compute(snap, n, in[n], revoked[n], publicRevoked[n], b.log())
		idx.names[n] = nm
		b.tell(ctx, c, n, refused)
	}
	idx.public, idx.PublicRoot = idx.View(func(string) bool { return false }, false), &Signed{}
	// what the index takes of memory, approximately: itself, the snapshot it is of (which lives as
	// long), its names' files and rows, and the public root once signed
	idx.cost = indexOverhead + int64(len(snap.Releases)+len(snap.Revoked))*releaseCost + int64(idx.public.size)*4/3 + nameOverhead
	for _, n := range names {
		idx.cost += idx.names[n].cost() + in[n].cost()
	}
	if prev != nil && prev.err == nil && prev.idx.public.ETag == idx.public.ETag {
		idx.PublicRoot = prev.idx.PublicRoot // the same content under the same key: its signature stands
	}
	return idx, in, nil
}

// What an index takes of memory beside its files' bytes, roughly: a name's maps, structures and
// hashes; a release's row in the snapshot; the index's own maps and the snapshot's.
const (
	nameOverhead  = 1 << 10
	releaseCost   = 1 << 10
	indexOverhead = 16 << 10
)

// cost is what a name's files take of memory, approximately.
func (n *Name) cost() int64 {
	size := int64(nameOverhead)
	for _, f := range []*File{n.public, n.whole, n.suspended} {
		if f != nil {
			size += int64(len(f.Data))
		}
	}
	for _, f := range n.infos {
		size += int64(len(f.Data)) + nameOverhead/4
	}
	return size + int64(len(n.artifacts))*nameOverhead/4
}

// cost is what a name's rows take of memory, approximately.
func (in *input) cost() int64 {
	m := in.meta
	size := int64(len(m.Summary) + len(m.Docs) + len(m.Homepage) + len(m.Repository) + len(m.License))
	return size
}
