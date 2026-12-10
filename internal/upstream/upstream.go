// Package upstream fills the catalogue from the server's upstreams (spec 0009; spec 0053 phase 5b-6:
// a server administrator's): DuckDB's core and community repositories and other DuckDB repositories.
// It manages the upstream records and runs their matrices through the intake into the catalogue, as
// the upstream's builds; the channels of any tenant take them by their rules and follows (spec 0053
// phase 4b).
package upstream

import (
	"cmp"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream/duckdbkeys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream/upspec"
)

// DuckDB's repositories, over https (spec 0009).
const (
	CoreURL      = upspec.CoreURL
	CommunityURL = upspec.CommunityURL
)

// Errors.
var (
	// ErrNoKeys is a repository whose .well-known file lists none of the pinned fingerprints.
	ErrNoKeys = errors.New("upstream: the repository lists none of the pinned keys")
	// ErrPullThrough is a run asked of a pull-through upstream, which fetches on a miss (409).
	ErrPullThrough = errors.New("upstream: a pull-through upstream fetches on a miss, not in runs")
	// ErrBundle is a run asked of a bundle-mode upstream, which only bundle imports fill (409).
	ErrBundle = errors.New("upstream: a bundle-mode upstream is filled by bundle imports, not runs")
	// ErrPaused is a run asked of a paused upstream (409).
	ErrPaused = errors.New("upstream: the upstream is paused; resume it first")
)

// Fetcher is egress as upstreams use it.
type Fetcher interface {
	Get(ctx context.Context, raw string) ([]byte, http.Header, error)
	Download(ctx context.Context, raw string, o egress.DownloadOptions, w io.Writer) (egress.Download, error)
	PortAllowed(port uint16) bool
}

// Config bounds runs (config upstreams:).
type Config struct {
	Concurrency  int           // cells fetched at once per replica (default 4)
	PerHost      int           // upstreams.max_per_host: cells fetched at once per upstream host per replica (default 2)
	LazyPerHost  int           // upstreams.pull_max_per_host: a lazy mirror's first requests at once per host and asking tenant (default 1)
	FetchTimeout time.Duration // default 10m
	MinRate      int64         // bytes per second (default 64 KiB/s)
	Interval     time.Duration // between scheduled runs (phase 1b); 0: runs on request only
}

// maxPerHost is upstreams.max_per_host in force.
func (c Config) maxPerHost() int { return cmp.Or(max(c.PerHost, 0), config.DefaultUpstreamMaxPerHost) }

// lazyPerHost is upstreams.pull_max_per_host in force.
func (c Config) lazyPerHost() int {
	return cmp.Or(max(c.LazyPerHost, 0), config.DefaultUpstreamPullMaxPerHost)
}

// Service manages upstreams and runs them.
type Service struct {
	Store    *store.Store
	Releases *release.Service
	Blob     *blob.Service
	Fetch    Fetcher
	// Hosts is egress.hosts (spec 0044), checked before an add's, a run's or a fetch's first
	// request; nil: no list
	Hosts  egress.HostChecker
	Authz  authz.Authorizer
	Config Config
	// MaxBody is blob.max_body; MaxIngests the blob service's ingest slots (runs use half).
	MaxBody    int64
	MaxIngests int
	TempDir    string // downloads; "" is the system's
	// Uploads are the limits on bundles uploaded over the API (spec 0014 phase 2)
	Uploads     UploadSettings
	wakeOnce    sync.Once
	wakeUploads chan struct{}
	Log         Logger
	// DuckDB replaces DuckDB's repositories and keys (tests); the zero value is the real ones.
	DuckDB DuckDB
	// Credentials resolves the credential a private upstream names (phase 3): a configured one, or
	// a credential row (spec 0053 phase 5b-4). One instance, shared with the licence relay.
	Credentials *credential.Resolver
	// Licenses are the licences a bundle carries out and in (spec 0021); nil: none.
	Licenses *licenses.Service

	gate gates
}

// DuckDB is where DuckDB's core and community repositories are and which keys sign them.
type DuckDB struct {
	CoreURL, CommunityURL   string
	CoreKeys, CommunityKeys []*rsa.PublicKey
}

// Logger is the logging a run does.
type Logger interface {
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
	Error(msg string, args ...any)
}

// Spec is what a server administrator gives to add an upstream. An upstream has no home channel
// (spec 0053 phase 4d): channels of any tenant follow it (phase 5b-6).
type Spec struct {
	Name, Kind, Prefix, Mode, Visibility string
	Credential                           string // a credential's name: a file entry (phase 3) or a row (spec 0053 phase 5b-4)
	FetchMode                            string // a mirror's: eager (the default) or lazy (spec 0032)
	Keys, Platforms                      []string
	Entries                              []store.UpstreamEntry
	// DuckDBVersions is the upstream's own list of DuckDB versions, its matrix's (spec 0053 phase 4b:
	// the server administrator's); none: the DuckDB versions registered on the server. Each must be
	// registered.
	DuckDBVersions []string
}

// server authorises a write or a read of the server's upstreams (spec 0053 phase 5b-6): a server
// administrator's.
func (s *Service) server(ctx context.Context, a authz.Actor) error {
	return s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server)
}

