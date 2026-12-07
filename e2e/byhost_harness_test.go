package e2e

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
)

// The by-host harness (spec 0051): DuckDB v2.0.1 registers a repository by its host,
//
//	CREATE EXTENSION REPOSITORY repo.kista.test;
//
// which reads https://repo.kista.test/.well-known/duckdb-extension-repo.json on port 443. DuckDB
// refuses an IP, a port, localhost and *.localhost as such a name, and httpfs has no way to resolve
// a name elsewhere, so the test process runs
//
//   - a CONNECT proxy, which DuckDB is pointed at with SET GLOBAL http_proxy and which maps
//     byHostName:443 (and nothing else but kista's own address) to
//   - a TLS front with the harness CA's leaf for that name (SET GLOBAL ca_cert_file), which hands
//     every request to a kista the suite started, as the client sent it (the same Host, no header
//     added), and records it: the front is what sees Authorization and If-None-Match.
//
// Nothing here is privileged: no DNS, no /etc/hosts, no port 443. Not exercised for the same reason:
// DNS and a listener on a real port 443.
//
// kista does not serve the host's file yet (serve.host_repository, a later pull request of spec
// 0051). Until it does, a test tells the front to answer it (serveHostFile), with a static document
// naming a real kista channel's prefix under the same host. With no answer set the host's file goes
// to kista like everything else: the pull request that adds kista's route removes one line of the
// test and changes no case. The refusals keep their answers: kista never serves a malformed file.

// hostFilePath is where DuckDB reads a host's file, and a prefix's keys under the prefix.
const hostFilePath = "/.well-known/duckdb-extension-repo.json"

// byHostName is the name the by-host cases register: two labels, the last one letters only, and not
// under .localhost (DuckDB's rule for a repository's host).
const byHostName = "repo.kista.test"

// frontRequest is one request the TLS front saw, as DuckDB sent it.
type frontRequest struct {
	Method      string
	Host        string
	Path        string
	Auth        string
	IfNoneMatch string
	Status      int
}

func (q frontRequest) String() string {
	s := fmt.Sprintf("%s https://%s%s -> %d", q.Method, q.Host, q.Path, q.Status)
	if q.Auth != "" {
		s += " [Authorization]"
	}
	if q.IfNoneMatch != "" {
		s += " [If-None-Match]"
	}
	return s
}

// byHost is the proxy and the front of one test.
type byHost struct {
	t     *testing.T
	proxy string // host:port of the CONNECT proxy, for http_proxy

	mu       sync.Mutex
	hostFile *hostFileAnswer // what the front answers for the host's file; nil: kista answers it
	log      []frontRequest
	connects []string // every request the proxy got: "CONNECT host:port", or a refused one
}

// hostFileAnswer is the front's answer for /.well-known/duckdb-extension-repo.json at the root.
type hostFileAnswer struct {
	status int
	body   string
	header http.Header
}

