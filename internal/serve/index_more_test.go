package serve

import (
	"bytes"
	"context"
	"crypto/rsa"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/infoindex"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// snapshotsWith gives the index a copy of each snapshot with more revoked releases: what no test
// can make through the services (a megabyte of reason, tens of thousands of names) without changing
// the snapshot every other reader shares.
type snapshotsWith struct {
	real    *release.Snapshots
	revoked []store.Candidate

	mu     sync.Mutex
	copies map[*release.Snapshot]*release.Snapshot
}

func (f *snapshotsWith) Get(ctx context.Context, c store.Channel) (*release.Snapshot, error) {
	s, err := f.real.Get(ctx, c)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.copies == nil {
		f.copies = map[*release.Snapshot]*release.Snapshot{}
	}
	cp := f.copies[s]
	if cp == nil {
		cp = release.NewSnapshot(s.Channel, s.Releases, s.CAPIs, s.Keys)
		cp.Blocked, cp.Provided, cp.Shadowed, cp.PullThrough, cp.Listed, cp.Kids = s.Blocked, s.Provided, s.Shadowed, s.PullThrough, s.Listed, s.Kids
		cp.Selected, cp.Withdrawn, cp.UpstreamBlocks = s.Selected, s.Withdrawn, s.UpstreamBlocks
		cp.Revoked = slices.Concat(s.Revoked, f.revoked)
		f.copies[s] = cp
	}
	return cp, nil
}

// doHeader is do with a header as written: a name twice, an empty value.
func (en *env) doHeader(t *testing.T, path string, hdr http.Header) answer {
	t.Helper()
	req, err := http.NewRequest("GET", en.srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = hdr
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return answer{resp.StatusCode, resp.Header, b}
}

// Spec 0050: on the root and the parts an Authorization header that does not give an accepted token
// is 401, never the public view; a server token and a retired API key are no token. A suspended
// tenant answers a missing path to anyone who is not a token holding install, whatever else is wrong
// with the request. The info and the artifact answer a refused token as the binary does; an
// artifact answers unread grants 503.
func TestIndexTokens(t *testing.T) {
	x, idp, adm := newIndexEnv(t)
	pub := x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	priv := x.add(t, ext(t, 2000, 2, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "acl", Private: true})
	x.share(pub, store.KindNotes, attachment.Markdown, "# Notes\n")
	if _, err := x.rel.Apply(ctx, admin, "acme", "prod", "acl", priv.ID, release.Yank, 0); err != nil {
		t.Fatal(err)
	}
	priv = x.add(t, ext(t, 2000, 3, cpp("1.1")), release.AddOptions{Unchecked: true, Name: "acl", Private: true})
	secret := x.share(priv, store.KindNotes, attachment.Markdown, "# Private notes\n")
	if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Package: "acl"}); err != nil {
		t.Fatal(err)
	}
	good := idp.token(t, nil)
	paths := []string{rootPath, partsAt + "tresor.info.json"}
	refused := map[string]http.Header{
		"two headers":          {"Authorization": {"Bearer " + good, "Bearer " + good}},
		"another scheme":       {"Authorization": {"Basic YWxpY2U6c2VjcmV0"}},
		"Bearer with nothing":  {"Authorization": {"Bearer"}},
		"Bearer and a space":   {"Authorization": {"Bearer "}},
		"an empty header":      {"Authorization": {""}},
		"a token of elsewhere": {"Authorization": {"Bearer " + idp.token(t, map[string]any{"aud": "https://other.example"})}},
		"no token at all":      {"Authorization": {"Bearer not-a-token"}},
	}
	for what, hdr := range refused {
		for _, p := range paths {
			if g := x.doHeader(t, p, hdr.Clone()); g.status != 401 || g.header.Get("WWW-Authenticate") == "" || g.header.Get("ETag") != "" {
				t.Errorf("%s, %s: %d", what, p, g.status)
			}
		}
	}
	// a server that verifies no token cannot accept one
	verifier := x.h.o.Verifier
	x.h.o.Verifier = nil
	for _, p := range paths {
		if g := x.do(t, "GET", p, bearerHdr(good)); g.status != 401 {
			t.Errorf("no verifier, %s: %d", p, g.status)
		}
		if g := x.do(t, "GET", p, nil); g.status != 200 {
			t.Errorf("no verifier, no header, %s: %d", p, g.status)
		}
	}
	x.h.o.Verifier = verifier
	// a server token and a retired API key: no token, the public view
	x.h.o.Server = &auth.Server{Audiences: []string{publicURL + "/server"}}
	public := x.do(t, "GET", rootPath, nil)
	for what, tok := range map[string]string{"a server token": idp.token(t, map[string]any{"aud": publicURL + "/server"}),
		"a retired API key": "kista_" + strings.Repeat("a", 40)} {
		for _, p := range paths {
			if g := x.do(t, "GET", p, bearerHdr(tok)); g.status != 200 || p == rootPath && g.header.Get("ETag") != public.header.Get("ETag") {
				t.Errorf("%s, %s: %d", what, p, g.status)
			}
		}
	}
	// the info and the artifact: a header that gives no token is no token, as on the binary
	for what, hdr := range refused {
		if i, b := x.doHeader(t, flat+"tresor.info.json", hdr.Clone()), x.doHeader(t, flat+"tresor.duckdb_extension", hdr.Clone()); i.status != 200 || b.status != 200 {
			t.Errorf("%s: the info %d, its binary %d", what, i.status, b.status)
		}
	}
	// unread grants: 503 on the artifact too, for a private one would answer as missing
	closed, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	auths := x.h.o.Auths
	x.h.o.Auths = &auth.TenantAuths{Store: closed}
	art := "/acme/prod/" + info.ArtifactPath("acl", secret.ContentHash)
	if g := x.do(t, "GET", art, bearerHdr(good)); g.status != 503 {
		t.Errorf("an artifact with the grants unread: %d", g.status)
	}
	if g := x.do(t, "GET", art, nil); g.status != 404 {
		t.Errorf("a private artifact, anonymous, with the grants unread: %d", g.status)
	}
	x.h.o.Auths = auths
	if g := x.do(t, "GET", art, bearerHdr(good)); g.status != 200 {
		t.Fatalf("a private artifact to its install holder: %d", g.status)
	}

	// a token over plain http is never read: 401, not the public view
	plainEnv, plainIDP, _ := authEnv(t, "http")
	plainEnv.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	for _, p := range paths {
		if g := plainEnv.do(t, "GET", p, bearerHdr(plainIDP.token(t, nil))); g.status != 401 {
			t.Errorf("a token over plain http, %s: %d", p, g.status)
		}
		if g := plainEnv.do(t, "GET", p, nil); g.status != 200 {
			t.Errorf("plain http without a token, %s: %d", p, g.status)
		}
	}

	// a suspended tenant: a missing path to everyone but a token holding install, whatever is wrong
	ten := &tenants.Service{Store: x.st, Authz: authz.ServerAdmin{}}
	if _, err := ten.SetTenantState(ctx, admin, "acme", store.TenantSuspended, 0); err != nil {
		t.Fatal(err)
	}
	paths = []string{rootPath, partsAt + "acl.info.json"}
	for what, hdr := range refused {
		for _, p := range paths {
			if g := x.doHeader(t, p, hdr.Clone()); g.status != 404 {
				t.Errorf("suspended, %s, %s: %d", what, p, g.status)
			}
		}
	}
	x.h.o.Auths = &auth.TenantAuths{Store: closed}
	for _, p := range paths {
		if g := x.do(t, "GET", p, bearerHdr(good)); g.status != 404 {
			t.Errorf("suspended, the grants unread, %s: %d", p, g.status)
		}
	}
	x.h.o.Auths = auths
	for _, p := range paths {
		if g := x.do(t, "GET", p, bearerHdr(good)); g.status != 200 {
			t.Errorf("suspended, an install holder, %s: %d", p, g.status)
		}
	}
}

