package info

import (
	"errors"
	"fmt"
	"strings"
)

// ErrHref is an href outside the grammar: its reader skips it, and fetches nothing.
var ErrHref = errors.New("info: the href")

// CheckHref checks an href (spec 0050): a path relative to the repository's prefix, never to the
// file's own address and never absolute. It is at most MaxHref bytes of segments of
// [A-Za-z0-9._+-] separated by single slashes, none of them "." or "..". So it names no scheme,
// host, port, credentials, query or fragment, carries no escape, and cannot leave the prefix: a
// source cannot send a reader's request, or its credential, elsewhere.
func CheckHref(href string) error {
	if href == "" || len(href) > MaxHref {
		return fmt.Errorf("%w: it is 1 to %d bytes", ErrHref, MaxHref)
	}
	for seg := range strings.SplitSeq(href, "/") {
		if seg == "" {
			return fmt.Errorf("%w: it is relative to the repository's prefix, without an empty segment", ErrHref)
		}
		if seg == "." || seg == ".." {
			return fmt.Errorf("%w: no segment is a dot or two", ErrHref)
		}
		for i := 0; i < len(seg); i++ {
			if !hrefByte(seg[i]) {
				return fmt.Errorf("%w: a segment is of [A-Za-z0-9._+-]", ErrHref)
			}
		}
	}
	return nil
}

func hrefByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '+' || c == '-'
}

// CheckInfoHref checks the href of a build's info: an href that ends in /<name>.info.json and is
// not under -/, where the index's own files are (an info is beside its build's file).
func CheckInfoHref(href, name string) error {
	if err := CheckHref(href); err != nil {
		return err
	}
	if !ValidName(name) || !strings.HasSuffix(href, "/"+name+Suffix) {
		return fmt.Errorf("%w: an info's ends in /<name>%s", ErrHref, Suffix)
	}
	if strings.HasPrefix(href, "-/") {
		return fmt.Errorf("%w: an info is beside its build, not under -/", ErrHref)
	}
	return nil
}

// CheckArtifactHref checks the href of an icon or a document: an href that begins with
// -/artifacts/.
func CheckArtifactHref(href string) error {
	if err := CheckHref(href); err != nil {
		return err
	}
	if !strings.HasPrefix(href, artifactDir) {
		return fmt.Errorf("%w: an artifact's begins with %s", ErrHref, artifactDir)
	}
	return nil
}
