package info

import (
	"slices"
	"testing"
)

// The path a part names for a build served at several: a versioned one before a flat one, then
// byte order. Every writer chooses with it.
func TestChooseHref(t *testing.T) {
	hrefs := []string{"v2.0.1/p/x.info.json", "x/1.0/v2.0.1/p/x.info.json", "v2.0.0/p/x.info.json", "x/1.0/v2.0.0/p/x.info.json"}
	if got := ChooseHref(hrefs); got != "x/1.0/v2.0.0/p/x.info.json" {
		t.Fatal(got)
	}
	if got := ChooseHref(hrefs[:1:1]); got != hrefs[0] {
		t.Fatal(got)
	}
	if got := ChooseHref([]string{hrefs[0], hrefs[2]}); got != hrefs[2] {
		t.Fatal(got)
	}
	slices.Reverse(hrefs)
	if got := ChooseHref(hrefs); got != "x/1.0/v2.0.0/p/x.info.json" {
		t.Fatalf("the choice depends on the order given: %s", got)
	}
}

// The order every writer writes a part's builds in: version, platform, body hash, each in byte
// order (so 1.10 is before 1.9: the order names nothing but the bytes).
func TestSortBuilds(t *testing.T) {
	b := func(version, platform, body string) Build {
		return Build{Version: version, Platform: platform, BodyHash: body}
	}
	want := []Build{b("1.10", "linux_amd64", "a"), b("1.9", "linux_amd64", "a"), b("1.9", "linux_amd64", "b"), b("1.9", "osx_arm64", "a"),
		b("2.0", "linux_amd64", "a")}
	got := []Build{want[3], want[0], want[4], want[2], want[1]}
	SortBuilds(got)
	if !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
}
