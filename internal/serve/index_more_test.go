package serve

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/infoindex"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/repoindex"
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
// with the request. The info and the icon answer a refused token as the binary does; an icon
// answers unread grants 503.
func TestIndexTokens(t *testing.T) {
	x, idp, adm := newIndexEnv(t)
	x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	priv := x.add(t, ext(t, 2000, 2, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "acl", Private: true})
	if _, err := x.rel.Apply(ctx, admin, "acme", "prod", "acl", priv.ID, release.Yank, 0); err != nil {
		t.Fatal(err)
	}
	x.add(t, ext(t, 2000, 3, cpp("1.1")), release.AddOptions{Unchecked: true, Name: "acl", Private: true})
	secret := x.meta("acl", "Access control", pngIcon(t))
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
	art := "/acme/prod/" + info.ArtifactPath("acl", secret)
	if g := x.do(t, "GET", art, bearerHdr(good)); g.status != 503 {
		t.Errorf("an icon with the grants unread: %d", g.status)
	}
	if g := x.do(t, "GET", art, nil); g.status != 404 {
		t.Errorf("a private name's icon, anonymous, with the grants unread: %d", g.status)
	}
	x.h.o.Auths = auths
	if g := x.do(t, "GET", art, bearerHdr(good)); g.status != 200 {
		t.Fatalf("a private name's icon to its install holder: %d", g.status)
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
	x.add(t, ext(t, 2000, 2, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "acl", Private: true})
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
	signs := cs.signs.Load()
	x.meta("acl", "Access control", nil)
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
	x, idp, adm := newIndexEnv(t)
	ev := &fakeEvents{}
	x.h.o.Events = ev
	x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	var many []store.Candidate
	for i := range 28000 { // 64-byte names: over 4 MiB of names and hashes
		many = append(many, store.Candidate{Release: store.Release{ID: "y" + itoa(i), Name: fmt.Sprintf("n%063d", i), PackageVersion: "1.0",
			Platform: "linux_amd64", State: store.ReleaseYanked, Visibility: store.Public}, BodyHash: strings.Repeat("a", 64)})
	}
	for who, name := range map[string]string{"alice": "acl", "bob": "hidden"} {
		x.add(t, ext(t, 2000, uint64(len(name)), cpp("1.0")), release.AddOptions{Unchecked: true, Name: name, Private: true})
		if _, err := adm.AddGrant(ctx, admin, "acme", "subject:corp|"+who, []string{"install"}, tenants.GrantOn{Package: name}); err != nil {
			t.Fatal(err)
		}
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
	// two tokens' views do not fit either: told once for the channel, not once per view
	for _, who := range []string{"alice", "bob"} {
		if g := x.do(t, "GET", rootPath, bearerHdr(idp.token(t, map[string]any{"sub": who}))); g.status != 503 {
			t.Fatalf("%s's root, which does not fit: %d", who, g.status)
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

// Spec 0050: an icon is a download. It is read whole before anything is sent, and the send takes a
// download slot of the replica and of the client, as a binary's.
func TestIndexArtifactBudget(t *testing.T) {
	x, _, _ := newIndexEnv(t)
	x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	icon := pngIcon(t)
	art := "/acme/prod/" + info.ArtifactPath("tresor", x.meta("tresor", "A vault", icon))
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
	if g := x.do(t, "HEAD", art, nil); g.status != 200 || g.header.Get("Content-Length") != itoa(len(icon)) {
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
	var names []string
	for _, list := range [][]store.Candidate{x.Snap.Releases, x.Snap.Revoked} {
		for _, c := range list {
			if !slices.Contains(names, c.Name) {
				names = append(names, c.Name)
			}
		}
	}
	for _, name := range names {
		n := x.Name(name)
		if n == nil {
			t.Fatalf("the index has nothing of %s", name)
		}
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
		fresh := &infoindex.Builder{Store: x.st, Snapshots: x.h.o.Snapshots, MaxBytes: long.MaxBytes}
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
	_, err = x.rel.SetEntryMeta(ctx, admin, "acme", "", "tenant", "tresor", release.MetaWrite{Docs: &docs})
	must(err)
	check("the summary and the icon cleared")
	x.meta("acl", "Access control", pngIcon(t))
	check("another name's metadata")
	// several names marked between two requests
	x.meta("acl", "Access control lists", nil)
	x.meta("tresor", "A vault, again", pngIcon(t))
	check("two names' metadata")
	// the body of tresor 1.0 released under another name
	x.add(t, file, release.AddOptions{Unchecked: true, Name: "vault"})
	check("a body under another name")
	x.meta("vault", "The same vault", nil)
	check("its metadata")
	_, err = x.rel.Apply(ctx, admin, "acme", "prod", "tresor", r11.ID, release.Yank, 0)
	must(err)
	check("a yank")
	x.add(t, ext(t, 2000, 5, cpp("1.2")), release.AddOptions{Unchecked: true, Name: "tresor"})
	check("a release after the metadata")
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
	// an index costs something whatever it holds: of two channels without a name, a small cache
	// keeps one
	x.h.idx.MaxBytes = 1 << 10
	none, other := get("empty"), get("mirror")
	if get("mirror") != other || get("empty") == none {
		t.Fatal("two indexes without names are kept in a cache smaller than either")
	}
	// room for one: the least recently used goes, the one just used stays
	x.h.idx.MaxBytes = 1
	empty = get("empty")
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

// The root is signed by the serving key of the index its ETag was computed from, whatever the
// channel's row said when the request read it: a rotation between the two reads must not sign with
// the old key under the new key's ETag.
func TestIndexRootKeyIsTheIndexs(t *testing.T) {
	x, _, _ := newIndexEnv(t)
	x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	stale, err := x.st.GetServeChannel(ctx, "acme", "prod") // read before the rotation
	if err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(x.dir, "b.pem")); err != nil {
		t.Fatal(err)
	}
	k2, err := x.keys.Add(ctx, admin, "acme", "prod", "file:b.pem", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.keys.Activate(ctx, admin, "acme", "prod", k2.ID, 0, true); err != nil {
		t.Fatal(err)
	}
	if _, moved, err := x.rel.Resign(ctx, stale.Channel.ID, nil); err != nil || !moved {
		t.Fatalf("the serving key did not move: %v", err)
	}
	now, err := x.st.GetServeChannel(ctx, "acme", "prod")
	if err != nil || now.Channel.ServingKeyID == stale.Channel.ServingKeyID {
		t.Fatalf("the channel after the rotation: %v", err)
	}
	idx, err := x.h.idx.Get(ctx, now.Channel)
	if err != nil {
		t.Fatal(err)
	}
	file := x.h.signedRoot(ctx, stale, idx, idx.Public(), idx.PublicRoot)
	pub, _ := x509.ParsePKIXPublicKey(k2.PublicKey)
	if _, err := info.VerifyRoot(file, map[string]*rsa.PublicKey{k2.Fingerprint: pub.(*rsa.PublicKey)}); err != nil {
		t.Fatalf("a root signed for a request that read the channel before the rotation: %v", err)
	}
	if served := x.do(t, "GET", rootPath, nil); !bytes.Equal(served.body, file) || served.header.Get("ETag") != idx.Public().ETag {
		t.Fatal("the root served is not the one signed for the index")
	}
}

// panicSigners is a key source whose signatures panic.
type panicSigners struct{ next countingOpener }

type countingOpener interface {
	Open(ctx context.Context, ref string) (signer.Signer, error)
}

func (p panicSigners) Open(ctx context.Context, ref string) (signer.Signer, error) {
	sg, err := p.next.Open(ctx, ref)
	return panicSigner{sg}, err
}

type panicSigner struct{ signer.Signer }

func (panicSigner) Sign(context.Context, extfile.BodyHash) ([]byte, error) { panic("the signer broke") }

// A signature or a computation that panics leaves nothing waiting for it: the requests that shared
// it are answered, and the next one starts again.
func TestIndexFlightsSurviveAPanic(t *testing.T) {
	x, _, _ := newIndexEnv(t)
	x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor"})
	sc, err := x.st.GetServeChannel(ctx, "acme", "prod")
	if err != nil {
		t.Fatal(err)
	}
	idx, err := x.h.idx.Get(ctx, sc.Channel)
	if err != nil {
		t.Fatal(err)
	}
	signers := x.keys.Signers
	x.keys.Signers = panicSigners{signers}
	panicked := func(f func()) (did bool) {
		defer func() { did = recover() != nil }()
		f()
		return false
	}
	if !panicked(func() { x.h.signedRoot(ctx, sc, idx, idx.Public(), idx.PublicRoot) }) {
		t.Fatal("the signer did not panic")
	}
	idx.PublicRoot.Mu.Lock()
	flight, file := idx.PublicRoot.Flight, idx.PublicRoot.File
	idx.PublicRoot.Mu.Unlock()
	if flight != nil || file != nil {
		t.Fatal("a signature that panicked left its flight, or a file")
	}
	x.keys.Signers = signers
	if g := x.do(t, "GET", rootPath, nil); g.status != 200 {
		t.Fatalf("the root after a signature that panicked: %d", g.status)
	}

	// the index: a computation that panics (here, telling of a part that is not served)
	x.h.idx.Snapshots = &snapshotsWith{real: x.h.o.Snapshots, revoked: []store.Candidate{{Release: store.Release{ID: "w", Name: "tresor",
		PackageVersion: "0.1", Platform: "linux_amd64", State: store.ReleaseYanked, Visibility: store.Public}, BodyHash: strings.Repeat("a", 64),
		Withdrawn: true, WithdrawnReason: strings.Repeat("r", 5<<20)}}}
	refused := x.h.idx.Refused
	x.h.idx.Refused = func(context.Context, store.Channel, string, string, string) { panic("telling broke") }
	if !panicked(func() { _, _ = x.h.idx.Get(ctx, sc.Channel) }) {
		t.Fatal("the computation did not panic")
	}
	x.h.idx.Refused = refused
	done := make(chan error, 1)
	go func() { _, err := x.h.idx.Get(ctx, sc.Channel); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the index after a computation that panicked: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("a computation that panicked left the channel's requests waiting")
	}
}

// An info answers a valid token without install on the name as the binary does: a missing path, and
// the refusal recorded.
func TestIndexInfoRefusal(t *testing.T) {
	x, idp, _ := newIndexEnv(t)
	ev := &fakeEvents{}
	x.h.o.Events = ev
	x.add(t, ext(t, 2000, 1, cpp("1.0")), release.AddOptions{Unchecked: true, Name: "tresor", Private: true})
	tok := bearerHdr(idp.token(t, nil))
	const p = "/acme/prod/tresor/1.0/v2.0.0/linux_amd64/tresor"
	if g := x.do(t, "GET", p+".info.json", tok); g.status != 404 {
		t.Fatalf("a private build's info, a token without install: %d", g.status)
	}
	if g := x.do(t, "GET", p+".duckdb_extension", tok); g.status != 404 {
		t.Fatalf("its binary: %d", g.status)
	}
	if g := x.do(t, "GET", p+".info.json", nil); g.status != 401 {
		t.Fatalf("anonymous: %d", g.status)
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	var info, binary int
	for i, e := range ev.events {
		switch {
		case strings.HasPrefix(e, "authz.refused ") && strings.HasSuffix(e, " route:info"):
			info++
			if ev.data[i]["route"] != "GET info" || ev.data[i]["status"] != 404 || ev.tenants[i] == "" {
				t.Fatalf("the info's refusal: %s %+v", e, ev.data[i])
			}
		case strings.HasPrefix(e, "authz.refused ") && strings.HasSuffix(e, " route:extension"):
			binary++
		}
	}
	if info != 1 || binary != 1 {
		t.Fatalf("refusals recorded: %d for the info, %d for the binary: %v", info, binary, ev.events)
	}
}

// Spec 0050: a server and a static tree that hold the same builds and metadata write the same
// part, byte for byte: one order of the builds and one choice of a build's href (internal/info).
func TestIndexPartEqualsStaticTree(t *testing.T) {
	x, _, _ := newIndexEnv(t)
	// versions whose byte order is not their number order, one of them current
	for i, v := range []string{"1.9", "1.10", "1.2"} {
		x.add(t, ext(t, 2000, uint64(i+1), cpp(v)), release.AddOptions{Unchecked: true, Name: "tresor"})
	}
	x.add(t, ext(t, 2000, 9, cpp("2.0")), release.AddOptions{Unchecked: true, Name: "acl"})
	x.meta("tresor", "A vault", nil)
	// the tree: what the channel serves, file by file, at the paths it serves them
	tree := t.TempDir()
	fetch := func(rel string) {
		t.Helper()
		a := x.do(t, "GET", "/acme/prod/"+rel, nil)
		if a.status != 200 {
			t.Fatalf("%s: %d", rel, a.status)
		}
		if err := os.MkdirAll(filepath.Join(tree, filepath.Dir(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tree, rel), a.body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range []string{"v2.0.0/linux_amd64/tresor.duckdb_extension.gz", "v2.0.0/linux_amd64/acl.duckdb_extension.gz",
		"tresor/1.9/v2.0.0/linux_amd64/tresor.duckdb_extension.gz", "tresor/1.10/v2.0.0/linux_amd64/tresor.duckdb_extension.gz",
		"tresor/1.2/v2.0.0/linux_amd64/tresor.duckdb_extension.gz", "acl/2.0/v2.0.0/linux_amd64/acl.duckdb_extension.gz"} {
		fetch(rel)
	}
	meta := filepath.Join(t.TempDir(), "meta.yaml")
	if err := os.WriteFile(meta, []byte("extensions:\n  tresor:\n    summary: A vault\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sg, err := x.keys.Signers.Open(ctx, "file:a.pem")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repoindex.Run(ctx, repoindex.Options{Dir: tree, Signer: sg, Meta: meta, Limits: x.rel.Meta, MaxBody: 1 << 20}); err != nil {
		t.Fatalf("the static tree: %v", err)
	}
	_, root := x.root(nil)
	for _, name := range []string{"tresor", "acl"} {
		served, part := x.part(root, name, nil)
		static, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(info.PartPath(name))))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(static, served.body) {
			t.Fatalf("the part of %s:\nthe server  %s\nthe tree    %s", name, served.body, static)
		}
		// and the info at the href both name is the same file
		for _, b := range part.Builds {
			tree, err := os.ReadFile(filepath.Join(tree, filepath.FromSlash(b.Href)))
			if a := x.do(t, "GET", "/acme/prod/"+b.Href, nil); err != nil || !bytes.Equal(a.body, tree) {
				t.Fatalf("the info of %s %s at %s: %v", name, b.Version, b.Href, err)
			}
		}
	}
	// the order is the format's, not the versions': 1.10 before 1.2 before 1.9
	_, part := x.part(root, "tresor", nil)
	if got := []string{part.Builds[0].Version, part.Builds[1].Version, part.Builds[2].Version}; !slices.Equal(got, []string{"1.10", "1.2", "1.9"}) {
		t.Fatalf("the builds' order: %v", got)
	}
}
