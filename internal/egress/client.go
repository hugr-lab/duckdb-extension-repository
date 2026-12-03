package egress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/idna"

	"github.com/hugr-lab/duckdb-extension-repository/internal/secretfile"
)

// Errors, one per class; messages carry the host and nothing else.
var (
	ErrRefused  = errors.New("egress: refused")
	ErrConnect  = errors.New("egress: cannot connect")
	ErrStatus   = errors.New("egress: unexpected status")
	ErrTooLarge = errors.New("egress: response too large")
	// ErrAuth is an answer 401 or 403: the request's credential is not accepted.
	ErrAuth = errors.New("egress: not authorized")
)

// Config configures a client.
type Config struct {
	Allow             []Allow
	AllowLoopbackHTTP bool   // development only (config enforces it)
	OwnHost           string // the deployment's public host: never fetched
	Proxy             *url.URL
	CAFile            string
	Timeout           time.Duration // total per request; default 10s
	MaxBytes          int64         // default 1 MiB
	// Hosts is egress.hosts (spec 0044): nil narrows nothing; non-nil (empty included), only a URL
	// whose host is on it is fetched, the address rules applying as ever.
	Hosts *Hosts
	// Log takes the refusals of hosts not on Hosts (default slog.Default()).
	Log *slog.Logger
	// Resolve replaces DNS resolution (tests).
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
}

// Client fetches URLs on a tenant's behalf.
type Client struct {
	allow    []Allow
	loopback bool
	ownHost  string
	proxy    *url.URL
	timeout  time.Duration
	maxBytes int64
	hosts    *Hosts
	log      *slog.Logger
	resolve  func(ctx context.Context, host string) ([]netip.Addr, error)
	hc       *http.Client
}

