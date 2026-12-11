package bootstrap_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob/fs"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bootstrap"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/symbols/symtest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

const sourcePrefix = "https://up.example/vendor/prod"

// source is another repository's .well-known: its key, down for a while, or gone.
type source struct {
	mu         sync.Mutex
	pem        string
	down, gone int   // answers left that fail: no connection; 404
	busy       []int // statuses to answer first, in order (503, 429)
	reads      int
}

func newSource(t *testing.T) (*source, string) {
	t.Helper()
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	der, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	return &source{pem: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))}, extfile.Fingerprint(&k.PublicKey)
}

func (s *source) Get(_ context.Context, url string) ([]byte, http.Header, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if url != sourcePrefix+"/.well-known/duckdb-extension-repo.json" {
		return nil, nil, &egress.StatusError{Status: 404, Host: "up.example"}
	}
	switch {
	case len(s.busy) > 0:
		code := s.busy[0]
		s.busy = s.busy[1:]
		return nil, nil, &egress.StatusError{Status: code, Host: "up.example"}
	case s.down > 0:
		s.down--
		return nil, nil, egress.ErrConnect
	case s.gone > 0:
		s.gone--
		return nil, nil, &egress.StatusError{Status: 404, Host: "up.example"}
	}
	b, _ := json.Marshal(map[string]any{"signature_keys": []string{s.pem}})
	return b, http.Header{}, nil
}

func (s *source) Download(context.Context, string, egress.DownloadOptions, io.Writer) (egress.Download, error) {
	return egress.Download{}, errors.New("no downloads in the bootstrap")
}

func (s *source) PortAllowed(uint16) bool { return true }

// withUpstreams gives the env an upstream service reading the source, and the section two upstreams
// of the server's that its channel prod follows: DuckDB core, and the source.
func (en *env) withUpstreams(t *testing.T, src *source, fp string) config.Bootstrap {
	t.Helper()
	en.d.Upstreams = &upstream.Service{Store: en.st, Fetch: src, Authz: authz.ServerAdmin{}, Log: slog.New(slog.DiscardHandler),
		Releases: en.d.Releases}
	b := section()
	b.Channels[0].Follows = []config.BootstrapFollow{{Source: "upstream:core"}, {Source: "upstream:vendor"}}
	b.Upstreams = []config.BootstrapUpstream{
		{Name: "core", Kind: store.UpstreamCore, Platforms: []string{"linux_amd64"}, Fetch: store.FetchLazy,
			Extensions: []config.BootstrapUpstreamEntry{{Name: "httpfs", Eager: true}}},
		{Name: "vendor", Kind: store.UpstreamRepo, Prefix: sourcePrefix + "/", Keys: []string{fp},
			Platforms: []string{"linux_amd64", "linux_arm64"}, Extensions: []config.BootstrapUpstreamEntry{{Name: "acl", Versions: []string{"1.0.0"}}},
			DuckDBVersions: []string{"v1.4.1"}}, // spec 0053 phase 4b: its own matrix
	}
	return b
}

// followMode is a channel's follow of a source (stored form), "" for none.
func (en *env) followMode(t *testing.T, tenant, channel, source string) string {
	t.Helper()
	ch, err := en.st.GetChannel(ctx, tenant, channel)
	if err != nil {
		t.Fatal(err)
	}
	mode, err := en.st.FollowMode(ctx, ch.ID, source)
	if err != nil {
		t.Fatal(err)
	}
	return mode
}

// upstreams lists the server's upstreams.
func (en *env) upstreams(t *testing.T) []store.Upstream {
	t.Helper()
	var ups []store.Upstream
	must(t, func() error {
		return en.st.InTx(ctx, "", func(tx *store.Tx) error {
			var err error
			ups, err = tx.ListUpstreams(ctx)
			return err
		})
	})
	return ups
}

// Spec 0024: the section's upstreams are made through upstream add, each with its event as
// system:bootstrap (spec 0053 phase 5b-6: the server's upstreams, their events the server's), due for
// a first run; spec 0053 phase 5c-5: before the channels, named by no channel, the channel that
// follows them naming them in its follows (planned as follow <channel> upstream:<name>, made after
// the grants); the next start finds them the same; a follow removed since is planned and made again
// by a re-armed section, and one there is the same.
func TestBootstrapUpstreams(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, fp := newSource(t)
			b := en.withUpstreams(t, src, fp)

			// dry run first: the plan names them, nothing is written
			res, err := bootstrap.Run(ctx, en.d, b, bootstrap.Options{Actor: authz.OSActor(), DryRun: true})
			if err != nil {
				t.Fatalf("dry run: %v", err)
			}
			if a := planned(res.Plan, "upstream", "vendor"); a != bootstrap.Create {
				t.Fatalf("dry run, vendor: %q (%v)", a, res.Plan.Items)
			}
			if a := planned(res.Plan, "follow", "prod upstream:vendor"); a != bootstrap.Create {
				t.Fatalf("dry run, vendor's follow: %q (%v)", a, res.Plan.Items)
			}
			if _, err := en.st.GetTenant(ctx, "acme"); !errors.Is(err, store.ErrNotFound) {
				t.Fatal("a dry run wrote")
			}

			res, err = bootstrap.Run(ctx, en.d, b, serveOpts)
			if err != nil || !res.Applied {
				t.Fatalf("apply: %+v %v", res, err)
			}
			ups := en.upstreams(t)
			if len(ups) != 2 || ups[1].Name != "vendor" || ups[1].Prefix != sourcePrefix || ups[1].Visibility != store.Private ||
				!ups[1].NextRunAt.IsZero() || ups[1].FetchMode != store.FetchEager || ups[0].FetchMode != store.FetchLazy || !ups[0].Entries[0].Eager ||
				len(ups[1].DuckDBVersions) != 1 || ups[1].DuckDBVersions[0] != "v1.4.1" || len(ups[0].DuckDBVersions) != 0 {
				t.Fatalf("the upstreams: %+v", ups)
			}
			evs := en.events(t, "upstream.add")
			if len(evs) != 2 || evs[0].Actor != "system:bootstrap" {
				t.Fatalf("upstream.add: %+v", evs)
			}
			// due for a first run: a mirror without a next run
			due, err := en.st.DueUpstreams(ctx, time.Now(), true)
			if err != nil || len(due) != 2 {
				t.Fatalf("due: %d %v", len(due), err)
			}
			for _, u := range ups { // both followed by prod, auto
				if got := en.followMode(t, "acme", "prod", store.UpstreamSource(u.ID)); got != store.RuleAuto {
					t.Fatalf("%s in prod: follow %q", u.Name, got)
				}
			}

			// the record holds: the next start applies nothing; a re-armed one finds them the same
			if res, err := bootstrap.Run(ctx, en.d, b, serveOpts); err != nil || !res.Already {
				t.Fatalf("again: %+v %v", res, err)
			}
			if err := bootstrap.Rearm(ctx, en.d, authz.OSActor()); err != nil {
				t.Fatal(err)
			}
			// vendor's follow removed by an administrator: the re-armed section plans it, and makes it
			if err := en.d.Releases.RemoveFollow(ctx, authz.OSActor(), "acme", "prod", "upstream:vendor"); err != nil {
				t.Fatal(err)
			}
			res, err = bootstrap.Run(ctx, en.d, b, bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1})
			if err != nil || planned(res.Plan, "upstream", "vendor") != bootstrap.Same || planned(res.Plan, "upstream", "core") != bootstrap.Same ||
				planned(res.Plan, "follow", "prod upstream:vendor") != bootstrap.Create || planned(res.Plan, "follow", "prod upstream:core") != bootstrap.Same {
				t.Fatalf("re-armed: %+v %v", res.Plan.Items, err)
			}
			if got := en.followMode(t, "acme", "prod", store.UpstreamSource(ups[1].ID)); got != store.RuleAuto {
				t.Fatalf("vendor's follow made again: %q", got)
			}
		})
	}
}