// newByHost starts the proxy and the front before kista at upstream (host:port of its TLS listener).
func newByHost(t *testing.T, upstream string) *byHost {
	t.Helper()
	bh := &byHost{t: t}
	ca := testCA(t)
	pool := x509.NewCertPool()
	caPEM, err := os.ReadFile(ca.caFile)
	if err != nil {
		t.Fatal(err)
	}
	pool.AppendCertsFromPEM(caPEM)
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(&url.URL{Scheme: "https", Host: upstream})
			r.Out.Host = r.In.Host // kista sees the name the client asked for
		},
		// no Accept-Encoding of Go's own: DuckDB's client sends none
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, DisableCompression: true},
	}
	front := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		defer func() {
			bh.mu.Lock()
			bh.log = append(bh.log, frontRequest{Method: r.Method, Host: r.Host, Path: r.URL.Path,
				Auth: r.Header.Get("Authorization"), IfNoneMatch: r.Header.Get("If-None-Match"), Status: rec.status})
			bh.mu.Unlock()
		}()
		var a *hostFileAnswer
		if r.URL.Path == hostFilePath {
			bh.mu.Lock()
			a = bh.hostFile
			bh.mu.Unlock()
		}
		if a == nil {
			rp.ServeHTTP(rec, r)
			return
		}
		for k, v := range a.header {
			rec.Header()[k] = v
		}
		if rec.Header().Get("Content-Type") == "" {
			rec.Header().Set("Content-Type", "application/json")
		}
		rec.WriteHeader(a.status)
		_, _ = io.WriteString(rec, a.body)
	}))
	front.TLS = &tls.Config{Certificates: []tls.Certificate{ca.leaf}}
	// a client that does not trust the CA is a case here, not noise for stderr
	front.Config.ErrorLog = log.New(io.Discard, "", 0)
	front.StartTLS()
	t.Cleanup(front.Close)
	frontAddr := front.Listener.Addr().String()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	bh.proxy = ln.Addr().String()
	var tunnels sync.WaitGroup
	proxy := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := r.Method + " " + r.RequestURI
		// two names are hosts here: the test name on 443, which is the front, and kista's own
		// address (the boot repository's: a bare UPDATE EXTENSIONS goes back to it). Everything
		// else DuckDB asks the proxy for is refused and stays in the log.
		dial := ""
		if r.Method == http.MethodConnect {
			switch r.RequestURI {
			case byHostName + ":443":
				dial = frontAddr
			case upstream:
				dial = upstream
			}
		}
		if dial == "" {
			bh.note(target + " refused")
			http.Error(w, "the by-host harness tunnels only "+byHostName+":443 and "+upstream, http.StatusBadGateway)
			return
		}
		bh.note(target)
		up, err := net.Dial("tcp", dial)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			up.Close()
			http.Error(w, "no hijack", http.StatusInternalServerError)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			up.Close()
			return
		}
		tunnels.Add(2)
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() {
			defer tunnels.Done()
			_, _ = io.Copy(up, buf)
			_ = up.(*net.TCPConn).CloseWrite()
		}()
		go func() {
			defer tunnels.Done()
			_, _ = io.Copy(conn, up)
			conn.Close()
			up.Close()
		}()
	})}
	go func() { _ = proxy.Serve(ln) }()
	t.Cleanup(func() {
		proxy.Close()
		front.CloseClientConnections()
		tunnels.Wait()
	})
	return bh
}

func (bh *byHost) note(s string) {
	bh.mu.Lock()
	bh.connects = append(bh.connects, s)
	bh.mu.Unlock()
}

// serveHostFile makes the front answer the host's file with body (status 200) from now on.
func (bh *byHost) serveHostFile(body string) {
	bh.answerHostFile(&hostFileAnswer{status: 200, body: body})
}

// noHostFile is the answer of a host that has no such file.
func noHostFile() *hostFileAnswer {
	return &hostFileAnswer{status: http.StatusNotFound, body: "404 page not found\n", header: http.Header{"Content-Type": {"text/plain; charset=utf-8"}}}
}

// answerHostFile makes the front answer the host's file with a (nil: kista answers it), and returns
// what puts the earlier answer back.
func (bh *byHost) answerHostFile(a *hostFileAnswer) (restore func()) {
	bh.mu.Lock()
	was := bh.hostFile
	bh.hostFile = a
	bh.mu.Unlock()
	return func() {
		bh.mu.Lock()
		bh.hostFile = was
		bh.mu.Unlock()
	}
}