// A channel without a serving key answers an info as its binary: a missing path for the caller.
func TestIndexNoServingKey(t *testing.T) {
	x, idp, _ := newIndexEnv(t)
	tok := bearerHdr(idp.token(t, nil))
	const p = "/acme/empty/v2.0.0/linux_amd64/json"
	for who, hdr := range map[string]map[string]string{"anonymous": nil, "a token": tok} {
		i, b := x.do(t, "GET", p+".info.json", hdr), x.do(t, "GET", p+".duckdb_extension", hdr)
		if i.status != b.status || i.status == 200 {
			t.Errorf("%s: the info %d, its binary %d", who, i.status, b.status)
		}
	}
}

// countingSigners counts the signatures made through a key source, and can hold each until told.
type countingSigners struct {
	next interface {
		Open(ctx context.Context, ref string) (signer.Signer, error)
	}
	opens atomic.Int64
	signs atomic.Int64
	hold  chan struct{} // nil: no signature waits
}

func (c *countingSigners) Open(ctx context.Context, ref string) (signer.Signer, error) {
	c.opens.Add(1)
	sg, err := c.next.Open(ctx, ref)
	if err != nil {
		return nil, err
	}
	return &countingSigner{sg, c}, nil
}

type countingSigner struct {
	signer.Signer
	c *countingSigners
}

