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
// fetches, stores and serves nothing, and imports no store, service or configuration (a test holds
// that), so any of them may import it.
//
// # Reading
//
// A file is refused whole only for what makes it untrustworthy or unidentifiable:
//
//   - its size, its signature (a root) or its hash (a part, an info);
//   - bytes that are not one JSON object in UTF-8, or that break the member-name rule
//     (statement.MemberNames: every member name at every depth is [a-z0-9_]{1,64}, none twice), in
//     every major: without it two readers could read the same bytes differently;
//   - a frozen member that is missing or of the wrong type, or that names another file than the one
//     its parent names.
//
// Everything else degrades item by item, the same in major 1 and above it, and is counted
// (Skipped): a non-frozen member of the wrong type (a null too) is taken as absent; a list item
// outside its grammar, or that does not read, is left out; unknown members are ignored. So a
// revocation or a withdrawal is never lost to an unrelated defect in the same file. A file of a
// higher major answers its frozen members with ErrNewer, and nothing else of it is read.
//
// # Writing
//
// A writer's file passes every check whole or is not written (ErrMalformed), is canonical JSON, so
// every replica computes the same bytes and hash, never carries a null (a list that is required is
// [], anything else without a value is left out), and is never over the format's size (ErrSize).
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

	"github.com/hugr-lab/duckdb-extension-repository/internal/statement"
)

// The format's bounds, the same for every reader and writer (no setting changes them, so none can
// stop a revocation or a withdrawal).
const (
	// MaxSize is the largest root, part or info, in bytes: of the file as it is served.
	MaxSize = 4 << 20
	// MaxHref is the longest href, in bytes.
	MaxHref = 512
	// MaxStatement is the largest statement an info carries (decoded).
	MaxStatement = statement.MaxSize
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
	// ErrMalformed is an authentic file (signed, or bound by its hash) that does not parse, breaks
	// the member-name rule, or whose frozen member is missing, of the wrong type or another file's.
	// It will not get better. It is also a value a writer refuses to write.
	ErrMalformed = errors.New("info: the file's members")
	// ErrNewer is a file of a major above the one this binary reads (spec 0046): its frozen members
	// are answered with it, nothing else of it is read.
	ErrNewer = errors.New("info: the file is of a newer format")
)

// UnpinnedError is a root signed by a key its reader does not pin: an ErrSignature that names the
// key, so an upstream can show which one its source now signs with. The fingerprint is the file's
// own claim, in a fingerprint's grammar: nothing verified it.
type UnpinnedError struct{ Key string }

func (e *UnpinnedError) Error() string {
	return ErrSignature.Error() + ": it is signed by a key that is not pinned (" + e.Key + ")"
}

func (e *UnpinnedError) Unwrap() error { return ErrSignature }

func malformed(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrMalformed, fmt.Sprintf(format, a...))
}

// Skipped counts what a reader left out of a file it read, by what it was. It is never written.
type Skipped struct {
	// Members: non-frozen members of the wrong type (a null too), taken as absent.
	Members int
	// Names: a root's names outside the grammar. A root with one does not list all of its names.
	Names int
	// Issuers: a root's issuer rows that do not read, are out of bound or repeat an identity.
	Issuers int
	// Revoked: a part's revoked rows that do not read or are outside the grammar.
	Revoked int
	// Icons: a part's icon that does not read or is outside the grammar.
	Icons int
	// Builds: a part's builds that do not read or are outside the grammar.
	Builds int
	// Infos: builds kept without the reference to their info, which was outside the grammar.
	Infos int
	// Artifacts: an info's artifacts left out (no statement that decodes), and documents kept as
	// their statement alone because where their content is was outside the grammar.
	Artifacts int
}

// Total is everything left out.
func (s Skipped) Total() int {
	return s.Members + s.Names + s.Issuers + s.Revoked + s.Icons + s.Builds + s.Infos + s.Artifacts
}

