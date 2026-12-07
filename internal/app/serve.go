package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/api"
	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/audit/buffer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/audit/sinks"
	"github.com/hugr-lab/duckdb-extension-repository/internal/audit/writer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bootstrap"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/reservedsync"
	"github.com/hugr-lab/duckdb-extension-repository/internal/serve"
	"github.com/hugr-lab/duckdb-extension-repository/internal/stats"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/telemetry"
	tenantsvc "github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
	"github.com/hugr-lab/duckdb-extension-repository/internal/usage"
	"github.com/hugr-lab/duckdb-extension-repository/internal/vaultlogin"
	"github.com/hugr-lab/duckdb-extension-repository/web/console"
)

// Serve runs kista serve until ctx is done (spec 0006): the store, the blob service, the handler,
// the listeners, readiness, the public check of storage domains, and the re-signer if enabled.
func Serve(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	if len(cfg.Serve.Listeners) == 0 {
		return errors.New("app: serve.listeners is empty")
	}
	st, err := OpenStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer st.Close()
	st.Log = log
	// spec 0038: the lengths of builds an older replica inserted during the rollout of migration
	// 0047, for a server whose collector does not run (the collector fills them too)
	if n, err := st.FillBodyLen(ctx, ""); err != nil {
		log.Warn("serve: filling builds' body lengths", "error", err)
	} else if n > 0 {
		log.Info("serve: builds' body lengths filled", "builds", n)
	}
	svc, err := NewServices(cfg, st, authz.ServerAdmin{})
	if err != nil {
		return err
	}
	bs, err := BlobService(ctx, cfg, st, log)
	if err != nil {
		return err
	}
	defer func() { _ = bs.Close() }()
	svc.WithBlob(bs)
	lim := cfg.ServeLimits()
	eg, err := Egress(cfg)
	if err != nil {
		return err
	}
	// spec 0044: the host list's state (the stored records it refuses are warned about once serving)
	hostsOn, hostEntries := eg.HostsOn()
	if hostsOn {
		log.Info("egress: host list on", "entries", hostEntries)
	} else {
		log.Info("egress: host list off")
	}
	verifier := &auth.Verifier{Fetch: eg}
	server, err := ServerAuth(ctx, cfg, st)
	if err != nil {
		return err
	}
	auths, snaps := &auth.TenantAuths{Store: st}, &release.Snapshots{Store: st}
	grants := authz.Grants{Store: st, Auths: auths}
	// one read of the issuer records: the CI issuer warning here, the host list's below
	issuerRecs, ierr := st.IssuerURLs(ctx)
	if ierr != nil {
		log.Error("serve: reading issuer records", "error", ierr)
	} else {
		for _, r := range issuerRecs {
			if auth.RefusedIssuer(r[2]) {
				log.Warn("serve: an issuer record has a CI token issuer's URL (GitHub Actions, GitHub Enterprise) and is not used; a publisher signs its requests with a key (spec 0023)",
					"tenant_id", r[0], "issuer", r[1], "url", r[2])
			}
		}
	}
	// events (spec 0010): refusals through the asynchronous writer; the sinks' registry, loaded
	// again for serve's own resolver, which refreshes
	events := &writer.Writer{Store: st, Log: log}
	resolver, err := sinks.Attach(ctx, st, cfg.Events.Sinks)
	if errors.Is(err, store.ErrNoSinkBit) {
		log.Error("serve: an event sink has no bit yet; removed sinks' bits are freed 10 minutes after they leave every configuration", "error", err)
	} else if err != nil {
		return err
	}
	host, _ := os.Hostname()
	if len(host) > 120 {
		host = host[:120] // leases.holder is 200 characters
	}
	instance := host + "/" + store.NewID()
	eventSinks, err := EventSinks(cfg, instance)
	if err != nil {
		return err
	}
	if len(cfg.Licenses.Keys) > 0 { // spec 0021: refused in the next release
		log.Warn("serve: licenses.keys is ignored: licences verify against the keys in the extensions' builds (spec 0021); remove it",
			"keys", len(cfg.Licenses.Keys))
	}
	// spec 0004: a vault source's keys are software keys (acknowledged with software_keys outside dev), said at every start
	for _, s := range cfg.Signers.Sources {
		if s.Kind == "vault" {
			log.Warn("serve: a key source holds software keys (Vault Transit); its private keys live in Vault's storage, not an HSM",
				"source", s.Name)
		}
	}
	// spec 0026: a kubesecret source's keys are as safe as the cluster's Secrets, said at every start
	for _, s := range cfg.Signers.Sources {
		if s.Kind == "kubesecret" && s.KubeSecret != nil {
			log.Warn("serve: a key source holds its keys in a Kubernetes Secret; they are protected by the cluster's etcd encryption at rest "+
				"and its RBAC on Secrets, not by an HSM or a KMS: whoever reads Secrets in this namespace, or etcd's disks, has the keys",
				"source", s.Name, "dir", s.KubeSecret.Dir, "etcd_encryption_at_rest", s.KubeSecret.EtcdEncryptionAtRest)
		}
	}
	if err := ServerStart(ctx, cfg, st); err != nil {
		log.Error("serve: recording server.start", "error", err)
	}
	maxBody, maxIngests := cfg.BlobLimits()
	perActor, perTenant := cfg.PublishLimits()
	mgmt := svc.WithAuthz(grants)
	ss := cfg.StatisticsSettings()
	apiHandler := api.New(api.Options{Store: st, Snapshots: snaps, Auths: auths, Verifier: verifier,
		PublicURL: cfg.Serve.PublicURL, Rate: cfg.Serve.APIRate, Burst: cfg.Serve.APIBurst, Log: log, KistaVersion: Version,
		Server: server, Authz: grants, Tenants: mgmt.Tenants, Auth: mgmt.Auth, Keys: mgmt.Keys,
		Releases: mgmt.Releases, Upstreams: mgmt.Upstreams, Attachments: mgmt.Attachments, Feeds: mgmt.Feeds, Licenses: mgmt.Licenses, Credentials: mgmt.Credentials,
		MaxBody: maxBody,
		MinRate: int64(lim.MinRate), PublishPerActor: perActor,
		PublishPerTenant: perTenant, PublishMax: max(1, maxIngests-1), AdminTokenMaxAge: cfg.AdminTokenMaxAge(), Events: events,
		EventSettle:  cfg.EventSettings().Settle,
		MinSuspended: apiMinSuspended(cfg.Tenants.MinSuspended),
		Console:      ConsoleInfo(cfg)})
	logPublicTenants(ctx, st, ss.PublicTenants, log)
	// pull-through (spec 0009 phase 2): misses of callers holding install, fetched in the background
	puller := &upstream.Puller{Service: svc.Upstreams, Holder: host + "/" + store.NewID(), Log: log,
		NegativeTTL: cfg.UpstreamLimits().NegativeTTL}
	// download statistics (spec 0010 phase 2a): counts every minute, installers once a day
	downloads := stats.Downloads(st, log)
	// usage reports (spec 0012 phase 1b): counts of their own, unless statistics.usage_accept is false
	reports := stats.Usage(st, log)
	var usageCounter serve.UsageCounter
	var received serve.Received
	if ss.UsageAccepted() {
		usageCounter, received = reports, st
	}
	// OpenTelemetry metrics (spec 0010 phase 2b): where they go is the OTEL_* environment's
	mp, flushMetrics, err := telemetry.Setup(ctx, telemetry.Options{Version: Version, Instance: instance,
		MaxSeries: cfg.TelemetrySettings().Metrics.MaxSeries, Log: log})
	if err != nil {
		return err
	}
	defer func() {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := flushMetrics(fctx); err != nil {
			log.Error("serve: flushing metrics", "error", err)
		}
	}()
	var served atomic.Pointer[serve.Handler] // the gauge may be read before the handler is made
	tenants := metricTenants(cfg)
	metrics, err := telemetry.New(mp, tenants, metricLabels(cfg), withStoreLogin(st.Login, telemetry.Gauges{
		Log: log,
		DownloadsActive: func() int64 {
			if h := served.Load(); h != nil {
				return h.DownloadsActive()
			}
			return 0
		},
		UploadsActive: apiHandler.UploadsActive,
		PullQueue:     puller.Queued,
		EventsDropped: events.Dropped,
		UsageDropped:  reports.Dropped,
		EventsPending: func(ctx context.Context) (map[string]int64, error) {
			counts, err := st.PendingCounts(ctx, resolver.Masks())
			if err != nil {
				return nil, err
			}
			return sinkNames(cfg, tenants, counts), nil
		},
		UpstreamCells: st.CellOutcomes,
		UpstreamAsks:  puller.Asks,
		LimitRefusals: func(context.Context) (map[string]int64, error) { return store.LimitRefusals(), nil }, // spec 0038
	}))
	if err != nil {
		return err
	}
	if vl, ok := st.Login.(*vaultlogin.Login); ok {
		vl.Observe(metrics.StoreLoginCall) // spec 0027: the Vault reads' latency
	}
	if telemetry.Enabled() {
		log.Info("serve: exporting OpenTelemetry metrics")
	}
	var ui http.Handler
	var corsOrigins []string
	if cfg.UIEnabled() {
		corsOrigins = cfg.UI.AllowedOrigins
		var serverFetch auth.Fetcher = eg
		if server != nil {
			serverFetch = server.Verifier.Fetch
		}
		c, err := console.New(console.Options{Origins: ConsoleOrigins(cfg, st, serverFetch, eg),
			FrameAncestors: cfg.UI.FrameAncestors, ConnectSrc: cfg.UI.ConnectSrc})
		if err != nil {
			return err
		}
		ui = c
	}
	h := serve.NewHandler(st, svc.Keys, bs, serve.Options{Console: ui, CORSOrigins: corsOrigins, Puller: puller, Events: events, Downloads: downloads, Metrics: metrics,
		Licenses: licenses.Served{Service: svc.Licenses}, Usage: usageCounter, Received: received,
		PublicURL: cfg.Serve.PublicURL, Verifier: verifier, Server: server, Auths: auths, Snapshots: snaps, API: apiHandler,
		MaxDownloads: lim.MaxDownloads, MaxDownloadsPerClient: lim.MaxDownloadsPerClient, MinRate: int64(lim.MinRate),
		WriteIdleTimeout: lim.WriteIdleTimeout, TrustedProxies: cfg.TrustedProxyPrefixes(), Log: log,
		InfoMaxSize: int(cfg.InfoSettings().MaxSize), RootAge: cfg.InfoSettings().RootAge, RootCache: int64(cfg.InfoSettings().RootCache),
		IndexCache: int64(cfg.InfoSettings().IndexCache),
	})
	served.Store(h)
	var ls []serve.Listener
	for _, l := range cfg.Serve.Listeners {
		ls = append(ls, serve.Listener{Listener: l})
	}
	srv := &serve.Server{Handler: h, Listeners: ls, TrustedProxies: cfg.TrustedProxyPrefixes(),
		DrainTimeout: lim.DrainTimeout, ShutdownTimeout: lim.ShutdownTimeout, Log: log}
	// the configuration's bootstrap (spec 0020 phase 4a): a replica serves only once it is done
	if cfg.Bootstrap.Set() {
		res, err := bootstrap.Run(ctx, BootstrapDeps(svc, log), cfg.Bootstrap, bootstrap.Options{Actor: authz.Bootstrap,
			Source: cfg.Source, Version: Version, Host: host, Holder: instance})
		if err != nil {
			return fmt.Errorf("serve: bootstrap: %w", err)
		}
		if res.Applied {
			log.Info("serve: bootstrap applied", "tenant", cfg.Bootstrap.Tenant.Name)
		}
	}
	// bind every listener before any background work (the bootstrap's lease apart): a port in use
	// fails before a lease is taken
	if err := srv.Bind(); err != nil {
		return err
	}
	bg, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	// the event writer and the download counter, started below, outlive the runners
	evCtx, evStop := context.WithCancel(context.WithoutCancel(ctx))
	var evDone, cntDone, useDone chan struct{} // nil until started
	// shutdown (spec 0013): the runners release their leases within shutdown_timeout (one still busy
	// then is abandoned, and its lease expires as after a crash); then the event writer writes what
	// they and the drain recorded, and the counter its last counts, in a window of their own, so a
	// stuck runner cannot take it from them
	defer func() {
		stop()
		wgDone := make(chan struct{})
		go func() { wg.Wait(); close(wgDone) }() // left behind with an abandoned runner: the process exits
		waitBounded(wgDone, time.Now().Add(lim.ShutdownTimeout), log, "the background runners")
		evStop()
		if evDone != nil {
			flushed := time.Now().Add(flushWindow)
			waitBounded(evDone, flushed, log, "the event writer")
			waitBounded(cntDone, flushed, log, "the download counter")
			waitBounded(useDone, flushed, log, "the usage counter")
		}
	}()
	wg.Add(2)
	go func() { defer wg.Done(); readiness(bg, st, h) }()
	go func() { defer wg.Done(); publicCheck(bg, bs, h) }()
	if cfg.Serve.Resign {
		r := &release.Resigner{Service: svc.Releases, Holder: host + "/" + store.NewID(), Log: log}
		wg.Add(1)
		go func() { defer wg.Done(); r.Run(bg) }()
	}
	// upstream runs (spec 0009): every replica polls; a run's lease keeps it on one
	// downloads a crash left behind are swept: the directory is this replica's (blob.spool_dir)
	_ = os.RemoveAll(svc.Upstreams.TempDir)
	if svc.Feeds != nil && svc.Feeds.TempDir != "" { // a bundle import's documents a crash left behind
		_ = os.RemoveAll(svc.Feeds.TempDir)
	}
	if err := os.MkdirAll(svc.Upstreams.TempDir, 0o700); err != nil {
		return fmt.Errorf("app: the upstream download directory: %w", err)
	}
	svc.Upstreams.Log = log
	ev := cfg.EventSettings()
	pruner := &buffer.Pruner{Store: st, Holder: host + "/" + store.NewID(), Retention: ev.Retention, MaxRowsPerTenant: ev.MaxRowsPerTenant, Log: log}
	wg.Add(1)
	go func() { defer wg.Done(); pruner.Run(bg) }()
	// the writer outlives the listeners: refusals while draining are written
	evDone, cntDone, useDone = make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() { defer close(evDone); events.Run(evCtx) }()
	go func() { defer close(cntDone); downloads.Run(evCtx) }() // counts of draining downloads too
	go func() { defer close(useDone); reports.Run(evCtx) }()
	// storage garbage collection (spec 0016): the resolver always, full passes every gc.interval
	collector := Collector(cfg, st, bs, instance, log)
	wg.Add(1)
	go func() { defer wg.Done(); collector.Run(bg, cfg.GCSettings().Interval) }()
	daily := newDaily(ss, st, instance, ev.Retention, log)
	wg.Add(1)
	go func() { defer wg.Done(); daily.Run(bg) }()
	// spec 0030 part 3: duckdb/community-extensions' new names, reserved as community (off by default)
	if cs := cfg.CommunitySyncSettings(); cs.Enabled {
		ceg, err := CommunityEgress(cfg) // its own client: egress.hosts does not narrow it (spec 0044)
		if err != nil {
			return err
		}
		sync := &reservedsync.Sync{Store: st, Fetch: ceg, URL: cs.URL, Every: cs.Interval, Holder: instance, Log: log}
		wg.Add(1)
		go func() { defer wg.Done(); sync.Run(bg) }()
	}
	m := &sinks.Manager{Store: st, Resolver: resolver, Sinks: eventSinks, Holder: instance, Log: log}
	wg.Add(1)
	go func() { defer wg.Done(); m.Run(bg) }()
	ur := &upstream.Runner{Service: svc.Upstreams, Holder: host + "/" + store.NewID(), Log: log}
	fr := &attachment.Runner{Feeds: svc.Feeds, Holder: host + "/" + store.NewID(), Log: log}
	// bundles uploaded over the API, imported once complete (spec 0014 phase 2)
	br := &upstream.UploadRunner{Service: svc.Upstreams, Holder: host + "/" + store.NewID(), BundleKeys: cfg.BundleKeysFor, Log: log}
	// licences (spec 0012): the relay from credentialed upstreams, and licences past their grace removed
	svc.Licenses.Log = log
	lr := &licenses.Runner{Service: svc.Licenses, Holder: host + "/" + store.NewID()}
	wg.Add(1)
	go func() { defer wg.Done(); lr.Run(bg) }()
	// usage forwarded daily to the upstreams that supplied the versions used (spec 0012 phase 1c)
	fw := &usage.Forwarder{Store: st, Post: eg, Hosts: eg, Credentials: svc.Upstreams.Credentials, Holder: instance, Log: log}
	wg.Add(1)
	go func() { defer wg.Done(); fw.Run(bg) }()
	if !svc.Licenses.Enabled {
		log.Info("serve: licensing off (licenses.enabled: false)")
	}
	// the placement pass (spec 0033): what the channels' rules take from the catalogue
	placer := &release.Placer{Service: svc.Releases, Holder: host + "/" + store.NewID(), Log: log}
	wg.Add(1)
	go func() { defer wg.Done(); placer.Run(bg) }()
	// the retention pass (spec 0042): the channels' rules retire old versions and purge them after a grace
	retainer := &release.Retainer{Service: svc.Releases, Holder: host + "/" + store.NewID(), Interval: cfg.Retention.IntervalOrDefault(), Log: log}
	wg.Add(1)
	go func() { defer wg.Done(); retainer.Run(bg) }()
	// deleting tenants (spec 0019): their rows in batches, then their tombstones
	reaper := &tenantsvc.Reaper{Store: st, Holder: host + "/" + store.NewID(), Log: log}
	wg.Add(4)
	go func() { defer wg.Done(); ur.Run(bg) }()
	go func() { defer wg.Done(); fr.Run(bg) }()
	wg.Add(1)
	go func() { defer wg.Done(); br.Run(bg) }()
	go func() { defer wg.Done(); puller.Run(bg) }()
	go func() { defer wg.Done(); reaper.Run(bg) }()
	if hostsOn { // spec 0044: stored records off the list, read beside serving, never before it
		wg.Add(1)
		go func() { defer wg.Done(); warnEgressHosts(bg, st, cfg.EgressHosts(), issuerRecs, log) }()
	}
	return srv.Run(ctx)
}