// CheckSource makes Add's checks of the upstream itself: its fields, its credential, and a
// repository's .well-known read through egress with a pinned key among its keys. A credential row
// (spec 0053 phase 5b-4) is read here, and again by Add inside its locked transaction. The answer is
// the upstream as Add would record it (defaulted, normalised), without ids. A passthrough channel's
// checks are its follow's (store.PassthroughUpstream).
func (s *Service) CheckSource(ctx context.Context, sp Spec) (store.Upstream, error) {
	if sp.Mode == "" {
		sp.Mode = store.ModeMirror
	}
	if sp.Visibility == "" {
		sp.Visibility = store.Private
	}
	u := store.Upstream{Name: sp.Name, Kind: sp.Kind, Mode: sp.Mode, Visibility: sp.Visibility, State: store.UpstreamActive,
		FetchMode: sp.FetchMode}
	if err := store.ValidUpstreamName(sp.Name); err != nil {
		return u, err
	}
	var err error
	switch sp.Kind {
	case store.UpstreamCore, store.UpstreamCommunity:
		if sp.Prefix != "" || len(sp.Keys) > 0 {
			return u, fmt.Errorf("%w: a %s upstream takes no prefix or keys", store.ErrInvalid, sp.Kind)
		}
	case store.UpstreamRepo:
		portAllowed := func(p uint16) bool { return s.Fetch != nil && s.Fetch.PortAllowed(p) }
		if u.Prefix, err = upspec.Prefix(sp.Prefix, sp.Mode, portAllowed); err != nil {
			return u, err
		}
		if len(sp.Keys) == 0 {
			return u, fmt.Errorf("%w: a repository upstream pins at least one key", store.ErrInvalid)
		}
	default:
		return u, fmt.Errorf("%w: kind %q (duckdb-core, duckdb-community or repository)", store.ErrInvalid, sp.Kind)
	}
	// spec 0044: the host the upstream is fetched from, before any fetch (a bundle-mode upstream
	// contacts nothing)
	if sp.Mode != store.ModeBundle {
		if err := egress.CheckHost(s.Hosts, s.prefix(u), s.Log, "upstream", sp.Name); err != nil {
			return u, err
		}
	}
	if sp.Mode != store.ModeMirror && sp.Mode != store.ModePullThrough && sp.Mode != store.ModeBundle {
		return u, fmt.Errorf("%w: mode %q (mirror, pull-through or bundle)", store.ErrInvalid, sp.Mode)
	}
	if sp.Visibility != store.Public && sp.Visibility != store.Private {
		return u, fmt.Errorf("%w: visibility %q", store.ErrInvalid, sp.Visibility)
	}
	if err := checkFetchMode(sp.Mode, &u.FetchMode); err != nil {
		return u, err
	}
	for _, k := range sp.Keys {
		if err := upspec.Fingerprint(k); err != nil {
			return u, err
		}
	}
	if len(sp.Platforms) == 0 {
		return u, fmt.Errorf("%w: an upstream fetches at least one platform", store.ErrInvalid)
	}
	for _, p := range sp.Platforms {
		if err := release.ValidPlatform(p); err != nil {
			return u, err
		}
	}
	entries := slices.Clone(sp.Entries)
	for i := range entries {
		if err := upspec.Entry(sp.Kind, sp.Mode, &entries[i]); err != nil {
			return u, err
		}
	}
	u.Keys, u.Platforms, u.Entries = upspec.Dedup(sp.Keys), upspec.Dedup(sp.Platforms), entries
	u.DuckDBVersions = upspec.Dedup(sp.DuckDBVersions)
	if sp.Credential != "" {
		if u.Mode == store.ModeBundle { // it contacts no source; the exporting side authenticates (spec 0014)
			return u, errBundleCredential
		}
		if err := s.checkCredential(ctx, nil, sp.Credential, u, sp.Visibility == store.Public); err != nil {
			return u, err
		}
		u.Credential = sp.Credential
	}
	if u.Kind == store.UpstreamRepo && u.Mode != store.ModeBundle { // bundle mode: checked at import, from the bundle
		if _, err := s.repoKeys(ctx, u); err != nil {
			var se *egress.StatusError
			if errors.Is(err, egress.ErrConnect) || errors.As(err, &se) && se.Temporary() {
				// still ErrInvalid for the API (400, as before); the bootstrap tries ErrSourceFetch again
				return u, fmt.Errorf("%w: %w: %w", ErrSourceFetch, store.ErrInvalid, err)
			}
			return u, fmt.Errorf("%w: %w", store.ErrInvalid, err)
		}
	}
	// spec 0039: "*" on a repository mirror takes a kista remote, whose -/names answers kista's shape;
	// read once now (spec 0053 phase 5b-1: a remote's revocations are never read)
	if u.Kind == store.UpstreamRepo && u.AnyMirror() {
		kista, err := s.probeKista(ctx, u)
		if err != nil {
			return u, err
		}
		u.RemoteKista = kista
	}
	if err := anyAllowed(u, u.RemoteKista); err != nil {
		return u, err
	}
	return u, nil
}

// checkFetchMode checks a fetch mode for an upstream of mode, and defaults it (spec 0032): a mirror's
// is eager or lazy, eager by default; other modes take none.
func checkFetchMode(mode string, fetch *string) error {
	switch {
	case mode != store.ModeMirror && *fetch != "":
		return fmt.Errorf("%w: only a mirror takes a fetch mode", store.ErrInvalid)
	case mode != store.ModeMirror:
		return nil
	case *fetch == "":
		*fetch = store.FetchEager
	case *fetch != store.FetchEager && *fetch != store.FetchLazy:
		return fmt.Errorf("%w: fetch %q (eager or lazy)", store.ErrInvalid, *fetch)
	}
	return nil
}

