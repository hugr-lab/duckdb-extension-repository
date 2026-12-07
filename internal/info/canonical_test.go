package info

import (
	"testing"
	"time"
)

// RFC 8785's rules on what the formats carry: members sorted by UTF-16 code units, the shortest
// string escapes, integers only.
func TestCanonicalize(t *testing.T) {
	for in, want := range map[string]string{
		`{"b":1, "a":[true,null,"x"]}`:  `{"a":[true,null,"x"],"b":1}`,
		`{"€":1,"😀":2,"a":3}`:           `{"a":3,"€":1,"😀":2}`, // U+20AC < U+D83D (a surrogate) in UTF-16
		`{"s":"\u0001\n\"\\ </>&é"}`:    `{"s":"\u0001\n\"\\` + " " + `</>&é"}`,
		`{"n":-9007199254740992,"m":0}`: `{"m":0,"n":-9007199254740992}`,
		// U+FF61 sorts before U+1F600 by code point, after it by UTF-16 code units (0xFF61 > 0xD83D)
		"{\"\uff61\":1,\"\U0001f600\":2}":          "{\"\U0001f600\":2,\"\uff61\":1}",
		`{"nested":{"z":{"y":1,"x":2},"a":"b"}}  `: `{"nested":{"a":"b","z":{"x":2,"y":1}}}`,
	} {
		got, err := Canonicalize([]byte(in))
		if err != nil || string(got) != want {
			t.Errorf("%s: %s %v", in, got, err)
		}
	}
	for _, in := range []string{`{"n":1.5}`, `{"n":1e3}`, `{"n":9007199254740993}`, `{} {}`, `{"a":`} {
		if _, err := Canonicalize([]byte(in)); err == nil {
			t.Errorf("%s accepted", in)
		}
	}
}

// The member-name rule on its own: the documents a signed or bundled format may be.
func TestMemberNames(t *testing.T) {
	for doc, ok := range map[string]bool{
		`{"a":1,"b_2":{"c":[{"d":1},{"d":2}]}}`: true,
		`{}`:                                    true,
		`[{"a":1},{"a":1}]`:                     true, // the same name in two objects
		`{"a":{"a":1}}`:                         true,
		`{"A":1}`:                               false,
		`{"a-b":1}`:                             false,
		`{"":1}`:                                false,
		`{"a":1,"a":2}`:                         false,
		`{"a":[{"b":1,"b":2}]}`:                 false,
		"{\"\u212a\":1}":                        false,
		`{"\u0061":1,"a":2}`:                    false, // the same name, one escaped
		`{"a":`:                                 false,
	} {
		if err := MemberNames([]byte(doc)); (err == nil) != ok {
			t.Errorf("%s: %v", doc, err)
		}
	}
}

func TestTimestamp(t *testing.T) {
	at := time.Date(2026, 12, 3, 11, 0, 0, 500, time.FixedZone("CET", 3600))
	if got := Timestamp(at); got != "2026-12-03T10:00:00Z" {
		t.Fatalf("UTC to the second: %s", got)
	}
}