// What upstream add would refuse is found before any write: a source without the pinned key, an
// allowlist that differs from an upstream that exists, a name another upstream of the channel lists.
func TestBootstrapUpstreamsRefused(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, _ := newSource(t)
			_, other := newSource(t)
			b := en.withUpstreams(t, src, other) // pins a key the source does not have
			_, err := bootstrap.Run(ctx, en.d, b, serveOpts)
			if !errors.Is(err, bootstrap.ErrRefused) || !strings.Contains(err.Error(), "vendor") {
				t.Fatalf("an unpinned key: %v", err)
			}
			if _, err := en.st.GetTenant(ctx, "acme"); !errors.Is(err, store.ErrNotFound) {
				t.Fatal("written before the refusal")
			}

			// its own DuckDB versions registered neither by the section nor on the server (spec 0053 phase 4b)
			src3, fp3 := newSource(t)
			b = en.withUpstreams(t, src3, fp3)
			b.Upstreams[1].DuckDBVersions = []string{"v9.9.9"}
			if _, err := bootstrap.Run(ctx, en.d, b, serveOpts); !errors.Is(err, bootstrap.ErrRefused) || !strings.Contains(err.Error(), "v9.9.9") {
				t.Fatalf("an unregistered DuckDB version: %v", err)
			}

			// a development build registered on the server, in a DuckDB upstream's own list
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					return tx.AddDuckDBVersion(ctx, &store.DuckDBVersion{Name: "eb0d9df1a2", Kind: "dev"})
				})
			})
			b = en.withUpstreams(t, src3, fp3)
			b.Upstreams[0].DuckDBVersions = []string{"eb0d9df1a2"}
			if _, err := bootstrap.Run(ctx, en.d, b, serveOpts); !errors.Is(err, bootstrap.ErrRefused) || !strings.Contains(err.Error(), "development build") {
				t.Fatalf("a development build on a core upstream: %v", err)
			}

			// a source that is gone (404) is a refusal, not a wait
			src2, fp2 := newSource(t)
			src2.gone = 100
			b = en.withUpstreams(t, src2, fp2)
			if _, err := bootstrap.Run(ctx, en.d, b, serveOpts); !errors.Is(err, bootstrap.ErrRefused) {
				t.Fatalf("a 404: %v", err)
			}
		})
	}
}

// A source not reachable for now is tried again: the bootstrap converges.
func TestBootstrapUpstreamsWait(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, fp := newSource(t)
			src.down = 2
			b := en.withUpstreams(t, src, fp)
			o := serveOpts
			o.Retry = 30 * time.Second // the first tries wait 1s, 2s
			res, err := bootstrap.Run(ctx, en.d, b, o)
			if err != nil || !res.Applied {
				t.Fatalf("converged: %+v %v", res, err)
			}
			if src.reads < 3 {
				t.Fatalf("read %d times", src.reads)
			}
		})
	}
}

func planned(p bootstrap.Plan, kind, name string) bootstrap.Action {
	for _, i := range p.Items {
		if i.Kind == kind && i.Name == name {
			return i.Action
		}
	}
	return ""
}

// In a tenant that exists, the section's upstreams are checked against what it holds, all of them
// together: a different allowlist, a collision with an upstream there, two of the section's that
// collide with each other: refused before any write. Without -adopt, none is made at all.
func TestBootstrapUpstreamsExisting(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, fp := newSource(t)
			b := en.withUpstreams(t, src, fp)
			if _, err := bootstrap.Run(ctx, en.d, b, serveOpts); err != nil {
				t.Fatal(err)
			}
			count := func() int {
				var n int
				_ = en.st.InTx(ctx, "", func(tx *store.Tx) error {
					ups, err := tx.ListUpstreams(ctx)
					n = len(ups)
					return err
				})
				return n
			}
			if err := bootstrap.Rearm(ctx, en.d, authz.OSActor()); err != nil {
				t.Fatal(err)
			}
			adopt := bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1}
			refused := func(b config.Bootstrap, name, want string) {
				t.Helper()
				res, err := bootstrap.Run(ctx, en.d, b, adopt)
				if !errors.Is(err, bootstrap.ErrRefused) || planned(res.Plan, "upstream", name) != bootstrap.Refused || !strings.Contains(err.Error(), want) {
					t.Fatalf("%s: %v %v", name, err, res.Plan.Items)
				}
				if count() != 2 {
					t.Fatal("written before the refusal")
				}
			}
			// another allowlist for an upstream that exists
			changed := en.withUpstreams(t, src, fp)
			changed.Upstreams[1].Extensions[0].Versions = []string{"2.0.0"}
			refused(changed, "vendor", "allowlist entry acl")
			// spec 0053 phase 4d: a name another upstream the channel follows lists is no collision (each
			// upstream is its own source; the channel's first follow takes it): planned as made
			taken := en.withUpstreams(t, src, fp)
			taken.Upstreams = append(taken.Upstreams, config.BootstrapUpstream{Name: "core2", Kind: store.UpstreamCore,
				Platforms: []string{"linux_arm64"}, Extensions: []config.BootstrapUpstreamEntry{{Name: "httpfs"}}})
			taken.Channels[0].Follows = append(taken.Channels[0].Follows, config.BootstrapFollow{Source: "upstream:core2"})
			dry := adopt
			dry.DryRun = true
			if res, err := bootstrap.Run(ctx, en.d, taken, dry); err != nil || planned(res.Plan, "upstream", "core2") != bootstrap.Create ||
				planned(res.Plan, "follow", "prod upstream:core2") != bootstrap.Create {
				t.Fatalf("core2: %v %v", err, res.Plan.Items)
			}
			// without -adopt: a new upstream in a tenant the bootstrap did not make (it was re-armed)
			more := en.withUpstreams(t, src, fp)
			more.Upstreams = append(more.Upstreams, config.BootstrapUpstream{Name: "json", Kind: store.UpstreamCore,
				Platforms: []string{"linux_amd64"}, Extensions: []config.BootstrapUpstreamEntry{{Name: "json"}}})
			if _, err := bootstrap.Run(ctx, en.d, more, serveOpts); !errors.Is(err, bootstrap.ErrRefused) || !strings.Contains(err.Error(), "-adopt") {
				t.Fatalf("without -adopt: %v", err)
			}
			if count() != 2 {
				t.Fatal("made without -adopt")
			}
		})
	}
}