// The grammars of what the files name: an extension's name, version and platform as kista's
// releases have them (internal/release/grammar.go, whose test ties the two), a package type, a
// lowercase hex SHA-256, a key's fingerprint, a revoked row's state as a writer words it.
var (
	nameRE     = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	versionRE  = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)
	platformRE = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	typeRE     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	hashRE     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	keyRE      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	stateRE    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,15}$`)
)

// ValidName reports whether a name is in the files' grammar for one. It is release's grammar
// without its refusals of names DuckDB never requests: a reader is no stricter than a writer.
func ValidName(name string) bool { return nameRE.MatchString(name) }

// ValidVersion reports whether an extension version is in the files' grammar: release's.
func ValidVersion(v string) bool { return versionRE.MatchString(v) && v != "." && v != ".." }

// ValidPlatform reports whether a platform is in the files' grammar: release's, without its
// refusal of wasm platforms.
func ValidPlatform(p string) bool { return platformRE.MatchString(p) }

func validBuild(version, platform, bodyHash string) bool {
	return ValidVersion(version) && ValidPlatform(platform) && hashRE.MatchString(bodyHash)
}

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

// object is a JSON object's members, each as its bytes: a member is read by itself, so one that
// does not read takes nothing else with it.
type object map[string]json.RawMessage

// parse reads a file's JSON as an object and its major. The bytes are authentic already: every
// failure is ErrMalformed.
func parse(data []byte) (object, int64, error) {
	if !utf8.Valid(data) {
		return nil, 0, malformed("it is not UTF-8")
	}
	if err := statement.MemberNames(data); err != nil {
		return nil, 0, malformed("it does not parse, or %v", err)
	}
	o, ok := asObject(data)
	if !ok {
		return nil, 0, malformed("it is not one JSON object")
	}
	v, ok := decode[int64](o["v"])
	if !ok || v < 1 {
		return nil, 0, malformed("v")
	}
	return o, v, nil
}

// asObject reads a JSON object's members, and nothing after it.
func asObject(raw []byte) (object, bool) {
	var o object
	d := json.NewDecoder(bytes.NewReader(raw))
	if err := d.Decode(&o); err != nil || o == nil || d.More() {
		return nil, false
	}
	return o, true
}

// decode reads a member's value as a T: absent, null and another type are all "not a T".
func decode[T any](raw json.RawMessage) (T, bool) {
	var v T
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return v, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if _, isInt := any(v).(int64); isInt {
		// an integer is written as one: no fraction, no exponent, within int64, and not in a string
		// (which Go's decoder would read into a json.Number)
		var n json.Number
		d.UseNumber()
		if err := d.Decode(&n); err != nil || bytes.HasPrefix(bytes.TrimSpace(raw), []byte(`"`)) {
			return v, false
		}
		i, err := strconv.ParseInt(n.String(), 10, 64)
		if err != nil {
			return v, false
		}
		return any(i).(T), true
	}
	if err := d.Decode(&v); err != nil {
		return v, false
	}
	return v, true
}

// frozenString reads a frozen string member: one missing or of another type refuses the file.
func frozenString(o object, name string) (string, error) {
	s, ok := decode[string](o[name])
	if !ok {
		return "", malformed("%s", name)
	}
	return s, nil
}

// frozenList reads a frozen list member, each item as its bytes.
func frozenList(o object, name string) ([]json.RawMessage, error) {
	l, ok := decode[[]json.RawMessage](o[name])
	if !ok {
		return nil, malformed("%s", name)
	}
	return l, nil
}

// optional reads a non-frozen member: absent is its zero; one of another type is taken as absent
// and counted.
func optional[T any](o object, name string, sk *Skipped) T {
	raw, has := o[name]
	if !has {
		var zero T
		return zero
	}
	v, ok := decode[T](raw)
	if !ok {
		sk.Members++
	}
	return v
}

// encode writes a value as the canonical JSON a writer serves (RFC 8785 with integers only), so
// every replica computes the same bytes and the same hash, and refuses what is over the format's
// size: a writer never serves such a file, and never cuts what only takes away to make it fit.
func encode(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	b, err := statement.Canonicalize(raw)
	if err != nil {
		return nil, err
	}
	if bytes.Contains(b, []byte("null")) && hasNull(b) {
		return nil, malformed("a writer writes no null")
	}
	if len(b) > MaxSize {
		return nil, fmt.Errorf("%w: %d bytes (at most %d)", ErrSize, len(b), MaxSize)
	}
	return b, nil
}

// hasNull reports whether a JSON text carries a null value.
func hasNull(b []byte) bool {
	d := json.NewDecoder(bytes.NewReader(b))
	for {
		t, err := d.Token()
		if err != nil {
			return false
		}
		if t == nil {
			return true
		}
	}
}
