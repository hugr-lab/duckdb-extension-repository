package layout

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/bundle"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

func TestPrefix(t *testing.T) {
	for _, c := range []struct{ publicURL, base string }{
		{"https://kista.example", "https://kista.example"},
		{"https://kista.example/", "https://kista.example"},
		{"https://Kista.Example/", "https://kista.example"},
		{"https://kista.example:443", "https://kista.example"},
		{"https://KISTA.example:443/", "https://kista.example"},
		{"https://kista.example:8443", "https://kista.example:8443"},
		{"https://kista.example:4430", "https://kista.example:4430"},
		{"https://[::1]:443", "https://[::1]"},
		{"https://[2001:DB8::1]:8443", "https://[2001:db8::1]:8443"},
		{"https://10.0.0.1", "https://10.0.0.1"},
		{"http://localhost:8080", "http://localhost:8080"}, // profile dev
		{"http://127.0.0.1:80", "http://127.0.0.1"},
		{"http://localhost:443", "http://localhost:443"},
		{"https://kista.example:80", "https://kista.example:80"},
		// no public URL
		{"", ""},
		{"/", ""},
		{"kista.example", ""},
		{"//kista.example", ""},
		{"https://", ""},
		{"https:kista.example", ""},
		{"ftp://kista.example", ""},
		{"https://kista.example/x", ""},
		{"https://kista.example//", ""},
		{"https://kista.example?x", ""},
		{"https://kista.example?", ""},
		{"https://kista.example#f", ""},
		{"https://user@kista.example", ""},
		{"https://kista.example:port", ""},
		{"https://kista example", ""},
	} {
		s := New(c.publicURL)
		if s.Base() != c.base {
			t.Errorf("New(%q).Base() = %q, want %q", c.publicURL, s.Base(), c.base)
		}
		want := ""
		if c.base != "" {
			want = c.base + "/acme/prod"
		}
		got := s.Prefix("acme", "prod")
		if got != want {
			t.Errorf("New(%q).Prefix = %q, want %q", c.publicURL, got, want)
		}
		if c.base == "" {
			continue
		}
		// the parser is the builder's inverse, and what the builder prints is a plan's normalised form
		if tenant, channel, ok := s.ParsePrefix(got); !ok || tenant != "acme" || channel != "prod" {
			t.Errorf("New(%q).ParsePrefix(%q) = %q, %q, %v", c.publicURL, got, tenant, channel, ok)
		}
		if err := bundle.ValidPrefix(got); (err == nil) != strings.HasPrefix(got, "https://") {
			t.Errorf("%q as a bundle source's prefix: %v", got, err)
		}
	}
	if tenant, channel, rest, ok := (Server{}).Split([]string{"acme", "prod", "-", "licenses"}); !ok || tenant != "acme" || channel != "prod" ||
		!slices.Equal(rest, []string{"-", "licenses"}) {
		t.Errorf("the zero layout splits a path: %q %q %q %v", tenant, channel, rest, ok)
	}
}