// 503 and 429 from a source are answers that may pass: tried again.
func TestBootstrapUpstreamsBusy(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, fp := newSource(t)
			src.busy = []int{503, 429}
			b := en.withUpstreams(t, src, fp)
			o := serveOpts
			o.Retry = 30 * time.Second
			if res, err := bootstrap.Run(ctx, en.d, b, o); err != nil || !res.Applied {
				t.Fatalf("converged: %+v %v", res, err)
			}
		})
	}
}

// Spec 0053 phase 5b-6: an upstream is the server's, its name unique: a section declaring an
// upstream of a name the server holds with another spec is refused at plan time, in a dry run and at
// serve, with nothing written.
func TestBootstrapUpstreamNameTaken(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, fp := newSource(t)
			b := en.withUpstreams(t, src, fp)
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					u := store.Upstream{Name: "core", Kind: store.UpstreamCore, Mode: store.ModeMirror, Visibility: store.Private,
						State: store.UpstreamActive, CreatedBy: "os:1:t", FetchMode: store.FetchEager, Platforms: []string{"linux_amd64"},
						Entries: []store.UpstreamEntry{{Name: "*"}}}
					return tx.InsertUpstream(ctx, &u)
				})
			})
			const want = "an upstream of the name exists on the server"
			res, err := bootstrap.Run(ctx, en.d, b, bootstrap.Options{Actor: authz.OSActor(), DryRun: true})
			if err != nil || !slices.ContainsFunc(res.Plan.Items, func(i bootstrap.Item) bool {
				return i.Kind == "upstream" && i.Name == "core" && i.Action == bootstrap.Refused && strings.Contains(i.Detail, want)
			}) {
				t.Fatalf("dry run: %+v %v", res.Plan.Items, err)
			}
			if _, err := bootstrap.Run(ctx, en.d, b, serveOpts); !errors.Is(err, bootstrap.ErrRefused) || !strings.Contains(err.Error(), want) {
				t.Fatalf("serve: %v", err)
			}
			if _, err := en.st.GetTenant(ctx, "acme"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("written before the refusal: %v", err)
			}
		})
	}
}

// Spec 0053 phase 5b-6: a section's upstream is the server's (phase 5c-5: its channels' follows name
// it). A second tenant's section naming the same upstream with the same spec reuses it (Same: one
// upstream, its one upstream.add) and makes its own channel's follow; one with another spec is refused
// at plan time, nothing written.
func TestBootstrapUpstreamsShared(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, fp := newSource(t)
			b := en.withUpstreams(t, src, fp)
			if res, err := bootstrap.Run(ctx, en.d, b, serveOpts); err != nil || !res.Applied {
				t.Fatalf("acme: %+v %v", res, err)
			}
			// the second tenant's section: the same upstreams, its own channel
			beta := func() config.Bootstrap {
				s := en.withUpstreams(t, src, fp)
				s.Tenant = config.BootstrapTenant{Name: "beta", DisplayName: "Beta", Audiences: []string{"api://kista-beta"}}
				s.Issuer.Console.Audience = "api://kista-beta"
				s.Channels[0].Key = "file:other.pem"
				return s
			}
			if err := bootstrap.Rearm(ctx, en.d, authz.OSActor()); err != nil {
				t.Fatal(err)
			}
			adopt := bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1}
			// another spec: refused, nothing written
			other := beta()
			other.Upstreams[1].Extensions[0].Versions = []string{"2.0.0"}
			res, err := bootstrap.Run(ctx, en.d, other, adopt)
			if !errors.Is(err, bootstrap.ErrRefused) || planned(res.Plan, "upstream", "vendor") != bootstrap.Refused ||
				!strings.Contains(err.Error(), "an upstream of the name exists on the server") {
				t.Fatalf("another spec: %v %v", err, res.Plan.Items)
			}
			if _, err := en.st.GetTenant(ctx, "beta"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("written before the refusal: %v", err)
			}
			// the same spec: reused, and followed in beta's channel
			res, err = bootstrap.Run(ctx, en.d, beta(), adopt)
			if err != nil || !res.Applied || planned(res.Plan, "upstream", "vendor") != bootstrap.Same ||
				planned(res.Plan, "upstream", "core") != bootstrap.Same || planned(res.Plan, "follow", "prod upstream:vendor") != bootstrap.Create {
				t.Fatalf("beta: %+v %v", res.Plan.Items, err)
			}
			var ups []store.Upstream
			must(t, func() error {
				return en.st.InTx(ctx, "", func(tx *store.Tx) error {
					var err error
					ups, err = tx.ListUpstreams(ctx)
					return err
				})
			})
			if len(ups) != 2 {
				t.Fatalf("the server's upstreams: %+v", ups)
			}
			if evs := en.events(t, "upstream.add"); len(evs) != 2 {
				t.Fatalf("upstream.add: %d", len(evs))
			}
			for _, tenant := range []string{"acme", "beta"} {
				ch, err := en.st.GetChannel(ctx, tenant, "prod")
				if err != nil {
					t.Fatal(err)
				}
				for _, u := range ups {
					if mode, err := en.st.FollowMode(ctx, ch.ID, store.UpstreamSource(u.ID)); err != nil || mode != store.RuleAuto {
						t.Fatalf("%s's prod following %s: %q %v", tenant, u.Name, mode, err)
					}
				}
			}
		})
	}
}

