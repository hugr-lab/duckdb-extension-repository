package upstream_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bundle"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// Spec 0046: "api": 1 is frozen on the dash routes and its value is checked as a guard. A higher
// one on -/names fails the run with its reason: nothing is read as major 1, and no name is taken or
// removed; back at major 1 the run reads again (spec 0053 phase 5b-1: -/revocations is never read).
func TestDashRoutesNewerAPI(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.kista()
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		en.repo.mu.Lock()
		en.repo.names = []string{"tresor"}
		en.repo.mu.Unlock()
		if _, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "*"})); err != nil {
			t.Fatal(err)
		}
		if r := en.sync(t, false); r.Counts[store.CellLanded] != 1 || r.Counts["discovered"] != 1 {
			t.Fatalf("the first run: %+v", r)
		}
		// the names route answers a later major: the run fails, the discovered names stay
		en.repo.mu.Lock()
		en.repo.names, en.repo.namesAPI = []string{"other"}, 2
		en.repo.mu.Unlock()
		r := en.sync(t, false)
		if !strings.Contains(r.Error, "an api newer than this kista reads") {
			t.Fatalf("api 2 on -/names: %+v", r)
		}
		if got := en.discovered(t); !slices.Equal(got, []string{"tresor"}) {
			t.Fatalf("api 2 changed the names: %v", got)
		}
		u, _ := en.up.Get(ctx, admin, "acme", "acme-repo")
		if !u.RemoteKista || !strings.Contains(upstream.OlderThanSource(u.LastRun), "not read until an upgrade") {
			t.Fatalf("the upstream after api 2: %+v, %q", u, upstream.OlderThanSource(u.LastRun))
		}
		// back at major 1 the run reads again
		en.repo.mu.Lock()
		en.repo.names, en.repo.namesAPI = []string{"tresor"}, 0
		en.repo.mu.Unlock()
		if r := en.sync(t, false); r.Error != "" || r.Counts["discovered"] != 1 {
			t.Fatalf("api 1 again: %+v", r)
		}
		if n := en.repo.gets["/-/revocations"]; n != 0 {
			t.Fatalf("-/revocations read %d times", n)
		}
	})
}

// newerLicense rewrites a licence into a later format: its payload's v raised to 2 and, with header,
// a member more in its header (a format this kista does not read may change that too). Its
// signature no longer verifies: nothing of such a token is verified here.
func newerLicense(t *testing.T, token string, header bool) string {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("not a compact token: %q", token)
	}
	enc := base64.RawURLEncoding
	payload, err := enc.DecodeString(parts[1])
	if err != nil || !bytes.Contains(payload, []byte(`"v":1,`)) {
		t.Fatalf("the payload: %s %v", payload, err)
	}
	parts[1] = enc.EncodeToString(bytes.Replace(payload, []byte(`"v":1,`), []byte(`"v":2,"seats":{"max":5},`), 1))
	if header {
		h, err := enc.DecodeString(parts[0])
		if err != nil {
			t.Fatal(err)
		}
		parts[0] = enc.EncodeToString(append(bytes.TrimSuffix(h, []byte("}")), []byte(`,"crit":["seats"]}`)...))
	}
	return strings.Join(parts, ".")
}

