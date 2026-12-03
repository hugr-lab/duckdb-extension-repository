// Package layout is the serving URL layout (spec 0051): where a channel is on a server,
// <public_url>/<tenant>/<channel>, built and parsed in one place. The serving path parser, a bundle
// export's own channels and whatever prints a channel's address read the same rule here, so a second
// form of the prefix (the short one of a single-tenant server) is added in this package alone.
package layout

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Server is one server's layout. The zero value has no public URL: it splits request paths and
// neither prints nor recognises a prefix.
type Server struct {
	base string // the public URL in its normalised form, or "" when there is none
}

// plainAuthority is an authority this package prints: a name or an IPv4 address of ASCII letters,
// digits, '.', '-' and '_', or a bracketed IPv6 address without a zone, and a port of digits.
var plainAuthority = regexp.MustCompile(`^([a-z0-9._-]+|\[[0-9a-f:.]+\])(:[0-9]+)?$`)

// New is the layout of the server at publicURL, which the caller has validated as serve.public_url:
// scheme://host[:port], one trailing slash tolerated. It is normalised once, here: lower case, no
// default port. Any other value gives a layout without a public URL, silently, and so does a host
// that could not be printed back as it is compared: one that is not ASCII (two hosts are never made
// equal by Unicode case folding), one with an escape or a zone, an empty host and an empty port.
func New(publicURL string) Server {
	u, err := url.Parse(strings.TrimSuffix(publicURL, "/"))
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Opaque != "" || u.User != nil || u.Path != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return Server{}
	}
	for i := 0; i < len(u.Host); i++ {
		if u.Host[i] >= 0x80 {
			return Server{}
		}
	}
	host := strings.ToLower(u.Host) // ASCII only
	if !plainAuthority.MatchString(host) {
		return Server{}
	}
	if u.Scheme == "https" {
		host = strings.TrimSuffix(host, ":443")
	} else {
		host = strings.TrimSuffix(host, ":80")
	}
	return Server{base: u.Scheme + "://" + host}
}

// Base is the server's public URL in its normalised form (lower-case host, no default port, no
// trailing slash), or "" when there is none.
func (s Server) Base() string { return s.base }

// Prefix prints a channel's prefix, the string a client registers the channel by: no trailing slash.
// It is false on a server without a public URL, which has no address to print. The names are a
// tenant row's and a channel row's.
func (s Server) Prefix(tenant, channel string) (string, bool) {
	if s.base == "" {
		return "", false
	}
	return s.base + "/" + tenant + "/" + channel, true
}

// ParsePrefix is Prefix's exact inverse: it accepts the strings Prefix prints for a tenant's and a
// channel's name, and no other spelling of them. The scheme and the host in another case, a written
// default port, a trailing slash, an escape, a query: each is another string, and "the form a client
// was given is the form it keeps" (spec 0051). So a prefix of another server, the server's base alone
// and a path under a channel are never a channel's prefix, and nothing is matched by a shorter base.
func (s Server) ParsePrefix(raw string) (tenant, channel string, ok bool) {
	path, found := strings.CutPrefix(raw, s.base+"/")
	if s.base == "" || !found {
		return "", "", false
	}
	tenant, channel, rest, ok := s.Split(strings.Split(path, "/"))
	if !ok || len(rest) != 0 {
		return "", "", false
	}
	return tenant, channel, true
}

// Split is the prefix step of a path under the server's root: the leading segments that name a
// channel, and the rest. Both names pass store.ValidName, so a reserved first segment (api, ui, …),
// an empty one and a dot segment are never a prefix. The rest is a part of segs, not a copy.
func (s Server) Split(segs []string) (tenant, channel string, rest []string, ok bool) {
	if len(segs) < 2 || store.ValidName(segs[0]) != nil || store.ValidName(segs[1]) != nil {
		return "", "", nil, false
	}
	return segs[0], segs[1], segs[2:], true
}