// client is a Go client that reaches the host as DuckDB does: through the proxy's tunnel, trusting
// the harness CA. It holds kista's side of a request DuckDB does not send (yet).
func (bh *byHost) client() *http.Client {
	bh.t.Helper()
	pool := x509.NewCertPool()
	caPEM, err := os.ReadFile(testCA(bh.t).caFile)
	if err != nil {
		bh.t.Fatal(err)
	}
	pool.AppendCertsFromPEM(caPEM)
	tr := &http.Transport{
		Proxy:              http.ProxyURL(&url.URL{Scheme: "http", Host: bh.proxy}),
		TLSClientConfig:    &tls.Config{RootCAs: pool},
		DisableCompression: true,
	}
	bh.t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

// mark is a position in the front's log; requests(mark) is what came after it.
func (bh *byHost) mark() int {
	bh.mu.Lock()
	defer bh.mu.Unlock()
	return len(bh.log)
}

func (bh *byHost) requests(mark int) []frontRequest {
	bh.mu.Lock()
	defer bh.mu.Unlock()
	return append([]frontRequest(nil), bh.log[mark:]...)
}

// proxied is every request the proxy got since the test began.
func (bh *byHost) proxied() []string {
	bh.mu.Lock()
	defer bh.mu.Unlock()
	return append([]string(nil), bh.connects...)
}

// byHostClient is one DuckDB installation: an extension directory and a repository directory of its
// own (not the caller's ~/.duckdb, where a second run of a plain CREATE would find the first run's
// repository), shared by the processes started from it.
type byHostClient struct {
	t      *testing.T
	b      *build
	bh     *byHost
	extDir string
	opts   map[string]string
}

// newClient makes an installation and gives it httpfs the only way a client of a kista alone can
// get it: a first process with allow_extension_repositories = 'allowed' registers boot by prefix,
// over plain http with the key in the statement, and installs httpfs from it. The setting only
// tightens (hosts, the default, is its loosest value), so the by-host statements, which are to be
// shown under the default, run in later processes: session() starts one with no setting at all.
//
// t is the test the client belongs to (a subtest's own t: its directories, and a failed bootstrap
// fails that subtest alone).
func (bh *byHost) newClient(t *testing.T, b *build, bootURL, bootKey string) *byHostClient {
	t.Helper()
	c := &byHostClient{t: t, b: b, bh: bh, extDir: t.TempDir()}
	c.opts = map[string]string{
		"extension_directory":            c.extDir,
		"extension_repository_directory": t.TempDir(),
		"autoinstall_known_extensions":   "false",
		"autoload_known_extensions":      "false",
	}
	first := map[string]string{"allow_extension_repositories": "allowed"}
	for k, v := range c.opts {
		first[k] = v
	}
	mustOK(t, (&session{t: t, b: b, opts: first}).exec(
		createRepo("boot", bootURL, bootKey),
		"INSTALL httpfs FROM boot",
	))
	return c
}

// prelude is what a by-host process runs first: httpfs from the repository the first process made
// (an existing repository stays trusted under the default), then the proxy and the CA. Both are
// GLOBAL: the SDK's licence fetch opens its own connection, and a prefix's keys are read through the
// database's file system, which sees no session setting.
func (c *byHostClient) prelude() []string {
	return []string{
		"LOAD httpfs FROM boot",
		"SET GLOBAL http_proxy = " + sqlString(c.bh.proxy),
		"SET GLOBAL ca_cert_file = " + sqlString(testCA(c.t).caFile),
	}
}

const preludeLen = 3

// run starts a process at DuckDB's default allow_extension_repositories, runs the prelude and stmts,
// logs every statement with its exact result, and returns the results of stmts.
func (c *byHostClient) run(stmts ...string) []result {
	c.t.Helper()
	res := c.bare(append(c.prelude(), stmts...)...)
	mustOK(c.t, res[:preludeLen])
	return res[preludeLen:]
}

// bare is run without the prelude: no httpfs, no proxy, no CA.
func (c *byHostClient) bare(stmts ...string) []result {
	c.t.Helper()
	return c.start(c.opts, stmts...)
}

// allowed is bare in a process started with allow_extension_repositories = 'allowed': one that may
// add a repository by its prefix.
func (c *byHostClient) allowed(stmts ...string) []result {
	c.t.Helper()
	opts := map[string]string{"allow_extension_repositories": "allowed"}
	for k, v := range c.opts {
		opts[k] = v
	}
	return c.start(opts, stmts...)
}

func (c *byHostClient) start(opts map[string]string, stmts ...string) []result {
	c.t.Helper()
	res := (&session{t: c.t, b: c.b, opts: opts}).exec(stmts...)
	for _, r := range res {
		logResult(c.t, r)
	}
	return res
}

// logResult records a statement and what DuckDB answered, exactly: the evidence of these cases.
func logResult(t *testing.T, r result) {
	t.Helper()
	stmt := r.Stmt
	// a key or a token says nothing here
	if i := strings.Index(stmt, "-----BEGIN"); i >= 0 {
		stmt = stmt[:i] + "…'"
	}
	if i := strings.Index(stmt, "BEARER_TOKEN '"); i >= 0 {
		if j := strings.Index(stmt[i+14:], "'"); j >= 0 {
			stmt = stmt[:i+14] + "…" + stmt[i+14+j:]
		}
	}
	if !r.OK {
		t.Logf("duckdb> %s\n         ERROR %s", stmt, r.Error)
		return
	}
	t.Logf("duckdb> %s\n         %v %v", stmt, r.Columns, r.Rows)
}

// logRequests records in t's log what the front saw since mark, and returns it.
func (bh *byHost) logRequests(t *testing.T, mark int) []frontRequest {
	t.Helper()
	qs := bh.requests(mark)
	for _, q := range qs {
		t.Logf("   front< %s", q)
	}
	return qs
}

// column returns the value of column name in the first row of r.
func column(t *testing.T, r result, name string) any {
	t.Helper()
	if !r.OK || len(r.Rows) == 0 {
		t.Fatalf("%s: no row (%s)", r.Stmt, r.Error)
	}
	for i, c := range r.Columns {
		if c == name {
			return r.Rows[0][i]
		}
	}
	t.Fatalf("%s: no column %q in %v", r.Stmt, name, r.Columns)
	return nil
}
