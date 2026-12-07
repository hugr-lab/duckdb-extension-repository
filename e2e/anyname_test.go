package e2e

import (
	"context"
	"net/url"
	"testing"
)

// Spec 0052: no name is reserved. A publisher with publish on prod, naming no extension, publishes
// a build under httpfs, a name DuckDB's core repository has; DuckDB installs and loads it FROM the
// channel, under the channel's key. A second publisher with the same wide grant is refused under
// the name: the channel's rule, which the first arrival wrote, holds it.
func TestWideGrantPublishesAnyName(t *testing.T) {
	b := needBuild(t)
	k := startKista(t, b)
	public := url.Values{"visibility": {"public"}}
	const route = "channels/prod/extensions/httpfs/releases"
	first := k.publisherKey(t, "wide-ci", false) // publish on prod, no extension named
	if st := k.publishTo(t, route, "httpfs", first, public); st != 201 {
		t.Fatalf("httpfs under a wide grant: %d", st)
	}
	v, err := k.rel.Source(context.Background(), serveAdmin, "acme", "prod", "httpfs")
	if err != nil || v.Source != "publisher:wide-ci" {
		t.Fatalf("the rule the arrival wrote: %+v %v", v, err)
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
	second := k.publisherKey(t, "other-ci", false)
	if st := k.publishTo(t, route, "httpfs", second, public); st != 409 {
		t.Fatalf("a second publisher under the name: %d", st)
	}
}