// New returns a client.
func New(cfg Config) (*Client, error) {
	c := &Client{allow: cfg.Allow, loopback: cfg.AllowLoopbackHTTP, ownHost: normalHost(cfg.OwnHost),
		proxy: cfg.Proxy, timeout: cfg.Timeout, maxBytes: cfg.MaxBytes, hosts: cfg.Hosts, log: cfg.Log, resolve: cfg.Resolve}
	if c.log == nil {
		c.log = slog.Default()
	}
	if c.timeout == 0 {
		c.timeout = 10 * time.Second
	}
	if c.maxBytes == 0 {
		c.maxBytes = 1 << 20
	}
	if c.resolve == nil {
		c.resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := secretfile.Read(cfg.CAFile, secretfile.Public, secretfile.LargeLimit)
		if err != nil {
			return nil, fmt.Errorf("egress: ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("egress: ca_file holds no certificate")
		}
		tlsCfg.RootCAs = pool
	}
	c.hc = &http.Client{
		Transport: &http.Transport{
			Proxy:                 nil, // never from the environment; an explicit proxy is dialed below
			DialContext:           c.dial,
			TLSClientConfig:       tlsCfg,
			TLSHandshakeTimeout:   c.timeout,
			ResponseHeaderTimeout: c.timeout,
			DisableCompression:    true, // the size cap applies to what is read
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c, nil
}

// dial checks the host's name against egress.hosts, resolves the host itself, checks every address,
// and connects to a checked one: directly, or through the explicit proxy with CONNECT to that
// address. A Control hook re-checks the address the socket actually connects to.
func (c *Client) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(address)
	if err != nil {
		return nil, ErrRefused
	}
	// spec 0044: the name the transport dials, before it is resolved, dialed or sent to the proxy
	if err := c.refusedHost(host); err != nil {
		return nil, err
	}
	p, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil {
		return nil, ErrRefused
	}
	port := uint16(p)
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else if addrs, err = c.resolve(ctx, host); err != nil {
		// one answer for "does not resolve" and "resolves inside": neither tells a tenant administrator
		// which internal names exist
		return nil, fmt.Errorf("%w: %s cannot be reached", ErrRefused, host)
	}
	var checked []netip.Addr
	for _, a := range addrs {
		if c.check(a, port) || c.loopback && a.Unmap().IsLoopback() {
			checked = append(checked, a.Unmap())
		}
	}
	if len(checked) == 0 || len(checked) != len(addrs) {
		// one refused address refuses the host: a name that resolves to an internal address too is
		// not trusted for its public ones either
		return nil, fmt.Errorf("%w: %s cannot be reached", ErrRefused, host)
	}
	d := &net.Dialer{Timeout: c.timeout, Control: func(_, addr string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(addr)
		if err != nil {
			return ErrRefused
		}
		if c.proxy != nil {
			return nil // the proxy's own address; the target was checked above
		}
		if !c.check(ap.Addr(), ap.Port()) && (!c.loopback || !ap.Addr().Unmap().IsLoopback()) {
			return ErrRefused
		}
		return nil
	}}
	target := netip.AddrPortFrom(checked[0], port).String()
	if c.proxy == nil {
		for _, a := range checked { // each checked address in turn (a dual-stack host without IPv6 routing)
			conn, err := d.DialContext(ctx, network, netip.AddrPortFrom(a, port).String())
			if err == nil {
				return conn, nil
			}
			if ctx.Err() != nil {
				break
			}
		}
		return nil, fmt.Errorf("%w: %s", ErrConnect, host)
	}
	conn, err := d.DialContext(ctx, network, c.proxy.Host)
	if err != nil {
		return nil, fmt.Errorf("%w: the egress proxy", ErrConnect)
	}
	_ = conn.SetDeadline(time.Now().Add(c.timeout))
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("%w: the egress proxy", ErrConnect)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != http.StatusOK || br.Buffered() > 0 {
		_ = conn.Close()
		return nil, fmt.Errorf("%w: the egress proxy refused %s", ErrConnect, host)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// checkURL refuses what egress never fetches: other schemes, userinfo, the deployment's own host,
// ports other than 443 unless allowlisted (the dial checks the port per address).
func (c *Client) checkURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Opaque != "" {
		return nil, fmt.Errorf("%w: not an absolute URL", ErrRefused)
	}
	switch u.Scheme {
	case "https":
	case "http":
		a, err := netip.ParseAddr(u.Hostname())
		if !c.loopback || (err != nil || !a.Unmap().IsLoopback()) && !strings.EqualFold(u.Hostname(), "localhost") {
			return nil, fmt.Errorf("%w: %s is not https", ErrRefused, u.Hostname())
		}
	default:
		return nil, fmt.Errorf("%w: %s is not https", ErrRefused, u.Hostname())
	}
	if strings.Contains(u.Hostname(), "%") {
		return nil, fmt.Errorf("%w: a zoned address", ErrRefused)
	}
	if err := c.refusedHost(u.Hostname()); err != nil { // spec 0044: early and clear; dial decides
		return nil, err
	}
	if c.ownHost != "" && normalHost(u.Hostname()) == c.ownHost {
		return nil, fmt.Errorf("%w: %s is this deployment", ErrRefused, u.Hostname())
	}
	return u, nil
}

// refusedHost is a host not on egress.hosts, logged (nil without a list, or for a listed host).
func (c *Client) refusedHost(host string) error {
	if c.hosts == nil || c.hosts.allowed(host) {
		return nil
	}
	c.log.Warn("egress: refused: the host is not on egress.hosts", "host", host)
	return &HostError{Host: host}
}

// normalHost is a host name as resolution sees it: the port dropped, IDNA-mapped, lowercase,
// without a trailing dot.
func normalHost(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	if a, err := idna.Lookup.ToASCII(h); err == nil {
		h = a
	}
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

// Get fetches a URL: a 200 answer of at most MaxBytes, its body and headers. It accepts JSON and a
// JWK Set's own type (RFC 7517): an issuer such as the Kubernetes API server answers a JWKS request
// that accepts only application/json with 406.
func (c *Client) Get(ctx context.Context, raw string) ([]byte, http.Header, error) {
	u, err := c.checkURL(raw)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: not an absolute URL", ErrRefused)
	}
	req.Header.Set("Accept", "application/json, application/jwk-set+json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, nil, doErr(err, u)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, &StatusError{Status: resp.StatusCode, Host: u.Hostname()}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %s", ErrConnect, u.Hostname())
	}
	if int64(len(b)) > c.maxBytes {
		return nil, nil, fmt.Errorf("%w: %s", ErrTooLarge, u.Hostname())
	}
	return b, resp.Header, nil
}

// doErr maps a transport error to its class; a refused host stays its *HostError.
func doErr(err error, u *url.URL) error {
	var oe *net.OpError
	if he := (*HostError)(nil); errors.As(err, &he) {
		return he
	}
	if errors.Is(err, ErrRefused) || errors.As(err, &oe) && errors.Is(oe.Err, ErrRefused) {
		return fmt.Errorf("%w: %s", ErrRefused, u.Hostname())
	}
	return fmt.Errorf("%w: %s", ErrConnect, u.Hostname())
}

// Post sends body to a URL; any 2xx answer is success. The answer's body is read up to MaxBytes and
// discarded; the status is returned with ErrStatus for any other answer.
func (c *Client) Post(ctx context.Context, raw, contentType string, header http.Header, body []byte) (int, error) {
	u, err := c.checkURL(raw)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("%w: not an absolute URL", ErrRefused)
	}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, doErr(err, u)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, c.maxBytes))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, fmt.Errorf("%w %d from %s", ErrStatus, resp.StatusCode, u.Hostname())
	}
	return resp.StatusCode, nil
}

