package store

import (
	"unicode"
	"unicode/utf8"
)

// Revocation states (spec 0039), strongest first: what a kista's -/revocations route shows of a
// release (spec 0053 phase 5b-1: a remote's are never read or applied here).
const (
	RevokeWithdrawn = "withdrawn"
	RevokeBlocked   = "blocked"
	RevokeYanked    = "yanked"
)

// RevocationRank orders revocation states: withdrawn > blocked > yanked > anything else (0).
func RevocationRank(state string) int {
	switch state {
	case RevokeWithdrawn:
		return 3
	case RevokeBlocked:
		return 2
	case RevokeYanked:
		return 1
	}
	return 0
}

// MaxRevocationReason is the most bytes of a revocation's reason kept.
const MaxRevocationReason = 400

// CleanReason makes a reason storable (spec 0039): printable runes only (others become a
// space), cut at a UTF-8 boundary at most MaxRevocationReason bytes. It never refuses.
func CleanReason(s string) string {
	b := make([]byte, 0, min(len(s), MaxRevocationReason))
	for _, r := range s {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			r = ' '
		}
		if len(b)+utf8.RuneLen(r) > MaxRevocationReason {
			break
		}
		b = utf8.AppendRune(b, r)
	}
	return string(b)
}