// flushWindow is the event writer's and the download counter's time to write their last rows at
// shutdown: the writer's own final flush is bounded by 10 seconds.
const flushWindow = 11 * time.Second

// waitBounded waits for done until the deadline, and says what it gave up on.
func waitBounded(done <-chan struct{}, deadline time.Time, log *slog.Logger, what string) {
	t := time.NewTimer(time.Until(deadline))
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		log.Error("serve: shutdown did not wait any longer for " + what)
	}
}

// ServerAuth builds server identity (spec 0007): the server issuers with a verifier and an egress
// client of their own, and their audiences, which no tenant may hold (a conflict refuses to start).
// Without server issuers no server token is accepted.
func ServerAuth(ctx context.Context, cfg config.Config, st *store.Store) (*auth.Server, error) {
	issuers := cfg.ServerIssuers()
	if len(issuers) == 0 {
		return nil, nil
	}
	auds := cfg.ServerAudiences()
	assigned, err := st.AssignedAudiences(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range assigned {
		if slices.Contains(auds, a) {
			return nil, fmt.Errorf("app: %s is a server audience and a tenant's assigned audience; remove one", a)
		}
	}
	eg, err := ServerEgress(cfg)
	if err != nil {
		return nil, err
	}
	return &auth.Server{Issuers: issuers, Audiences: auds, Admins: cfg.ServerAdmins(), LicenseAdmins: cfg.ServerLicenseAdmins(),
		DistributionAdmins: cfg.ServerDistributionAdmins(),
		Verifier:           &auth.Verifier{Fetch: eg}}, nil
}

// readiness recomputes /readyz every 5 seconds: the store reachable and its schema readable.
func readiness(ctx context.Context, st *store.Store, h *serve.Handler) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		h.SetReady(st.Ready(cctx) == nil)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// publicCheck finds storage domains readable without credentials every 10 minutes.
func publicCheck(ctx context.Context, bs interface {
	PublicDomains(context.Context) []string
}, h *serve.Handler) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.SetPublicDomains(bs.PublicDomains(ctx))
		}
	}
}

