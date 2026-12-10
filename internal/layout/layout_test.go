package layout

import (
	"net/url"
	"regexp"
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
		{"HTTPS://kista.example", "https://kista.example"},
		{"https://kista.example:443", "https://kista.example"},
		{"https://KISTA.example:443/", "https://kista.example"},
		{"https://kista.example:8443", "https://kista.example:8443"},
		{"https://kista.example:4430", "https://kista.example:4430"},
		{"https://kista.example:0443", "https://kista.example:0443"},
		{"https://[::1]:443", "https://[::1]"},
		{"https://[2001:DB8::1]:8443", "https://[2001:db8::1]:8443"},
		{"https://[::ffff:10.0.0.1]", "https://[::ffff:10.0.0.1]"},
		{"https://10.0.0.1", "https://10.0.0.1"},
		{"https://xn--e1afmkfd.example", "https://xn--e1afmkfd.example"},
		{"https://my_kista.example.", "https://my_kista.example."},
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
		// a host that would not be printed back as a URL, or as it is compared
		{"https://:443", ""},
		{"https://:8443", ""},
		{"https://kista.example:", ""},
		{"https://[::1]:", ""},
		{"https://[fe80::1%25eth0]", ""},
		{"https://[fe80::1%25eth0]:8443", ""},
		{"https://[]", ""},
		{"https://é.example", ""},
		{"https://%C3%A9.example", ""},
		{"https://Kista.example", ""}, // KELVIN SIGN lower-cases to k
		{"https://kista%2eexample", ""},
		{"https://kista.example%41", ""},
		{"https://kista!.example", ""},
		{"https://kista.example;x", ""},
		{"https://a,b", ""},
		{"https://<kista>", ""},
	} {
		s := New(c.publicURL)
		if s.Base() != c.base {
			t.Errorf("New(%q).Base() = %q, want %q", c.publicURL, s.Base(), c.base)
		}
		got, ok := s.Prefix("acme", "prod")
		if ok != (c.base != "") || ok && got != c.base+"/acme/prod" || !ok && got != "" {
			t.Errorf("New(%q).Prefix = %q, %v", c.publicURL, got, ok)
		}
		if !ok {
			if _, _, own := s.ParsePrefix(c.publicURL + "/acme/prod"); own {
				t.Errorf("New(%q) has no public URL and takes a prefix as its own", c.publicURL)
			}
			continue
		}
		// what is printed is a URL of that origin, the parser's input, and (https) a plan's normalised form
		if u, err := url.Parse(got); err != nil || u.Scheme+"://"+u.Host != c.base || u.Path != "/acme/prod" || u.RawPath != "" {
			t.Errorf("%q does not parse back: %+v %v", got, u, err)
		}
		if tenant, channel, ok := s.ParsePrefix(got); !ok || tenant != "acme" || channel != "prod" {
			t.Errorf("New(%q).ParsePrefix(%q) = %q, %q, %v", c.publicURL, got, tenant, channel, ok)
		}
		if err := bundle.ValidPrefix(got); (err == nil) != strings.HasPrefix(got, "https://") {
			t.Errorf("%q as a bundle source's prefix: %v", got, err)
		}
	}
	segs := []string{"acme", "prod", "-", "licenses"}
	if tenant, channel, rest, ok := (Server{}).Split(segs); !ok || tenant != "acme" || channel != "prod" ||
		!slices.Equal(rest, []string{"-", "licenses"}) {
		t.Errorf("the zero layout splits a path: %q %q %q %v", tenant, channel, rest, ok)
	}
}

