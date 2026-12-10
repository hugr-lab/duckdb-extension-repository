package upstream_test

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/serve"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// passthrough makes the fake repository DuckDB's core repository, feeding the passthrough channel.
func (en *env) passthrough(t *testing.T, names ...string) *serve.Handler {
	t.Helper()
	en.up.DuckDB = upstream.DuckDB{CoreURL: en.repo.srv.URL, CoreKeys: []*rsa.PublicKey{&en.key.PublicKey}}
	must(t, func() error {
		_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "mirror", []string{"v2.0.0"}, nil)
		return err
	})
	var entries []store.UpstreamEntry
	for _, n := range names {
		entries = append(entries, store.UpstreamEntry{Name: n})
	}
	u, err := en.addIn(upstream.Spec{Name: "core", Kind: store.UpstreamCore, Visibility: store.Public,
		Platforms: []string{"linux_amd64"}, Entries: entries}, "mirror")
	if err != nil {
		t.Fatal(err)
	}
	if u.Visibility != store.Public {
		t.Fatalf("a passthrough upstream's visibility: %s", u.Visibility)
	}
	h := serve.NewHandler(en.st, en.ks, en.blob, serve.Options{MaxDownloads: 8, MaxDownloadsPerClient: 8, MinRate: 1024,
		WriteIdleTimeout: 10 * time.Second, Log: slog.New(slog.DiscardHandler), PublicURL: "https://kista.example",
		Auths: &auth.TenantAuths{Store: en.st}, Snapshots: &release.Snapshots{Store: en.st}})
	h.SetReady(true)
	return h
}

func (en *env) syncCore(t *testing.T) upstream.Result {
	t.Helper()
	if _, err := en.up.Sync(ctx, admin, "core", false); err != nil {
		t.Fatal(err)
	}
	en.run.Once(ctx)
	u, _ := en.up.Get(ctx, admin, "core")
	var r upstream.Result
	mustJSON(t, u.LastRun, &r)
	return r
}

func fetch(t *testing.T, h http.Handler, method, path string) (int, []byte, http.Header) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes(), rec.Header()
}

