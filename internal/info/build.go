package info

import (
	"fmt"
)

// Info is a build's info: what the repository says about that build. One build serves several
// DuckDB versions, so an info names none and is the same at each path. It is plain JSON, bound by
// its hash in its name's part. Frozen in every major: v, name, version, platform, body_hash. The
// documents about a build it once carried with their issuers' signed statements went with the
// statements (spec 0053); unknown members are ignored, so a later release adds them back as members
// of its own.
type Info struct {
	V        int64  `json:"v"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	Platform string `json:"platform"`
	BodyHash string `json:"body_hash"`
}

// Encode writes an info as the canonical JSON a writer serves, whose hash its part names. A
// writer's info passes whole.
func (i Info) Encode() ([]byte, error) {
	if i.V != Major {
		return nil, malformed("an info is written with v %d", Major)
	}
	if !ValidName(i.Name) || !validBuild(i.Version, i.Platform, i.BodyHash) {
		return nil, malformed("name, version, platform, body_hash")
	}
	return encode(i)
}

// DecodeInfo reads the info a part's build names: the bytes are at most the format's size
// (ErrSize) and are the ones the build's hash names (ErrHash), and the info is of that name and
// build (ErrMalformed, as for a frozen member that does not read). An info of a higher major is
// ErrNewer with its frozen members (v, name, version, platform, body_hash).
func DecodeInfo(data []byte, name string, want Build) (Info, error) {
	if err := bound(data, want.Info); err != nil {
		return Info{}, err
	}
	o, v, err := parse(data)
	if err != nil {
		return Info{}, err
	}
	i := Info{V: v}
	for _, m := range []struct {
		name string
		into *string
	}{{"name", &i.Name}, {"version", &i.Version}, {"platform", &i.Platform}, {"body_hash", &i.BodyHash}} {
		if *m.into, err = frozenString(o, m.name); err != nil {
			return Info{}, err
		}
	}
	if i.Name != name || i.Version != want.Version || i.Platform != want.Platform || i.BodyHash != want.BodyHash ||
		!ValidName(i.Name) || !validBuild(i.Version, i.Platform, i.BodyHash) {
		return Info{}, malformed("the info is of another build than the one its part names")
	}
	if v > Major {
		return i, fmt.Errorf("%w: an info of v %d", ErrNewer, v)
	}
	return i, nil
}