// Spec 0046 at the licence relay: a token in a newer format is refused (v), and the licence stored
// for its name stays, since a token this kista cannot read is not a name left out; a name really
// left out is still removed. An import refuses such a token by the same rule.
func TestLicenseNewerFormat(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en, tokenFile := privateEnv(t, e)
			en.repo.token = "T-sub"
			if err := os.WriteFile(tokenFile, []byte("T-sub\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			lic := newLicensor(t)
			for i, name := range []string{"tresor", "geo"} {
				en.repo.put("v2.0.0", "linux_amd64", name, signedWith(t, en.key, cpp("1.0", "v2.0.0"), lic.block, name+"_duckdb_cpp_init"))
				if i == 0 {
					sp := en.spec(store.UpstreamEntry{Name: "tresor"}, store.UpstreamEntry{Name: "geo"})
					sp.Credential = "sub"
					if _, err := en.up.Add(ctx, admin, "acme", sp); err != nil {
						t.Fatal(err)
					}
				}
			}
			if r := en.sync(t, false); r.Counts[store.CellLanded] != 2 {
				t.Fatalf("a run: %+v", r)
			}
			u, err := en.up.Get(ctx, admin, "acme", "acme-repo")
			if err != nil {
				t.Fatal(err)
			}
			svc := &licenses.Service{Store: en.st, Authz: authz.ServerAdmin{}, Enabled: true, Fetch: en.up.Fetch,
				Credentials: en.up.Credentials, Interval: time.Hour, Log: slog.New(slog.DiscardHandler)}
			now := en.st.Now().Unix()
			day := int64(24 * 3600)
			run := func() licenses.Result {
				t.Helper()
				res, err := svc.RunUpstream(ctx, u.ID)
				if err != nil {
					t.Fatal(err)
				}
				return res
			}
			held := func() map[string]string {
				t.Helper()
				ls, err := en.st.ListLicenses(ctx, en.tenantID(t), pkgtype.DuckDBExtension)
				if err != nil {
					t.Fatal(err)
				}
				out := map[string]string{}
				for _, l := range ls {
					out[l.Name] = l.Token
				}
				return out
			}
			tresor, geo := lic.sign("tresor", "pro", now-60, now+30*day), lic.sign("geo", "pro", now-60, now+30*day)
			en.answer(t, tresor, geo)
			if res := run(); res.Counts["stored"] != 2 || res.Error != "" {
				t.Fatalf("the first relay: %+v", res)
			}

			// the source moved to a newer format for both names: refused as v, counted, nothing removed
			tresor2 := newerLicense(t, lic.sign("tresor", "pro", now-30, now+60*day), false)
			geo2 := newerLicense(t, lic.sign("geo", "pro", now-30, now+60*day), true)
			en.answer(t, tresor2, geo2)
			res := run()
			if res.Error != "" || res.Counts["refused"] != 2 || res.Counts["newer"] != 2 || res.Counts["removed"] != 0 || res.Counts["stored"] != 0 {
				t.Fatalf("a newer format: %+v", res)
			}
			for _, r := range res.Refused {
				if r.Rule != license.RuleV || (r.Name != "tresor" && r.Name != "geo") {
					t.Fatalf("the refusal: %+v", r)
				}
			}
			if h := held(); h["tresor"] != tresor || h["geo"] != geo {
				t.Fatalf("the stored licences after a newer format: %v", h)
			}
			if evs := en.events(t, "license.remove"); len(evs) != 0 {
				t.Fatalf("a licence was reported removed: %+v", evs)
			}

			// a name left out is removed all the same; the newer token of the other keeps it
			en.answer(t, tresor2)
			res = run()
			if res.Counts["removed"] != 1 || res.Counts["newer"] != 1 {
				t.Fatalf("a name left out: %+v", res)
			}
			if h := held(); len(h) != 1 || h["tresor"] != tresor {
				t.Fatalf("the stored licences after a name left out: %v", h)
			}
			// a payload whose v and ext cannot be read keeps nothing
			en.answer(t, "e30.e30.e30")
			if res := run(); res.Counts["removed"] != 1 || res.Counts["newer"] != 0 || len(held()) != 0 {
				t.Fatalf("an unreadable token: %+v", res)
			}

			// the same rule wherever a token is read
			if _, err := license.Parse(geo2); err == nil || !strings.Contains(err.Error(), "format version 2") {
				t.Fatalf("a newer token parsed: %v", err)
			}
			var le *license.Error
			if _, err := license.Parse(geo2); !errors.As(err, &le) || le.Rule != license.RuleV {
				t.Fatalf("a newer token with another header: %v", err)
			}
			if ext, ok := license.Newer(tresor2); !ok || ext != "tresor" {
				t.Fatalf("the name of a newer token: %q %v", ext, ok)
			}
			if _, ok := license.Newer(tresor); ok {
				t.Fatal("a v1 token read as a newer one")
			}
		})
	}
}

// Spec 0046 at the exporter: an older gateway reads a newer site's plan. A member it does not know
// is ignored, and a source of a package type it does not know is left out by itself, with its
// problem; the rest is exported.
func TestExportNewerPlan(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			g := newGateway(t, e)
			g.put(t, "tresor", "1.0", 1)
			sp := g.spec(store.UpstreamEntry{Name: "tresor"})
			sp.Visibility = store.Public
			if _, err := g.up.Add(ctx, admin, "acme", sp); err != nil {
				t.Fatal(err)
			}
			g.sync(t, false)
			g.air(t, "tresor")
			var m map[string]any
			if err := json.Unmarshal(planBytes(t, g.plan(t)), &m); err != nil {
				t.Fatal(err)
			}
			m["accepts_reports"] = map[string]any{"envelope": 2}
			// before the repository source, in canonical order; its members in a shape of its own
			m["sources"] = append([]any{map[string]any{"kind": "adbc-registry", "package_type": "adbc_driver",
				"prefix": "https://drivers.example.org/adbc", "keys": map[string]any{"cosign": true}, "cells": []any{map[string]any{"driver": "postgresql"}}}},
				m["sources"].([]any)...)
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			res, err := g.up.Export(ctx, admin, "acme", &buf, upstream.ExportOptions{Plan: raw, Key: g.priv, Holder: "test", Version: "kista test"})
			if err != nil {
				t.Fatalf("the export of a newer site's plan: %v", err)
			}
			if len(res.Sources) != 2 || !strings.Contains(res.Sources[0].Error, "package type adbc_driver is not known here") ||
				res.Sources[0].Kind != "adbc-registry" || res.Sources[1].Error != "" || res.Sources[1].Counts[bundle.Fetched] != 1 {
				t.Fatalf("the sources: %+v", res.Sources)
			}
			// the bundle carries the known source, and the site takes it
			if r := g.importSite(t, buf.Bytes()); len(r.Targets) != 1 || r.Targets[0].Status != upstream.TargetImported ||
				r.Targets[0].Result.Counts[store.CellLanded] != 1 || len(r.LeftOut) != 0 {
				t.Fatalf("the import: %+v", r)
			}
		})
	}
}