// Spec 0053 phase 5b-6 (P23, the coordinator's review): every upstream a section would make counts
// against limits.ceilings.upstreams at plan time, one whose DuckDB versions the section registers
// (checked by itself, not by the trial insert) among them, so the plan refuses what the apply's adds
// would.
func TestBootstrapUpstreamCeiling(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, fp := newSource(t)
			b := en.withUpstreams(t, src, fp) // vendor's v1.4.1 is the section's to register
			old := store.MaxUpstreams
			store.MaxUpstreams = 1
			defer func() { store.MaxUpstreams = old }()
			res, err := bootstrap.Run(ctx, en.d, b, bootstrap.Options{Actor: authz.OSActor(), DryRun: true})
			if err != nil && !errors.Is(err, bootstrap.ErrRefused) {
				t.Fatal(err)
			}
			i := slices.IndexFunc(res.Plan.Items, func(it bootstrap.Item) bool { return it.Kind == "upstream" && it.Name == "*" })
			if i < 0 || res.Plan.Items[i].Action != bootstrap.Refused || !strings.Contains(res.Plan.Items[i].Detail, "would hold 2 upstreams (at most 1)") {
				t.Fatalf("the plan: %v", res.Plan.Items)
			}
		})
	}
}

// Spec 0053 phase 5c-5: an upstream names no channel. A section of upstreams alone (and versions) is
// the server's (spec 0051): its upstreams made, recorded without a tenant, applied and re-armed at the
// server. A tenant's section's channel follows the server's upstreams and the section's; one of the
// section's that none of its channels takes is made all the same, followed by none.
func TestBootstrapServerUpstreams(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			// a source without the pinned key: refused at plan time, its versions not written, no record
			// (the coordinator's review: the server's section reads its sources)
			bad, _ := newSource(t)
			_, other := newSource(t)
			b := en.withUpstreams(t, bad, other)
			if _, err := bootstrap.Run(ctx, en.d, config.Bootstrap{Versions: b.Versions, Upstreams: b.Upstreams}, serveOpts); !errors.Is(err, bootstrap.ErrRefused) {
				t.Fatalf("an unpinned key in the server's section: %v", err)
			}
			if vs, err := en.st.ListDuckDBVersions(ctx); err != nil || len(vs) != 0 {
				t.Fatalf("written before the refusal: %+v %v", vs, err)
			}
			if _, err := en.st.GetBootstrap(ctx); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("recorded: %v", err)
			}
			src, fp := newSource(t)
			b = en.withUpstreams(t, src, fp)
			res, err := bootstrap.Run(ctx, en.d, config.Bootstrap{Versions: b.Versions, Upstreams: b.Upstreams}, serveOpts)
			if err != nil || !res.Applied || planned(res.Plan, "upstream", "core") != bootstrap.Create || planned(res.Plan, "upstream", "vendor") != bootstrap.Create {
				t.Fatalf("the server's section: %+v %v", res.Plan.Items, err)
			}
			if ups := en.upstreams(t); len(ups) != 2 {
				t.Fatalf("the upstreams: %+v", ups)
			}
			if rec, err := en.st.GetBootstrap(ctx); err != nil || rec.Tenant != "" {
				t.Fatalf("the record: %+v %v", rec, err)
			}
			if ap := en.events(t, "bootstrap.apply"); len(ap) != 1 || ap[0].Subject != "server" || ap[0].TenantID != audit.ServerTenant {
				t.Fatalf("bootstrap.apply: %+v", ap)
			}
			if _, err := en.st.GetTenant(ctx, "acme"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("a tenant made: %v", err)
			}

			// re-armed at the server (P37)
			if err := bootstrap.Rearm(ctx, en.d, authz.OSActor()); err != nil {
				t.Fatal(err)
			}
			if ev := en.events(t, "bootstrap.rearm"); len(ev) != 1 || ev[0].Subject != "server" || ev[0].TenantID != audit.ServerTenant {
				t.Fatalf("bootstrap.rearm: %+v", ev)
			}

			// a tenant's section: prod follows vendor, the server's (not the section's), and json, the
			// section's, made now; json2, the section's too, and core, the server's, are followed by none
			b.Channels[0].Follows = []config.BootstrapFollow{{Source: "upstream:vendor"}, {Source: "upstream:json", Mode: store.RuleManual}}
			b.Upstreams = []config.BootstrapUpstream{
				{Name: "json", Kind: store.UpstreamCore, Platforms: []string{"linux_amd64"}, Extensions: []config.BootstrapUpstreamEntry{{Name: "json"}}},
				{Name: "json2", Kind: store.UpstreamCore, Platforms: []string{"linux_arm64"}, Extensions: []config.BootstrapUpstreamEntry{{Name: "json"}}},
			}
			res, err = bootstrap.Run(ctx, en.d, b, serveOpts)
			if err != nil || !res.Applied || planned(res.Plan, "upstream", "json") != bootstrap.Create || planned(res.Plan, "upstream", "vendor") != "" ||
				planned(res.Plan, "follow", "prod upstream:vendor") != bootstrap.Create || planned(res.Plan, "follow", "prod upstream:json") != bootstrap.Create {
				t.Fatalf("the tenant's section: %+v %v", res.Plan.Items, err)
			}
			for _, u := range en.upstreams(t) {
				want := map[string]string{"vendor": store.RuleAuto, "json": store.RuleManual}[u.Name]
				if got := en.followMode(t, "acme", "prod", store.UpstreamSource(u.ID)); got != want {
					t.Fatalf("prod's follow of %s: %q, want %q", u.Name, got, want)
				}
			}
		})
	}
}