func (s *countingSigner) Sign(ctx context.Context, h extfile.BodyHash) ([]byte, error) {
	s.c.signs.Add(1)
	if s.c.hold != nil {
		<-s.c.hold
	}
	return s.Signer.Sign(ctx, h)
}

func (s *countingSigner) Public() *rsa.PublicKey { return s.Signer.Public() }

// Spec 0050: a root is signed once however many requests ask for it at the same time, and the
// signature does not end with the request that started it. The public view is computed with the
// index, once; its signature is kept with it and stands while its content does.
func TestIndexRootSingleFlight(t *testing.T) {
	x, idp, adm := newIndexEnv(t)
	x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	priv := x.add(t, ext(t, 2000, 2, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "acl", Private: true})
	if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Package: "acl"}); err != nil {
		t.Fatal(err)
	}
	tok := bearerHdr(idp.token(t, nil))
	x.do(t, "GET", partsAt+"tresor.info.json", nil) // the index is built: only signing is counted
	cs := &countingSigners{next: x.keys.Signers, hold: make(chan struct{})}
	x.keys.Signers = cs
	for what, hdr := range map[string]map[string]string{"the public view": nil, "a token's view": tok} {
		before := cs.signs.Load()
		const n = 12
		bodies := make([][]byte, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if a := x.do(t, "GET", rootPath, hdr); a.status == 200 {
					bodies[i] = a.body
				}
			}()
		}
		// every request is in: one holds the signature, the others wait for it
		for deadline := time.Now().Add(10 * time.Second); cs.signs.Load() == before && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		close(cs.hold)
		wg.Wait()
		cs.hold = make(chan struct{})
		if got := cs.signs.Load() - before; got != 1 {
			t.Fatalf("%s: %d signatures for %d requests at once", what, got, n)
		}
		for i, b := range bodies {
			if !bytes.Equal(b, bodies[0]) || len(b) == 0 {
				t.Fatalf("%s: request %d was answered another root, or none", what, i)
			}
		}
	}
	cs.hold = nil

	// the public view is the index's: one content, and its signature stands across a private change
	ch, err := x.st.GetChannel(ctx, "acme", "prod")
	if err != nil {
		t.Fatal(err)
	}
	idx, err := x.h.idx.Get(ctx, ch)
	if err != nil {
		t.Fatal(err)
	}
	if once, again := idx.Public(), idx.Public(); once != again || once.Err != nil {
		t.Fatalf("the public view is computed per call: %v", once.Err)
	}
	public := x.do(t, "GET", rootPath, nil)
	x.share(priv, store.KindNotes, attachment.Markdown, "# Private notes\n")
	signs := cs.signs.Load() // the statement's signature is counted too: the root's is what follows
	ch, _ = x.st.GetChannel(ctx, "acme", "prod")
	if moved, err := x.h.idx.Get(ctx, ch); err != nil || moved == idx || moved.PublicRoot != idx.PublicRoot || moved.Public().ETag != idx.Public().ETag {
		t.Fatalf("the index after a private change: %v", err)
	}
	if again := x.do(t, "GET", rootPath, nil); !bytes.Equal(again.body, public.body) || cs.signs.Load() != signs {
		t.Fatal("a private change signed the public root again")
	}
	// a request that gives up does not end the signature the others wait for
	x.st.Now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	cs.hold = make(chan struct{})
	gone, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(gone, "GET", x.srv.URL+rootPath, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultTransport.RoundTrip(req); err == nil {
			resp.Body.Close()
		}
	}()
	for deadline := time.Now().Add(10 * time.Second); cs.signs.Load() == signs && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	var waiter answer
	wait := make(chan struct{})
	go func() { defer close(wait); waiter = x.do(t, "GET", rootPath, nil) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	<-done
	close(cs.hold)
	<-wait
	if waiter.status != 200 || cs.signs.Load() != signs+1 {
		t.Fatalf("the request that waited: %d, %d signatures", waiter.status, cs.signs.Load()-signs)
	}
}