// Spec 0046: the probe that tells whether a source is a kista (its -/names: spec 0053 phase 5b-1)
// checks api too. A source answering a higher one is not taken as a kista of this wire major: "*" is
// refused, saying why; a mirror without "*" asks nothing and is added, not known as a kista.
func TestProbeNewerAPI(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.repo.mu.Lock()
		en.repo.names, en.repo.namesAPI = []string{"tresor"}, 2
		en.repo.mu.Unlock()
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		if _, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "*"})); err == nil ||
			!strings.Contains(err.Error(), "an api newer than this kista reads") {
			t.Fatalf("a * mirror of a newer source: %v", err)
		}
		u, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "tresor"}))
		if err != nil || u.RemoteKista {
			t.Fatalf("a plain mirror of a newer source: %+v %v", u, err)
		}
		if _, err := en.up.PutEntry(ctx, admin, "acme", "acme-repo", store.UpstreamEntry{Name: "*"}); err == nil ||
			!strings.Contains(err.Error(), "an api newer than this kista reads") {
			t.Fatalf("* on a mirror of a newer source: %v", err)
		}
	})
}

// Spec 0046 (review): an import reads no more of its input than ImportOptions.MaxBytes (the
// administrators' bundles.max_size, as for an upload): a bundle past it stops, whatever it holds.
func TestImportMaxBytes(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			g := newGateway(t, e)
			g.put(t, "tresor", "1.0", 1)
			sp := g.spec(store.UpstreamEntry{Name: "tresor"})
			sp.Visibility = store.Public
			if _, err := g.up.Add(ctx, admin, "acme", sp); err != nil {
				t.Fatal(err)
			}
			g.sync(t, false)
			g.air(t, "tresor")
			_, data := g.export(t, g.plan(t), upstream.ExportOptions{})
			imp := func(max int64) (upstream.ImportResult, error) {
				return g.up.Import(ctx, admin, "site", bytes.NewReader(data), upstream.ImportOptions{BundleKeys: []string{g.fp}, Holder: "test",
					MaxBytes: max})
			}
			res, err := imp(int64(len(data)) - 600) // the bundle's last blocks are past the bound
			if !errors.Is(err, upstream.ErrBundleTooLarge) && !strings.Contains(res.Problem, "bundles.max_size") {
				t.Fatalf("a bundle over the bound: %+v %v", res, err)
			}
			if res, err := imp(2048); !errors.Is(err, upstream.ErrBundleTooLarge) { // not even its head
				t.Fatalf("a bundle whose head is over the bound: %+v %v", res, err)
			}
			res, err = imp(int64(len(data)))
			if err != nil || res.Problem != "" || len(res.Targets) != 1 || res.Targets[0].Status != upstream.TargetImported {
				t.Fatalf("a bundle within the bound: %+v %v", res, err)
			}
		})
	}
}

// Spec 0046 (review): what an upstream last learned of a newer source stays in its record through
// runs that do not reach the source's names (a dry run, a source that does not answer). A run that
// reads them to their end says it anew.
func TestOlderThanSourceKept(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.kista()
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		en.repo.mu.Lock()
		en.repo.names = []string{"tresor"}
		en.repo.mu.Unlock()
		if _, err := en.up.Add(ctx, admin, "acme", en.spec(store.UpstreamEntry{Name: "*"})); err != nil {
			t.Fatal(err)
		}
		en.sync(t, false)
		ahead := func() (upstream.SourceAhead, bool) {
			t.Helper()
			u, err := en.up.Get(ctx, admin, "acme", "acme-repo")
			if err != nil {
				t.Fatal(err)
			}
			return upstream.AheadOf(u.LastRun)
		}
		if _, ok := ahead(); ok {
			t.Fatal("a plain run says the source is newer")
		}
		en.repo.mu.Lock()
		en.repo.namesAPI = 2
		en.repo.mu.Unlock()
		en.sync(t, false)
		if a, ok := ahead(); !ok || !a.API {
			t.Fatalf("after a newer api: %+v %v", a, ok)
		}
		// the source answers major 1 again, but a dry run stores nothing: the record keeps what it said
		en.repo.mu.Lock()
		en.repo.namesAPI = 0
		en.repo.mu.Unlock()
		en.sync(t, true)
		if a, ok := ahead(); !ok || !a.API {
			t.Fatalf("after a dry run: %+v %v", a, ok)
		}
		// the source stops answering the route: the same
		en.repo.mu.Lock()
		en.repo.namesStatus = http.StatusBadGateway
		en.repo.mu.Unlock()
		en.sync(t, false)
		if a, ok := ahead(); !ok || !a.API {
			t.Fatalf("after a run that did not reach the route: %+v %v", a, ok)
		}
		// it answers again: read anew, nothing is ahead
		en.repo.mu.Lock()
		en.repo.namesStatus = 0
		en.repo.mu.Unlock()
		en.sync(t, false)
		if a, ok := ahead(); ok {
			t.Fatalf("after a read at major 1: %+v", a)
		}
	})
}