// Spec 0053 phase 5c-5: a passthrough channel names its upstream, its one follow: one of the
// section's, or one an administrator made before the section. It is made with the channel
// (CreatePassthrough), or by SetFollow in a channel that exists without a follow; the same follow is
// Same. Refused, nothing written: an upstream that is none, a repository upstream, a private or a lazy
// one, and a channel that follows another.
func TestBootstrapPassthrough(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, fp := newSource(t)
			b := en.withUpstreams(t, src, fp)
			b.Channels[0].Follows = nil
			b.Upstreams = append(b.Upstreams, config.BootstrapUpstream{Name: "pt", Kind: store.UpstreamCore, Visibility: store.Public,
				Platforms: []string{"linux_amd64"}, Extensions: []config.BootstrapUpstreamEntry{{Name: "json"}}})
			// upstreams an administrator made before the section, on the server's DuckDB version
			must(t, func() error {
				_, err := en.d.Tenants.AddVersion(ctx, authz.OSActor(), "v1.4.1", "release", []string{"v1.2.0"})
				return err
			})
			for _, u := range []upstream.Spec{
				{Name: "pcore", Kind: store.UpstreamCore, Visibility: store.Public},
				{Name: "private", Kind: store.UpstreamCore, Visibility: store.Private},
				{Name: "lazy", Kind: store.UpstreamCore, Visibility: store.Public, FetchMode: store.FetchLazy},
			} {
				u.Platforms, u.Entries = []string{"linux_amd64"}, []store.UpstreamEntry{{Name: "json"}}
				must(t, func() error { _, err := en.d.Upstreams.Add(ctx, authz.OSActor(), u); return err })
			}
			with := func(chs ...config.BootstrapChannel) config.Bootstrap {
				s := b
				s.Channels = append(slices.Clone(b.Channels), chs...)
				return s
			}
			pass := func(name, up string) config.BootstrapChannel {
				return config.BootstrapChannel{Name: name, Kind: store.ChannelPassthrough, Upstream: up}
			}
			for up, want := range map[string]string{
				"nope":    "upstream nope is neither the section's nor one the server has",
				"vendor":  "a passthrough channel follows a duckdb-core upstream, not repository",
				"private": "a passthrough channel's releases are public: its upstream must be",
				"lazy":    "a passthrough channel follows an eager mirror or a bundle-mode upstream",
			} {
				res, err := bootstrap.Run(ctx, en.d, with(pass("autoload", up)), serveOpts)
				if !errors.Is(err, bootstrap.ErrRefused) || planned(res.Plan, "passthrough", "autoload upstream:"+up) != bootstrap.Refused || !strings.Contains(err.Error(), want) {
					t.Fatalf("%s: %v %+v", up, err, res.Plan.Items)
				}
				if _, err := en.st.GetTenant(ctx, "acme"); !errors.Is(err, store.ErrNotFound) {
					t.Fatalf("%s: written before the refusal", up)
				}
			}

			// made with its channel: the administrator's upstream, and the section's
			res, err := bootstrap.Run(ctx, en.d, with(pass("autoload", "pcore"), pass("mine", "pt")), serveOpts)
			if err != nil || !res.Applied || planned(res.Plan, "channel", "autoload") != bootstrap.Create ||
				planned(res.Plan, "passthrough", "autoload upstream:pcore") != bootstrap.Create || planned(res.Plan, "passthrough", "mine upstream:pt") != bootstrap.Create {
				t.Fatalf("apply: %+v %v", res.Plan.Items, err)
			}
			ups := map[string]store.Upstream{}
			for _, u := range en.upstreams(t) {
				ups[u.Name] = u
			}
			for ch, up := range map[string]string{"autoload": "pcore", "mine": "pt"} {
				if got := en.followMode(t, "acme", ch, store.UpstreamSource(ups[up].ID)); got != store.RuleAuto {
					t.Fatalf("%s's follow of %s: %q", ch, up, got)
				}
			}

			// a channel an administrator made without a follow takes it by SetFollow; the same one is Same
			if _, err := en.d.Tenants.CreateChannel(ctx, authz.OSActor(), "acme", "bare", store.ChannelPassthrough, ""); err != nil {
				t.Fatal(err)
			}
			if err := bootstrap.Rearm(ctx, en.d, authz.OSActor()); err != nil {
				t.Fatal(err)
			}
			adopt := bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1}
			res, err = bootstrap.Run(ctx, en.d, with(pass("autoload", "pcore"), pass("mine", "pt"), pass("bare", "pcore")), adopt)
			if err != nil || planned(res.Plan, "channel", "bare") != bootstrap.Same || planned(res.Plan, "passthrough", "bare upstream:pcore") != bootstrap.Create ||
				planned(res.Plan, "passthrough", "autoload upstream:pcore") != bootstrap.Same {
				t.Fatalf("an existing channel: %+v %v", res.Plan.Items, err)
			}
			if got := en.followMode(t, "acme", "bare", store.UpstreamSource(ups["pcore"].ID)); got != store.RuleAuto {
				t.Fatalf("bare's follow: %q", got)
			}

			// a channel that follows another upstream: refused, its follow never changed
			if err := bootstrap.Rearm(ctx, en.d, authz.OSActor()); err != nil {
				t.Fatal(err)
			}
			res, err = bootstrap.Run(ctx, en.d, with(pass("autoload", "pt")), adopt)
			if !errors.Is(err, bootstrap.ErrRefused) || planned(res.Plan, "passthrough", "autoload upstream:pt") != bootstrap.Refused ||
				!strings.Contains(err.Error(), "the channel follows upstream:pcore") {
				t.Fatalf("another upstream: %+v %v", res.Plan.Items, err)
			}
			if got := en.followMode(t, "acme", "autoload", store.UpstreamSource(ups["pt"].ID)); got != store.RuleNone {
				t.Fatalf("written before the refusal: %q", got)
			}
		})
	}
}

