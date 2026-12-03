package info

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hugr-lab/duckdb-extension-repository/internal/statement"
)

// KindWithdrawal is the kind of an artifact that is an issuer's signed withdrawal statement: it
// carries no document.
const KindWithdrawal = "withdrawal"

// Info is a build's info: the documents about that build, each with its issuer's signed statement.
// One build serves several DuckDB versions, so an info names none and is the same at each path. It
// is plain JSON, bound by its hash in its name's part. Frozen in every major: v, name, version,
// platform, body_hash.
type Info struct {
	V         int64      `json:"v"`
	Name      string     `json:"name"`
	Version   string     `json:"version"`
	Platform  string     `json:"platform"`
	BodyHash  string     `json:"body_hash"`
	Artifacts []Artifact `json:"artifacts,omitempty"`

	// Skipped is what a reader left out of an info it read: Artifacts, Members.
	Skipped Skipped `json:"-"`
}

// Artifact is a document about the build, or a withdrawal. A document carries the statement its
// issuer signed, unchanged, with where its content is; a withdrawal the issuer's signed withdrawal
// statement alone. Statement and Signature are standard base64.
//
// What a row is, is its signed statement's word, not the row's: Kind and the members about the
// content are unsigned. A reader verifies the statement (Signed, statement.Verify) and asks Bind,
// which answers whether it is a withdrawal.
type Artifact struct {
	Kind      string `json:"kind"`
	MediaType string `json:"media_type,omitempty"`
	Href      string `json:"href,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Statement string `json:"statement"`
	Signature string `json:"signature"`
}

// Ref is where a document's content is.
func (a Artifact) Ref() Ref { return Ref{Href: a.Href, SHA256: a.SHA256, Size: a.Size} }

// Signed decodes the statement's exact bytes and its signature, for statement.Verify.
func (a Artifact) Signed() (stmt, signature []byte, err error) {
	if stmt, err = unbase64(a.Statement); err != nil || len(stmt) == 0 {
		return nil, nil, errors.New("the statement is standard base64")
	}
	if len(stmt) > MaxStatement {
		return nil, nil, fmt.Errorf("the statement is at most %d bytes", MaxStatement)
	}
	if signature, err = unbase64(a.Signature); err != nil || len(signature) == 0 {
		return nil, nil, errors.New("the signature is standard base64")
	}
	return stmt, signature, nil
}

// document checks the members about a document's content.
func (a Artifact) document() error {
	if a.MediaType == "" || len(a.MediaType) > statement.MaxMediaType {
		return errors.New("media_type")
	}
	return a.Ref().check()
}

// check is the writer's: a kind, a statement and a signature that decode; a withdrawal carries no
// document, anything else carries one.
func (a Artifact) check() error {
	if !statement.KindRE.MatchString(a.Kind) {
		return errors.New("kind")
	}
	if _, _, err := a.Signed(); err != nil {
		return err
	}
	if a.Kind == KindWithdrawal {
		if a.MediaType != "" || a.Href != "" || a.SHA256 != "" || a.Size != 0 {
			return errors.New("a withdrawal carries no document")
		}
		return nil
	}
	return a.document()
}

// Bind checks a verified statement against the artifact that carries it and the info that lists it
// (spec 0050), and answers whether it is a withdrawal. The statement is verified first
// (statement.Verify, on what Signed answered): nothing of it is read for meaning before.
//
//   - The statement is about the info's build.
//   - A statement that withdraws is a withdrawal, whatever kind the row names and whatever sits
//     beside it: the issuer's signed word is never lost to its unsigned wrapper.
//   - A row of the kind withdrawal whose statement does not withdraw is refused.
//   - A document's kind, media type, hash and size are the statement's: the row cannot relabel a
//     signed document. A statement of a higher major answers its frozen members only, so only its
//     build is compared.
func (a Artifact) Bind(i Info, st statement.Statement) (withdrawal bool, err error) {
	if st.BodyHash != i.BodyHash {
		return false, errors.New("info: the statement is about another build")
	}
	if st.Withdrawn {
		return true, nil
	}
	if a.Kind == KindWithdrawal {
		return false, errors.New("info: the row is a withdrawal, its statement is not")
	}
	if st.Major() > 1 {
		return false, nil
	}
	if st.Kind != a.Kind || st.MediaType != a.MediaType || st.ContentHash != a.SHA256 || st.Size != a.Size {
		return false, errors.New("info: the document is not the one its statement names")
	}
	return false, nil
}

// Encode writes an info as the canonical JSON a writer serves, whose hash its part names. A
// writer's info passes whole. An info over the format's size is ErrSize: its writer cuts documents,
// never withdrawals, or does not serve it.
func (i Info) Encode() ([]byte, error) {
	if i.V != Major {
		return nil, malformed("an info is written with v %d", Major)
	}
	if !ValidName(i.Name) || !validBuild(i.Version, i.Platform, i.BodyHash) {
		return nil, malformed("name, version, platform, body_hash")
	}
	for n, a := range i.Artifacts {
		if err := a.check(); err != nil {
			return nil, malformed("artifacts[%d]: %v", n, err)
		}
	}
	return encode(i)
}

// DecodeInfo reads the info a part's build names: the bytes are at most the format's size
// (ErrSize) and are the ones the build's hash names (ErrHash), and the info is of that name and
// build (ErrMalformed, as for a frozen member that does not read). An info of a higher major is
// ErrNewer with its frozen members (v, name, version, platform, body_hash).
//
// An artifact is kept whenever its statement and signature decode: the statement says what it is.
// The members about a document's content that are outside the grammar are left out and counted,
// and the row stands as its statement alone: a withdrawal is then still a withdrawal, and a
// document does not bind (Bind). A row of the kind withdrawal never answers a document's members.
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
	for _, raw := range optional[[]json.RawMessage](o, "artifacts", &i.Skipped) {
		row, ok := asObject(raw)
		a := Artifact{}
		var ok1, ok2 bool
		a.Statement, ok1 = decode[string](row["statement"])
		a.Signature, ok2 = decode[string](row["signature"])
		if _, _, err := a.Signed(); !ok || !ok1 || !ok2 || err != nil {
			i.Skipped.Artifacts++
			continue
		}
		if a.Kind, _ = decode[string](row["kind"]); !statement.KindRE.MatchString(a.Kind) {
			a.Kind = "" // unsigned: the statement names the kind
		}
		if a.Kind != KindWithdrawal {
			mt, ok1 := decode[string](row["media_type"])
			ref, ok2 := readRef(row)
			if a.MediaType, a.Href, a.SHA256, a.Size = mt, ref.Href, ref.SHA256, ref.Size; !ok1 || !ok2 || a.document() != nil {
				a.MediaType, a.Href, a.SHA256, a.Size = "", "", "", 0
				i.Skipped.Artifacts++ // no document that can be fetched: kept as its statement
			}
		}
		i.Artifacts = append(i.Artifacts, a)
	}
	return i, nil
}
