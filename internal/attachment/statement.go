package attachment

import (
	"context"
	"crypto/rsa"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/statement"
)

// Signed statements (spec 0011 phase 1b): what a source says about a document. The format, its
// canonical form, the member-name rule, signing and verification are internal/statement's, a leaf
// package the index's formats (internal/info, spec 0050) build on too; the names here are its.

// StatementDomain separates a statement's digest from every other kista signature.
const StatementDomain = statement.Domain

// MaxStatement is a statement's largest encoding.
const MaxStatement = statement.MaxSize

var (
	// ErrStatement is a statement that does not verify or does not parse.
	ErrStatement = statement.ErrStatement
	// ErrMalformed is an authentic statement (its signature verified) whose frozen or known member has
	// the wrong type or is out of its bound (spec 0046): refused for good, never held.
	ErrMalformed = statement.ErrMalformed
	// KindRE is a kind's grammar: what a statement and a plan may name, known here or not.
	KindRE = statement.KindRE
)

// Statement is a statement's fields. A withdrawal carries the document's identity only.
type Statement = statement.Statement

// Timestamp is a statement's time format.
func Timestamp(t time.Time) string { return statement.Timestamp(t) }

// Canonicalize re-encodes a JSON text by RFC 8785 with integers only.
func Canonicalize(raw []byte) ([]byte, error) { return statement.Canonicalize(raw) }

// Sign signs a statement's canonical bytes with an attestation key's signer.
func Sign(ctx context.Context, sg signer.Signer, stmt []byte) ([]byte, error) {
	return statement.Sign(ctx, sg, stmt)
}

// MemberNames checks the member-name rule of kista's signed and bundled JSON (spec 0046).
func MemberNames(data []byte) error { return statement.MemberNames(data) }

// Verify checks a statement against the pinned keys (by fingerprint) and reads it (spec 0046).
func Verify(stmt, sig []byte, pinned map[string]*rsa.PublicKey) (Statement, error) {
	return statement.Verify(stmt, sig, pinned)
}

// Waiting reasons (spec 0046): why a verified statement is passed over until this kista is
// upgraded. An export feed keeps the statement under its reason, and a bundle carries the reason as
// the statement's note.
const (
	WaitNewer    = "newer"            // a statement format above the one this binary reads
	WaitKind     = "unknown kind"     // a kind this binary does not know
	WaitMedia    = "media type"       // a media type the kind does not take here
	WaitDocument = "document version" // a document version this binary does not read
)

// Waits reports whether a word is a waiting reason.
func Waits(word string) bool {
	return word == WaitNewer || word == WaitKind || word == WaitMedia || word == WaitDocument
}

// OlderThanSource says, from what a feed passed over by each body's last reason, that this kista
// is older than the feed's source (spec 0046), or nothing: for the administrators' view.
func OlderThanSource(waiting map[string]int) string {
	why, n := reasons(waiting)
	if n == 0 {
		return ""
	}
	return "This kista is older than its source: documents wait for an upgrade (" + why + ")."
}

// ExporterOlderThanSource says, from the statements a bundle-mode feed received without content
// because the exporting kista could not read them, that the exporting kista is the older one (spec
// 0046), or nothing. This kista reads them: it asks for them again with every plan.
func ExporterOlderThanSource(waiting map[string]int) string {
	why, n := reasons(waiting)
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("The exporting kista is older than its source: %d statements arrived without content (%s).", n, why)
}

func reasons(waiting map[string]int) (string, int) {
	var why []string
	total := 0
	for w, n := range waiting {
		if n > 0 && w != "" {
			why = append(why, "`"+w+"`")
			total += n
		}
	}
	sort.Strings(why)
	return strings.Join(why, ", "), total
}

// ReaderLevel is what this binary reads of a feed (spec 0046): raised whenever the kinds, the media
// types, a readable document version or the statement format's major grow, so that a feed takes
// again what an older binary passed over. 2: the kind report (spec 0045).
const ReaderLevel = 2