// eventIDs are the ids of a tenant's events of a kind, the oldest first (ids are UUIDv7: ordered in
// time).
func (en *env) eventIDs(t *testing.T, tenant, kind string) []string {
	t.Helper()
	tn, err := en.st.GetTenant(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	evs, err := en.st.ListEvents(ctx, tn.ID, store.EventFilter{Kind: kind, Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range evs {
		ids = append(ids, e.ID)
	}
	slices.Sort(ids)
	return ids
}

// Spec 0053 phase 5c-5 (P37, P40): a signed channel's hold, follows and rules, each mode (a follow auto
// and a rule manual by default), of the tenant's own source, of another tenant's (a multi-tenant
// server's) and of an upstream; the plan's items; the holds set first, then the rules, then the
// follows (the coordinator's review); a hold of 0 on a new channel planning nothing; the apply done
// twice making nothing more; another mode, source or hold refused with nothing written; a source that
// is none, or was removed, refused; in a tenant the bootstrap did not make, only with -adopt; a hold
// cleared, a follow and a rule removed since, and a rule naming a removed source, all made (the
// coordinator's review).
func TestBootstrapFollowsAndRules(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, fp := newSource(t)
			b := en.withUpstreams(t, src, fp)
			b.Upstreams = b.Upstreams[:1] // core
			for _, tn := range []string{"beta", "gone"} {
				if _, err := en.d.Tenants.CreateTenant(ctx, authz.OSActor(), tn, ""); err != nil {
					t.Fatal(err)
				}
			}
			b.Channels = append(b.Channels, config.BootstrapChannel{Name: "stage", Kind: store.ChannelSigned, Key: "file:other.pem", Hold: "0"})
			b.Channels[0].Hold = "24h"
			b.Channels[0].Follows = []config.BootstrapFollow{{Source: "tenant:acme"}, {Source: "tenant:beta", Mode: store.RuleManual}}
			b.Channels[0].Rules = []config.BootstrapRule{{Name: "tresor", Source: "tenant:beta"}, {Name: "httpfs", Source: "upstream:core", Mode: store.RuleAuto}}
			res, err := bootstrap.Run(ctx, en.d, b, serveOpts)
			if err != nil || !res.Applied {
				t.Fatalf("apply: %+v %v", res.Plan.Items, err)
			}
			for _, it := range [][2]string{{"hold", "prod"}, {"follow", "prod tenant:acme"}, {"follow", "prod tenant:beta"},
				{"rule", "prod tresor"}, {"rule", "prod httpfs"}} {
				if a := planned(res.Plan, it[0], it[1]); a != bootstrap.Create {
					t.Fatalf("%s %s: %q (%+v)", it[0], it[1], a, res.Plan.Items)
				}
			}
			// a new channel's hold of 0 is what it has: nothing planned, nothing written
			if a := planned(res.Plan, "hold", "stage"); a != "" {
				t.Fatalf("stage's hold of 0: %q", a)
			}
			acme, _ := en.st.GetTenant(ctx, "acme")
			beta, _ := en.st.GetTenant(ctx, "beta")
			core := en.upstreams(t)[0]
			ch, err := en.st.GetChannel(ctx, "acme", "prod")
			if err != nil || ch.Hold != 24*time.Hour {
				t.Fatalf("prod's hold: %+v %v", ch, err)
			}
			if en.followMode(t, "acme", "prod", store.TenantSource(acme.ID)) != store.RuleAuto ||
				en.followMode(t, "acme", "prod", store.TenantSource(beta.ID)) != store.RuleManual {
				t.Fatal("prod's follows")
			}
			rules, err := en.st.ChannelSources(ctx, ch.ID)
			if err != nil || rules["tresor"].Source != store.TenantSource(beta.ID) || rules["tresor"].Mode != store.RuleManual ||
				rules["httpfs"].Source != store.UpstreamSource(core.ID) || rules["httpfs"].Mode != store.RuleAuto {
				t.Fatalf("prod's rules: %+v %v", rules, err)
			}
			// the hold first (P40), then the rules, then the follows (the coordinator's review): their events
			// in that order
			holds, follows, sets := en.eventIDs(t, "acme", "catalogue.hold"), en.eventIDs(t, "acme", "follow.set"), en.eventIDs(t, "acme", "source.set")
			if len(holds) != 1 || len(follows) != 2 || len(sets) != 2 || holds[0] > sets[0] || sets[1] > follows[0] {
				t.Fatalf("the order: holds %v, rules %v, follows %v", holds, sets, follows)
			}

			// done twice: the record holds; re-armed, everything is the same and nothing is written
			if res, err := bootstrap.Run(ctx, en.d, b, serveOpts); err != nil || !res.Already {
				t.Fatalf("again: %+v %v", res, err)
			}
			if err := bootstrap.Rearm(ctx, en.d, authz.OSActor()); err != nil {
				t.Fatal(err)
			}
			adopt := bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1}
			res, err = bootstrap.Run(ctx, en.d, b, adopt)
			if err != nil || !res.Applied || res.Plan.Changes() {
				t.Fatalf("re-armed: %+v %v", res.Plan.Items, err)
			}
			unchanged := func(what string) {
				t.Helper()
				if len(en.eventIDs(t, "acme", "catalogue.hold")) != 1 || len(en.eventIDs(t, "acme", "follow.set")) != 2 || len(en.eventIDs(t, "acme", "source.set")) != 2 {
					t.Fatalf("%s: written", what)
				}
			}
			unchanged("re-armed")

			// another mode, source or hold: refused, nothing written (a refusal records nothing)
			if err := bootstrap.Rearm(ctx, en.d, authz.OSActor()); err != nil {
				t.Fatal(err)
			}
			gone, _ := en.st.GetTenant(ctx, "gone")
			if err := store.ExecRaw(ctx, en.st, "UPDATE tenants SET deleting_at = ? WHERE id = ?", store.TimeArg(en.st, en.st.Now()), gone.ID); err != nil {
				t.Fatal(err)
			}
			for name, c := range map[string]struct {
				change func(*config.BootstrapChannel)
				kind   string
				item   string
				want   string
			}{
				"a follow's mode": {func(c *config.BootstrapChannel) { c.Follows[1].Mode = store.RuleAuto }, "follow", "prod tenant:beta",
					"its mode differs (it is manual, not auto)"},
				"a rule's source": {func(c *config.BootstrapChannel) { c.Rules[0].Source = "tenant:acme" }, "rule", "prod tresor",
					"its source differs (it is tenant:beta, not tenant:acme)"},
				"a rule's source to make": {func(c *config.BootstrapChannel) { c.Rules[1].Source = "upstream:later" }, "rule", "prod httpfs",
					"its source differs (it is upstream:core, not upstream:later)"},
				"a rule's mode": {func(c *config.BootstrapChannel) { c.Rules[1].Mode = store.RuleManual }, "rule", "prod httpfs",
					"its mode differs (it is auto, not manual)"},
				"the hold":           {func(c *config.BootstrapChannel) { c.Hold = "48h" }, "hold", "prod", "its hold differs (it is 24h0m0s, not 48h0m0s)"},
				"no hold":            {func(c *config.BootstrapChannel) { c.Hold = "0" }, "hold", "prod", "its hold differs (it is 24h0m0s, not 0s)"},
				"no source":          {func(c *config.BootstrapChannel) { c.Follows[0].Source = "tenant:nobody" }, "follow", "prod tenant:nobody", "tenant:nobody is no source"},
				"no upstream source": {func(c *config.BootstrapChannel) { c.Rules[0].Source = "upstream:nope" }, "rule", "prod tresor", "upstream:nope is no source"},
				"a deleted tenant":   {func(c *config.BootstrapChannel) { c.Rules[0].Source = "tenant:gone" }, "rule", "prod tresor", "tenant:gone was removed"},
			} {
				s := b
				s.Channels = slices.Clone(b.Channels)
				prod := s.Channels[0]
				prod.Follows, prod.Rules = slices.Clone(prod.Follows), slices.Clone(prod.Rules)
				if name == "a rule's source to make" {
					s.Upstreams = append(slices.Clone(s.Upstreams), config.BootstrapUpstream{Name: "later", Kind: store.UpstreamCore,
						Platforms: []string{"linux_amd64"}, Extensions: []config.BootstrapUpstreamEntry{{Name: "httpfs"}}})
				}
				c.change(&prod)
				s.Channels[0] = prod
				res, err := bootstrap.Run(ctx, en.d, s, adopt)
				if err == nil {
					_ = bootstrap.Rearm(ctx, en.d, authz.OSActor())
				}
				if !errors.Is(err, bootstrap.ErrRefused) || planned(res.Plan, c.kind, c.item) != bootstrap.Refused || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("%s: %v %+v", name, err, res.Plan.Items)
				}
				unchanged(name)
			}
			if len(en.upstreams(t)) != 1 {
				t.Fatal("an upstream made before a refusal")
			}

			// a hold an administrator cleared since, a follow and a rule removed since: made again
			if _, err := en.d.Releases.SetChannelHold(ctx, authz.OSActor(), "acme", "prod", 0); err != nil {
				t.Fatal(err)
			}
			if err := en.d.Releases.RemoveFollow(ctx, authz.OSActor(), "acme", "prod", "tenant:beta"); err != nil {
				t.Fatal(err)
			}
			if err := en.d.Releases.ClearSource(ctx, authz.OSActor(), "acme", "prod", "httpfs"); err != nil {
				t.Fatal(err)
			}
			// without -adopt: nothing is made in a tenant the bootstrap did not make (it was re-armed)
			if _, err := bootstrap.Run(ctx, en.d, b, serveOpts); !errors.Is(err, bootstrap.ErrRefused) || !strings.Contains(err.Error(), "-adopt") {
				t.Fatalf("without -adopt: %v", err)
			}
			res, err = bootstrap.Run(ctx, en.d, b, adopt)
			if err != nil || planned(res.Plan, "hold", "prod") != bootstrap.Create || planned(res.Plan, "follow", "prod tenant:beta") != bootstrap.Create ||
				planned(res.Plan, "rule", "prod httpfs") != bootstrap.Create || planned(res.Plan, "follow", "prod tenant:acme") != bootstrap.Same {
				t.Fatalf("made again: %+v %v", res.Plan.Items, err)
			}
			if ch, _ := en.st.GetChannel(ctx, "acme", "prod"); ch.Hold != 24*time.Hour || en.followMode(t, "acme", "prod", store.TenantSource(beta.ID)) != store.RuleManual {
				t.Fatalf("made again: %+v", ch)
			}

			// a rule naming a removed source counts as none: the section's rule takes it over (the
			// coordinator's review), the upstream made again
			if err := en.d.Upstreams.Remove(ctx, authz.OSActor(), "core", 0); err != nil {
				t.Fatal(err)
			}
			if err := bootstrap.Rearm(ctx, en.d, authz.OSActor()); err != nil {
				t.Fatal(err)
			}
			res, err = bootstrap.Run(ctx, en.d, b, adopt)
			if err != nil || planned(res.Plan, "rule", "prod httpfs") != bootstrap.Create ||
				planned(res.Plan, "upstream", "core") != bootstrap.Create || planned(res.Plan, "rule", "prod tresor") != bootstrap.Same {
				t.Fatalf("taken over: %+v %v", res.Plan.Items, err)
			}
			newCore := en.upstreams(t)[0]
			rules, err = en.st.ChannelSources(ctx, ch.ID)
			if err != nil || newCore.ID == core.ID || rules["httpfs"].Source != store.UpstreamSource(newCore.ID) || rules["httpfs"].Mode != store.RuleAuto {
				t.Fatalf("the rule taken over: %+v %v", rules, err)
			}
		})
	}
}