func TestPassthrough(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		file := signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "json_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "json", file)
		// a body DuckDB's core keys do not verify is refused at intake
		stranger, _ := rsa.GenerateKey(rand.Reader, 2048)
		en.repo.put("v2.0.0", "linux_amd64", "parquet", signed(t, stranger, cpp("1.0", "v2.0.0"), 2, "parquet_duckdb_cpp_init"))
		h := en.passthrough(t, "json", "parquet")
		if r := en.syncCore(t); r.Counts[store.CellLanded] != 1 || r.Counts[store.CellRejected] != 1 {
			t.Fatalf("the run: %+v", r)
		}
		if code, _, _ := fetch(t, h, "GET", "/acme/mirror/v2.0.0/linux_amd64/parquet.duckdb_extension.gz"); code != 404 {
			t.Fatalf("a body DuckDB's keys do not verify: %d", code)
		}
		// DuckDB's file, its own signature: identical once inflated, over plain http, GET and HEAD
		const P = "/acme/mirror/v2.0.0/linux_amd64/json.duckdb_extension"
		code, body, hd := fetch(t, h, "GET", P)
		if code != 200 || !bytes.Equal(body, file) || hd.Get("Cache-Control") != "public, no-cache, no-transform" {
			t.Fatalf("plain: %d %d bytes %v", code, len(body), hd)
		}
		code, gz, hd := fetch(t, h, "GET", P+".gz")
		if code != 200 || hd.Get("ETag") == "" {
			t.Fatalf("gz: %d", code)
		}
		if got := gunzip(t, gz); !bytes.Equal(got, file) {
			t.Fatal("the gz answer is not DuckDB's file")
		}
		if code, body, _ := fetch(t, h, "HEAD", P+".gz"); code != 200 || len(body) != 0 {
			t.Fatalf("HEAD: %d", code)
		}
		if code, _, _ := fetch(t, h, "GET", "/acme/mirror/v2.0.0/linux_amd64/nope.duckdb_extension.gz"); code != 404 {
			t.Fatalf("a miss: %d", code)
		}
		// over https with a token: the token is never looked at, the answer is the same
		req := serve.WithHTTPS(httptest.NewRequest("GET", P+".gz", nil))
		req.Header.Set("Authorization", "Bearer not-a-token")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), gz) || rec.Header().Get("Vary") != "" {
			t.Fatalf("https: %d %v", rec.Code, rec.Header())
		}
		// no signature rows: DuckDB's signature is the release's
		var sigs int
		if err := store.QueryRowRaw(ctx, en.st, "SELECT COUNT(*) FROM release_signatures s JOIN channels c ON c.id = s.channel_id WHERE c.kind = 'passthrough'", &sigs); err != nil || sigs != 0 {
			t.Fatalf("signature rows in a passthrough channel: %d %v", sigs, err)
		}
		// its releases stay public
		pr, err := en.rel.List(ctx, admin, "acme", "mirror", "json")
		if err != nil || len(pr) != 1 {
			t.Fatal(pr, err)
		}
		if _, err := en.rel.Apply(ctx, admin, "acme", "mirror", "json", pr[0].ID, release.SetPrivate, 0); !errors.Is(err, release.ErrState) {
			t.Fatalf("a private passthrough release: %v", err)
		}
		if code, _, _ := fetch(t, h, "GET", "/acme/mirror/.well-known/duckdb-extension-repo.json"); code != 404 {
			t.Fatalf(".well-known: %d", code)
		}
		// spec 0052: the tenant's own json in a signed channel changes nothing here: a client names
		// the repository it installs from
		repl := signed(t, en.key, cpp("9.0", "v2.0.0"), 7, "json_duckdb_cpp_init")
		if _, _, err := placeOwn(en.rel, "prod", repl, "json"); err != nil {
			t.Fatal(err)
		}
		if code, body, _ := fetch(t, h, "GET", P); code != 200 || !bytes.Equal(body, file) {
			t.Fatalf("beside the tenant's own build: %d", code)
		}
		// a passthrough channel's releases are public: its upstream made private (a server
		// administrator's change proceeds: spec 0053 phase 5b-6, P25), it serves nothing; public
		// again, it serves
		if _, err := en.up.Set(ctx, admin, "core", store.Private, "", 0); err != nil {
			t.Fatalf("a passthrough channel's upstream made private: %v", err)
		}
		if code, _, _ := fetch(t, h, "GET", P); code != 404 {
			t.Fatalf("its upstream private: %d", code)
		}
		if _, err := en.up.Set(ctx, admin, "core", store.Public, "", 0); err != nil {
			t.Fatal(err)
		}
		if code, _, _ := fetch(t, h, "GET", P); code != 200 {
			t.Fatalf("its upstream public again: %d", code)
		}
		// a block reaches passthrough channels
		hb, _, _ := extfile.HashBody(bytes.NewReader(file[:len(file)-extfile.SignatureSize]), 1<<30)
		if _, _, err := en.rel.Block(ctx, admin, "acme", hb.String(), "CVE"); err != nil {
			t.Fatal(err)
		}
		if code, _, _ := fetch(t, h, "GET", P+".gz"); code != 404 {
			t.Fatalf("a blocked body: %d", code)
		}
		// a build that lands while it is private is placed nowhere in the passthrough channel (by the
		// run nor the pass); public again, the pass places it with the upstream's visibility then, and
		// it is served (the coordinator's review of 5b-6)
		if _, err := en.up.Set(ctx, admin, "core", store.Private, "", 0); err != nil {
			t.Fatal(err)
		}
		next := signed(t, en.key, cpp("1.1", "v2.0.0"), 3, "json_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "json", next)
		if r := en.syncCore(t); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the run while private: %+v", r)
		}
		placePass(en)
		if rs, err := en.rel.List(ctx, admin, "acme", "mirror", "json"); err != nil || len(rs) != 1 {
			t.Fatalf("placed while its upstream is private: %+v %v", rs, err)
		}
		if _, err := en.up.Set(ctx, admin, "core", store.Public, "", 0); err != nil {
			t.Fatal(err)
		}
		placePass(en)
		if code, body, _ := fetch(t, h, "GET", P); code != 200 || !bytes.Equal(body, next) {
			t.Fatalf("what landed while private, once public: %d", code)
		}
		rs, err := en.rel.List(ctx, admin, "acme", "mirror", "json")
		if err != nil || len(rs) != 2 {
			t.Fatalf("its releases: %+v %v", rs, err)
		}
		for _, r := range rs {
			if r.Visibility != store.Public {
				t.Fatalf("a release not public: %+v", r)
			}
		}
	})
}

