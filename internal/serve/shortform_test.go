package serve

import (
	"bytes"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/layout"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0051's security: the short path serves nobody new. On a single-tenant server both forms of a
// channel's path become one parsed route before any decision, so the access matrix run through both
// gives the same answers, byte by byte: status, headers (the ETag too) and body.
func TestShortFormAnswers(t *testing.T) {
	en, idp, adm := authEnv(t, "https")
	en.h.o.Layout = layout.New(publicURL).SingleTenant("acme", nil)
	en.add(t, ext(t, 2000, 1, cpp("1.0")), addOpts{Name: "tresor"})
	en.add(t, ext(t, 2000, 2, cpp("1.1")), addOpts{Name: "tresor", Private: true})
	if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Package: "tresor"}); err != nil {
		t.Fatal(err)
	}
	callers := map[string]map[string]string{
		"anonymous":   nil,
		"granted":     bearerHdr(idp.token(t, nil)),
		"no grant":    bearerHdr(idp.token(t, map[string]any{"sub": "bob"})),
		"expired":     bearerHdr(idp.token(t, map[string]any{"exp": time.Now().Add(-time.Hour).Unix(), "iat": time.Now().Add(-2 * time.Hour).Unix()})),
		"other's aud": bearerHdr(idp.token(t, map[string]any{"aud": publicURL + "/other"})),
	}
	rests := []string{
		"prod/tresor/1.1/v2.0.0/linux_amd64/tresor.duckdb_extension.gz", // private
		"prod/tresor/1.0/v2.0.0/linux_amd64/tresor.duckdb_extension.gz", // public
		"prod/tresor/1.0/v2.0.0/linux_amd64/tresor.duckdb_extension",
		"prod/tresor/9.9/v2.0.0/linux_amd64/tresor.duckdb_extension.gz", // missing
		"prod/v2.0.0/linux_amd64/tresor.duckdb_extension.gz",            // current per caller
		"prod/v2.0.0/linux_amd64/tresor.info.json",
		"prod/.well-known/duckdb-extension-repo.json",
		"prod/-/licenses", "prod/-/licenses/tresor", "prod/-/names", "prod/-/index.info.json", "prod/-/index/tresor.info.json",
		"mirror/.well-known/duckdb-extension-repo.json", "empty/.well-known/duckdb-extension-repo.json",
		"nochannel/.well-known/duckdb-extension-repo.json", "prod/nothing",
	}
	served := 0
	for _, rest := range rests {
		for name, hdr := range callers {
			for _, method := range []string{"GET", "HEAD"} {
				long, short := en.do(t, method, "/acme/"+rest, hdr), en.do(t, method, "/"+rest, hdr)
				if long.status != short.status || !sameHeaders(long.header, short.header) || !bytes.Equal(long.body, short.body) {
					t.Errorf("%s %s, %s: the long form %d %v, the short form %d %v", method, rest, name, long.status, long.header, short.status, short.header)
				}
				if long.status == 200 {
					served++
				}
			}
		}
	}
	if served < 40 {
		t.Fatalf("the matrix serves %d answers: it compares too little", served)
	}
	// a multi-tenant server has the long form only
	en.h.o.Layout = layout.Server{}
	if a := en.do(t, "GET", "/prod/.well-known/duckdb-extension-repo.json", nil); a.status != 404 {
		t.Errorf("a multi-tenant server answers a short path: %d", a.status)
	}
	if a := en.do(t, "GET", "/acme/prod/.well-known/duckdb-extension-repo.json", nil); a.status != 200 {
		t.Errorf("a multi-tenant server's long path: %d", a.status)
	}
}
