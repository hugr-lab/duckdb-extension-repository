package info

import (
	"errors"
	"fmt"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
)

// KindWithdrawal is the kind of an artifact that is an issuer's signed withdrawal statement: it
// carries no document.
const KindWithdrawal = "withdrawal"

// maxMediaType is a media type's longest form: a statement's bound for it.
const maxMediaType = 200

// Info is a build's info: the documents about that build, each with its issuer's signed statement.
// One build serves several DuckDB versions, so an info names none and is the same at each path. It
// is plain JSON, bound by its hash in its name's part.
type Info struct {
	V         int64      `json:"v"`
	Name      string     `json:"name"`
	Version   string     `json:"version"`
	Platform  string     `json:"platform"`
	BodyHash  string     `json:"body_hash"`
	Artifacts []Artifact `json:"artifacts,omitempty"`

	// Skipped counts what a reader left out of an info it read: an artifact outside the grammar.
	// Never written.
	Skipped int `json:"-"`
}

// Artifact is a document about the build, or a withdrawal. A document carries the statement its
// issuer signed, unchanged, with where its content is; a withdrawal the issuer's signed withdrawal
// statement alone. Statement and Signature are standard base64.
type Artifact struct {
	Kind      string `json:"kind"`
	MediaType string `json:"media_type,omitempty"`
	Href      string `json:"href,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Statement string `json:"statement"`
	Signature string `json:"signature"`
}

// Withdrawal reports whether the artifact is a withdrawal.
func (a Artifact) Withdrawal() bool { return a.Kind == KindWithdrawal }

// Ref is where a document's content is.
func (a Artifact) Ref() Ref { return Ref{Href: a.Href, SHA256: a.SHA256, Size: a.Size} }

// Signed decodes the statement's exact bytes and its signature, for attachment.Verify.
func (a Artifact) Signed() (statement, signature []byte, err error) {
	if statement, err = unbase64(a.Statement); err != nil || len(statement) == 0 {
		return nil, nil, errors.New("the statement is standard base64")
	}
	if len(statement) > MaxStatement {
		return nil, nil, fmt.Errorf("the statement is at most %d bytes", MaxStatement)
	}
	if signature, err = unbase64(a.Signature); err != nil || len(signature) == 0 {
		return nil, nil, errors.New("the signature is standard base64")
	}
	return statement, signature, nil
}

func (a Artifact) check() error {
	if !attachment.KindRE.MatchString(a.Kind) {
		return errors.New("kind")
	}
	if _, _, err := a.Signed(); err != nil {
		return err
	}
	if a.Withdrawal() {
		if a.MediaType != "" || a.Href != "" || a.SHA256 != "" || a.Size != 0 {
			return errors.New("a withdrawal carries no document")
		}
		return nil
	}
	if a.MediaType == "" || len(a.MediaType) > maxMediaType {
		return errors.New("media_type")
	}
	return a.Ref().check()
}

// Bind checks a verified statement against the artifact that carries it and the info that lists it
// (spec 0050): the statement is about the info's build, a withdrawal's statement is a withdrawal,
// and a document's kind, media type, hash and size are the statement's. The statement is verified
// first (attachment.Verify): nothing of it is read for meaning before.
func (a Artifact) Bind(i Info, st attachment.Statement) error {
	if st.BodyHash != i.BodyHash {
		return errors.New("info: the statement is about another build")
	}
	if a.Withdrawal() != st.Withdrawn {
		return errors.New("info: a withdrawal is listed as a withdrawal, and nothing else is")
	}
	if st.Withdrawn || st.Major() > 1 {
		return nil // a higher major answers its frozen members only
	}
	if st.Kind != a.Kind || st.MediaType != a.MediaType || st.ContentHash != a.SHA256 || st.Size != a.Size {
		return errors.New("info: the document is not the one its statement names")
	}
	return nil
}

func (i *Info) check(strict bool) error {
	switch {
	case !nameRE.MatchString(i.Name):
		return errors.New("name")
	case !validVersion(i.Version):
		return errors.New("version")
	case !platformRE.MatchString(i.Platform):
		return errors.New("platform")
	case !hashRE.MatchString(i.BodyHash):
		return errors.New("body_hash")
	}
	var artifacts []Artifact
	for n, a := range i.Artifacts {
		if err := a.check(); err != nil {
			if strict {
				return fmt.Errorf("artifacts[%d]: %w", n, err)
			}
			i.Skipped++
			continue
		}
		artifacts = append(artifacts, a)
	}
	i.Artifacts = artifacts
	return nil
}

// Encode writes an info as the canonical JSON a writer serves, whose hash its part names. An info
// over the format's size is ErrSize: its writer cuts documents, never withdrawals, or does not
// serve it.
func (i Info) Encode() ([]byte, error) {
	if i.V != Major {
		return nil, fmt.Errorf("%w: an info is written with v %d", ErrMalformed, Major)
	}
	if err := i.check(true); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrMalformed, err)
	}
	return encode(i)
}

// DecodeInfo reads the info a part's build names: the bytes are at most the format's size
// (ErrSize) and are the ones the build's hash names (ErrHash), and the info is of that name and
// build. An info of a higher major is ErrNewer with its frozen members (v, name, version, platform,
// body_hash).
func DecodeInfo(data []byte, name string, want Build) (Info, error) {
	if err := bound(data, want.Info); err != nil {
		return Info{}, err
	}
	var i Info
	var frozen struct {
		V        int64  `json:"v"`
		Name     string `json:"name"`
		Version  string `json:"version"`
		Platform string `json:"platform"`
		BodyHash string `json:"body_hash"`
	}
	v, err := parse(data, &i, &frozen)
	if err != nil {
		return Info{}, err
	}
	if v > Major {
		i = Info{V: frozen.V, Name: frozen.Name, Version: frozen.Version, Platform: frozen.Platform, BodyHash: frozen.BodyHash}
	}
	if err := i.check(false); err != nil {
		return Info{}, malformed("%v", err)
	}
	if i.Name != name || i.Version != want.Version || i.Platform != want.Platform || i.BodyHash != want.BodyHash {
		return Info{}, malformed("the info is of another build than the one its part names")
	}
	if v > Major {
		return i, fmt.Errorf("%w: an info of v %d", ErrNewer, v)
	}
	return i, nil
}