// Spec 0052: a passthrough channel serves every name its upstreams brought, whatever the tenant's
// signed channels hold: the tenant's own httpfs, and another repository's (httpfs listed on a
// repository upstream as any name), each in a signed channel.
func TestPassthroughBesideSigned(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		// the tenant's own httpfs, released before the passthrough upstream exists
		own := signed(t, en.key, cpp("9.0", "v2.0.0"), 7, "httpfs_duckdb_cpp_init")
		if _, _, err := placeOwn(en.rel, "prod", own, "httpfs"); err != nil {
			t.Fatal(err)
		}
		duck := signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "httpfs_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "httpfs", duck)
		h := en.passthrough(t, "httpfs")
		if r := en.syncCore(t); r.Counts[store.CellLanded] != 1 {
			t.Fatalf("the run: %+v", r)
		}
		// another repository's httpfs in a second signed channel
		other, _ := rsa.GenerateKey(rand.Reader, 2048)
		theirs := newRepo(t)
		der, _ := x509.MarshalPKIXPublicKey(&other.PublicKey)
		theirs.keys = []string{base64.StdEncoding.EncodeToString(der)}
		theirs.put("v2.0.0", "linux_amd64", "httpfs", signed(t, other, cpp("1.0", "v2.0.0"), 3, "httpfs_duckdb_cpp_init"))
		if _, err := en.addIn(upstream.Spec{Name: "theirs", Kind: store.UpstreamRepo, Prefix: theirs.srv.URL,
			Keys: []string{extfile.Fingerprint(&other.PublicKey)}, Platforms: []string{"linux_amd64"},
			Entries: []store.UpstreamEntry{{Name: "httpfs"}}}, "other"); err != nil {
			t.Fatal(err)
		}
		if _, err := en.up.Sync(ctx, admin, "theirs", false); err != nil {
			t.Fatal(err)
		}
		en.run.Once(ctx)
		placePass(en) // a signed channel: the placement pass's (spec 0053 phase 5b-6, P22)
		if rs := en.releasesIn(t, "other", "httpfs"); len(rs) != 1 {
			t.Fatalf("another repository's httpfs in a signed channel: %+v", rs)
		}
		if rs := en.releasesIn(t, "prod", "httpfs"); len(rs) != 1 {
			t.Fatalf("the tenant's own httpfs: %+v", rs)
		}
		if code, body, _ := fetch(t, h, "GET", "/acme/mirror/v2.0.0/linux_amd64/httpfs.duckdb_extension"); code != 200 || !bytes.Equal(body, duck) {
			t.Fatalf("DuckDB's httpfs from the passthrough channel: %d", code)
		}
		// a passthrough channel's follow of a private upstream is refused
		if _, err := en.addIn(upstream.Spec{Name: "core2", Kind: store.UpstreamCore,
			Platforms: []string{"linux_amd64"}, Visibility: store.Private}, "mirror"); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a private passthrough upstream: %v", err)
		}
	})
}