func TestParsePrefix(t *testing.T) {
	s := New("https://Kista.Example:443/")
	for raw, want := range map[string][2]string{
		"https://kista.example/acme/prod": {"acme", "prod"},
		"https://kista.example/main/main": {"main", "main"},
		"https://kista.example/0/a-b":     {"0", "a-b"},
		"https://kista.example/" + strings.Repeat("a", 63) + "/" + strings.Repeat("b", 63): {strings.Repeat("a", 63), strings.Repeat("b", 63)},
	} {
		if tenant, channel, ok := s.ParsePrefix(raw); !ok || tenant != want[0] || channel != want[1] {
			t.Errorf("ParsePrefix(%q) = %q, %q, %v", raw, tenant, channel, ok)
		}
		if p, ok := s.Prefix(want[0], want[1]); !ok || p != raw {
			t.Errorf("Prefix(%q, %q) = %q, want %q", want[0], want[1], p, raw)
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
		"https://kista.example/acme/prod;x",
		"https://kista.example/acme/pr%6Fd",
		"https://kista.example/acme%2Fprod/x",
		"https://kista.example/acme/prod%2F",
		"https://kista.example/acme\\prod",
		"https://kista.example/acme/prod ",
		" https://kista.example/acme/prod",
		"https://kista.example/acme/prod\n",
		"https://kista.example/acme/prod\t",
		"https://kista.example/acme/prod\x00",
		"https://kista.example/acme/pröd",
		"https://kista.example/acme/prod\xff",
		// another spelling of this server: the parser is the builder's inverse, with no tolerance
		"HTTPS://kista.example/acme/prod",
		"Https://kista.example/acme/prod",
		"https://KISTA.example/acme/prod",
		"https://Kista.Example/acme/prod",
		"https://Kista.example/acme/prod", // KELVIN SIGN
		"https://kista.example:443/acme/prod",
		"https://kista.example:/acme/prod",
		"https://kista.example./acme/prod",
		"https://kista%2Eexample/acme/prod",
		"https:/kista.example/acme/prod",
		"https:///kista.example/acme/prod",
		// another server: never a match by a shorter or a longer base
		"http://kista.example/acme/prod",
		"https://kista.example:8443/acme/prod",
		"https://kista.example:80/acme/prod",
		"https://kista.example.evil.test/acme/prod",
		"https://kista.exampl/e/acme/prod",
		"https://kista.examplex/acme/prod",
		"https://a.kista.example/acme/prod",
		"https://kista.example@evil.test/acme/prod",
		"https://evil.test@kista.example/acme/prod",
		"https://user:pw@kista.example/acme/prod",
		"https://kista.example:443@evil.test/acme/prod",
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
	for _, raw := range []string{"https://kista.example/acme/prod", "https://kista.example:443/acme/prod", "https://kista.example:84430/acme/prod",
		"https://kista.example:08443/acme/prod"} {
		if _, _, ok := p.ParsePrefix(raw); ok {
			t.Errorf("a server on port 8443 takes %q as its own", raw)
		}
	}
	// without a public URL nothing is the server's own
	for _, s := range []Server{{}, New(""), New("https://kista.example/x"), New("https://:443"), New("https://é.example")} {
		for _, raw := range []string{"https://kista.example/acme/prod", "/acme/prod", "", "https:///acme/prod", "://acme/prod", "https://é.example/acme/prod",
			"https://%C3%A9.example/acme/prod", "https://:443/acme/prod"} {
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

// newOwn is internal/upstream's ownPrefix as it is now.
func newOwn(publicURL, tenant, prefix string) (string, bool) {
	t, channel, ok := New(publicURL).ParsePrefix(prefix)
	if !ok || t != tenant {
		return "", false
	}
	return channel, true
}

// plainHost is a public URL's authority in the form New takes, written here on its own: letters,
// digits, '.', '-', '_' or a bracketed IPv6 address without a zone, and a port of digits or none.
var plainHost = regexp.MustCompile(`^([A-Za-z0-9._-]+|\[[0-9A-Fa-f:.]+\])(:[0-9]+)?$`)

// sameOwn compares the parser with the old code where an export uses it: a public URL the
// configuration accepts (validateServe), a tenant's name, and a plan source's prefix
// (bundle.ValidPrefix). They find the same channel but for the two differences
// TestOwnPrefixDifferences holds, which this function leaves out:
//
//  1. a public URL whose host New does not print (not plainHost);
//  2. a rest that is no channel's name, which the old code handed on and no channel row has.
func sameOwn(t testing.TB, publicURL, tenant, prefix string) {
	t.Helper()
	u, err := url.Parse(publicURL)
	if err != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil ||
		u.Scheme != "https" && u.Scheme != "http" || store.ValidName(tenant) != nil || bundle.ValidPrefix(prefix) != nil {
		return // not a configuration, a tenant or a plan
	}
	if !plainHost.MatchString(u.Host) {
		return // difference 1
	}
	oldName, oldOK := oldOwnPrefix(publicURL, tenant, prefix)
	oldOK = oldOK && store.ValidName(oldName) == nil // difference 2
	name, ok := newOwn(publicURL, tenant, prefix)
	if ok != oldOK || ok && name != oldName {
		t.Fatalf("public URL %q, tenant %q, prefix %q: channel %q (%v), before spec 0051 %q (%v)", publicURL, tenant, prefix, name, ok, oldName, oldOK)
	}
}

// TestOwnPrefixDifferences is the whole list of inputs on which an export's own-channel check
// answers differently than before spec 0051's PR 0, for a public URL the configuration accepts and
// a prefix a plan may carry. Each is a refusal now: nothing is an own channel that was not one.
func TestOwnPrefixDifferences(t *testing.T) {
	for _, c := range []struct{ why, publicURL, prefix, oldName string }{
		// 1. a host New does not print: the old code escaped it into the base, and a prefix in that
		// same spelling was under it
		{"a host that is not ASCII, the prefix escaped", "https://é.example", "https://%C3%A9.example/acme/prod", "prod"},
		{"an empty port", "https://kista.example:", "https://kista.example:/acme/prod", "prod"},
		{"a host with other punctuation", "https://kista!.example", "https://kista!.example/acme/prod", "prod"},
		// 2. a rest that is no channel's name: no channel row has it, so both end in "not mirrored here"
		{"a path under a channel", "https://kista.example", "https://kista.example/acme/prod/x", "prod/x"},
		{"a name no channel has", "https://kista.example", "https://kista.example/acme/Prod", "Prod"},
		{"a reserved name", "https://kista.example", "https://kista.example/acme/api", "api"},
	} {
		if err := bundle.ValidPrefix(c.prefix); err != nil {
			t.Errorf("%s: %v", c.why, err)
		}
		if name, ok := oldOwnPrefix(c.publicURL, "acme", c.prefix); !ok || name != c.oldName {
			t.Errorf("%s: before spec 0051 %q (%v), want %q", c.why, name, ok, c.oldName)
		}
		if name, ok := newOwn(c.publicURL, "acme", c.prefix); ok {
			t.Errorf("%s: %q is an own channel", c.why, name)
		}
	}
	// and where the old code refused, the parser refuses: these were suspected and are no difference
	for _, c := range [][2]string{
		{"https://kista.example", "HTTPS://kista.example/acme/prod"}, // bundle.ValidPrefix lets the scheme's case through
		{"https://é.example", "https://é.example/acme/prod"},
		{"https://kista.example", "https://kista.example:/acme/prod"},
		{"http://localhost:8080", "https://localhost:8080/acme/prod"}, // an http base: a plan's prefix is https
		{"https://kista.example", "https://kista.example/other/prod"}, // another tenant's channel
	} {
		if err := bundle.ValidPrefix(c[1]); err != nil {
			t.Errorf("%q: %v", c[1], err)
		}
		_, oldOK := oldOwnPrefix(c[0], "acme", c[1])
		if _, ok := newOwn(c[0], "acme", c[1]); ok || oldOK {
			t.Errorf("public URL %q, prefix %q: own now %v, before %v", c[0], c[1], ok, oldOK)
		}
	}
}

func TestOwnPrefixSameAsBefore(t *testing.T) {
	publicURLs := []string{"https://kista.example", "https://Kista.Example", "HTTPS://kista.example", "https://kista.example:443",
		"https://kista.example:8443", "https://[::1]:8443", "https://10.0.0.1", "http://localhost:8080", "http://kista.example", "https://kista"}
	schemes := []string{"https://", "HTTPS://", "Https://"}
	hosts := []string{"kista.example", "Kista.example", "kista.example:8443", "kista.example:80", "kista.example:", "kista.examplex", "kista.exampl",
		"a.kista.example", "kista.example.evil.test", "[::1]:8443", "[::1]", "10.0.0.1", "localhost:8080", "kista", "evil.test", "é.example"}
	paths := []string{"", "/acme", "/acme/prod", "/acme/prod/x", "/other/prod", "/acme/acme", "/prod", "/api/v1", "/acme/api", "/acme/-",
		"/acme/Prod", "/acme/pr_od", "/acme/prod.x", "/acmex/prod", "/acm/prod", "/acme/" + strings.Repeat("b", 63), "/acme/" + strings.Repeat("b", 64),
		"/kista.example/acme/prod", "/acme/prod/-/licenses", "/-/acme/prod"}
	n, own := 0, 0
	for _, pub := range publicURLs {
		for _, tenant := range []string{"acme", "prod", "other", "a"} {
			for _, scheme := range schemes {
				for _, h := range hosts {
					for _, p := range paths {
						sameOwn(t, pub, tenant, scheme+h+p)
						n++
						if _, ok := newOwn(pub, tenant, scheme+h+p); ok {
							own++
						}
					}
				}
			}
		}
	}
	// the cases must reach own channels, or they compare nothing
	if n < 30000 || own < 20 {
		t.Fatal(n, own)
	}
}

// FuzzParsePrefix holds the parser's contract on any string: it accepts exactly what the builder
// prints for two names, and an export finds the channels it found before spec 0051.
func FuzzParsePrefix(f *testing.F) {
	for _, s := range []string{"https://kista.example/acme/prod", "https://KISTA.example:443/acme/prod", "https://kista.example/prod",
		"https://kista.example/acme/prod/", "https://kista.example.evil.test/acme/prod", "https://kista.example/api/v1", "http://kista.example/acme/prod",
		"https://kista.example/acme/pr%6Fd", "https://u@kista.example/acme/prod", "https://kista.example/acme/prod?x#y", "",
		"HTTPS://kista.example/acme/prod", "httpS://kista.example/acme/0", "https://kista.example:/acme/prod", "https://Kista.example/acme/prod"} {
		f.Add("https://kista.example", "acme", s)
	}
	f.Add("https://kistA.eXAmple", "acme", "httpS://kista.example/acme/0") // the reviewer's failure
	f.Add("https://Kista.Example:8443/", "acme", "https://kista.example:8443/acme/prod")
	f.Add("http://localhost:8080", "main", "http://localhost:8080/main/prod")
	f.Add("https://é.example", "acme", "https://é.example/acme/prod")
	f.Add("https://é.example", "acme", "https://%C3%A9.example/acme/prod")
	f.Add("https://kista.example:", "acme", "https://kista.example:/acme/prod")
	f.Add("https://:443", "acme", "https:///acme/prod")
	f.Add("https://[fe80::1%25eth0]", "acme", "https://[fe80::1%25eth0]/acme/prod")
	f.Fuzz(func(t *testing.T, publicURL, tenant, raw string) {
		s := New(publicURL)
		if base := s.Base(); base != "" {
			// a base is a URL that prints back as itself, in ASCII
			u, err := url.Parse(base)
			if err != nil || u.String() != base || u.Hostname() == "" || u.Path != "" || strings.ToLower(base) != base ||
				strings.HasSuffix(base, ":") || strings.ContainsFunc(base, func(r rune) bool { return r >= 0x80 || r == '%' }) {
				t.Fatalf("New(%q).Base() = %q", publicURL, base)
			}
		}
		gotTenant, channel, ok := s.ParsePrefix(raw)
		printed, has := s.Prefix(gotTenant, channel)
		switch {
		case !ok && (gotTenant != "" || channel != ""):
			t.Fatalf("a refusal with names: %q %q", gotTenant, channel)
		case ok && (!has || printed != raw || store.ValidName(gotTenant) != nil || store.ValidName(channel) != nil):
			t.Fatalf("New(%q).ParsePrefix(%q) = %q, %q: the builder prints %q", publicURL, raw, gotTenant, channel, printed)
		}
		// and the other way: what the builder prints for two names parses back
		if p, has := s.Prefix(tenant, "prod"); has && store.ValidName(tenant) == nil {
			if t2, c2, ok := s.ParsePrefix(p); !ok || t2 != tenant || c2 != "prod" {
				t.Fatalf("%q does not parse back: %q %q %v", p, t2, c2, ok)
			}
		}
		sameOwn(t, publicURL, tenant, raw)
	})
}

// TestSingleTenant is a single-tenant server's layout (spec 0051): its tenant's channels printed in
// the short form, both forms parsed as its own, a first segment that is a tenant's name (a deleted
// one's too) the long form, and a multi-tenant server's layout unchanged.
func TestSingleTenant(t *testing.T) {
	const base = "https://kista.example"
	s := New(base+"/").SingleTenant("main", []string{"main", "acme"}) // acme: a deleted tenant's tombstone
	if s.DefaultTenant() != "main" || New(base).DefaultTenant() != "" || New(base).SingleTenant("", []string{"acme"}).DefaultTenant() != "" {
		t.Fatal("the default tenant")
	}
	for _, c := range []struct{ tenant, channel, want string }{
		{"main", "prod", base + "/prod"},
		{"main", "main", base + "/main/main"}, // a channel named as a tenant has the long form alone
		{"main", "acme", base + "/main/acme"},
		{"acme", "prod", base + "/acme/prod"},
	} {
		if got, ok := s.Prefix(c.tenant, c.channel); !ok || got != c.want {
			t.Errorf("Prefix(%q, %q) = %q, want %q", c.tenant, c.channel, got, c.want)
		}
		// what is printed parses back
		if tenant, channel, ok := s.ParsePrefix(c.want); !ok || tenant != c.tenant || channel != c.channel {
			t.Errorf("ParsePrefix(%q) = %q, %q, %v", c.want, tenant, channel, ok)
		}
	}
	// a tenant the server did not read at its start has no address on it
	if p, ok := s.Prefix("other", "prod"); ok {
		t.Errorf("another tenant's prefix: %q", p)
	}
	// the long form of the tenant's channel is its own too, and parses to the same channel
	if tenant, channel, ok := s.ParsePrefix(base + "/main/prod"); !ok || tenant != "main" || channel != "prod" {
		t.Errorf("the long form: %q %q %v", tenant, channel, ok)
	}
	for _, raw := range []string{
		base, base + "/", base + "/prod/", base + "/prod/x", base + "/prod/-/licenses", // a path under a channel
		base + "/acme", base + "/main", // a tenant's name alone is no channel: the long form needs two segments
		base + "/api", base + "/ui", base + "/-", base + "/.well-known", base + "/Prod", base + "/pr%6Fd",
		base + "/api/v1/tenants", base + "/main/prod/x", base + "/other/prod/x",
		"https://kista.example:443/prod", "HTTPS://kista.example/prod", "https://kista.example.evil.test/prod", "http://kista.example/prod",
	} {
		if tenant, channel, ok := s.ParsePrefix(raw); ok {
			t.Errorf("ParsePrefix(%q) = %q, %q: want a refusal", raw, tenant, channel)
		}
	}
	// a multi-tenant server's layout takes no short string as its own
	if _, _, ok := New(base).ParsePrefix(base + "/prod"); ok {
		t.Error("a multi-tenant server takes a short prefix")
	}
	// the path step
	for _, c := range []struct {
		segs            []string
		tenant, channel string
		rest            []string
		ok              bool
	}{
		{[]string{"prod", "-", "licenses"}, "main", "prod", []string{"-", "licenses"}, true},
		{[]string{"prod"}, "main", "prod", []string{}, true},
		{[]string{"main", "prod", "-", "names"}, "main", "prod", []string{"-", "names"}, true},
		{[]string{"acme", "prod", "-", "names"}, "acme", "prod", []string{"-", "names"}, true},
		{[]string{"acme"}, "", "", nil, false},
		{[]string{"api", "v1"}, "", "", nil, false},
		{[]string{"-", "x"}, "", "", nil, false},
		{[]string{"Prod", "x"}, "", "", nil, false},
		{[]string{"assets", "x"}, "main", "assets", []string{"x"}, true}, // a creation rule only: an existing channel is served
	} {
		tenant, channel, rest, ok := s.Split(c.segs)
		if ok != c.ok || tenant != c.tenant || channel != c.channel || ok && !slices.Equal(rest, c.rest) {
			t.Errorf("Split(%q) = %q, %q, %q, %v", c.segs, tenant, channel, rest, ok)
		}
	}
	// without a public URL the path step still reads the short form: serving needs no public URL
	if tenant, channel, _, ok := (Server{}).SingleTenant("main", nil).Split([]string{"prod", "x"}); !ok || tenant != "main" || channel != "prod" {
		t.Error("a single-tenant layout without a public URL")
	}
}

// FuzzSingleTenant holds the single-tenant parser's contract on any string: what it accepts is what
// the builder prints for the channel, or the channel's long form; and what the builder prints for two
// names parses back.
func FuzzSingleTenant(f *testing.F) {
	for _, s := range []string{"https://kista.example/prod", "https://kista.example/main/prod", "https://kista.example/acme/prod",
		"https://kista.example/acme", "https://kista.example/prod/x", "https://kista.example/main/main", "https://kista.example/api"} {
		f.Add(s, "prod")
	}
	f.Fuzz(func(t *testing.T, raw, channel string) {
		s := New("https://kista.example").SingleTenant("main", []string{"acme"})
		tenant, ch, ok := s.ParsePrefix(raw)
		if ok {
			printed, _ := s.Prefix(tenant, ch)
			if raw != printed && raw != s.Base()+"/"+tenant+"/"+ch || store.ValidName(tenant) != nil || store.ValidName(ch) != nil {
				t.Fatalf("ParsePrefix(%q) = %q, %q: the builder prints %q", raw, tenant, ch, printed)
			}
		}
		if store.ValidName(channel) == nil {
			p, _ := s.Prefix("main", channel)
			if t2, c2, ok := s.ParsePrefix(p); !ok || t2 != "main" || c2 != channel {
				t.Fatalf("%q does not parse back: %q %q %v", p, t2, c2, ok)
			}
		}
	})
}