// Spec 0050: a root that does not fit the format's size is refused before any key is opened; the
// tenant's administrators are told once per content and info.root_age, and nothing is served.
func TestIndexRootRefused(t *testing.T) {
	x, _, _ := newIndexEnv(t)
	ev := &fakeEvents{}
	x.h.o.Events = ev
	x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	var many []store.Candidate
	for i := range 28000 { // 64-byte names: over 4 MiB of names and hashes
		many = append(many, store.Candidate{Release: store.Release{ID: "y" + itoa(i), Name: fmt.Sprintf("n%063d", i), PackageVersion: "1.0",
			Platform: "linux_amd64", State: store.ReleaseYanked, Visibility: store.Public}, BodyHash: strings.Repeat("a", 64)})
	}
	x.h.idx.Snapshots = &snapshotsWith{real: x.h.o.Snapshots, revoked: many}
	cs := &countingSigners{next: x.keys.Signers}
	x.keys.Signers = cs
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	x.st.Now = func() time.Time { return now }
	told := func() int {
		ev.mu.Lock()
		defer ev.mu.Unlock()
		n := 0
		for i, e := range ev.events {
			if strings.HasPrefix(e, "index.refused ") {
				n++
				if e != "index.refused "+indexActor+" index:prod" || ev.data[i]["file"] != info.RootPath || !strings.Contains(ev.data[i]["reason"].(string), "size") {
					t.Fatalf("the refusal: %s %+v", e, ev.data[i])
				}
			}
		}
		return n
	}
	for range 3 {
		if g := x.do(t, "GET", rootPath, nil); g.status != 503 || g.header.Get("ETag") != "" {
			t.Fatalf("a root that does not fit: %d", g.status)
		}
	}
	if told() != 1 || cs.opens.Load() != 0 {
		t.Fatalf("told %d times, the key opened %d times", told(), cs.opens.Load())
	}
	// the parts are served all the same: a reader that knows a name still reads what it took back
	if g := x.do(t, "GET", partsAt+many[0].Name+".info.json", nil); g.status != 200 {
		t.Fatalf("a part beside a root that is not served: %d", g.status)
	}
	now = now.Add(25 * time.Hour)
	if g := x.do(t, "GET", rootPath, nil); g.status != 503 || told() != 2 || cs.opens.Load() != 0 {
		t.Fatalf("after info.root_age: %d, told %d times", g.status, told())
	}
}