// ErrSourceFetch is a source's .well-known that cannot be read for now: no connection, a timeout, a
// 5xx or 429 (a bootstrap tries again; spec 0024).
var ErrSourceFetch = errors.New("upstream: the source cannot be read for now")

// Add creates an upstream (spec 0009), a server administrator's (spec 0053 phase 5b-6): it fills the
// catalogue, and the channels of any tenant take its builds by their rules and follows (spec 0053;
// phase 4d: it has no home channel). A repository's .well-known file must list a pinned key. Its name
// is unique (store.ErrUpstreamName). Adds take store.UpstreamsAddLock, one at a time, so
// limits.ceilings.upstreams holds under concurrent adds (the coordinator's review of 5b-6).
func (s *Service) Add(ctx context.Context, a authz.Actor, sp Spec) (store.Upstream, error) {
	if err := s.server(ctx, a); err != nil {
		return store.Upstream{}, err
	}
	u, err := s.CheckSource(ctx, sp)
	u.CreatedBy = a.String()
	if err != nil {
		return u, err
	}
	err = s.Store.InTxLocks(ctx, addLocks(s.credentialLocks(u.Credential)), func(tx *store.Tx) error {
		return s.insert(ctx, tx, a, &u)
	})
	return u, err
}

// addLocks are an add's locks: store.UpstreamsAddLock, then a credential row's (the order every add
// and the bootstrap take them in).
func addLocks(credential []string) []string {
	return append([]string{store.UpstreamsAddLock}, credential...)
}

// CheckAddAll makes every check Add would make for each upstream, in order, as if each before it had
// been added (the bootstrap's check, spec 0024): the sources' .well-known reads, then one
// transaction of Add's own writes, rolled back. It answers the index of the first upstream refused,
// with its error; -1 and nil when Add would take them all.
func (s *Service) CheckAddAll(ctx context.Context, a authz.Actor, sps []Spec) (int, error) {
	if err := s.server(ctx, a); err != nil {
		return 0, err
	}
	us := make([]store.Upstream, len(sps))
	for i, sp := range sps {
		var err error
		if us[i], err = s.CheckSource(ctx, sp); err != nil {
			return i, err
		}
		us[i].CreatedBy = a.String()
	}
	failed := -1
	var locks []string
	for _, u := range us {
		if l := s.credentialLocks(u.Credential); len(l) > 0 {
			locks = l
			break
		}
	}
	err := s.Store.InTxLocks(ctx, addLocks(locks), func(tx *store.Tx) error {
		for i := range us {
			if err := s.insert(ctx, tx, a, &us[i]); err != nil {
				failed = i
				return err
			}
		}
		return errPlanned
	})
	if errors.Is(err, errPlanned) {
		return -1, nil
	}
	return max(failed, 0), err
}

// errPlanned rolls CheckAddAll's transaction back.
var errPlanned = errors.New("upstream: planned, not added")

// insert records an upstream: a name not taken, its event (the server's), and the limits.
func (s *Service) insert(ctx context.Context, tx *store.Tx, a authz.Actor, u *store.Upstream) error {
	if _, err := tx.GetUpstream(ctx, u.Name); err == nil {
		return fmt.Errorf("%w: upstream %s: %w", store.ErrExists, u.Name, store.ErrUpstreamName)
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	names := make([]string, len(u.Entries))
	for i, e := range u.Entries {
		names[i] = e.Name
	}
	// spec 0053 phase 5b-4: a credential row's check, made by CheckSource before this transaction, is
	// made again in it, under the lock a row's removal takes: no removal passes between the check and
	// the insert, and a later row of the name is not adopted
	if u.Credential != "" && !s.Credentials.IsConfigured(u.Credential) {
		if err := s.checkCredential(ctx, tx, u.Credential, *u, u.Visibility == store.Public); err != nil {
			return err
		}
	}
	if err := registered(ctx, tx, *u, u.DuckDBVersions); err != nil { // spec 0053 phase 4b: its own matrix
		return err
	}
	if err := tx.InsertUpstream(ctx, u); err != nil {
		return err
	}
	f := map[string]any{"name": u.Name, "kind": u.Kind, "prefix": u.Prefix, "mode": u.Mode, "visibility": u.Visibility,
		"keys": u.Keys, "platforms": u.Platforms, "extensions": names, "credential": u.Credential}
	if u.Mode == store.ModeMirror {
		f["fetch"] = u.FetchMode
	}
	if len(u.DuckDBVersions) > 0 {
		f["duckdb_versions"] = u.DuckDBVersions // spec 0053 phase 4b: its own matrix
	}
	if err := tx.Event(ctx, "", a.String(), "upstream.add", "upstream:"+u.Name, f); err != nil {
		return err
	}
	return s.checkCells(ctx, tx, *u)
}

// registered checks that each of an upstream's own DuckDB versions is registered on the server, and
// a development build's for a repository upstream only (DuckDB publishes nothing for one).
func registered(ctx context.Context, tx *store.Tx, u store.Upstream, versions []string) error {
	for _, v := range versions {
		d, err := tx.GetDuckDBVersion(ctx, v)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return fmt.Errorf("%w: DuckDB version %q is not registered on the server", store.ErrInvalid, v)
		case err != nil:
			return err
		case d.Kind == "dev" && u.Kind != store.UpstreamRepo:
			return fmt.Errorf("%w: DuckDB version %q is a development build: DuckDB's repositories publish nothing for one", store.ErrInvalid, v)
		}
	}
	return nil
}

