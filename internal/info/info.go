// Package info holds the formats of a repository's index (spec 0050): what a repository says about
// its builds beyond their binaries, as one small tree of files under its prefix.
//
//	<prefix>/-/index.info.json                 the root, signed
//	<prefix>/-/index/<name>.info.json          a name's part
//	<dir of the build's file>/<name>.info.json a build's info
//	<prefix>/-/artifacts/<name>/<sha256>       an icon or a document
//
// Only the root is signed: a part is bound by its hash in the root, an info by its hash in its part.
// The package is the formats alone: their types, their canonical encoding, the root's signature,
// the hash binding, the href grammar and the format's size bounds, read under spec 0046's rules. It
// fetches, stores and serves nothing.
//
// Reading follows spec 0046. A file's v is its major: within major 1 unknown members are ignored,
// under the member-name rule (attachment.MemberNames); a higher major answers its frozen members
// only, with ErrNewer. A frozen or known member of the wrong type, and a null anywhere, is
// ErrMalformed: the file is what its source wrote (its signature or its hash say so) and will not
// get better. One item of a list whose value is out of its grammar is left out and counted
// (Skipped), and the rest is read: one unreadable item never hides the others.
package info

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
)

// The format's bounds, the same for every reader and writer (no setting changes them, so none can
// stop a revocation or a withdrawal).
const (
	// MaxSize is the largest root, part or info, in bytes: of the file as it is served.
	MaxSize = 4 << 20
	// MaxHref is the longest href, in bytes.
	MaxHref = 512
	// MaxStatement is the largest statement an info carries (decoded).
	MaxStatement = attachment.MaxStatement
	// Major is the major of the three formats this binary writes and reads whole.
	Major = 1
)

// Where the files are, relative to the repository's prefix.
const (
	// RootPath is the root's.
	RootPath = "-/index.info.json"
	// Suffix ends a part's and an info's file name, after the name.
	Suffix = ".info.json"

	partDir     = "-/index/"
	artifactDir = "-/artifacts/"
)

// PartPath is a name's part.
func PartPath(name string) string { return partDir + name + Suffix }

// ArtifactPath is an icon or a document of a name, by its hash.
func ArtifactPath(name, sha256Hex string) string { return artifactDir + name + "/" + sha256Hex }

var (
	// ErrSize is a file over the format's size (or empty): not read, and never written.
	ErrSize = errors.New("info: the file's size")
	// ErrSignature is a root that does not verify: nothing of it is trusted.
	ErrSignature = errors.New("info: the root's signature")
	// ErrHash is a part or an info whose bytes are not the ones its parent names.
	ErrHash = errors.New("info: the file is not the one its hash names")
	// ErrMalformed is an authentic file (signed, or bound by its hash) that does not parse or whose
	// frozen or known member has the wrong type or is out of its bound.
	ErrMalformed = errors.New("info: the file's members")
	// ErrNewer is a file of a major above the one this binary reads (spec 0046): its frozen members
	// are answered with it, nothing else of it is read.
	ErrNewer = errors.New("info: the file is of a newer format")
)

// UnpinnedError is a root signed by a key its reader does not pin: an ErrSignature that names the
// key, so an upstream can show which one its source now signs with.
type UnpinnedError struct{ Key string }

func (e *UnpinnedError) Error() string {
	return ErrSignature.Error() + ": it is signed by a key that is not pinned (" + e.Key + ")"
}

func (e *UnpinnedError) Unwrap() error { return ErrSignature }

func malformed(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrMalformed, fmt.Sprintf(format, a...))
}

// The grammars of what the files name: an extension's name, version and platform as kista's
// releases have them (internal/release/grammar.go), a package type, a lowercase hex SHA-256.
var (
	nameRE     = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	versionRE  = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)
	platformRE = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	typeRE     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	hashRE     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	keyRE      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

func validVersion(v string) bool { return versionRE.MatchString(v) && v != "." && v != ".." }

// unbase64 decodes standard base64 with its padding and nothing else: Go's strict decoder still
// passes line ends, so they are refused here.
func unbase64(s string) ([]byte, error) {
	if strings.ContainsAny(s, "\r\n") {
		return nil, base64.CorruptInputError(0)
	}
	return base64.StdEncoding.Strict().DecodeString(s)
}

// Sum is the hash a parent names a file by: the lowercase hex SHA-256 of its bytes.
func Sum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// bound checks a part's or an info's bytes against the format's size and the hash its parent names.
func bound(data []byte, sum string) error {
	if len(data) == 0 || len(data) > MaxSize {
		return fmt.Errorf("%w: %d bytes (at most %d)", ErrSize, len(data), MaxSize)
	}
	if !hashRE.MatchString(sum) || Sum(data) != sum {
		return ErrHash
	}
	return nil
}

// parse reads a file's JSON under spec 0046's rules into v1 (major 1: every known member) or into
// frozen (a higher major: the members frozen in every major), and answers its major. The bytes are
// authentic already: every failure is ErrMalformed.
func parse(data []byte, v1, frozen any) (int64, error) {
	if !utf8.Valid(data) {
		return 0, malformed("it is not UTF-8")
	}
	if err := attachment.MemberNames(data); err != nil {
		return 0, malformed("it does not parse, or %v", err)
	}
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(&m); err != nil || m == nil {
		return 0, malformed("it is not a JSON object")
	}
	if d.More() {
		return 0, malformed("data after the JSON object")
	}
	if hasNull(m) {
		return 0, malformed("a null member")
	}
	n, ok := m["v"].(json.Number)
	if !ok {
		return 0, malformed("v")
	}
	v, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil || v < 1 {
		return 0, malformed("v")
	}
	into := v1
	if v > Major {
		into = frozen
	}
	if err := json.Unmarshal(data, into); err != nil {
		return 0, malformed("a member of the wrong type")
	}
	return v, nil
}

func hasNull(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case []any:
		for _, e := range x {
			if hasNull(e) {
				return true
			}
		}
	case map[string]any:
		for _, e := range x {
			if hasNull(e) {
				return true
			}
		}
	}
	return false
}

// encode writes a value as the canonical JSON a writer serves (RFC 8785 with integers only), so
// every replica computes the same bytes and the same hash, and refuses what is over the format's
// size: a writer never serves such a file, and never cuts what only takes away to make it fit.
func encode(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	b, err := attachment.Canonicalize(raw)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxSize {
		return nil, fmt.Errorf("%w: %d bytes (at most %d)", ErrSize, len(b), MaxSize)
	}
	return b, nil
}
