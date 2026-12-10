// Package credspec checks a credential row's members (spec 0049, simplified by spec 0053 phase
// 5b-4): the checks credential.Service makes of a row, in a package the configuration's bootstrap
// section (spec 0053 phase 5c-6) uses too. It decides nothing about what exists.
package credspec

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec is what an administrator states of a credential row.
type Spec struct {
	Name, TokenURL, ClientID, Scope, Audience, Prefix string
	AllowPublic                                       bool
}

// Reserved is no credential's name, a file entry's or a row's: the API's route of the server's
// client key (spec 0053 phase 5b-4).
const Reserved = "client-key"

// Name is a credential's name's grammar.
var Name = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// Lengths are the columns' widths.
const (
	maxURL   = 1024
	maxID    = 255
	maxScope = 1024
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{store.ErrInvalid}, args...)...)
}

// Check is the grammar of every member (allowHTTP: egress.allow_loopback_http, the dev profile, lets
// token_url be http to loopback).
func Check(sp Spec, allowHTTP bool) error {
	if !Name.MatchString(sp.Name) {
		return invalid("a credential's name must match [a-z][a-z0-9-]{0,31}")
	}
	if sp.Name == Reserved {
		return invalid("%s is the route of the server's client key, no credential's name", sp.Name)
	}
	if err := checkTokenURL(sp.TokenURL, allowHTTP); err != nil {
		return err
	}
	if err := checkPrefix(sp.Prefix); err != nil {
		return err
	}
	if sp.ClientID == "" || len(sp.ClientID) > maxID || !printable(sp.ClientID) {
		return invalid("client_id is 1 to %d bytes of printable ASCII without a space", maxID)
	}
	if len(sp.Audience) > maxID || !printable(sp.Audience) {
		return invalid("audience is at most %d bytes of printable ASCII without a space", maxID)
	}
	if sp.Scope != "" {
		if len(sp.Scope) > maxScope || slices.ContainsFunc(strings.Split(sp.Scope, " "), func(t string) bool { return !scopeToken(t) }) {
			return invalid("scope is scope tokens separated by single spaces, at most %d bytes", maxScope)
		}
	}
	return nil
}

// printable reports printable ASCII without a space (%x21-7E): no control character reaches the
// form, an event or a log.
func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// plainAuthority reports a URL whose authority (between "//" and the path) holds no "%": Go's
// parser decodes one there, and a host could then carry a control character or bytes that are not
// UTF-8 into a host member, an event, a record, the operator's table or a log.
func plainAuthority(raw string) bool {
	_, rest, ok := strings.Cut(raw, "//")
	if !ok {
		return false
	}
	authority, _, _ := strings.Cut(rest, "/")
	return !strings.Contains(authority, "%")
}

// checkTokenURL is token_url's grammar: an https URL with a host, no user info, no query, no
// fragment, no "..", no percent-encoding in the host, at most 1,024 bytes; http to a loopback
// address or localhost when allowHTTP.
func checkTokenURL(raw string, allowHTTP bool) error {
	bad := func(why string) error { return invalid("token_url %s", why) }
	if raw == "" || len(raw) > maxURL || !printable(raw) {
		return bad(fmt.Sprintf("is 1 to %d bytes of printable ASCII without a space", maxURL))
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" || u.Hostname() == "" {
		return bad("is not an absolute URL")
	}
	if !plainAuthority(raw) {
		return bad("takes no percent-encoding in its host")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(raw, "?#") {
		return bad("takes no user info, query or fragment")
	}
	if slices.Contains(strings.Split(u.Path, "/"), "..") || slices.Contains(strings.Split(u.EscapedPath(), "/"), "..") {
		return bad("takes no \"..\"")
	}
	switch u.Scheme {
	case "https":
	case "http":
		a, err := netip.ParseAddr(u.Hostname())
		if !allowHTTP || (err != nil || !a.Unmap().IsLoopback()) && !strings.EqualFold(u.Hostname(), "localhost") {
			return bad("must be https")
		}
	default:
		return bad("must be https")
	}
	return nil
}

// checkPrefix is prefix's grammar, a configured credential's (httpsPrefix): an https URL without
// user info, query, fragment or "..", at most 1,024 bytes.
func checkPrefix(raw string) error {
	bad := invalid("prefix must be an https URL without user info, query, fragment, \"..\" or a percent-encoded host, of at most %d bytes", maxURL)
	if raw == "" || len(raw) > maxURL || !printable(raw) || strings.ContainsAny(raw, "?#") || !plainAuthority(raw) {
		return bad
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" ||
		u.Fragment != "" || strings.Contains(u.Path, "..") {
		return bad
	}
	return nil
}

// scopeToken reports one RFC 6749 scope token: %x21 / %x23-5B / %x5D-7E, at least one.
func scopeToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}