// SetDuckDBVersions sets an upstream's own list of DuckDB versions, its matrix's (spec 0053 phase 4b;
// none: the DuckDB versions registered on the server), each registered (expected: its version). The
// matrix caps are checked with it; a mirror is due at once. Cells and asks leaving the matrix go with
// its next run.
func (s *Service) SetDuckDBVersions(ctx context.Context, a authz.Actor, name string, versions []string, expected int64) (store.Upstream, error) {
	versions = upspec.Dedup(versions)
	return s.change(ctx, a, name, "duckdb_versions", map[string]any{"value": versions}, func(tx *store.Tx, u *store.Upstream) error {
		if expected != 0 && expected != u.Version {
			return store.ErrConflict
		}
		if err := registered(ctx, tx, *u, versions); err != nil {
			return err
		}
		if err := tx.SetUpstreamDuckDBVersions(ctx, u, versions); err != nil {
			return err
		}
		if err := tx.MakeDue(ctx, u.ID); err != nil {
			return err
		}
		return s.checkCells(ctx, tx, *u)
	})
}

var errBundleCredential = fmt.Errorf("%w: a bundle-mode upstream contacts no source and takes no credential", store.ErrInvalid)

// credentialLocks is the credential rows' lock for a write that names a row (a file entry's name,
// or none, takes none).
func (s *Service) credentialLocks(name string) []string {
	if name == "" || s.Credentials.IsConfigured(name) {
		return nil
	}
	return []string{store.CredentialLock()}
}

// checkCredential checks that an upstream may use a credential: a repository upstream, at a prefix
// the file's entry or the row covers; public only when the one rule for public allows it. tx is the
// caller's transaction, nil outside one: a row is read through it. A failed read is itself, never
// "not one this upstream may use".
func (s *Service) checkCredential(ctx context.Context, tx *store.Tx, name string, u store.Upstream, public bool) error {
	if u.Kind != store.UpstreamRepo {
		return fmt.Errorf("%w: only a repository upstream takes a credential", store.ErrInvalid)
	}
	var err error
	if tx != nil {
		_, err = s.Credentials.ForTx(ctx, tx, name, u.Prefix)
	} else {
		_, err = s.Credentials.For(ctx, name, u.Prefix)
	}
	switch {
	case credential.NotConfigured(err):
		return fmt.Errorf("%w: credential %s is not one this upstream may use", store.ErrInvalid, name)
	case err != nil:
		return err
	}
	if public && !s.Credentials.MayPublish(ctx, tx, name, time.Time{}) {
		return fmt.Errorf("%w: credential %s does not allow public releases", store.ErrInvalid, name)
	}
	return nil
}

// SetCredential sets an upstream's credential, or clears it ("") (expected: its version). A public
// upstream takes a credential only when the credential allows public releases.
func (s *Service) SetCredential(ctx context.Context, a authz.Actor, name, cred string, expected int64) (store.Upstream, error) {
	return s.change(ctx, a, name, "credential", map[string]any{"value": cred}, func(tx *store.Tx, u *store.Upstream) error {
		if u.Mode == store.ModeBundle {
			return errBundleCredential
		}
		if cred != "" {
			if err := s.checkCredential(ctx, tx, cred, *u, u.Visibility == store.Public); err != nil {
				return err
			}
		}
		return tx.SetUpstreamCredential(ctx, u, cred, expected)
	}, s.credentialLocks(cred)...)
}

// SetFetchMode sets a mirror's fetch mode (spec 0032; expected: its version). Turning eager makes it
// due at once (its whole matrix); turning lazy keeps its releases current: each cell a release
// fills is recorded as asked for. A passthrough channel following it then serves nothing until it is
// eager again (spec 0053 phase 5b-6, P25: the server administrator's change proceeds; passthroughUnfit
// tells each tenant).
func (s *Service) SetFetchMode(ctx context.Context, a authz.Actor, name, mode string, expected int64) (store.Upstream, error) {
	return s.change(ctx, a, name, "fetch", map[string]any{"value": mode}, func(tx *store.Tx, u *store.Upstream) error {
		if u.Mode != store.ModeMirror {
			return fmt.Errorf("%w: only a mirror takes a fetch mode", store.ErrInvalid)
		}
		if mode != store.FetchEager && mode != store.FetchLazy {
			return fmt.Errorf("%w: fetch %q (eager or lazy)", store.ErrInvalid, mode)
		}
		was := u.FetchMode
		if err := tx.SetUpstreamFetchMode(ctx, u, mode, expected); err != nil {
			return err
		}
		switch {
		case was == mode:
			return nil
		case mode == store.FetchEager:
			return tx.MakeDue(ctx, u.ID)
		}
		return tx.AskFilled(ctx, u.ID)
	})
}

// checkCells enforces the matrix cap for an upstream as stored in tx (spec 0053 phase 5b-6, P23:
// limits.ceilings.upstream_cells, per upstream).
func (s *Service) checkCells(ctx context.Context, tx *store.Tx, u store.Upstream) error {
	n, err := tx.UpstreamCells(ctx, u.ID)
	if err != nil {
		return err
	}
	if n > store.MaxUpstreamCells {
		return fmt.Errorf("%w: the upstream's matrix would be %d cells (at most %d)", store.ErrInvalid, n, store.MaxUpstreamCells)
	}
	return nil
}

