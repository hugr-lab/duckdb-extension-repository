// Package layout is the serving URL layout (spec 0051): where a channel is on a server,
// <public_url>/<tenant>/<channel>, built and parsed in one place. The serving path parser, a bundle
// export's own channels and whatever prints a channel's address read the same rule here, so a second
// form of the prefix (the short one of a single-tenant server) is added in this package alone.
package layout

import (
	"net/url"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Server is one server's layout. The zero value has no public URL: it splits request paths and
// neither prints nor recognises a prefix.
type Server struct {
	base string // the public URL in its normalised form, or "" when there is none
}

// New is the layout of the server at publicURL (serve.public_url: scheme://host[:port], one trailing
// slash tolerated). A value that is no such URL gives a layout without a public URL.
func New(publicURL string) Server {
	u, err := url.Parse(strings.TrimSuffix(publicURL, "/"))
	if err != nil || u.Path != "" {
		return Server{}
	}
	return Server{base: origin(u)}
}

// origin is a URL's scheme and authority in the one form prefixes are printed and compared in: lower
// case, no default port. It is "" for a URL that is not plain http or https: an opaque one, one with
// user info, a query or a fragment, or one without a host.
func origin(u *url.URL) string {
	if u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.Opaque != "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return ""
	}
	host := strings.ToLower(u.Host)
	if u.Scheme == "https" {
		host = strings.TrimSuffix(host, ":443")
	} else {
		host = strings.TrimSuffix(host, ":80")
	}
	return u.Scheme + "://" + host
}

// Base is the server's public URL in its normalised form (lower-case host, no default port, no
// trailing slash), or "" when there is none.
func (s Server) Base() string { return s.base }

// Prefix prints a channel's prefix, the string a client registers the channel by: no trailing slash.
// It is "" on a server without a public URL. The names are a tenant row's and a channel row's.
func (s Server) Prefix(tenant, channel string) string {
	if s.base == "" {
		return ""
	}
	return s.base + "/" + tenant + "/" + channel
}

// ParsePrefix is Prefix's inverse: the tenant and the channel a prefix of this server names. It is
// exact. The scheme, the host and the port must be the server's (the host in any case, the default
// port written or not), and the path must be a tenant's name and a channel's name and nothing more:
// no trailing slash, no escaping, no query. A prefix of another server, the server's base alone and
// a path under a channel are not a channel's prefix.
func (s Server) ParsePrefix(raw string) (tenant, channel string, ok bool) {
	u, err := url.Parse(raw)
	if s.base == "" || err != nil || origin(u) != s.base || strings.ContainsAny(raw, "#?") {
		return "", "", false
	}
	p := u.EscapedPath()
	if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "%\\") {
		return "", "", false
	}
	tenant, channel, rest, ok := s.Split(strings.Split(p[1:], "/"))
	if !ok || len(rest) != 0 {
		return "", "", false
	}
	return tenant, channel, true
}

// Split is the prefix step of a path under the server's root: the leading segments that name a
// channel, and the rest. Both names pass store.ValidName, so a reserved first segment (api, ui, …),
// an empty one and a dot segment are never a prefix.
func (s Server) Split(segs []string) (tenant, channel string, rest []string, ok bool) {
	if len(segs) < 2 || store.ValidName(segs[0]) != nil || store.ValidName(segs[1]) != nil {
		return "", "", nil, false
	}
	return segs[0], segs[1], segs[2:], true
}