// metricTenants are the tenants metrics may name (telemetry.metrics.tenants).
func metricTenants(cfg config.Config) telemetry.Tenants {
	t := telemetry.Tenants{Names: map[string]bool{}}
	for _, n := range cfg.Telemetry.Metrics.Tenants {
		if n == "*" {
			t.All = true
		} else {
			t.Names[n] = true
		}
	}
	return t
}

// metricLabels are kista.downloads' optional labels (telemetry.metrics.labels).
func metricLabels(cfg config.Config) telemetry.Labels {
	ls := cfg.Telemetry.Metrics.Labels
	return telemetry.Labels{Version: slices.Contains(ls, "version"), Platform: slices.Contains(ls, "platform"),
		DuckDBVersion: slices.Contains(ls, "duckdb_version")}
}

// sinkNames names a sink's pending count only when metrics may name every tenant it takes (or it
// takes the server's events only); the others count together as "_other" (never a sink's name): a
// sink's name may be a tenant's.
func sinkNames(cfg config.Config, tenants telemetry.Tenants, counts map[string]int64) map[string]int64 {
	out := map[string]int64{}
	for _, s := range cfg.Events.Sinks {
		n, ok := counts[s.Name]
		if !ok {
			continue
		}
		named := !slices.Contains(s.Tenants, "*") || tenants.All
		for _, t := range s.Tenants {
			if t != "*" && !tenants.All && !tenants.Names[t] {
				named = false
			}
		}
		if named {
			out[s.Name] += n
		} else {
			out["_other"] += n // never a sink's name
		}
	}
	return out
}

