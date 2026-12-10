// Package layout is the serving URL layout (spec 0051): where a channel is on a server,
// <public_url>/<tenant>/<channel>, and on a single-tenant server also <public_url>/<channel> for its
// tenant's channels, built and parsed in one place. The serving path parser, a bundle export's own
// channels and whatever prints a channel's address read the same rule here.
package layout

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Server is one server's layout. The zero value has no public URL and is multi-tenant: it splits
// request paths and neither prints nor recognises a prefix.
type Server struct {
	base string // the public URL in its normalised form, or "" when there is none
	// def is a single-tenant server's tenant (spec 0051), "" on a multi-tenant server; names are the
	// tenants' names, every row's (a deleted tenant's too) and def: a first segment that is one is
	// the long form, any other a channel of def.
	def   string
	names map[string]bool
}

// SingleTenant is the layout of a single-tenant server whose tenant is def, given the names of the
// tenant rows its store holds, read at its start (spec 0051: on such a server only def is made, so
// they do not change while it runs). def "" gives the layout back unchanged: multi-tenant.
func (s Server) SingleTenant(def string, names []string) Server {
	if def == "" {
		return s
	}
	s.def, s.names = def, map[string]bool{def: true}
	for _, n := range names {
		s.names[n] = true
	}
	return s
}

// DefaultTenant is a single-tenant server's tenant, "" on a multi-tenant one.
func (s Server) DefaultTenant() string { return s.def }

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
// tenant row's and a channel row's. A single-tenant server prints its tenant's channels in the short
// form, <public_url>/<channel>, but for a channel named as a tenant (made before the rule that no
// longer allows it), whose short address is that tenant's long one: it has the long form alone. A
// tenant it did not read at its start has no address on it (its long form would be read as a
// channel of the default tenant): false.
func (s Server) Prefix(tenant, channel string) (string, bool) {
	switch {
	case s.base == "", s.def != "" && !s.names[tenant]:
		return "", false
	case s.def != "" && tenant == s.def && !s.names[channel]:
		return s.base + "/" + channel, true
	}
	return s.base + "/" + tenant + "/" + channel, true
}

// ParsePrefix is Prefix's exact inverse: it accepts the strings Prefix prints for a tenant's and a
// channel's name, and no other spelling of them. The scheme and the host in another case, a written
// default port, a trailing slash, an escape, a query: each is another string, and "the form a client
// was given is the form it keeps" (spec 0051). So a prefix of another server, the server's base alone
// and a path under a channel are never a channel's prefix, and nothing is matched by a shorter base.
// A single-tenant server's tenant's channel is its own in both forms (the long one is never
// refused); a multi-tenant server has the long form only, so a short string is not its own.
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
//
// On a single-tenant server (spec 0051) a first segment that is a tenant's name is the long form,
// <tenant>/<channel>; any other first segment is a channel of the default tenant, the short form.
// No path is read both ways. A multi-tenant server has the long form only.
func (s Server) Split(segs []string) (tenant, channel string, rest []string, ok bool) {
	if s.def != "" && len(segs) >= 1 && !s.names[segs[0]] {
		if store.ValidName(segs[0]) != nil {
			return "", "", nil, false
		}
		return s.def, segs[0], segs[1:], true
	}
	if len(segs) < 2 || store.ValidName(segs[0]) != nil || store.ValidName(segs[1]) != nil {
		return "", "", nil, false
	}
	return segs[0], segs[1], segs[2:], true
}
