package e2e

import (
	"context"
	"net/url"
	"testing"
)

// Spec 0052: no name is reserved. A publisher with publish tenant-wide, naming no extension,
// publishes a build under httpfs, a name DuckDB's core repository has, placed in prod (spec 0053
// phase 4d: into the catalogue, then by hand); DuckDB installs and loads it FROM the channel, under
// the channel's key. A second publisher with the same wide grant is refused in prod under the name:
// the channel's rule, which the first placement wrote, holds it.
func TestWideGrantPublishesAnyName(t *testing.T) {
	b := needBuild(t)
	k := startKista(t, b)
	public := url.Values{"visibility": {"public"}}
	first := k.publisherKey(t, "wide-ci") // publish tenant-wide, no extension named
	if st := k.publishPlaced(t, "httpfs", first, public); st != 201 {
		t.Fatalf("httpfs under a wide grant: %d", st)
	}
	v, err := k.rel.Source(context.Background(), serveAdmin, "acme", "prod", "httpfs")
	if err != nil || v.Source != "publisher:wide-ci" {
		t.Fatalf("the rule the placement wrote: %+v %v", v, err)
	}
	res := newSession(t, b, nil).exec(
		createRepo("r", k.httpURL(), k.pem(t, k.activeKey(t))),
		"INSTALL httpfs FROM r",
		"LOAD httpfs FROM r",
		// since v2.0.1 httpfs is listed twice, as its own (not installed) and as the one from r
		"SELECT loaded FROM duckdb_extensions() WHERE extension_name = 'httpfs' AND installed",
	)
	mustOK(t, res)
	if len(res[3].Rows) != 1 || res[3].Rows[0][0] != "true" {
		t.Fatalf("httpfs not loaded: %v", res[3].Rows)
	}
	second := k.publisherKey(t, "other-ci")
	if st := k.publishPlaced(t, "httpfs", second, public); st != 409 {
		t.Fatalf("a second publisher under the name: %d", st)
	}
}