// renew renews the snapshots of the channels that take an upstream, of any tenant (spec 0053 phase
// 5b-6: serving's pull-through follows, allowlists, platforms, states and a passthrough channel's
// fit), and tells each tenant whose passthrough channel follows it when the change made it unfit or
// fit again (P25: store.PassthroughUpstream; the channel serves nothing and takes nothing while unfit,
// and recovers by itself): follow.unfit with the reason, or follow.fit, in the channel's tenant; fit
// again, the channel's follow is looked at afresh, so the pass places what arrived meanwhile with the
// upstream's visibility now (the coordinator's review).
func renew(ctx context.Context, tx *store.Tx, a authz.Actor, u store.Upstream, fitBefore bool) error {
	src := store.UpstreamSource(u.ID)
	ids, err := tx.ChannelsTaking(ctx, src)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := tx.BumpReleaseVersion(ctx, id); err != nil {
			return err
		}
	}
	unfit := store.PassthroughUpstream(u)
	if (unfit == nil) == fitBefore {
		return nil
	}
	chs, err := tx.Followers(ctx, src, true)
	if err != nil {
		return err
	}
	for _, ch := range chs {
		if ch.Kind != store.ChannelPassthrough {
			continue
		}
		kind, f := audit.Kind("follow.fit"), map[string]any{"source": store.SourceUpstreamPrefix + u.Name}
		if unfit != nil {
			kind, f["reason"] = "follow.unfit", strings.TrimPrefix(unfit.Error(), store.ErrInvalid.Error()+": ")+
				": the passthrough channel serves nothing until its upstream fits again"
		}
		if err := tx.Event(ctx, ch.TenantID, a.String(), kind, "channel:"+ch.Name, f); err != nil {
			return err
		}
		if unfit == nil {
			if err := tx.LookAgain(ctx, ch.ID, src); err != nil {
				return err
			}
		}
	}
	return nil
}

// List lists the server's upstreams (a server administrator's).
func (s *Service) List(ctx context.Context, a authz.Actor) ([]store.Upstream, error) {
	if err := s.server(ctx, a); err != nil {
		return nil, err
	}
	var out []store.Upstream
	err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		out, err = tx.ListUpstreams(ctx)
		return err
	})
	return out, err
}

// Get reads an upstream (a server administrator's).
func (s *Service) Get(ctx context.Context, a authz.Actor, name string) (store.Upstream, error) {
	if err := s.server(ctx, a); err != nil {
		return store.Upstream{}, err
	}
	var u store.Upstream
	err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		u, err = tx.GetUpstream(ctx, name)
		return err
	})
	return u, err
}

// upstreamID reads an upstream's id by its name, for its lock.
func (s *Service) upstreamID(ctx context.Context, name string) (string, error) {
	var id string
	err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		u, err := tx.GetUpstream(ctx, name)
		id = u.ID
		return err
	})
	return id, err
}

// inUpstreamTx runs fn on an upstream under its lock (store.UpstreamLock, spec 0053 phase 5b-6: the
// upstream's one lock) and the locks given after it. The upstream is read again under the lock:
// another of the name (removed and added again since its id was read) is a conflict.
func (s *Service) inUpstreamTx(ctx context.Context, name string, locks []string, fn func(tx *store.Tx, u store.Upstream) error) error {
	id, err := s.upstreamID(ctx, name)
	if err != nil {
		return err
	}
	return s.Store.InTxLocks(ctx, append([]string{store.UpstreamLock(id)}, locks...), func(tx *store.Tx) error {
		u, err := tx.GetUpstream(ctx, name)
		if err != nil {
			return err
		}
		if u.ID != id {
			return store.ErrConflict
		}
		return fn(tx, u)
	})
}

// change runs fn on an upstream under its lock (and the locks given after it), moves the record's
// version, and renews the snapshots of the channels that take it (renew). The change's event (spec
// 0010; spec 0053 phase 5b-6: the server's) names what changed and its value.
func (s *Service) change(ctx context.Context, a authz.Actor, name string, what string, fields map[string]any,
	fn func(tx *store.Tx, u *store.Upstream) error, locks ...string) (store.Upstream, error) {
	if err := s.server(ctx, a); err != nil {
		return store.Upstream{}, err
	}
	err := s.inUpstreamTx(ctx, name, locks, func(tx *store.Tx, u store.Upstream) error {
		before, fit := u.Version, store.PassthroughUpstream(u) == nil
		if err := fn(tx, &u); err != nil {
			return err
		}
		if u.Version == before { // the record changed: a new ETag (Set and Sync move it themselves or not at all)
			if err := tx.BumpUpstream(ctx, &u); err != nil {
				return err
			}
		}
		f := map[string]any{"name": u.Name, "change": what}
		for k, v := range fields {
			f[k] = v
		}
		if err := tx.Event(ctx, "", a.String(), "upstream.change", "upstream:"+u.Name, f); err != nil {
			return err
		}
		return renew(ctx, tx, a, u, fit)
	})
	if err != nil {
		return store.Upstream{}, err
	}
	return s.Get(ctx, a, name)
}