// PostForm posts a form (an OAuth 2.0 token request) and returns the answer's status and body (at
// most MaxBytes), whatever the status: the caller reads an error answer too.
func (c *Client) PostForm(ctx context.Context, raw string, form url.Values) (int, []byte, error) {
	status, b, _, err := c.PostFormDate(ctx, raw, form)
	return status, b, err
}

// PostFormDate is PostForm with the answer's Date header beside the status and the body: the zero
// time when the answer has none that parses (spec 0049: a refused client assertion is told from a
// clock that is off).
func (c *Client) PostFormDate(ctx context.Context, raw string, form url.Values) (int, []byte, time.Time, error) {
	u, err := c.checkURL(raw)
	if err != nil {
		return 0, nil, time.Time{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, time.Time{}, fmt.Errorf("%w: not an absolute URL", ErrRefused)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, time.Time{}, doErr(err, u)
	}
	defer resp.Body.Close()
	date, _ := http.ParseTime(resp.Header.Get("Date"))
	b, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBytes+1))
	if err != nil {
		return resp.StatusCode, nil, date, fmt.Errorf("%w: %s", ErrConnect, u.Hostname())
	}
	if int64(len(b)) > c.maxBytes {
		return resp.StatusCode, nil, date, fmt.Errorf("%w: %s", ErrTooLarge, u.Hostname())
	}
	return resp.StatusCode, b, date, nil
}

// StatusError is another unexpected answer (errors.Is ErrStatus).
type StatusError struct {
	Status int
	Host   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%v %d from %s", ErrStatus, e.Status, e.Host)
}

// Unwrap makes a StatusError ErrStatus.
func (e *StatusError) Unwrap() error { return ErrStatus }

// Temporary reports an answer that may pass: a 5xx, or 429.
func (e *StatusError) Temporary() bool {
	return e.Status >= 500 || e.Status == http.StatusTooManyRequests
}

// AuthError is an answer 401 or 403 (errors.Is ErrAuth).
type AuthError struct {
	Status int
	Host   string
}

func (e *AuthError) Error() string { return fmt.Sprintf("%v %d from %s", ErrAuth, e.Status, e.Host) }

// Unwrap makes an AuthError ErrAuth.
func (e *AuthError) Unwrap() error { return ErrAuth }

// PostJSON posts a JSON body with header and returns a 200 answer's body, at most max bytes (0:
// MaxBytes). A 401 or 403 is an AuthError, any other status ErrStatus; a redirect is never followed,
// so the header reaches the URL's host only.
func (c *Client) PostJSON(ctx context.Context, raw string, header http.Header, body []byte, max int64) ([]byte, error) {
	u, err := c.checkURL(raw)
	if err != nil {
		return nil, err
	}
	if max <= 0 {
		max = c.maxBytes
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("%w: not an absolute URL", ErrRefused)
	}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, doErr(err, u)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, &AuthError{Status: resp.StatusCode, Host: u.Hostname()}
	case resp.StatusCode != http.StatusOK:
		return nil, &StatusError{Status: resp.StatusCode, Host: u.Hostname()}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrConnect, u.Hostname())
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%w: %s", ErrTooLarge, u.Hostname())
	}
	return b, nil
}