// The cache of tokens' roots: a view asked for is the most recently used; a file is counted as it
// is, a second signature in place of the first; the least recently used views go first.
func TestRootCache(t *testing.T) {
	c := newRootCache(100)
	ids := func() (out []string) {
		for el := c.order.Front(); el != nil; el = el.Next() {
			out = append(out, el.Value.(*rootEntry).id)
		}
		return out
	}
	a, b := c.get("a"), c.get("b")
	c.account("a", 30)
	c.account("b", 30)
	cc := c.get("c")
	c.account("c", 30)
	if c.size != 93 || !slices.Equal(ids(), []string{"c", "b", "a"}) {
		t.Fatalf("three views: %d bytes, %v", c.size, ids())
	}
	if c.get("a") != a || !slices.Equal(ids(), []string{"a", "c", "b"}) { // a get refreshes
		t.Fatalf("after a get: %v", ids())
	}
	c.account("a", 10) // signed again, smaller: counted in place
	if c.size != 73 || !slices.Equal(ids(), []string{"a", "c", "b"}) {
		t.Fatalf("a file counted again: %d bytes, %v", c.size, ids())
	}
	c.account("c", 70) // over the bound: the least recently used goes, b, not a
	if c.size != 82 || !slices.Equal(ids(), []string{"a", "c"}) || c.byID["b"] != nil {
		t.Fatalf("an eviction: %d bytes, %v", c.size, ids())
	}
	if c.get("b") == b || c.get("c") != cc {
		t.Fatal("a view dropped comes back as it was, or one kept does not")
	}
	c.get("b")
	c.account("b", 500) // larger than the cache: it alone stays
	if !slices.Equal(ids(), []string{"b"}) || c.size != 501 {
		t.Fatalf("a root larger than the cache: %d bytes, %v", c.size, ids())
	}
	c.account("gone", 10) // a view dropped meanwhile is not put back
	if len(c.byID) != 1 {
		t.Fatalf("a view that is not kept was counted: %v", ids())
	}
}

// Spec 0050: an artifact is a download. The content leaves the store's read slot before anything is
// sent, and the send takes a download slot of the replica and of the client, as a binary's.
func TestIndexArtifactBudget(t *testing.T) {
	x, _, _ := newIndexEnv(t)
	r := x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	doc := x.share(r, store.KindNotes, attachment.Markdown, "# Notes\n")
	art := "/acme/prod/" + info.ArtifactPath("tresor", doc.ContentHash)
	if g := x.do(t, "GET", art, nil); g.status != 200 {
		t.Fatalf("the artifact: %d", g.status)
	}
	// every download slot of the replica taken: the artifact waits its turn, as a binary does
	var held []func()
	for i := 0; ; i++ {
		release, ok := x.h.acquire(fmt.Sprintf("10.0.0.%d", i))
		if !ok {
			break
		}
		held = append(held, release)
	}
	if g := x.do(t, "GET", art, nil); g.status != 503 || g.header.Get("Retry-After") == "" || g.header.Get("ETag") != "" {
		t.Fatalf("an artifact with no download slot: %d %v", g.status, g.header)
	}
	if g := x.do(t, "HEAD", art, nil); g.status != 200 || g.header.Get("Content-Length") != itoa(len("# Notes\n")) {
		t.Fatalf("HEAD takes no slot: %d", g.status)
	}
	if len(x.h.slots) != len(held) {
		t.Fatalf("a refused artifact kept a slot: %d of %d", len(x.h.slots), len(held))
	}
	for _, release := range held {
		release()
	}
	if g := x.do(t, "GET", art, nil); g.status != 200 || len(x.h.slots) != 0 {
		t.Fatalf("after the slots came back: %d, %d held", g.status, len(x.h.slots))
	}
}

// dump is everything a channel's index serves, by what names it: the parts in each view, the infos
// of the builds, and the roots' ETags.
func dump(t *testing.T, x *infoindex.Index) map[string]string {
	t.Helper()
	out := map[string]string{}
	all := func(string) bool { return true }
	for _, name := range x.Names() {
		n := x.Name(name)
		for view, at := range map[string][2]bool{"public": {false, false}, "whole": {true, false}, "suspended": {true, true}} {
			switch f, refused := n.Part(at[0], at[1]); {
			case refused:
				out[view+" "+name] = "refused"
			case f != nil:
				out[view+" "+name] = f.Sum + " " + string(f.Data)
			}
		}
	}
	for i := range x.Snap.Releases {
		c := &x.Snap.Releases[i]
		if n := x.Name(c.Name); n != nil && n.Info(c) != nil {
			out["info "+c.Name+" "+c.PackageVersion+" "+c.BodyHash] = string(n.Info(c).Data)
		}
	}
	out["root public"] = x.Public().ETag
	out["root whole"] = x.View(all, false).ETag
	out["root suspended"] = x.View(all, true).ETag
	return out
}