// Remove deletes an upstream (expected: its version, 0 from the CLI), a server administrator's. Its
// releases stay, and so do the licences of its entry (spec 0053 phase 5b-3, the owner's "removing a
// source keeps its licences"): the tenants' imports and the server rows its relay or bundles wrote,
// bound to its id, served nowhere (its keys count for nothing), ended by the expiry pass, removable
// (a tenant's by the entry's id form, the server rows by a server administrator). The channels that
// follow it, of any tenant, stop following it, each tenant told (a passthrough channel then serves
// nothing until it follows another duckdb-core upstream).
func (s *Service) Remove(ctx context.Context, a authz.Actor, name string, expected int64) error {
	if err := s.server(ctx, a); err != nil {
		return err
	}
	id, err := s.upstreamID(ctx, name)
	if err != nil {
		return err
	}
	// a licence write rechecks its entry's source under the entry's server rows' lock (the relay, a
	// bundle); one order everywhere: the upstream's, then the entry's
	locks := []string{store.ServerLicenseLock(store.UpstreamSource(id))}
	return s.inUpstreamTx(ctx, name, locks, func(tx *store.Tx, u store.Upstream) error {
		if expected != 0 && expected != u.Version { // a stale version: a conflict
			return store.ErrConflict
		}
		// its source removed first, then its followers and the channels taking it read (the
		// coordinator's review of 5b-6: the order of an arrival, which reads the source first)
		if err := tx.RemoveUpstreamSource(ctx, u.ID); err != nil {
			return err
		}
		// spec 0053: the channels that follow it stop following it, each told in its tenant; a
		// passthrough channel, whose one follow it was, then serves nothing (fail closed)
		followers, err := tx.Followers(ctx, store.UpstreamSource(u.ID), true)
		if err != nil {
			return err
		}
		taking, err := tx.ChannelsTaking(ctx, store.UpstreamSource(u.ID))
		if err != nil {
			return err
		}
		if err := tx.DeleteUpstream(ctx, u, expected); err != nil {
			return err
		}
		if err := tx.Event(ctx, "", a.String(), "upstream.remove", "upstream:"+u.Name, map[string]any{"name": u.Name}); err != nil {
			return err
		}
		for _, ch := range followers {
			reason := "the source was removed"
			if ch.Kind == store.ChannelPassthrough {
				reason = "its upstream was removed: the passthrough channel serves nothing until it follows another duckdb-core upstream"
			}
			if err := tx.Event(ctx, ch.TenantID, a.String(), "follow.clear", "channel:"+ch.Name,
				map[string]any{"source": store.SourceUpstreamPrefix + u.Name, "reason": reason}); err != nil {
				return err
			}
		}
		for _, id := range taking { // their snapshots: no pull-through to it any more
			if err := tx.BumpReleaseVersion(ctx, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// Set changes an upstream's visibility (for its new releases) or state; resuming makes a mirror
// due. Made private, a passthrough channel following it serves nothing until it is public again
// (spec 0053 phase 5b-6, P25: the server administrator's change proceeds; renew tells each tenant).
func (s *Service) Set(ctx context.Context, a authz.Actor, name, visibility, state string, expected int64) (store.Upstream, error) {
	set := map[string]any{}
	if visibility != "" {
		set["visibility"] = visibility
	}
	if state != "" {
		set["state"] = state
	}
	return s.change(ctx, a, name, "set", set, func(tx *store.Tx, u *store.Upstream) error {
		if visibility == store.Public && u.Credential != "" {
			if err := s.checkCredential(ctx, tx, u.Credential, *u, true); err != nil {
				return err
			}
		}
		wasPaused := u.State == store.UpstreamPaused
		if err := tx.SetUpstream(ctx, u, visibility, state, expected); err != nil {
			return err
		}
		if wasPaused && u.State == store.UpstreamActive {
			return tx.MakeDue(ctx, u.ID)
		}
		return nil
	})
}

// PutEntry adds an allowlist entry, or replaces an existing one's versions and eager; it reports
// whether the entry is new. "*" on a mirror takes a kista remote (spec 0039), read now when the
// upstream does not know it as one.
func (s *Service) PutEntry(ctx context.Context, a authz.Actor, name string, e store.UpstreamEntry) (bool, error) {
	kista := false
	if e.Name == "*" {
		u, err := s.Get(ctx, a, name) // authorised before anything is read or fetched (probeKista's request)
		if err != nil {
			return false, err
		}
		if kista = u.RemoteKista; !kista && u.Kind == store.UpstreamRepo && u.Mode == store.ModeMirror {
			if kista, err = s.probeKista(ctx, u); err != nil {
				return false, err
			}
		}
	}
	created := false
	_, err := s.change(ctx, a, name, "extension.put", map[string]any{"value": e.Name, "versions": e.Versions, "eager": e.Eager}, func(tx *store.Tx, u *store.Upstream) error {
		if err := upspec.Entry(u.Kind, u.Mode, &e); err != nil {
			return err
		}
		if e.Name == "*" && u.Mode == store.ModeMirror {
			if err := anyAllowed(store.Upstream{Mode: u.Mode, Entries: []store.UpstreamEntry{e}}, kista); err != nil {
				return err
			}
			if kista && !u.RemoteKista {
				if err := tx.SetUpstreamRemote(ctx, u.ID, true); err != nil {
					return err
				}
				u.RemoteKista = true
			}
		}
		created = !slices.ContainsFunc(u.Entries, func(x store.UpstreamEntry) bool { return x.Name == e.Name })
		if err := tx.PutUpstreamEntry(ctx, u.ID, e); err != nil {
			return err
		}
		if err := tx.MakeDue(ctx, u.ID); err != nil {
			return err
		}
		return s.checkCells(ctx, tx, *u)
	})
	return created, err
}

// RemoveEntry removes an allowlist entry; its cells go with the next run.
func (s *Service) RemoveEntry(ctx context.Context, a authz.Actor, name, ext string) error {
	_, err := s.change(ctx, a, name, "extension.remove", map[string]any{"value": ext}, func(tx *store.Tx, u *store.Upstream) error {
		if err := tx.RemoveUpstreamEntry(ctx, u.ID, ext); err != nil {
			return err
		}
		if ext == "*" && u.AnyMirror() { // spec 0039: its discovered names go, their releases stay
			return tx.ClearUpstreamNames(ctx, *u)
		}
		return nil
	})
	return err
}

// anyAllowed checks "*" on a mirror (spec 0039): its remote must be a kista, whose -/names lists the
// names.
func anyAllowed(u store.Upstream, kista bool) error {
	if u.AnyMirror() && !kista {
		return fmt.Errorf("%w: \"*\" on a mirror takes a kista channel (its -/names lists the names); the source is not a kista", store.ErrInvalid)
	}
	return nil
}

// AddPlatform adds a platform to an upstream.
func (s *Service) AddPlatform(ctx context.Context, a authz.Actor, name, platform string) error {
	if err := release.ValidPlatform(platform); err != nil {
		return err
	}
	_, err := s.change(ctx, a, name, "platform.add", map[string]any{"value": platform}, func(tx *store.Tx, u *store.Upstream) error {
		if err := tx.AddUpstreamPlatform(ctx, u.ID, platform); err != nil {
			return err
		}
		if err := tx.MakeDue(ctx, u.ID); err != nil {
			return err
		}
		return s.checkCells(ctx, tx, *u)
	})
	return err
}

// RemovePlatform removes a platform (at least one stays).
func (s *Service) RemovePlatform(ctx context.Context, a authz.Actor, name, platform string) error {
	_, err := s.change(ctx, a, name, "platform.remove", map[string]any{"value": platform}, func(tx *store.Tx, u *store.Upstream) error {
		if len(u.Platforms) == 1 && u.Platforms[0] == platform {
			return fmt.Errorf("%w: an upstream fetches at least one platform", store.ErrInvalid)
		}
		return tx.RemoveUpstreamPlatform(ctx, u.ID, platform)
	})
	return err
}

// AddKey pins a key fingerprint of a repository upstream.
func (s *Service) AddKey(ctx context.Context, a authz.Actor, name, fingerprint string) error {
	if err := upspec.Fingerprint(fingerprint); err != nil {
		return err
	}
	_, err := s.change(ctx, a, name, "key.add", map[string]any{"value": fingerprint}, func(tx *store.Tx, u *store.Upstream) error {
		if u.Kind != store.UpstreamRepo {
			return fmt.Errorf("%w: a %s upstream uses DuckDB's keys", store.ErrInvalid, u.Kind)
		}
		return tx.AddUpstreamKey(ctx, u.ID, fingerprint)
	})
	return err
}

// RemoveKey unpins a key (at least one stays).
func (s *Service) RemoveKey(ctx context.Context, a authz.Actor, name, fingerprint string) error {
	_, err := s.change(ctx, a, name, "key.remove", map[string]any{"value": fingerprint}, func(tx *store.Tx, u *store.Upstream) error {
		if len(u.Keys) == 1 && u.Keys[0] == fingerprint {
			return fmt.Errorf("%w: a repository upstream pins at least one key", store.ErrInvalid)
		}
		return tx.RemoveUpstreamKey(ctx, u.ID, fingerprint)
	})
	return err
}

// Sync asks for a run (a dry one checks without releasing); a replica holding the upstream's
// lease runs it.
func (s *Service) Sync(ctx context.Context, a authz.Actor, name string, dryRun bool) (store.Upstream, error) {
	if err := s.server(ctx, a); err != nil {
		return store.Upstream{}, err
	}
	var out store.Upstream
	err := s.inUpstreamTx(ctx, name, nil, func(tx *store.Tx, u store.Upstream) error {
		switch u.Mode { // before the state: resuming would not help
		case store.ModePullThrough:
			return ErrPullThrough
		case store.ModeBundle:
			return ErrBundle
		}
		if u.State != store.UpstreamActive {
			return ErrPaused
		}
		out = u
		return tx.RequestUpstreamRun(ctx, &out, dryRun) // the record's version stays: a request is not a change
	})
	return out, err
}

// cellOutcomes are the outcomes a cell records (spec 0053 phase 4b: the catalogue's).
var cellOutcomes = []string{store.CellLanded, store.CellUnchanged, store.CellConflict, store.CellMissing, store.CellRejected,
	store.CellBlocked, store.CellFailed, store.CellTakenBack}

// CellOutcomes are the outcomes a cell records, which the cells filter takes besides NotAsked.
func CellOutcomes() []string { return slices.Clone(cellOutcomes) }

// CellOutcome reports whether the cells filter takes an outcome: one a cell records, or NotAsked
// (spec 0053 phase 4c: another, an outcome no cell records any more, or a dry run's count, is not).
func CellOutcome(o string) bool { return o == NotAsked || slices.Contains(cellOutcomes, o) }

// Cells pages an upstream's cells after a cursor key, optionally of one outcome (CellOutcome).
func (s *Service) Cells(ctx context.Context, a authz.Actor, name, outcome string, after [3]string, limit int) ([]store.UpstreamCell, error) {
	if err := s.server(ctx, a); err != nil {
		return nil, err
	}
	if outcome != "" && !CellOutcome(outcome) {
		return nil, fmt.Errorf("%w: outcome is one of %s or %s", store.ErrInvalid, strings.Join(cellOutcomes, ", "), NotAsked)
	}
	var out []store.UpstreamCell
	err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		u, err := tx.GetUpstream(ctx, name)
		if err != nil {
			return err
		}
		if outcome == NotAsked {
			out, err = s.notAsked(ctx, tx, u, after, limit)
			return err
		}
		out, err = tx.ListCells(ctx, u.ID, outcome, after, limit)
		return err
	})
	return out, err
}

// NotAsked is the cells API's outcome for a lazy upstream's cells offered but not fetched yet
// (spec 0032).
const NotAsked = notAsked

// notAsked pages a lazy upstream's matrix cells that nobody asked for, of no eager entry, and never
// fetched, by (DuckDB version, platform, name) after a cursor key; an eager upstream has none.
func (s *Service) notAsked(ctx context.Context, tx *store.Tx, u store.Upstream, after [3]string, limit int) ([]store.UpstreamCell, error) {
	if u.FetchMode != store.FetchLazy {
		return nil, nil
	}
	versions, err := tx.MatrixVersions(ctx, u)
	if err != nil {
		return nil, err
	}
	cells, err := tx.Cells(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	asks, err := tx.Asks(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	var keys [][3]string
	for _, e := range u.Names() { // the discovered names too (spec 0039)
		if e.Eager {
			continue
		}
		for _, p := range u.Platforms {
			for _, v := range versions {
				k := [3]string{v, p, e.Name}
				_, asked := asks[k]
				_, fetched := cells[k]
				if !asked && !fetched && slices.Compare(k[:], after[:]) > 0 {
					keys = append(keys, k)
				}
			}
		}
	}
	slices.SortFunc(keys, func(a, b [3]string) int { return slices.Compare(a[:], b[:]) })
	var out []store.UpstreamCell
	for _, k := range keys[:min(limit, len(keys))] {
		out = append(out, store.UpstreamCell{UpstreamID: u.ID, DuckDBVersion: k[0], Platform: k[1], Name: k[2], Outcome: notAsked})
	}
	return out, nil
}

// keys returns the keys a run verifies with.
func (s *Service) keys(ctx context.Context, u store.Upstream) ([]*rsa.PublicKey, error) {
	if u.Kind != store.UpstreamRepo {
		return s.duckdbKeys(u.Kind), nil
	}
	return s.repoKeys(ctx, u)
}

// duckdbKeys are the keys DuckDB signs a kind's files with: compiled in, or the tests' override.
func (s *Service) duckdbKeys(kind string) []*rsa.PublicKey {
	switch {
	case kind == store.UpstreamCore && s.DuckDB.CoreKeys != nil:
		return s.DuckDB.CoreKeys
	case kind == store.UpstreamCore:
		return duckdbkeys.Core()
	case kind == store.UpstreamCommunity && s.DuckDB.CommunityKeys != nil:
		return s.DuckDB.CommunityKeys
	case kind == store.UpstreamCommunity:
		return duckdbkeys.Community()
	}
	return nil
}

// maxWellKnown is the most of a .well-known file read, as DuckDB reads it.
const maxWellKnown = 64 << 10

// repoKeys reads a repository's .well-known file and keeps the keys whose fingerprints are pinned.
func (s *Service) repoKeys(ctx context.Context, u store.Upstream) ([]*rsa.PublicKey, error) {
	b, _, err := s.Fetch.Get(ctx, u.Prefix+"/.well-known/duckdb-extension-repo.json")
	if err != nil {
		return nil, err
	}
	if len(b) > maxWellKnown {
		return nil, fmt.Errorf("upstream: the .well-known file is over %d bytes", maxWellKnown)
	}
	var wk struct {
		Keys []string `json:"signature_keys"`
	}
	if err := json.Unmarshal(b, &wk); err != nil {
		return nil, fmt.Errorf("upstream: the .well-known file is not valid: %w", err)
	}
	var out []*rsa.PublicKey
	for _, k := range wk.Keys {
		pub, err := extfile.ParsePublicKey(k)
		if err != nil {
			continue
		}
		if slices.Contains(u.Keys, extfile.Fingerprint(pub)) {
			out = append(out, pub)
		}
	}
	if len(out) == 0 {
		return nil, ErrNoKeys
	}
	return out, nil
}

// prefix is where an upstream's files are.
func (s *Service) prefix(u store.Upstream) string {
	switch {
	case u.Kind == store.UpstreamCore && s.DuckDB.CoreURL != "":
		return s.DuckDB.CoreURL
	case u.Kind == store.UpstreamCore:
		return CoreURL
	case u.Kind == store.UpstreamCommunity && s.DuckDB.CommunityURL != "":
		return s.DuckDB.CommunityURL
	case u.Kind == store.UpstreamCommunity:
		return CommunityURL
	}
	return u.Prefix
}

// WithAuthz returns a service with another authorizer, sharing the configuration (a run's gates
// are its own).
func (s *Service) WithAuthz(az authz.Authorizer) *Service {
	c := &Service{Store: s.Store, Releases: s.Releases, Blob: s.Blob, Fetch: s.Fetch, Hosts: s.Hosts, Authz: az, Config: s.Config,
		MaxBody: s.MaxBody, MaxIngests: s.MaxIngests, TempDir: s.TempDir, Uploads: s.Uploads, Log: s.Log,
		DuckDB: s.DuckDB, Credentials: s.Credentials, Licenses: s.Licenses}
	wake := s.WakeUploads() // one channel: an upload the API completes wakes this replica's runner
	c.wakeOnce.Do(func() { c.wakeUploads = wake })
	return c
}
