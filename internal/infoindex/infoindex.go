// Package infoindex computes what a signed channel serves as its index (spec 0050): a part per name
// and an info per build, in the formats of internal/info. Nothing of it is stored and nothing is
// signed per build: a name's part and infos are a function of the channel's snapshot, the entry's
// effective metadata, the documents the tenant shares about the builds' bodies and the statements
// it signed about them, written as canonical JSON, so every replica computes the same bytes and
// hashes. The root, which names the parts by their hashes in a caller's view and is the one signed
// file, is the server's (internal/serve); View gives it its names and issuers.
//
// A Builder keeps each channel's index in memory. What it reads from the database it reads once,
// and again only for a name something touched: a release, a yank, a block or a selection moves the
// snapshot (every part is then computed again, from memory), and everything else moves
// channels.info_version and marks its names (store.InfoNamesSince).
package infoindex

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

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
	// keys are the (issuer, key fingerprint) of the statements the file's infos carry (a part).
	keys [][2]string
}

// Artifact is what <prefix>/-/artifacts/<name>/<sha256> serves: an entry's icon, or a document's
// content.
type Artifact struct {
	SHA256, MediaType string
	Size              int64
	// Public: a part or an info that lists it is served to anyone; else to a caller holding install
	// on the name.
	Public bool
	// AttachmentID is the document whose content it is; "" for an icon.
	AttachmentID string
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

// Info is the info of a build of the name, or nil: a build without documents has none.
func (n *Name) Info(c *store.Candidate) *File {
	return n.infos[buildKey{c.PackageVersion, c.Platform, c.BodyHash}]
}

// Artifact is an icon or a document a part or an info of the name lists, by its hash, or nil.
func (n *Name) Artifact(sha256 string) *Artifact { return n.artifacts[sha256] }

// Index is a channel's index at one snapshot and one count of its other changes. It is not changed
// once made.
type Index struct {
	Snap   *release.Snapshot
	sorted []string
	names  map[string]*Name
	keys   map[string][]byte // the tenant's attestation keys by fingerprint: SPKI DER
}

// Name is a name's part and infos, or nil for a name the channel has nothing of.
func (x *Index) Name(name string) *Name { return x.names[name] }

// View is a root's content for a caller: the names it sees, each with the hash of its part in its
// view, and the issuers of the statements those parts' infos carry, with their keys. installs says
// whether the caller holds install on a name. partial: the names are not all of them, for a
// suspended tenant, or because a part of the view could not be written (a reader then removes no
// name it knows).
func (x *Index) View(installs func(name string) bool, suspended bool) (names []info.RootName, issuers []info.RootIssuer, partial bool) {
	partial = suspended
	fps := map[string]map[string]bool{}
	for _, name := range x.sorted {
		f, refused := x.names[name].Part(installs(name), suspended)
		if refused {
			partial = true
		}
		if f == nil {
			continue
		}
		names = append(names, info.RootName{Name: name, SHA256: f.Sum})
		for _, k := range f.keys {
			if fps[k[0]] == nil {
				fps[k[0]] = map[string]bool{}
			}
			fps[k[0]][k[1]] = true
		}
	}
	for issuer, set := range fps {
		is := info.RootIssuer{Issuer: issuer}
		list := make([]string, 0, len(set))
		for fp := range set {
			list = append(list, fp)
		}
		slices.Sort(list)
		for _, fp := range list {
			if der, ok := x.keys[fp]; ok { // a key the tenant no longer holds vouches for nothing
				is.Keys = append(is.Keys, info.IssuerKey{PublicKey: base64.StdEncoding.EncodeToString(der)})
			}
		}
		if len(is.Keys) > 0 {
			issuers = append(issuers, is)
		}
	}
	slices.SortFunc(issuers, func(a, b info.RootIssuer) int { return cmp.Compare(a.Issuer, b.Issuer) })
	return names, issuers, partial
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

// EffectiveOf reads the effective metadata of a name in a channel: of the source the channel
// selects for it.
func EffectiveOf(ctx context.Context, st *store.Store, snap *release.Snapshot, name string) (*info.Meta, *info.Ref, error) {
	source := snap.Selected[name]
	if source == "" {
		return nil, nil, nil
	}
	own, _, err := st.EntryMeta(ctx, snap.Channel.TenantID, snap.Channel.PackageType, source, name)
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
	docs   *store.InfoDocuments // nil for none
}

// refusal is a file the writer does not serve, and why.
type refusal struct{ file, reason string }

// served is a build the channel serves at a path, and where its info is.
type served struct {
	c    *store.Candidate
	href string
}

// servedBuilds lists the builds of a name the channel serves at a path in a view, each once, with
// the path of its info: beside its file on the versioned path of the first DuckDB version that
// serves it, or on the flat path when only that one does.
func servedBuilds(snap *release.Snapshot, name string, vis release.Visible) []served {
	var out []served
	seen := map[buildKey]bool{}
	add := func(c *store.Candidate, href string) {
		k := buildKey{c.PackageVersion, c.Platform, c.BodyHash}
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, served{c, href})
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
		}
		for _, v := range versions {
			if c := snap.Flat(v, platform, name, vis); c != nil {
				add(c, v+"/"+platform+"/"+name+info.Suffix)
			}
		}
	}
	return out
}