// Spec 0050: nothing is stored, so what a replica serves must not depend on what it saw before.
// After every change of a long sequence, a builder that starts on the store as it is computes the
// same bytes as the one that lived through the changes.
func TestIndexFreshEqualsLongLived(t *testing.T) {
	x, _, _ := newIndexEnv(t)
	long := x.h.idx
	check := func(what string) {
		t.Helper()
		ch, err := x.st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		a, err := long.Get(ctx, ch)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		fresh := &infoindex.Builder{Store: x.st, Snapshots: x.h.o.Snapshots, MaxInfo: long.MaxInfo, MaxBytes: long.MaxBytes}
		b, err := fresh.Get(ctx, ch)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		was, is := dump(t, a), dump(t, b)
		for k, v := range is {
			if was[k] != v {
				t.Fatalf("after %s, %s: the long-lived index holds\n%.300s\na fresh one\n%.300s", what, k, was[k], v)
			}
		}
		if len(was) != len(is) {
			t.Fatalf("after %s: the long-lived index holds %d files, a fresh one %d", what, len(was), len(is))
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	file := ext(t, 2000, 1, cpp("1.0"))
	r10 := x.add(t, file, release.AddOptions{Unchecked: true, Name: "tresor"})
	check("a release")
	r11 := x.add(t, ext(t, 2000, 2, cpp("1.1")), release.AddOptions{Unchecked: true, Name: "tresor", Private: true})
	x.add(t, ext(t, 2000, 3, cpp("2.0")), release.AddOptions{Unchecked: true, Name: "acl"})
	check("a private release and another name")
	summary, docs := "A vault", "https://docs.example/tresor"
	_, err := x.rel.SetEntryMeta(ctx, admin, "acme", "", "tenant", "tresor", release.MetaWrite{Summary: &summary})
	must(err)
	check("a summary")
	_, err = x.rel.SetEntryMeta(ctx, admin, "acme", "", "tenant", "tresor", release.MetaWrite{Summary: &summary, Docs: &docs,
		Icon: &release.IconInput{ContentType: "image/png", Data: pngIcon(t)}})
	must(err)
	check("an icon and a link")
	first := x.share(r10, store.KindNotes, attachment.Markdown, "# Notes\n")
	check("a document shared")
	x.share(r11, store.KindNotes, attachment.Markdown, "# Private notes\n")
	check("a private document shared")
	k2 := x.attestationKey("att2.pem", false)
	check("an attestation key added")
	_, err = x.keys.ActivateAttestation(ctx, admin, "acme", k2.ID, 0, true)
	must(err)
	check("an attestation key activated")
	// a chain: a second version of the notes, and a third; then the middle one removed (re-linked)
	chain := []store.Attachment{first}
	for i := range 2 {
		a, err := x.att.Attach(ctx, admin, "acme", pkgtype.Of("tresor"), attachment.AttachInput{BodyHash: first.BodyHash, Kind: store.KindNotes,
			MediaType: attachment.Markdown, Title: "Notes again", Content: []byte("# Notes " + itoa(i) + "\n"), Supersedes: chain[len(chain)-1].ID})
		must(err)
		check("a superseding document attached")
		chain = append(chain, x.flag(a, true))
		check("a superseding document shared")
	}
	x.flag(chain[1], false)
	check("the middle of a chain un-shared")
	must(x.att.Remove(ctx, admin, "acme", pkgtype.Of("tresor"), chain[1].ID))
	check("the middle of a chain removed")
	x.flag(chain[0], false)
	check("a document un-shared")
	must(x.att.Remove(ctx, admin, "acme", pkgtype.Of("tresor"), chain[2].ID))
	check("a shared document removed")
	x.flag(chain[0], true)
	check("a document shared again")
	// the body of tresor 1.0, which has a document, released under another name
	x.add(t, file, release.AddOptions{Unchecked: true, Name: "vault"})
	check("a build for a body with documents")
	_, err = x.rel.Apply(ctx, admin, "acme", "prod", "tresor", r11.ID, release.Yank, 0)
	must(err)
	check("a yank")
	x.add(t, ext(t, 2000, 5, cpp("1.2")), release.AddOptions{Unchecked: true, Name: "tresor"})
	check("a release after documents")
	must(x.rel.ClearSource(ctx, admin, "acme", "prod", "tresor"))
	check("a name's source cleared")
	_, err = x.rel.SetSource(ctx, admin, "acme", "prod", "tresor", "tenant", "")
	must(err)
	check("a name's source selected again")
	_, _, err = x.rel.Block(ctx, admin, "acme", candidate(t, x.env, r10).BodyHash, "malware")
	must(err)
	check("a block")
}

// Spec 0050: the parts and infos kept take info.index_cache bytes: the least recently used
// channel's index goes first and is computed again when asked for; requests at the same time share
// one computation.
func TestIndexCache(t *testing.T) {
	x, _, _ := newIndexEnv(t)
	x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	channel := func(name string) store.Channel {
		t.Helper()
		c, err := x.st.GetChannel(ctx, "acme", name)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	get := func(name string) *infoindex.Index {
		t.Helper()
		idx, err := x.h.idx.Get(ctx, channel(name))
		if err != nil {
			t.Fatal(err)
		}
		return idx
	}
	// at once: one index
	got := make([]*infoindex.Index, 16)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() { defer wg.Done(); got[i] = get("prod") }()
	}
	wg.Wait()
	for _, idx := range got {
		if idx != got[0] || idx == nil {
			t.Fatal("requests at the same time computed the index more than once")
		}
	}
	// room for both channels: each is kept
	prod, empty := get("prod"), get("empty")
	if get("prod") != prod || get("empty") != empty {
		t.Fatal("an index was computed again with room for it")
	}
	// room for one: the least recently used goes, the one just used stays
	x.h.idx.MaxBytes = 1
	x.add(t, ext(t, 2000, 2, cpp("1.1")), release.AddOptions{Unchecked: true, Name: "tresor"})
	prod = get("prod") // computed again for the release: over the bound, the other channel's goes
	if get("prod") != prod {
		t.Fatal("the index just computed was dropped")
	}
	if again := get("empty"); again == empty {
		t.Fatal("the least recently used index was kept over the bound")
	}
	if get("prod") == prod {
		t.Fatal("two indexes kept in a cache with room for one")
	}
}

// Spec 0050: a change no replica marked (an older replica's write during a rolling upgrade) is
// served at the channel's next release, when everything is read again.
func TestIndexUnmarkedWrite(t *testing.T) {
	x, _, _ := newIndexEnv(t)
	x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	summary := "A vault"
	if _, err := x.rel.SetEntryMeta(ctx, admin, "acme", "", "tenant", "tresor", release.MetaWrite{Summary: &summary}); err != nil {
		t.Fatal(err)
	}
	_, root := x.root(nil)
	if _, p := x.part(root, "tresor", nil); p.Meta.Summary != summary {
		t.Fatalf("the part: %+v", p.Meta)
	}
	if err := store.ExecRaw(ctx, x.st, "UPDATE entry_meta SET summary = 'Written by an older replica' WHERE name = 'tresor'"); err != nil {
		t.Fatal(err)
	}
	_, root = x.root(nil)
	if _, p := x.part(root, "tresor", nil); p.Meta.Summary != summary {
		t.Fatalf("an unmarked write was read without a mark or a release: %+v", p.Meta)
	}
	x.add(t, ext(t, 2000, 2, cpp("2.0")), release.AddOptions{Unchecked: true, Name: "acl"})
	_, root = x.root(nil)
	if _, p := x.part(root, "tresor", nil); p.Meta.Summary != "Written by an older replica" {
		t.Fatalf("an unmarked write after the channel's next release: %+v", p.Meta)
	}
}
