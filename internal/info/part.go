package info

import (
	"errors"
	"fmt"
)

// Part is a name's part: the entry's metadata, the builds the channel serves at a path, and the
// builds it took back. It is plain JSON, bound by its hash in the root.
type Part struct {
	V    int64  `json:"v"`
	Name string `json:"name"`
	// Revoked are the builds the channel took back. A newer part that no longer lists one says
	// nothing about it: absence means nothing.
	Revoked []Revoked `json:"revoked"`
	Meta    *Meta     `json:"meta,omitempty"`
	Icon    *Ref      `json:"icon,omitempty"`
	Builds  []Build   `json:"builds,omitempty"`

	// Skipped counts what a reader left out of a part it read: a revoked row, an icon, a build or a
	// build's info outside the grammar. Never written.
	Skipped int `json:"-"`
}

// Revoked is a build the channel took back (spec 0039's row, without the name): its strongest
// state and that state's reason. A reader that does not know the state takes it as a yank (spec
// 0046); the state is answered as written.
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

// Build is a build the channel serves at a path. Info and Href are the hash and the place of its
// info; a build without an info has neither.
type Build struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
	BodyHash string `json:"body_hash"`
	Info     string `json:"info,omitempty"`
	Href     string `json:"href,omitempty"`
}

func validBuild(version, platform, bodyHash string) bool {
	return validVersion(version) && platformRE.MatchString(platform) && hashRE.MatchString(bodyHash)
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

// check bounds a part's members. A writer's part passes whole (strict); a reader leaves out the
// item that does not, and counts it: a build's info outside the grammar leaves the build, without
// an info.
func (p *Part) check(strict bool) error {
	if !nameRE.MatchString(p.Name) {
		return errors.New("name")
	}
	skip := func(err error) error {
		if strict {
			return err
		}
		p.Skipped++
		return nil
	}
	revoked := make([]Revoked, 0, len(p.Revoked))
	for _, r := range p.Revoked {
		if !validBuild(r.Version, r.Platform, r.BodyHash) {
			if err := skip(fmt.Errorf("revoked: %q %q", r.Version, r.Platform)); err != nil {
				return err
			}
			continue
		}
		revoked = append(revoked, r)
	}
	p.Revoked = revoked
	if p.Icon != nil {
		if err := p.Icon.check(); err != nil {
			if err := skip(fmt.Errorf("icon: %w", err)); err != nil {
				return err
			}
			p.Icon = nil
		}
	}
	var builds []Build
	for _, b := range p.Builds {
		if !validBuild(b.Version, b.Platform, b.BodyHash) {
			if err := skip(fmt.Errorf("builds: %q %q", b.Version, b.Platform)); err != nil {
				return err
			}
			continue
		}
		if err := b.checkInfo(p.Name); err != nil {
			if err := skip(fmt.Errorf("builds: %s %s: %w", b.Version, b.Platform, err)); err != nil {
				return err
			}
			b.Info, b.Href = "", ""
		}
		builds = append(builds, b)
	}
	p.Builds = builds
	return nil
}

// Encode writes a part as the canonical JSON a writer serves, whose hash the root names. A part
// over the format's size is ErrSize: its writer cuts builds, never revoked rows, or does not serve
// it.
func (p Part) Encode() ([]byte, error) {
	if p.V != Major {
		return nil, fmt.Errorf("%w: a part is written with v %d", ErrMalformed, Major)
	}
	if p.Revoked == nil {
		p.Revoked = []Revoked{} // frozen: always there
	}
	if err := p.check(true); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMalformed, err)
	}
	return encode(p)
}

// DecodePart reads the part a root names: the bytes are at most the format's size (ErrSize) and
// are the ones the root's hash names (ErrHash), and the part is of the root's name. A part of a
// higher major is ErrNewer with its frozen members (v, name, revoked).
func DecodePart(data []byte, want RootName) (Part, error) {
	if err := bound(data, want.SHA256); err != nil {
		return Part{}, err
	}
	var p Part
	var frozen struct {
		V       int64     `json:"v"`
		Name    string    `json:"name"`
		Revoked []Revoked `json:"revoked"`
	}
	v, err := parse(data, &p, &frozen)
	if err != nil {
		return Part{}, err
	}
	if v > Major {
		p = Part{V: frozen.V, Name: frozen.Name, Revoked: frozen.Revoked}
	}
	if p.Revoked == nil {
		return Part{}, malformed("revoked") // frozen: always there
	}
	if err := p.check(false); err != nil {
		return Part{}, malformed("%v", err)
	}
	if p.Name != want.Name {
		return Part{}, malformed("the part is of %s, not of %s", p.Name, want.Name)
	}
	if v > Major {
		return p, fmt.Errorf("%w: a part of v %d", ErrNewer, v)
	}
	return p, nil
}