func TestParsePrefix(t *testing.T) {
	s := New("https://Kista.Example/")
	for raw, want := range map[string][2]string{
		"https://kista.example/acme/prod":     {"acme", "prod"},
		"https://kista.example/main/main":     {"main", "main"},
		"https://kista.example/0/a-b":         {"0", "a-b"},
		"https://KISTA.example/acme/prod":     {"acme", "prod"}, // a host in any case
		"HTTPS://kista.example/acme/prod":     {"acme", "prod"},
		"https://kista.example:443/acme/prod": {"acme", "prod"}, // the default port written
		"https://kista.example/" + strings.Repeat("a", 63) + "/" + strings.Repeat("b", 63): {strings.Repeat("a", 63), strings.Repeat("b", 63)},
	} {
		if tenant, channel, ok := s.ParsePrefix(raw); !ok || tenant != want[0] || channel != want[1] {
			t.Errorf("ParsePrefix(%q) = %q, %q, %v", raw, tenant, channel, ok)
		}
	}
	for _, raw := range []string{
		"",
		"https://kista.example", // the base is no channel
		"https://kista.example/",
		"https://kista.example/prod", // a short string: this server has the long form only
		"https://kista.example/prod/",
		"https://kista.example/acme/prod/", // not as printed
		"https://kista.example/acme/prod/x",
		"https://kista.example/acme/prod/-/licenses",
		"https://kista.example/api/v1", // reserved first segments
		"https://kista.example/api/v1/tenants",
		"https://kista.example/ui/prod",
		"https://kista.example/acme/api",
		"https://kista.example/healthz/prod",
		"https://kista.example/-/prod",
		"https://kista.example/acme/-",
		"https://kista.example/.well-known/duckdb-extension-repo.json",
		"https://kista.example/Acme/prod",
		"https://kista.example/acme/Prod",
		"https://kista.example/acme/pr_od",
		"https://kista.example/acme/" + strings.Repeat("b", 64),
		"https://kista.example//acme/prod",
		"https://kista.example/acme//prod",
		"https://kista.example/acme/./prod",
		"https://kista.example/x/../acme/prod",
		"https://kista.example/acme/..",
		"https://kista.example/acme/prod?",
		"https://kista.example/acme/prod?a=b",
		"https://kista.example/acme/prod#",
		"https://kista.example/acme/prod#f",
		"https://kista.example/acme/pr%6Fd",
		"https://kista.example/acme%2Fprod/x",
		"https://kista.example/acme/prod%2F",
		"https://kista.example/acme\\prod",
		"https://kista.example/acme/prod ",
		" https://kista.example/acme/prod",
		// another server: never a match by a shorter or a longer base
		"http://kista.example/acme/prod",
		"https://kista.example:8443/acme/prod",
		"https://kista.example:80/acme/prod",
		"https://kista.example:/acme/prod",
		"https://kista.example.evil.test/acme/prod",
		"https://kista.exampl/e/acme/prod",
		"https://kista.examplex/acme/prod",
		"https://a.kista.example/acme/prod",
		"https://kista.example@evil.test/acme/prod",
		"https://evil.test@kista.example/acme/prod",
		"https://user:pw@kista.example/acme/prod",
		"https://kista.example./acme/prod",
		"https://evil.test/https://kista.example/acme/prod",
		"https://evil.test/kista.example/acme/prod",
		"//kista.example/acme/prod",
		"kista.example/acme/prod",
		"/acme/prod",
		"acme/prod",
		"https:kista.example/acme/prod",
		"https:///acme/prod",
		"ftp://kista.example/acme/prod",
	} {
		if tenant, channel, ok := s.ParsePrefix(raw); ok || tenant != "" || channel != "" {
			t.Errorf("ParsePrefix(%q) = %q, %q, %v: want a refusal", raw, tenant, channel, ok)
		}
	}
	// a port is part of the server
	p := New("https://kista.example:8443")
	if _, _, ok := p.ParsePrefix("https://kista.example:8443/acme/prod"); !ok {
		t.Error("a server on a port does not recognise its own prefix")
	}
	for _, raw := range []string{"https://kista.example/acme/prod", "https://kista.example:443/acme/prod", "https://kista.example:84430/acme/prod"} {
		if _, _, ok := p.ParsePrefix(raw); ok {
			t.Errorf("a server on port 8443 takes %q as its own", raw)
		}
	}
	// without a public URL nothing is the server's own
	for _, s := range []Server{{}, New(""), New("https://kista.example/x")} {
		for _, raw := range []string{"https://kista.example/acme/prod", "/acme/prod", "", "https:///acme/prod", "://acme/prod"} {
			if _, _, ok := s.ParsePrefix(raw); ok {
				t.Errorf("a layout without a public URL takes %q as its own", raw)
			}
		}
	}
}

// oldOwnPrefix is internal/upstream's ownPrefix and its use as they were before spec 0051's PR 0: the
// tenant's base by string, a source under it by strings.HasPrefix, the rest as the channel's name.
func oldOwnPrefix(publicURL, tenant, prefix string) (string, bool) {
	u, err := url.Parse(strings.TrimSuffix(publicURL, "/"))
	if publicURL == "" || err != nil || u.Scheme != "https" {
		return "", false
	}
	u.Host = strings.ToLower(strings.TrimSuffix(u.Host, ":443"))
	own := u.String() + "/" + tenant
	if !strings.HasPrefix(prefix, own+"/") {
		return "", false
	}
	return strings.TrimPrefix(prefix, own+"/"), true
}

// sameOwn compares the parser with the old code where an export uses it: for a public URL the
// configuration accepts, a tenant's name and a plan source's prefix (bundle.ValidPrefix), both find
// the same channel. The old code also returned strings that are no channel's name ("a/b"), which
// name no channel row: the parser refuses those.
func sameOwn(t testing.TB, publicURL, tenant, prefix string) {
	t.Helper()
	if u, err := url.Parse(publicURL); err != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil ||
		u.Scheme != "https" && u.Scheme != "http" ||
		store.ValidName(tenant) != nil || bundle.ValidPrefix(prefix) != nil {
		return
	}
	oldName, oldOK := oldOwnPrefix(publicURL, tenant, prefix)
	oldOK = oldOK && store.ValidName(oldName) == nil
	gotTenant, name, ok := New(publicURL).ParsePrefix(prefix)
	ok = ok && gotTenant == tenant
	if ok != oldOK || ok && name != oldName {
		t.Fatalf("public URL %q, tenant %q, prefix %q: channel %q (%v), before spec 0051 %q (%v)", publicURL, tenant, prefix, name, ok, oldName, oldOK)
	}
}

