package info

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Part is a name's part: the entry's metadata, the builds the channel serves at a path, and the
// builds it took back. It is plain JSON, bound by its hash in the root. Frozen in every major: v,
// name, revoked.
type Part struct {
	V    int64  `json:"v"`
	Name string `json:"name"`
	// Revoked are the builds the channel took back. A newer part that no longer lists one says
	// nothing about it: absence means nothing.
	Revoked []Revoked `json:"revoked"`
	Meta    *Meta     `json:"meta,omitempty"`
	Icon    *Ref      `json:"icon,omitempty"`
	Builds  []Build   `json:"builds,omitempty"`

	// Skipped is what a reader left out of a part it read: Revoked, Icons, Builds, Infos, Members.
	Skipped Skipped `json:"-"`
}

// Revoked is a build the channel took back (spec 0039's row, without the name): its strongest
// state and that state's reason. Frozen in every major: version, platform, body_hash, state. The
// reason is not: one that does not read is an empty reason. A reader that does not know the state
// takes it as a yank (spec 0046); the state is answered as written.
type Revoked struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
	BodyHash string `json:"body_hash"`
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
}

// Meta is an entry's metadata: text and addresses only, every member optional. The values are as
// their source wrote them: a reader passes each through the checks an administrator's write passes
// before it keeps or shows one.
type Meta struct {
	Summary    string `json:"summary,omitempty"`
	Docs       string `json:"docs,omitempty"`
	Homepage   string `json:"homepage,omitempty"`
	Repository string `json:"repository,omitempty"`
	License    string `json:"license,omitempty"`
}