// Spec 0053 phase 5c-5 (the coordinator's review): a hold's range is the ceiling in force
// (limits.ceilings.max_hold): past a lowered one it is refused at plan time, with nothing written;
// under a raised one, above the default, it is made.
func TestBootstrapHoldCeiling(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			prev := store.CurrentCeilings()
			t.Cleanup(func() { store.SetCeilings(prev) })
			c := store.DefaultCeilings()
			c.MaxHold = time.Hour
			store.SetCeilings(c)
			b := section()
			b.Channels[0].Hold = "24h"
			res, err := bootstrap.Run(ctx, en.d, b, serveOpts)
			if it, ok := refusal(res.Plan, "hold", "prod"); !errors.Is(err, bootstrap.ErrRefused) || !ok || !strings.Contains(it.Detail, "to 1h0m0s") {
				t.Fatalf("past a lowered ceiling: %v %+v", err, res.Plan.Items)
			}
			if _, err := en.st.GetTenant(ctx, "acme"); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("written before the refusal: %v", err)
			}
			c.MaxHold = 2400 * time.Hour
			store.SetCeilings(c)
			b.Channels[0].Hold = "2280h"
			if res, err := bootstrap.Run(ctx, en.d, b, serveOpts); err != nil || !res.Applied || planned(res.Plan, "hold", "prod") != bootstrap.Create {
				t.Fatalf("under a raised ceiling: %+v %v", res.Plan.Items, err)
			}
			if ch, err := en.st.GetChannel(ctx, "acme", "prod"); err != nil || ch.Hold != 2280*time.Hour {
				t.Fatalf("prod's hold: %+v %v", ch, err)
			}
		})
	}
}

// built is an extension file of tresor for linux_amd64 and DuckDB v1.4.1: an ELF exporting its entry
// point, then the footer.
func built(t *testing.T, version string) []byte {
	t.Helper()
	block, err := extfile.EncodeMetadata(extfile.Metadata{Platform: "linux_amd64", DuckDBVersion: "v1.4.1", ExtensionVersion: version, ABI: extfile.ABICPP})
	if err != nil {
		t.Fatal(err)
	}
	b := append(symtest.ELF("tresor_duckdb_cpp_init"), extfile.MetadataPrefix...)
	b = append(b, block[:]...)
	return append(b, make([]byte, extfile.SignatureSize)...)
}

// Spec 0053 phase 5c-5 (P40, the coordinator's review): the channel's hold is set before its follows,
// so a follow's first placement waits for the channel's delay: another tenant's build in the
// catalogue before the apply is placed by the follow only once the delay from its arrival ended.
func TestBootstrapHoldBeforeFollow(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			fsStore, err := fs.Open(filepath.Join(t.TempDir(), "blobs"))
			if err != nil {
				t.Fatal(err)
			}
			bs, err := blob.NewService(ctx, en.st, []blob.Domain{{Name: "default", Kind: "fs", Store: fsStore}},
				blob.Options{SpoolDir: filepath.Join(t.TempDir(), "spool"), MaxBody: 64 << 20, MaxIngests: 2, Log: slog.New(slog.DiscardHandler)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { bs.Close() })
			en.d.Releases.Blob = bs
			// the clock a day and a half back: moved forward past the delay below, while a blob commit's
			// claim, on the real clock, stays live
			clock := time.Now().UTC().Add(-36 * time.Hour).Truncate(time.Second)
			en.st.Now = func() time.Time { return clock }
			must(t, func() error {
				_, err := en.d.Tenants.AddVersion(ctx, authz.OSActor(), "v1.4.1", "release", []string{"v1.2.0"})
				return err
			})
			if _, err := en.d.Tenants.CreateTenant(ctx, authz.OSActor(), "beta", "Beta"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := en.d.Releases.AddToCatalogue(ctx, authz.OSActor(), "beta", bytes.NewReader(built(t, "1.0")), release.AddOptions{Name: "tresor"}); err != nil {
				t.Fatal(err)
			}
			b := section()
			b.Channels[0].Hold = "24h"
			b.Channels[0].Follows = []config.BootstrapFollow{{Source: "tenant:beta"}}
			if res, err := bootstrap.Run(ctx, en.d, b, serveOpts); err != nil || !res.Applied {
				t.Fatalf("apply: %+v %v", res, err)
			}
			placed := func() int {
				t.Helper()
				(&release.Placer{Service: en.d.Releases, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, false)
				ch, err := en.st.GetChannel(ctx, "acme", "prod")
				if err != nil {
					t.Fatal(err)
				}
				rs, err := en.st.ListReleases(ctx, ch.ID, "tresor")
				if err != nil {
					t.Fatal(err)
				}
				return len(rs)
			}
			if n := placed(); n != 0 {
				t.Fatalf("placed within the channel's delay: %d", n)
			}
			clock = clock.Add(24*time.Hour + time.Minute)
			if n := placed(); n != 1 {
				t.Fatalf("after the channel's delay: %d", n)
			}
		})
	}
}

