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
// leaves out only what a reader loses nothing by: a part's builds. What only takes away is never
// left out: when a part's revoked rows do not fit by themselves, the file is not written at all
// (ErrSize), and the writer says why. (An info lists nothing yet, so it has nothing to cut.)

// encodedSize is what a list item adds to a file: its canonical JSON and the comma before it. The
// plain encoding is never shorter than the canonical one, so a file filled by it fits.
func encodedSize(v any) int {
	b, _ := json.Marshal(v)
	return len(b) + 1
}

// writePart encodes a name's part with as many of its builds as fit in the format's size, and
// answers how many it left out: those of the oldest versions first. The builds are written in the
// order every writer writes them (info.SortBuilds). The revoked rows, the metadata and the icon
// are all written; a part they do not fit in is ErrSize.
func writePart(p info.Part) (data []byte, cut int, err error) {
	p.V = info.Major
	info.SortBuilds(p.Builds)
	if data, err = p.Encode(); err == nil || !errors.Is(err, info.ErrSize) || len(p.Builds) == 0 {
		return data, 0, err
	}
	// what stays: the newest versions, as versions are numbered
	all := slices.Clone(p.Builds)
	slices.SortFunc(all, func(a, b info.Build) int {
		return cmp.Or(store.CompareVersions(a.Version, b.Version), cmp.Compare(a.Platform, b.Platform), cmp.Compare(a.BodyHash, b.BodyHash))
	})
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
		p.Builds = slices.Clone(all[len(all)-n:])
		info.SortBuilds(p.Builds)
		data, err = p.Encode()
		if err == nil || !errors.Is(err, info.ErrSize) || n == 0 {
			return data, len(all) - n, err
		}
	}
}
