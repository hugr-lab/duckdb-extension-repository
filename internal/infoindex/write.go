package infoindex

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"

	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// The writer's cut (spec 0050, "Sizes"). A root, a part and an info are each at most the format's
// size (info.MaxSize), the same for every reader and writer. A writer whose file would be larger
// leaves out only what a reader loses nothing by: an info's documents, oldest first, then a part's
// builds. What only takes away is never left out: when a part's revoked rows or an info's
// withdrawals do not fit by themselves, the file is not written at all (ErrSize), and the writer
// says why.

// document is a document an info may list: its row, when it was attached, and whether another
// document supersedes it.
type document struct {
	row        info.Artifact
	created    int64 // unix nanoseconds
	id         string
	superseded bool
}

// encodedSize is what a list item adds to a file: its canonical JSON and the comma before it. The
// plain encoding is never shorter than the canonical one, so a file filled by it fits.
func encodedSize(v any) int {
	b, _ := json.Marshal(v)
	return len(b) + 1
}

// writeInfo encodes a build's info with its withdrawals and as many of its documents as fit in
// limit bytes (info.max_size), and answers how many documents it left out. The documents go oldest
// first, a superseded one before any head: a reader that misses one keeps what it has (absence
// means nothing). The withdrawals are all written, whatever limit says; an info they do not fit
// in at the format's size is ErrSize.
func writeInfo(i info.Info, withdrawals []info.Artifact, docs []document, limit int) (data []byte, cut int, err error) {
	i.V = info.Major
	i.Artifacts = withdrawals
	base, err := i.Encode()
	if err != nil {
		return nil, 0, err
	}
	if len(docs) == 0 {
		return base, 0, nil
	}
	// the ones kept: heads before superseded ones, the newest first
	keep := slices.Clone(docs)
	slices.SortFunc(keep, func(a, b document) int {
		if a.superseded != b.superseded {
			if a.superseded {
				return 1
			}
			return -1
		}
		return cmp.Or(cmp.Compare(b.created, a.created), cmp.Compare(b.id, a.id))
	})
	limit = min(limit, info.MaxSize)
	size, n := len(base)+len(`,"artifacts":[]`), 0
	for n < len(keep) {
		if size += encodedSize(keep[n].row); size > limit {
			break
		}
		n++
	}
	for ; ; n-- {
		kept := slices.Clone(keep[:n])
		// as written: the oldest first, so that a document added changes the file's end
		slices.SortFunc(kept, func(a, b document) int { return cmp.Or(cmp.Compare(a.created, b.created), cmp.Compare(a.id, b.id)) })
		i.Artifacts = slices.Clone(withdrawals)
		for _, d := range kept {
			i.Artifacts = append(i.Artifacts, d.row)
		}
		data, err = i.Encode()
		if err == nil || !errors.Is(err, info.ErrSize) || n == 0 {
			return data, len(docs) - n, err
		}
	}
}

// writePart encodes a name's part with as many of its builds as fit in the format's size, and
// answers how many it left out: those of the oldest versions first. The revoked rows, the metadata
// and the icon are all written; a part they do not fit in is ErrSize.
func writePart(p info.Part) (data []byte, cut int, err error) {
	p.V = info.Major
	slices.SortFunc(p.Builds, func(a, b info.Build) int {
		return cmp.Or(store.CompareVersions(a.Version, b.Version), cmp.Compare(a.Platform, b.Platform), cmp.Compare(a.BodyHash, b.BodyHash))
	})
	if data, err = p.Encode(); err == nil || !errors.Is(err, info.ErrSize) || len(p.Builds) == 0 {
		return data, 0, err
	}
	all := p.Builds
	p.Builds = nil
	base, err := p.Encode()
	if err != nil {
		return nil, 0, err
	}
	size, n := len(base)+len(`,"builds":[]`), 0
	for n < len(all) { // from the newest version down
		if size += encodedSize(all[len(all)-1-n]); size > info.MaxSize {
			break
		}
		n++
	}
	for ; ; n-- {
		p.Builds = all[len(all)-n:]
		data, err = p.Encode()
		if err == nil || !errors.Is(err, info.ErrSize) || n == 0 {
			return data, len(all) - n, err
		}
	}
}
