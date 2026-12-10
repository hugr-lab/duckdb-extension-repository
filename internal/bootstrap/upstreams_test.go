package bootstrap_test

import (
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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bootstrap"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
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
// of its channel: DuckDB core, and the source.
func (en *env) withUpstreams(t *testing.T, src *source, fp string) config.Bootstrap {
	t.Helper()
	en.d.Upstreams = &upstream.Service{Store: en.st, Fetch: src, Authz: authz.ServerAdmin{}, Log: slog.New(slog.DiscardHandler),
		Releases: &release.Service{Store: en.st, Authz: authz.ServerAdmin{}}}
	b := section()
	b.Upstreams = []config.BootstrapUpstream{
		{Name: "core", Kind: store.UpstreamCore, Channel: "prod", Platforms: []string{"linux_amd64"}, Fetch: store.FetchLazy,
			Extensions: []config.BootstrapUpstreamEntry{{Name: "httpfs", Eager: true}}},
		{Name: "vendor", Kind: store.UpstreamRepo, Prefix: sourcePrefix + "/", Keys: []string{fp}, Channel: "prod",
			Platforms: []string{"linux_amd64", "linux_arm64"}, Extensions: []config.BootstrapUpstreamEntry{{Name: "acl", Versions: []string{"1.0.0"}}},
			DuckDBVersions: []string{"v1.4.1"}}, // spec 0053 phase 4b: its own matrix
	}
	return b
}

// Spec 0024: the section's upstreams are made after the grants, through upstream add, each with its
// event as system:bootstrap (spec 0053 phase 5b-6: the server's upstreams, their events the
// server's), due for a first run, its channel following it (spec 0053 phase 4d, P27: the sugar, a
// follow planned and made after the upstream); the next start finds them the same; a follow removed
// since is planned and made again.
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
			var ups []store.Upstream
			_ = en.st.InTx(ctx, "", func(tx *store.Tx) error {
				var err error
				ups, err = tx.ListUpstreams(ctx)
				return err
			})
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
			// each followed in its section's channel
			follows := func(u store.Upstream, channel string) string {
				t.Helper()
				ch, err := en.st.GetChannel(ctx, "acme", channel)
				if err != nil {
					t.Fatal(err)
				}
				mode, err := en.st.FollowMode(ctx, ch.ID, store.UpstreamSource(u.ID))
				if err != nil {
					t.Fatal(err)
				}
				return mode
			}
			for _, u := range ups { // both the section's prod's
				if got := follows(u, "prod"); got != store.RuleAuto {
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
			vendor := b.Upstreams[slices.IndexFunc(b.Upstreams, func(u config.BootstrapUpstream) bool { return u.Name == "vendor" })]
			if err := en.d.Upstreams.Releases.RemoveFollow(ctx, authz.OSActor(), "acme", vendor.Channel, "upstream:vendor"); err != nil {
				t.Fatal(err)
			}
			res, err = bootstrap.Run(ctx, en.d, b, bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1})
			if err != nil || planned(res.Plan, "upstream", "vendor") != bootstrap.Same || planned(res.Plan, "upstream", "core") != bootstrap.Same ||
				planned(res.Plan, "follow", vendor.Channel+" upstream:vendor") != bootstrap.Create || planned(res.Plan, "follow", "prod upstream:core") != "" {
				t.Fatalf("re-armed: %+v %v", res.Plan.Items, err)
			}
			vu := ups[slices.IndexFunc(ups, func(u store.Upstream) bool { return u.Name == "vendor" })]
			if got := follows(vu, vendor.Channel); got != store.RuleAuto {
				t.Fatalf("vendor's follow made again: %q", got)
			}

			// spec 0053 phase 4d (post-PR review): the follow is checked at plan time, as SetFollow checks
			// it: a passthrough channel that exists follows no repository upstream (a loaded section naming
			// it is refused at load too: the plan checks the channel as it is)
			vi := slices.IndexFunc(b.Upstreams, func(u config.BootstrapUpstream) bool { return u.Name == "vendor" })
			if _, err := en.d.Tenants.CreateChannel(ctx, authz.OSActor(), "acme", "pt", store.ChannelPassthrough, ""); err != nil {
				t.Fatal(err)
			}
			if err := bootstrap.Rearm(ctx, en.d, authz.OSActor()); err != nil {
				t.Fatal(err)
			}
			b.Upstreams[vi].Channel = "pt"
			res, err = bootstrap.Run(ctx, en.d, b, bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1})
			if !errors.Is(err, bootstrap.ErrRefused) || !strings.Contains(err.Error(), "duckdb-core") {
				t.Fatalf("a passthrough channel following a repository upstream: %v", err)
			}
			// and the follow is planned and made in a channel the section makes in the same run
			b.Channels = append(b.Channels, config.BootstrapChannel{Name: "stage", Kind: store.ChannelSigned, Versions: []string{"v1.4.1"}, Key: "file:other.pem"})
			b.Upstreams[vi].Channel = "stage"
			res, err = bootstrap.Run(ctx, en.d, b, bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1})
			if err != nil || planned(res.Plan, "channel", "stage") != bootstrap.Create || planned(res.Plan, "follow", "stage upstream:vendor") != bootstrap.Create {
				t.Fatalf("a channel the section makes: %+v %v", res.Plan.Items, err)
			}
			if got := follows(vu, "stage"); got != store.RuleAuto {
				t.Fatalf("stage's follow of vendor: %q", got)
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
			taken.Upstreams = append(taken.Upstreams, config.BootstrapUpstream{Name: "core2", Kind: store.UpstreamCore, Channel: "prod",
				Platforms: []string{"linux_arm64"}, Extensions: []config.BootstrapUpstreamEntry{{Name: "httpfs"}}})
			dry := adopt
			dry.DryRun = true
			if res, err := bootstrap.Run(ctx, en.d, taken, dry); err != nil || planned(res.Plan, "upstream", "core2") != bootstrap.Create {
				t.Fatalf("core2: %v %v", err, res.Plan.Items)
			}
			// without -adopt: a new upstream in a tenant the bootstrap did not make (it was re-armed)
			more := en.withUpstreams(t, src, fp)
			more.Upstreams = append(more.Upstreams, config.BootstrapUpstream{Name: "json", Kind: store.UpstreamCore, Channel: "prod",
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

// Spec 0053 phase 5b-6 (P27): an upstream is the server's, its name unique: a section declaring an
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

// Spec 0053 phase 5b-6 (P27): a section's upstream is sugar for the server's upstream and a follow of
// it. A second tenant's section naming the same upstream with the same spec reuses it (Same: one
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