// Ref names an artifact: where it is, the hash of its bytes and its size. A reader reads no more
// than Size before it hashes.
type Ref struct {
	Href   string `json:"href"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func (r Ref) check() error {
	if err := CheckArtifactHref(r.Href); err != nil {
		return err
	}
	if !hashRE.MatchString(r.SHA256) || r.Size <= 0 {
		return errors.New("an artifact is {href, sha256, size}")
	}
	return nil
}

// readRef reads an artifact's reference from its members; ok is false for one that does not read
// or is outside the grammar.
func readRef(o object) (Ref, bool) {
	href, ok1 := decode[string](o["href"])
	sum, ok2 := decode[string](o["sha256"])
	size, ok3 := decode[int64](o["size"])
	r := Ref{Href: href, SHA256: sum, Size: size}
	return r, ok1 && ok2 && ok3 && r.check() == nil
}

// Build is a build the channel serves at a path. Info and Href are the hash and the place of its
// info; a build without an info has neither.
type Build struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
	BodyHash string `json:"body_hash"`
	Info     string `json:"info,omitempty"`
	Href     string `json:"href,omitempty"`
}

// SortBuilds puts a part's builds in the order every writer writes them: by version, platform and
// body hash, each in byte order. A server and a static tree that hold the same builds then write
// the same part, byte for byte.
func SortBuilds(builds []Build) {
	slices.SortFunc(builds, func(a, b Build) int {
		return cmp.Or(cmp.Compare(a.Version, b.Version), cmp.Compare(a.Platform, b.Platform), cmp.Compare(a.BodyHash, b.BodyHash))
	})
}

// ChooseHref answers, of the paths one build's info is served at, the one its part names, for every
// writer the same: a versioned path before a flat one (a flat path is the next version's
// tomorrow), then the first in byte order. hrefs is not empty.
func ChooseHref(hrefs []string) string {
	return slices.MinFunc(hrefs, func(a, b string) int {
		return cmp.Or(cmp.Compare(strings.Count(b, "/"), strings.Count(a, "/")), cmp.Compare(a, b))
	})
}

// checkInfo checks a build's reference to its info: both members or neither.
func (b Build) checkInfo(name string) error {
	if b.Info == "" && b.Href == "" {
		return nil
	}
	if !hashRE.MatchString(b.Info) {
		return errors.New("a build's info is the hash of its info's bytes, with its href")
	}
	return CheckInfoHref(b.Href, name)
}

// Encode writes a part as the canonical JSON a writer serves, whose hash the root names. A writer's
// part passes whole: each revoked row in the grammar with a state a reader can word
// ([a-z][a-z0-9_-]{0,15}), the icon, each build and its info. A part over the format's size is
// ErrSize: its writer cuts builds, never revoked rows, or does not serve it.
func (p Part) Encode() ([]byte, error) {
	bad := func(format string, a ...any) ([]byte, error) { return nil, malformed(format, a...) }
	if p.V != Major {
		return bad("a part is written with v %d", Major)
	}
	if !ValidName(p.Name) {
		return bad("name")
	}
	revoked := make([]Revoked, 0, len(p.Revoked)) // frozen: always there
	for _, r := range p.Revoked {
		if !validBuild(r.Version, r.Platform, r.BodyHash) || !stateRE.MatchString(r.State) {
			return bad("revoked: %q %q %q", r.Version, r.Platform, r.State)
		}
		revoked = append(revoked, r)
	}
	p.Revoked = revoked
	if p.Icon != nil {
		if err := p.Icon.check(); err != nil {
			return bad("icon: %v", err)
		}
	}
	if p.Meta != nil && *p.Meta == (Meta{}) {
		p.Meta = nil
	}
	for _, b := range p.Builds {
		if !validBuild(b.Version, b.Platform, b.BodyHash) {
			return bad("builds: %q %q", b.Version, b.Platform)
		}
		if err := b.checkInfo(p.Name); err != nil {
			return bad("builds: %s %s: %v", b.Version, b.Platform, err)
		}
	}
	return encode(p)
}

// DecodePart reads the part a root names: the bytes are at most the format's size (ErrSize) and
// are the ones the root's hash names (ErrHash), and the part is of the root's name (ErrMalformed,
// as for a frozen member that does not read). The rest is read by the package's reading rule, item
// by item. A part of a higher major is ErrNewer with its frozen members: v, name, and its revoked
// rows, which still apply.
func DecodePart(data []byte, want RootName) (Part, error) {
	if err := bound(data, want.SHA256); err != nil {
		return Part{}, err
	}
	o, v, err := parse(data)
	if err != nil {
		return Part{}, err
	}
	p := Part{V: v}
	if p.Name, err = frozenString(o, "name"); err != nil {
		return Part{}, err
	}
	if p.Name != want.Name || !ValidName(p.Name) {
		return Part{}, malformed("the part is not of %s", want.Name)
	}
	rows, err := frozenList(o, "revoked")
	if err != nil {
		return Part{}, err
	}
	p.Revoked = make([]Revoked, 0, len(rows))
	for _, raw := range rows {
		// a row is read by its own frozen members; one that does not read takes no other with it
		row, ok := asObject(raw)
		version, ok1 := decode[string](row["version"])
		platform, ok2 := decode[string](row["platform"])
		body, ok3 := decode[string](row["body_hash"])
		state, ok4 := decode[string](row["state"])
		if !ok || !ok1 || !ok2 || !ok3 || !ok4 || !validBuild(version, platform, body) {
			p.Skipped.Revoked++
			continue
		}
		reason, _ := decode[string](row["reason"]) // not frozen: one that does not read is empty
		p.Revoked = append(p.Revoked, Revoked{Version: version, Platform: platform, BodyHash: body, State: state, Reason: reason})
	}
	if v > Major {
		return p, fmt.Errorf("%w: a part of v %d", ErrNewer, v)
	}
	if raw, has := o["meta"]; has {
		if m, ok := asObject(raw); ok {
			meta := Meta{Summary: optional[string](m, "summary", &p.Skipped), Docs: optional[string](m, "docs", &p.Skipped),
				Homepage: optional[string](m, "homepage", &p.Skipped), Repository: optional[string](m, "repository", &p.Skipped),
				License: optional[string](m, "license", &p.Skipped)}
			if meta != (Meta{}) {
				p.Meta = &meta
			}
		} else {
			p.Skipped.Members++
		}
	}
	if raw, has := o["icon"]; has {
		icon, _ := asObject(raw)
		if ref, ok := readRef(icon); ok {
			p.Icon = &ref
		} else {
			p.Skipped.Icons++
		}
	}
	for _, raw := range optional[[]json.RawMessage](o, "builds", &p.Skipped) {
		row, ok := asObject(raw)
		version, ok1 := decode[string](row["version"])
		platform, ok2 := decode[string](row["platform"])
		body, ok3 := decode[string](row["body_hash"])
		if !ok || !ok1 || !ok2 || !ok3 || !validBuild(version, platform, body) {
			p.Skipped.Builds++
			continue
		}
		b := Build{Version: version, Platform: platform, BodyHash: body}
		_, hasInfo := row["info"]
		_, hasHref := row["href"]
		if hasInfo || hasHref {
			info, ok1 := decode[string](row["info"])
			href, ok2 := decode[string](row["href"])
			if b.Info, b.Href = info, href; !ok1 || !ok2 || b.checkInfo(p.Name) != nil {
				b.Info, b.Href = "", "" // the build stands, without an info
				p.Skipped.Infos++
			}
		}
		p.Builds = append(p.Builds, b)
	}
	return p, nil
}