func TestOwnPrefixSameAsBefore(t *testing.T) {
	publicURLs := []string{"https://kista.example", "https://Kista.Example", "https://kista.example:443", "https://kista.example:8443",
		"https://[::1]:8443", "https://10.0.0.1", "http://localhost:8080", "http://kista.example", "https://kista"}
	hosts := []string{"kista.example", "kista.example:8443", "kista.example:80", "kista.examplex", "kista.exampl", "a.kista.example",
		"kista.example.evil.test", "[::1]:8443", "[::1]", "10.0.0.1", "localhost:8080", "kista", "evil.test"}
	paths := []string{"", "/acme", "/acme/prod", "/acme/prod/x", "/other/prod", "/acme/acme", "/prod", "/api/v1", "/acme/api", "/acme/-",
		"/acme/Prod", "/acme/pr_od", "/acme/prod.x", "/acmex/prod", "/acm/prod", "/acme/" + strings.Repeat("b", 63), "/acme/" + strings.Repeat("b", 64),
		"/kista.example/acme/prod", "/acme/prod/-/licenses", "/-/acme/prod"}
	n := 0
	for _, pub := range publicURLs {
		for _, tenant := range []string{"acme", "prod", "other", "a"} {
			for _, h := range hosts {
				for _, p := range paths {
					sameOwn(t, pub, tenant, "https://"+h+p)
					n++
				}
			}
		}
	}
	// the cases must reach an own channel, or they compare nothing
	if _, _, ok := New(publicURLs[0]).ParsePrefix("https://" + hosts[0] + paths[2]); !ok || n < 5000 {
		t.Fatal(n, ok)
	}
}

// FuzzParsePrefix holds the parser's contract on any string: what it accepts is exactly what the
// builder prints (but for the host's case and a written default port), and an export finds the
// channels it found before spec 0051.
func FuzzParsePrefix(f *testing.F) {
	for _, s := range []string{"https://kista.example/acme/prod", "https://KISTA.example:443/acme/prod", "https://kista.example/prod",
		"https://kista.example/acme/prod/", "https://kista.example.evil.test/acme/prod", "https://kista.example/api/v1", "http://kista.example/acme/prod",
		"https://kista.example/acme/pr%6Fd", "https://u@kista.example/acme/prod", "https://kista.example/acme/prod?x#y", ""} {
		f.Add("https://kista.example", "acme", s)
	}
	f.Add("https://Kista.Example:8443/", "acme", "https://kista.example:8443/acme/prod")
	f.Add("http://localhost:8080", "main", "http://localhost:8080/main/prod")
	f.Fuzz(func(t *testing.T, publicURL, tenant, raw string) {
		s := New(publicURL)
		gotTenant, channel, ok := s.ParsePrefix(raw)
		if !ok {
			if gotTenant != "" || channel != "" {
				t.Fatalf("a refusal with names: %q %q", gotTenant, channel)
			}
		} else {
			printed := s.Prefix(gotTenant, channel)
			if store.ValidName(gotTenant) != nil || store.ValidName(channel) != nil || s.Base() == "" {
				t.Fatalf("New(%q).ParsePrefix(%q) = %q, %q", publicURL, raw, gotTenant, channel)
			}
			if t2, c2, ok2 := s.ParsePrefix(printed); !ok2 || t2 != gotTenant || c2 != channel {
				t.Fatalf("%q does not parse back: %q %q %v", printed, t2, c2, ok2)
			}
			// the same string but for the scheme's and the host's case and a written default port
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatalf("%q is no URL: %v", raw, err)
			}
			host := strings.ToLower(u.Host)
			if u.Scheme == "https" {
				host = strings.TrimSuffix(host, ":443")
			} else {
				host = strings.TrimSuffix(host, ":80")
			}
			if u.Scheme+"://"+host+"/"+gotTenant+"/"+channel != printed || !strings.HasSuffix(raw, "/"+gotTenant+"/"+channel) {
				t.Fatalf("New(%q).ParsePrefix(%q) accepts what it would print as %q", publicURL, raw, printed)
			}
		}
		sameOwn(t, publicURL, tenant, raw)
	})
}