// apiMinSuspended is tenants.min_suspended as api.Options takes it: 0 there is the default, so a
// configured 0 (the dev profile) is passed as none.
func apiMinSuspended(d time.Duration) time.Duration {
	if d == 0 {
		return -1
	}
	return d
}

// newDaily is the daily statistics pass with the statistics settings: retention, and the public
// tenants and minimum the distributors' weekly snapshots apply (spec 0036 phase 2).
func newDaily(ss config.Statistics, st *store.Store, holder string, eventRetention time.Duration, log *slog.Logger) *stats.Daily {
	return &stats.Daily{Store: st, Holder: holder, Retention: ss.Retention, EventRetention: eventRetention, Log: log,
		PublicTenants: ss.PublicTenants, MinTenants: ss.DistributorMinTenants}
}

// logPublicTenants says at start which of statistics.public_tenants match no active or suspended
// tenant (spec 0036 phase 2): such a name, unknown or of a tenant being deleted, exempts nothing
// until a tenant of that name exists.
func logPublicTenants(ctx context.Context, st *store.Store, names []string, log *slog.Logger) {
	if len(names) == 0 {
		return
	}
	ids, err := st.TenantIDsByName(ctx, names)
	if err != nil {
		log.Error("serve: reading statistics.public_tenants' tenants", "error", err)
		return
	}
	for _, n := range names {
		if ids[n] == "" {
			log.Warn("serve: statistics.public_tenants names no tenant (none, or one being deleted); it exempts nothing until a tenant of "+
				"that name exists", "tenant", n)
		}
	}
}

// withStoreLogin adds the database login's metrics when it reads Vault (spec 0027).
func withStoreLogin(l store.Login, g telemetry.Gauges) telemetry.Gauges {
	if vl, ok := l.(*vaultlogin.Login); ok {
		g.StoreLogin, g.StoreLoginCounts = "vault", vl.Counts
		g.StoreLoginExpiry = func() int64 { return int64(vl.Expiry() / time.Second) }
	}
	return g
}
