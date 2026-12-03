package info

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckHref(t *testing.T) {
	for _, href := range []string{
		"acl/1.4.2/v2.0.0/linux_amd64/acl.info.json",
		"v2.0.0/linux_amd64/acl.info.json",
		"-/artifacts/acl/" + hashA,
		"a",
		"A-Z_0.9+b/c",
		"...",    // a name of dots that is neither . nor ..
		"a/.b/c", // a dot file
		strings.Repeat("a", MaxHref),
		strings.Repeat("a/", MaxHref/2-1) + "ab",
	} {
		if err := CheckHref(href); err != nil {
			t.Errorf("%q: %v", href, err)
		}
	}
	for name, href := range map[string]string{
		"empty":                 "",
		"over 512 bytes":        strings.Repeat("a", MaxHref+1),
		"absolute path":         "/acl/acl.info.json",
		"a trailing slash":      "acl/",
		"an empty segment":      "acl//acl.info.json",
		"dot":                   "acl/./acl.info.json",
		"dot alone":             ".",
		"dot dot":               "acl/../acl.info.json",
		"dot dot first":         "../acl.info.json",
		"dot dot last":          "acl/..",
		"dot dot alone":         "..",
		"a scheme":              "https://evil.example/acl.info.json",
		"a scheme, no slashes":  "https:acl.info.json",
		"a host":                "//evil.example/acl.info.json",
		"a port":                "evil.example:8443/acl.info.json",
		"credentials":           "user@evil.example/acl.info.json",
		"a query":               "acl/acl.info.json?token=1",
		"a fragment":            "acl/acl.info.json#x",
		"an escape":             "acl/%2e%2e/acl.info.json",
		"an escaped slash":      "acl%2facl.info.json",
		"a backslash":           `acl\..\acl.info.json`,
		"a space":               "acl/acl info.json",
		"a tab":                 "acl/\tacl.info.json",
		"a newline":             "acl/acl.info.json\n",
		"a NUL":                 "acl/acl.info.json\x00",
		"a control":             "acl/\x1bacl.info.json",
		"a tilde":               "~/acl.info.json",
		"a comma":               "a,b",
		"a semicolon parameter": "acl;v=1/acl.info.json",
		"non-ASCII":             "acl/\u0430cl.info.json", // a Cyrillic a
		"a fullwidth dot":       "acl/\uFF0E\uFF0E/acl.info.json",
		"not UTF-8":             "acl/\xff",
	} {
		if err := CheckHref(href); !errors.Is(err, ErrHref) {
			t.Errorf("%s (%q): %v", name, href, err)
		}
	}
}

func TestCheckInfoHref(t *testing.T) {
	for _, href := range []string{"acl/1.4.2/v2.0.0/linux_amd64/acl.info.json", "v2.0.0/linux_amd64/acl.info.json", "x/acl.info.json"} {
		if err := CheckInfoHref(href, "acl"); err != nil {
			t.Errorf("%q: %v", href, err)
		}
	}
	for name, href := range map[string]string{
		"no directory":      "acl.info.json",
		"the name's part":   "-/index/acl.info.json", // under -/ are the index's own files
		"among artifacts":   "-/artifacts/acl/acl.info.json",
		"another name":      "v2.0.0/linux_amd64/tresor.info.json",
		"a longer name":     "v2.0.0/linux_amd64/my_acl.info.json",
		"another suffix":    "v2.0.0/linux_amd64/acl.info.json.gz",
		"the binary":        "v2.0.0/linux_amd64/acl.duckdb_extension.gz",
		"a directory":       "v2.0.0/acl.info.json/x",
		"outside the rules": "v2.0.0/../acl.info.json",
		"absolute":          "https://evil.example/v2.0.0/acl.info.json",
		"empty":             "",
	} {
		if err := CheckInfoHref(href, "acl"); !errors.Is(err, ErrHref) {
			t.Errorf("%s (%q): %v", name, href, err)
		}
	}
	// a name outside the grammar ends no href
	if err := CheckInfoHref("x/a.b.info.json", "a.b"); !errors.Is(err, ErrHref) {
		t.Errorf("a name outside the grammar: %v", err)
	}
}

func TestCheckArtifactHref(t *testing.T) {
	if err := CheckArtifactHref("-/artifacts/acl/" + hashA); err != nil {
		t.Fatal(err)
	}
	for name, href := range map[string]string{
		"elsewhere":         "acl/icon.png",
		"the index":         "-/index/acl.info.json",
		"the directory":     "-/artifacts",
		"an empty artifact": "-/artifacts/",
		"left by dot dot":   "-/artifacts/../../secret",
		"absolute":          "/-/artifacts/acl/" + hashA,
		"a host":            "https://evil.example/-/artifacts/acl/" + hashA,
		"empty":             "",
	} {
		if err := CheckArtifactHref(href); !errors.Is(err, ErrHref) {
			t.Errorf("%s (%q): %v", name, href, err)
		}
	}
}