// compute writes a name's parts and infos. revoked and publicRevoked are the name's revoked rows
// in the two views.
func compute(snap *release.Snapshot, name string, in *input, revoked, publicRevoked []info.Revoked, maxInfo int, log *slog.Logger) (*Name, []refusal) {
	n := &Name{infos: map[buildKey]*File{}, artifacts: map[string]*Artifact{}}
	var refused []refusal
	refuse := func(file string, err error) {
		refused = append(refused, refusal{file, err.Error()})
	}
	all, public := servedBuilds(snap, name, release.Everything), servedBuilds(snap, name, release.PublicOnly)
	isPublic := map[buildKey]bool{}
	for _, b := range public {
		isPublic[buildKey{b.c.PackageVersion, b.c.Platform, b.c.BodyHash}] = true
	}

	// the infos: of every build either view serves
	latest := map[string]store.IssuedStatement{} // by the document's id
	if in.docs != nil {
		for _, st := range in.docs.Latest {
			latest[st.IssuerID] = st
		}
	}
	keys := map[buildKey][][2]string{}
	for _, b := range slices.Concat(all, public) {
		k := buildKey{b.c.PackageVersion, b.c.Platform, b.c.BodyHash}
		if _, done := keys[k]; done || in.docs == nil {
			continue
		}
		keys[k] = nil
		var withdrawals []info.Artifact
		var docs []document
		for _, st := range in.docs.Latest { // in the order they were issued
			if st.BodyHash == b.c.BodyHash && st.Withdrawn {
				withdrawals = append(withdrawals, info.Artifact{Kind: info.KindWithdrawal, Statement: b64(st.Statement), Signature: b64(st.Signature)})
			}
		}
		for _, a := range in.docs.Shared {
			st, ok := latest[a.IssuerID]
			if a.BodyHash != b.c.BodyHash || !ok || st.Withdrawn {
				continue
			}
			docs = append(docs, document{created: a.CreatedAt.UnixNano(), id: a.ID,
				superseded: slices.ContainsFunc(in.docs.Shared, func(o store.Attachment) bool { return o.Supersedes == a.IssuerID && o.BodyHash == a.BodyHash }),
				row: info.Artifact{Kind: a.Kind, MediaType: a.MediaType, Href: info.ArtifactPath(name, a.ContentHash), SHA256: a.ContentHash,
					Size: a.Size, Statement: b64(st.Statement), Signature: b64(st.Signature)}})
		}
		if len(withdrawals)+len(docs) == 0 {
			continue // a build without an info
		}
		file := b.href
		data, cut, err := writeInfo(info.Info{Name: name, Version: b.c.PackageVersion, Platform: b.c.Platform, BodyHash: b.c.BodyHash},
			withdrawals, docs, maxInfo)
		if err != nil {
			refuse(file, err)
			continue
		}
		if cut > 0 {
			log.Warn("index: an info lists fewer documents than the tenant shares (info.max_size)", "channel", snap.Channel.ID, "file", file, "left_out", cut)
		}
		n.infos[k] = &File{Data: data, Sum: info.Sum(data)}
		// what the file lists: the keys of its statements, and its documents' content
		var listed info.Info
		_ = json.Unmarshal(data, &listed)
		for _, a := range listed.Artifacts {
			var st struct {
				Issuer string `json:"issuer"`
				Key    string `json:"key"`
			}
			if raw, err := base64.StdEncoding.DecodeString(a.Statement); err == nil && json.Unmarshal(raw, &st) == nil {
				if p := [2]string{st.Issuer, st.Key}; !slices.Contains(keys[k], p) {
					keys[k] = append(keys[k], p)
				}
			}
			if a.Kind == info.KindWithdrawal {
				continue
			}
			art := n.artifacts[a.SHA256]
			if art == nil {
				art = &Artifact{SHA256: a.SHA256, MediaType: a.MediaType, Size: a.Size}
				for _, d := range in.docs.Shared {
					if d.ContentHash == a.SHA256 {
						art.AttachmentID = d.ID
						break
					}
				}
				n.artifacts[a.SHA256] = art
			}
			art.Public = art.Public || isPublic[k]
		}
	}

	// the parts
	meta, icon := Effective(name, in.meta)
	part := func(builds []served, rows []info.Revoked, withMeta bool) (*File, bool) {
		if len(builds)+len(rows) == 0 {
			return nil, false
		}
		p := info.Part{Name: name, Revoked: rows}
		file := info.PartPath(name)
		var carried [][2]string
		if withMeta {
			p.Meta, p.Icon = meta, icon
			for _, b := range builds {
				k := buildKey{b.c.PackageVersion, b.c.Platform, b.c.BodyHash}
				row := info.Build{Version: k.version, Platform: k.platform, BodyHash: k.body}
				if f := n.infos[k]; f != nil {
					row.Info, row.Href = f.Sum, b.href
					for _, x := range keys[k] {
						if !slices.Contains(carried, x) {
							carried = append(carried, x)
						}
					}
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
		return &File{Data: data, Sum: info.Sum(data), keys: carried}, false
	}
	n.whole, n.refusedWhole = part(all, revoked, true)
	n.public, n.refusedPublic = part(public, publicRevoked, true)
	n.suspended, n.refusedSuspended = part(nil, revoked, false)
	if icon != nil && (n.whole != nil || n.public != nil) {
		n.artifacts[icon.SHA256] = &Artifact{SHA256: icon.SHA256, MediaType: IconMediaType, Size: icon.Size, Public: n.public != nil}
	}
	return n, refused
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// Builder computes and keeps the indexes of the channels asked for.
type Builder struct {
	Store     *store.Store
	Snapshots *release.Snapshots
	// MaxInfo is the size an info is filled to before documents are left out (info.max_size).
	MaxInfo int
	// Refused tells the channel's administrators that a file is not served, and why; nil: only the
	// log says so. It is told once per file and reason, and again after the file was served.
	Refused func(ctx context.Context, c store.Channel, name, file, reason string)
	Log     *slog.Logger

	mu    sync.Mutex
	chans map[string]*state // by channel id
}

// state is a channel's index and what it was computed from.
type state struct {
	mu          sync.Mutex
	idx         *Index
	in          map[string]*input
	infoVersion int64
	refused     map[string]string // by file: the reason told
}

// maxChannels bounds the channels a Builder keeps, as release.Snapshots bounds its snapshots: the
// cache is a speed-up, not a record.
const maxChannels = 4096

// Get answers a signed channel's index for the counters the caller read with the channel row.
func (b *Builder) Get(ctx context.Context, c store.Channel) (*Index, error) {
	snap, err := b.Snapshots.Get(ctx, c)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	if b.chans == nil {
		b.chans = map[string]*state{}
	}
	st := b.chans[c.ID]
	if st == nil {
		if len(b.chans) >= maxChannels {
			for id := range b.chans {
				delete(b.chans, id)
				break
			}
		}
		st = &state{refused: map[string]string{}}
		b.chans[c.ID] = st
	}
	b.mu.Unlock()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.idx != nil && st.idx.Snap == snap && st.infoVersion >= c.InfoVersion {
		return st.idx, nil
	}
	// one caller's cancellation must not fail the others waiting for the same index
	idx, in, err := b.build(context.WithoutCancel(ctx), st, c, snap)
	if err != nil {
		return nil, err
	}
	st.idx, st.in, st.infoVersion = idx, in, max(st.infoVersion, c.InfoVersion)
	return idx, nil
}

func (b *Builder) log() *slog.Logger {
	if b.Log != nil {
		return b.Log
	}
	return slog.Default()
}

// build computes a channel's index: every name's when the snapshot moved or nothing is held, else
// only the names marked since the count held.
func (b *Builder) build(ctx context.Context, st *state, c store.Channel, snap *release.Snapshot) (*Index, map[string]*input, error) {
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
	var stale []string // the names to read again
	switch {
	case st.idx == nil:
		// everything, in three reads
		metas, err := b.Store.EntryMetas(ctx, c.TenantID, c.PackageType)
		if err != nil {
			return nil, nil, err
		}
		docs, err := b.Store.InfoDocuments(ctx, c.TenantID, c.PackageType, nil)
		if err != nil {
			return nil, nil, err
		}
		for _, n := range names {
			src := snap.Selected[n]
			in[n] = &input{source: src, meta: metas[[2]string{src, n}], docs: docs[n]}
		}
	default:
		marked := map[string]bool{}
		if st.infoVersion < c.InfoVersion {
			list, err := b.Store.InfoNamesSince(ctx, c.ID, st.infoVersion)
			if err != nil {
				return nil, nil, err
			}
			for _, n := range list {
				marked[n] = true
			}
		}
		for _, n := range names {
			// a name new to the channel, or held by another source now, is read too
			if old := st.in[n]; old != nil && !marked[n] && old.source == snap.Selected[n] {
				in[n] = old
			} else {
				stale = append(stale, n)
			}
		}
		docs, err := b.Store.InfoDocuments(ctx, c.TenantID, c.PackageType, stale)
		if err != nil {
			return nil, nil, err
		}
		for _, n := range stale {
			x := &input{source: snap.Selected[n], docs: docs[n]}
			if x.source != "" {
				if x.meta, _, err = b.Store.EntryMeta(ctx, c.TenantID, c.PackageType, x.source, n); err != nil {
					return nil, nil, err
				}
			}
			in[n] = x
		}
	}
	if st.idx == nil || st.infoVersion < c.InfoVersion {
		keys, err := b.Store.AttestationKeys(ctx, c.TenantID)
		if err != nil {
			return nil, nil, err
		}
		idx.keys = make(map[string][]byte, len(keys))
		for _, k := range keys {
			idx.keys[k.Fingerprint] = k.PublicKey
		}
	} else {
		idx.keys = st.idx.keys
	}

	again := st.idx == nil || st.idx.Snap != snap // every part, from memory
	for _, n := range names {
		if !again && !slices.Contains(stale, n) {
			idx.names[n] = st.idx.names[n]
			continue
		}
		nm, refused := compute(snap, n, in[n], revoked[n], publicRevoked[n], b.MaxInfo, b.log())
		idx.names[n] = nm
		// told once per file and reason; a file served again is told anew the next time
		now := map[string]string{}
		for _, r := range refused {
			key := n + "\x00" + r.file
			if told, again := now[key]; again && told == r.reason || st.refused[key] == r.reason {
				now[key] = r.reason
				continue // the part's other variant, or told before
			}
			now[key] = r.reason
			b.log().Error("index: a file is not served", "channel", c.ID, "name", n, "file", r.file, "reason", r.reason)
			if b.Refused != nil {
				b.Refused(ctx, c, n, r.file, r.reason)
			}
		}
		for key := range st.refused {
			if strings.HasPrefix(key, n+"\x00") {
				delete(st.refused, key)
			}
		}
		maps.Copy(st.refused, now)
	}
	return idx, in, nil
}