// A mirror made due during its run (a new entry) is due again when the run ends.
func TestDueDuringRun(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.up.Config.Interval = time.Hour
		p := cellPath("v2.0.0", "linux_amd64", "tresor")
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		gate := make(chan struct{})
		en.repo.mu.Lock()
		en.repo.gate[p] = gate
		en.repo.mu.Unlock()
		if _, err := en.add(en.spec(store.UpstreamEntry{Name: "tresor"})); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { en.run.Once(ctx); close(done) }()
		<-en.repo.hit
		if _, err := en.up.PutEntry(ctx, admin, "acme-repo", store.UpstreamEntry{Name: "other"}); err != nil {
			t.Fatal(err)
		}
		close(gate)
		<-done
		u, _ := en.up.Get(ctx, admin, "acme-repo")
		if u.NextRunAt.After(time.Now()) {
			t.Fatalf("the run overwrote a due mark: next run %v", u.NextRunAt)
		}
	})
}

func TestSchedule(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		en.up.Config.Interval = time.Hour
		en.repo.put("v2.0.0", "linux_amd64", "tresor", signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "tresor_duckdb_cpp_init"))
		sp := en.spec(store.UpstreamEntry{Name: "tresor"})
		if _, err := en.add(sp); err != nil {
			t.Fatal(err)
		}
		p := cellPath("v2.0.0", "linux_amd64", "tresor")
		en.run.Once(ctx) // a new mirror is due
		if g, _ := en.repo.count(p); g != 1 {
			t.Fatalf("the first scheduled run: %d", g)
		}
		u, _ := en.up.Get(ctx, admin, "acme-repo")
		if d := time.Until(u.NextRunAt); d < 55*time.Minute || d > 67*time.Minute {
			t.Fatalf("the next run in %v", d)
		}
		en.run.Once(ctx) // not due
		if g, _ := en.repo.count(p); g != 1 {
			t.Fatal("a run before it was due")
		}
		// a new entry, and a new DuckDB version registered on the server, make it due (spec 0053 phase
		// 4b: a version added to a channel does not: the matrix is the server's)
		if _, err := en.up.PutEntry(ctx, admin, "acme-repo", store.UpstreamEntry{Name: "other"}); err != nil {
			t.Fatal(err)
		}
		en.run.Once(ctx)
		if g, _ := en.repo.count(p); g != 2 {
			t.Fatal("a new entry did not make it due")
		}
		must(t, func() error {
			_, err := en.ten.SetChannelVersions(ctx, admin, "acme", "prod", []string{"v2.1.0"}, nil)
			return err
		})
		en.run.Once(ctx)
		if g, _ := en.repo.count(p); g != 2 {
			t.Fatal("a DuckDB version added to a channel made it due")
		}
		must(t, func() error {
			_, err := en.ten.AddVersion(ctx, admin, "v2.2.0", "release", []string{"v1.6.0"})
			return err
		})
		en.run.Once(ctx)
		if g, _ := en.repo.count(p); g != 3 {
			t.Fatal("a new DuckDB version did not make it due")
		}
		// a dry run leaves the schedule
		before, _ := en.up.Get(ctx, admin, "acme-repo")
		en.sync(t, true)
		after, _ := en.up.Get(ctx, admin, "acme-repo")
		if !after.NextRunAt.Equal(before.NextRunAt) {
			t.Fatalf("a dry run moved the schedule: %v -> %v", before.NextRunAt, after.NextRunAt)
		}
	})
}

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzipReader(b)
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Spec 0053 phase 4a: a passthrough channel is one follow of a duckdb-core upstream: the upstream
// made in it is its follow (follow.set), a second is refused, and so are the tenant's changes that
// would break it (removing the follow, another follow, a rule naming another source). Removing the
// upstream proceeds: the channel then serves nothing (fail closed), and follow.clear says why, for a
// signed channel that followed it too; a new duckdb-core upstream made there follows it again and
// serves the names it brings.
func TestPassthroughFollow(t *testing.T) {
	each(t, func(t *testing.T, en *env) {
		file := signed(t, en.key, cpp("1.0", "v2.0.0"), 1, "json_duckdb_cpp_init")
		en.repo.put("v2.0.0", "linux_amd64", "json", file)
		h := en.passthrough(t, "json")
		fs, err := en.rel.Follows(ctx, admin, "acme", "mirror")
		if err != nil || len(fs) != 1 || fs[0].Source != "upstream:core" || fs[0].Mode != store.RuleAuto {
			t.Fatalf("the passthrough channel's follow: %+v %v", fs, err)
		}
		if _, err := en.addIn(upstream.Spec{Name: "second", Kind: store.UpstreamCore, Visibility: store.Public,
			Platforms: []string{"linux_amd64"}}, "mirror"); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "exactly one follow") {
			t.Fatalf("a second upstream in a passthrough channel: %v", err)
		}
		if err := en.rel.RemoveFollow(ctx, admin, "acme", "mirror", "upstream:core"); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("removing a passthrough channel's follow: %v", err)
		}
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "mirror", "upstream:core", store.RuleManual); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("changing a passthrough channel's follow: %v", err)
		}
		if _, err := en.rel.SetSource(ctx, admin, "acme", "mirror", "json", ownLabel, ""); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a passthrough channel's rule naming the tenant: %v", err)
		}
		if _, err := en.rel.SetSource(ctx, admin, "acme", "mirror", "json", "upstream:core", ""); err != nil {
			t.Fatalf("a passthrough channel's rule naming its upstream: %v", err)
		}
		// a signed channel follows the upstream too
		if _, err := en.rel.SetFollow(ctx, admin, "acme", "prod", "upstream:core", ""); err != nil {
			t.Fatal(err)
		}
		en.syncCore(t)
		const P = "/acme/mirror/v2.0.0/linux_amd64/json.duckdb_extension"
		if code, body, _ := fetch(t, h, "GET", P); code != 200 || !bytes.Equal(body, file) {
			t.Fatalf("served by its follow: %d", code)
		}
		core, err := en.up.Get(ctx, admin, "core")
		if err != nil {
			t.Fatal(err)
		}
		if err := en.up.Remove(ctx, admin, "core", 0); err != nil {
			t.Fatal(err)
		}
		if code, _, _ := fetch(t, h, "GET", P); code != 404 {
			t.Fatalf("its upstream removed: %d", code)
		}
		tn, _ := en.st.GetTenant(ctx, "acme")
		evs, err := en.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: "follow.clear"})
		if err != nil || len(evs) != 2 {
			t.Fatalf("follow.clear: %+v %v", evs, err)
		}
		cleared := map[string]string{}
		for _, e := range evs {
			cleared[e.Subject] = e.Data
		}
		if !strings.Contains(cleared["channel:mirror"], "serves nothing") || !strings.Contains(cleared["channel:prod"], `"reason":"the source was removed"`) ||
			!strings.Contains(cleared["channel:prod"], `"source":"upstream-id:`+core.ID+`"`) { // spec 0053 phase 5c-1: by its id once removed
			t.Fatalf("follow.clear: %v", cleared)
		}
		if evs, err := en.st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "upstream.remove"}); err != nil || len(evs) != 1 ||
			!strings.Contains(evs[0].Data, `"id":"`+core.ID+`"`) {
			t.Fatalf("upstream.remove names the id that names the source now: %+v %v", evs, err)
		}
		if fs, err := en.rel.Follows(ctx, admin, "acme", "prod"); err != nil || len(fs) != 0 {
			t.Fatalf("prod's follow of the removed upstream: %+v %v", fs, err)
		}
		// a new duckdb-core upstream there is its follow, and serves what it brings (the removed one's
		// release of the same body, taken over)
		u, err := en.addIn(upstream.Spec{Name: "core2", Kind: store.UpstreamCore, Visibility: store.Public,
			Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "json"}}}, "mirror")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := en.up.Sync(ctx, admin, u.Name, false); err != nil {
			t.Fatal(err)
		}
		en.run.Once(ctx)
		if code, body, _ := fetch(t, h, "GET", P); code != 200 || !bytes.Equal(body, file) {
			t.Fatalf("served by the new follow: %d", code)
		}
	})
}