// Spec 0053 phase 5c-5: an upstream's names are DuckDB extensions (spec 0034), so an upstream's source
// in a channel that exists of another package type is refused at plan time, as the API refuses it; a
// tenant's source, of any type, is not.
func TestBootstrapTakesPackageType(t *testing.T) {
	defer pkgtype.RegisterForTest("adbc_driver")()
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, fp := newSource(t)
			b := en.withUpstreams(t, src, fp)
			b.Upstreams = b.Upstreams[:1] // core
			b.Channels[0].Follows = nil
			if _, err := en.d.Tenants.CreateTenant(ctx, authz.OSActor(), "acme", "Acme"); err != nil {
				t.Fatal(err)
			}
			if _, err := en.d.Tenants.CreateChannel(ctx, authz.OSActor(), "acme", "drivers", store.ChannelSigned, "adbc_driver"); err != nil {
				t.Fatal(err)
			}
			b.Channels = append(b.Channels, config.BootstrapChannel{Name: "drivers", Kind: store.ChannelSigned, Key: "file:other.pem",
				Follows: []config.BootstrapFollow{{Source: "upstream:core"}, {Source: "tenant:acme"}},
				Rules:   []config.BootstrapRule{{Name: "httpfs", Source: "upstream:core"}}})
			adopt := bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1}
			res, err := bootstrap.Run(ctx, en.d, b, adopt)
			const want = "the channel serves adbc_driver, upstream:core brings duckdb_extension"
			if !errors.Is(err, bootstrap.ErrRefused) || !strings.Contains(err.Error(), want) ||
				planned(res.Plan, "follow", "drivers upstream:core") != bootstrap.Refused || planned(res.Plan, "rule", "drivers httpfs") != bootstrap.Refused ||
				planned(res.Plan, "follow", "drivers tenant:acme") != bootstrap.Create {
				t.Fatalf("another package type: %v %+v", err, res.Plan.Items)
			}
			if len(en.upstreams(t)) != 0 {
				t.Fatal("written before the refusal")
			}
		})
	}
}

// Spec 0053 phase 5c-5 (the coordinator's post-PR review): a rule a follow wrote is the section's to
// take over only when it names the section's source, its mode alone changing: the name stays served,
// and the placement pass after it keeps the release. Naming another live source it differs, refused
// with nothing written: taking it over would stop serving the name.
func TestBootstrapFollowRuleTakeover(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			fsStore, err := fs.Open(filepath.Join(t.TempDir(), "blobs"))
			if err != nil {
				t.Fatal(err)
			}
			bs, err := blob.NewService(ctx, en.st, []blob.Domain{{Name: "default", Kind: "fs", Store: fsStore}},
				blob.Options{SpoolDir: filepath.Join(t.TempDir(), "spool"), MaxBody: 64 << 20, MaxIngests: 2, Log: slog.New(slog.DiscardHandler)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { bs.Close() })
			en.d.Releases.Blob = bs
			must(t, func() error {
				_, err := en.d.Tenants.AddVersion(ctx, authz.OSActor(), "v1.4.1", "release", []string{"v1.2.0"})
				return err
			})
			if _, err := en.d.Tenants.CreateTenant(ctx, authz.OSActor(), "beta", "Beta"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := en.d.Releases.AddToCatalogue(ctx, authz.OSActor(), "beta", bytes.NewReader(built(t, "1.0")), release.AddOptions{Name: "tresor"}); err != nil {
				t.Fatal(err)
			}
			b := section()
			b.Channels[0].Follows = []config.BootstrapFollow{{Source: "tenant:beta"}}
			if res, err := bootstrap.Run(ctx, en.d, b, serveOpts); err != nil || !res.Applied {
				t.Fatalf("apply: %+v %v", res, err)
			}
			pass := func() {
				(&release.Placer{Service: en.d.Releases, Holder: "test", Log: slog.New(slog.DiscardHandler)}).Once(ctx, false)
			}
			served := func(when, mode string) {
				t.Helper()
				v, err := en.d.Releases.Source(ctx, authz.OSActor(), "acme", "prod", "tresor")
				if err != nil || v.Source != "tenant:beta" || v.Mode != mode || v.Current != "1.0" {
					t.Fatalf("%s: %+v %v", when, v, err)
				}
			}
			pass() // the follow takes tresor: its rule (mode follow) and the release
			served("the follow's", store.RuleFollow)
			if err := bootstrap.Rearm(ctx, en.d, authz.OSActor()); err != nil {
				t.Fatal(err)
			}
			adopt := bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1}

			// another live source: refused, naming the follow's, nothing written
			b.Channels[0].Rules = []config.BootstrapRule{{Name: "tresor", Source: "tenant:acme"}}
			res, err := bootstrap.Run(ctx, en.d, b, adopt)
			if it, ok := refusal(res.Plan, "rule", "prod tresor"); !errors.Is(err, bootstrap.ErrRefused) || !ok ||
				it.Detail != "its source differs (it is tenant:beta, a follow's rule, not tenant:acme)" {
				t.Fatalf("another source: %v %+v", err, res.Plan.Items)
			}
			served("refused", store.RuleFollow)

			// the follow's source: taken over, its mode the section's; the pass after it keeps the release
			b.Channels[0].Rules = []config.BootstrapRule{{Name: "tresor", Source: "tenant:beta", Mode: store.RuleAuto}}
			if res, err := bootstrap.Run(ctx, en.d, b, adopt); err != nil || !res.Applied || planned(res.Plan, "rule", "prod tresor") != bootstrap.Create {
				t.Fatalf("the follow's source: %+v %v", res.Plan.Items, err)
			}
			served("taken over", store.RuleAuto)
			pass()
			served("after the pass", store.RuleAuto)
			if evs := en.events(t, "follow.skip"); len(evs) != 0 {
				t.Fatalf("follow.skip: %+v", evs)
			}
		})
	}
}
