package upstream

import (
	"cmp"
	"context"
	"crypto/rsa"
	"errors"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Pull-through's times (spec 0009 phase 2).
const (
	keysTTL       = 5 * time.Minute
	failedTTL     = time.Minute // a failed fetch (network, store) is retried sooner than a refusal
	keysFailedTTL = time.Minute
	cellLeaseTTL  = 2 * time.Minute
)

// PullLimits are pull-through's and lazy mirrors' shares on a replica (spec 0009 phase 2, spec 0032;
// spec 0053 phase 5a: the settings upstreams.pull_* and upstreams.negative_max). A zero field is its
// setting's default.
type PullLimits struct {
	Queue           int // pull_queue: misses waiting for a worker; a full queue drops a miss
	TenantShare     int // pull_tenant_share: misses one tenant may have waiting
	CallerShare     int // pull_caller_share: misses one caller may have waiting (spec 0032)
	MaxPerTenant    int // pull_max_per_tenant: fetches at once per tenant (never every worker)
	TenantPerMinute int // pull_tenant_per_minute: fetches a tenant may start in a minute
	NegativeMax     int // negative_max: cells remembered as not to fetch again yet
}

// withDefaults is l with each zero field its setting's default.
func (l PullLimits) withDefaults() PullLimits {
	for _, f := range []struct {
		v   *int
		def int
	}{{&l.Queue, config.DefaultUpstreamPullQueue}, {&l.TenantShare, config.DefaultUpstreamPullTenantShare},
		{&l.CallerShare, config.DefaultUpstreamPullCallerShare}, {&l.MaxPerTenant, config.DefaultUpstreamPullMaxPerTenant},
		{&l.TenantPerMinute, config.DefaultUpstreamPullTenantPerMinute}, {&l.NegativeMax, config.DefaultUpstreamNegativeMax}} {
		if *f.v <= 0 {
			*f.v = f.def
		}
	}
	return l
}

// Puller fetches the cells authorized callers missed (spec 0009 phase 2) and the cells asked of lazy
// mirrors (spec 0032). Offer never blocks and never touches the database; workers check the
// upstream as it is now, take the cell's lease, run the intake and record the outcome. Misses and
// refusals are remembered for NegativeTTL. Ask records a lazy mirror's ask and tells the request's
// answer.
type Puller struct {
	Service     *Service
	Holder      string        // this replica
	NegativeTTL time.Duration // upstreams.negative_ttl; default 1h
	Limits      PullLimits    // the shares; read once, at the first use
	Log         *slog.Logger

	once     sync.Once
	queue    chan release.Miss
	mu       sync.Mutex
	inflight map[string]bool // cells queued or fetching on this replica
	queued   map[string]int  // misses waiting per tenant
	callers  map[string]int  // misses waiting per caller
	tenants  map[string]int  // fetches per tenant
	started  map[string][]time.Time
	negative map[string]time.Time // cell -> until
	keys     map[string]cachedKeys
	asks     map[string]int64 // lazy asks by outcome, cumulative (metrics)
}

// Lazy asks' outcomes (spec 0032 metrics): recorded or renewed, answered 503 (the build is coming),
// fetched (a new build landed in the catalogue, spec 0053 phase 4b), dropped (the queue, a share or
// the tenant's fetches at once or a minute).
const (
	AskRecorded = "recorded"
	Ask503      = "answered_503"
	AskFetched  = "fetched"
	AskDropped  = "dropped"
)

type cachedKeys struct {
	keys []*rsa.PublicKey
	err  error
	at   time.Time
}

func (p *Puller) init() {
	p.once.Do(func() {
		p.Limits = p.Limits.withDefaults()
		p.queue = make(chan release.Miss, p.Limits.Queue)
		p.inflight, p.queued, p.tenants, p.started = map[string]bool{}, map[string]int{}, map[string]int{}, map[string][]time.Time{}
		p.negative, p.keys, p.callers, p.asks = map[string]time.Time{}, map[string]cachedKeys{}, map[string]int{}, map[string]int64{}
		if p.NegativeTTL == 0 {
			p.NegativeTTL = config.DefaultUpstreamNegativeTTL
		}
	})
}

func cellKey(m release.Miss) string {
	return m.UpstreamID + "\x00" + m.DuckDBVersion + "\x00" + m.Platform + "\x00" + m.Name
}

// flightKey is a miss's key while it is queued or fetching: its cell's in its asking channel (spec
// 0053 phase 4b: a fetch places into the asking channel, so another channel's miss of the cell is
// its own, and finds the cell fetched, or waits for its lease).
func flightKey(m release.Miss) string { return cellKey(m) + "\x00" + m.ChannelID }

// Offer queues a miss unless it is not to be fetched again yet, already queued or fetching here, its
// tenant or caller has its share of the queue waiting, or the queue is full.
func (p *Puller) Offer(m release.Miss) {
	p.init()
	k, fk := cellKey(m), flightKey(m)
	p.mu.Lock()
	if p.remembered(k) || p.remembered(fk) || p.inflight[fk] {
		p.mu.Unlock()
		return
	}
	if p.queued[m.TenantID] >= p.Limits.TenantShare || p.callers[m.Principal] >= p.Limits.CallerShare {
		p.dropped(m)
		p.mu.Unlock()
		return
	}
	p.inflight[fk] = true
	p.queued[m.TenantID]++
	p.callers[m.Principal]++
	p.mu.Unlock()
	select {
	case p.queue <- m:
	default:
		p.mu.Lock()
		delete(p.inflight, fk)
		p.dequeued(m)
		p.dropped(m)
		p.mu.Unlock()
	}
}

// remembered reports whether a key is not to be fetched again yet (p.mu held): a cell's, for every
// channel, or a cell's in one channel (flightKey: a cell found unchanged there, spec 0053 phase 5b-6).
func (p *Puller) remembered(k string) bool {
	until, ok := p.negative[k]
	return ok && time.Now().Before(until)
}

// dropped counts a lazy ask's offer not fetched (p.mu held): its ask stays for the next run.
func (p *Puller) dropped(m release.Miss) {
	if m.Lazy {
		p.asks[AskDropped]++
	}
}

// dequeued counts a miss out of the queue (p.mu held).
func (p *Puller) dequeued(m release.Miss) {
	if p.queued[m.TenantID]--; p.queued[m.TenantID] <= 0 {
		delete(p.queued, m.TenantID)
	}
	if p.callers[m.Principal]--; p.callers[m.Principal] <= 0 {
		delete(p.callers, m.Principal)
	}
}

// askWindow is how long after its ask a cell never fetched is answered as coming (spec 0032), so a
// fetch that never comes (an offer dropped, a replica stopped) is not answered 503 for ever; a first
// request on the plain path after it opens the window again, and is offered again. A fetch that
// cannot start (the upstream's keys unreadable, kista's client refused) records the cell failed.
const askWindow = 2 * time.Minute

// Ask records a lazy mirror's ask for a missed cell (spec 0032) and tells whether its build is
// coming: a fetch holds the cell's lease, or the cell was never fetched and was asked for within
// askWindow (a request on the plain path, which is offered, opens it), or (spec 0053 phase 5b-6, the
// coordinator's reviews) on the plain path the cell's record holds a body (another tenant's ask or a
// run brought it) that the asking channel can still take by itself (store.TakesLanded: its rule or
// follow places it, and the build has no release there in any state, is not withdrawn, purged for
// good or blocked): the request's offer places it from the catalogue, so a first install is answered
// 503, never 404, while its build is coming or already landed. Every replica answers alike,
// from the database; the cell is read outside any write transaction, and the ask written only when
// it is new, due a renewal, or reopens the window.
func (p *Puller) Ask(ctx context.Context, plain bool, m release.Miss) (bool, error) {
	p.init()
	st, err := p.Service.Store.ReadAsk(ctx, m.UpstreamID, m.DuckDBVersion, m.Platform, m.Name,
		CellLease(m.UpstreamID, m.DuckDBVersion, m.Platform, m.Name))
	if err != nil {
		return false, err
	}
	now := p.Service.Store.Now()
	refresh := store.AskRefresh
	if plain && !st.Recorded && !st.Leased {
		refresh = askWindow
	}
	if st.AskedAt.IsZero() || now.Sub(st.AskedAt) >= refresh {
		wrote := false
		if err := p.Service.Store.InTx(ctx, "", func(tx *store.Tx) error {
			var err error
			wrote, err = tx.Ask(ctx, m.UpstreamID, m.DuckDBVersion, m.Platform, m.Name, refresh)
			return err
		}); err != nil {
			return false, err
		}
		if wrote {
			p.mu.Lock()
			p.asks[AskRecorded]++
			p.mu.Unlock()
		}
		st.AskedAt = now // ours, or another request's just now
	}
	if st.Leased || plain && !st.Recorded && now.Sub(st.AskedAt) < askWindow {
		return true, nil
	}
	if !plain || st.BodyHash == "" {
		return false, nil
	}
	return p.Service.Store.TakesLanded(ctx, m.TenantID, m.ChannelID, store.UpstreamSource(m.UpstreamID), m.Name, m.Platform, st.BodyHash)
}

// Answered503 counts a request answered 503 because its build is coming (metrics).
func (p *Puller) Answered503() {
	p.init()
	p.mu.Lock()
	p.asks[Ask503]++
	p.mu.Unlock()
}

// Asks are the lazy asks' outcomes so far on this replica (metrics, cumulative).
func (p *Puller) Asks(context.Context) (map[string]int64, error) {
	p.init()
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.asks), nil
}

// admit decides whether a tenant may start a fetch now: at most Limits.MaxPerTenant at once, and
// never every worker (at most upstreams.concurrency - 1, at least 1; spec 0032: a tenant's fetches
// waiting on a host do not hold the others back), and Limits.TenantPerMinute a minute (p.mu held).
func (p *Puller) admit(tenant string, now time.Time) bool {
	workers := p.Service.Config.Concurrency
	if workers <= 0 {
		workers = config.DefaultUpstreamConcurrency
	}
	if p.tenants[tenant] >= min(p.Limits.MaxPerTenant, max(1, workers-1)) {
		return false
	}
	recent := p.started[tenant][:0]
	for _, t := range p.started[tenant] {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	if len(recent) >= p.Limits.TenantPerMinute {
		p.started[tenant] = recent
		return false
	}
	p.started[tenant] = append(recent, now)
	p.tenants[tenant]++
	return true
}

// remember keeps a cell from being fetched again until a time; a full cache (Limits.NegativeMax)
// evicts the expired entries, then arbitrary ones down to nine tenths of it, never emptied unless it
// holds one cell (the new cell takes its room).
func (p *Puller) remember(k string, until time.Time) {
	if n := p.Limits.NegativeMax; len(p.negative) >= n {
		now := time.Now()
		for x, u := range p.negative {
			if !now.Before(u) {
				delete(p.negative, x)
			}
		}
		keep := min(n*9/10, n-1)
		for x := range p.negative {
			if len(p.negative) <= keep {
				break
			}
			delete(p.negative, x)
		}
	}
	p.negative[k] = until
}

// Run works the queue with upstreams.concurrency workers until ctx is done.
func (p *Puller) Run(ctx context.Context) {
	p.init()
	n := p.Service.Config.Concurrency
	if n <= 0 {
		n = config.DefaultUpstreamConcurrency
	}
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case m := <-p.queue:
					p.work(ctx, m)
				}
			}
		}()
	}
	wg.Wait()
}

// Drain works the queued misses now (tests).
func (p *Puller) Drain(ctx context.Context) {
	p.init()
	for {
		select {
		case m := <-p.queue:
			p.work(ctx, m)
		default:
			return
		}
	}
}

func (p *Puller) work(ctx context.Context, m release.Miss) {
	k, fk := cellKey(m), flightKey(m)
	defer func() {
		p.mu.Lock()
		delete(p.inflight, fk)
		p.mu.Unlock()
	}()
	p.mu.Lock()
	p.dequeued(m)
	if !p.admit(m.TenantID, time.Now()) {
		p.dropped(m)
		p.mu.Unlock()
		return // dropped: a later request retries (a lazy ask: the next run fetches it)
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if p.tenants[m.TenantID]--; p.tenants[m.TenantID] <= 0 {
			delete(p.tenants, m.TenantID)
		}
		p.mu.Unlock()
	}()
	outcome, err := p.fetch(ctx, m)
	if err != nil && !isRoomRefusal(err) && !errors.Is(err, egress.ErrHostNotAllowed) { // a refused host is logged where refused
		p.Log.Warn("upstream: a pull-through fetch failed", "upstream", m.UpstreamID, "name", m.Name, "error", err)
	}
	// a landed cell is placed and served from now on; any other outcome is not fetched again for a
	// while (an unchanged cell still missing, its channel's rule taking it by hand, say: fetching
	// again would change nothing)
	switch {
	case errors.Is(err, credential.ErrClient): // the operator's configuration: not asked again for a while
		p.mu.Lock()
		p.remember(k, time.Now().Add(failedTTL))
		p.mu.Unlock()
		return
	case isRoomRefusal(err): // spec 0038: failed, but refused again until room is made
		p.mu.Lock()
		p.remember(k, time.Now().Add(p.NegativeTTL))
		p.mu.Unlock()
		return
	}
	switch outcome {
	case store.CellLanded:
		if m.Lazy {
			p.mu.Lock()
			p.asks[AskFetched]++
			p.mu.Unlock()
		}
	case "":
	case store.CellFailed:
		p.mu.Lock()
		p.remember(k, time.Now().Add(failedTTL))
		p.mu.Unlock()
	case store.CellUnchanged:
		// the cell holds its body, placed in the asking channel: remembered for that channel only, so
		// another tenant's first request of it is offered and placed too (spec 0053 phase 5b-6, the
		// coordinator's review)
		p.mu.Lock()
		p.remember(fk, time.Now().Add(p.NegativeTTL))
		p.mu.Unlock()
	default:
		p.mu.Lock()
		p.remember(k, time.Now().Add(p.NegativeTTL))
		p.mu.Unlock()
	}
}

// fetch runs the intake for one missed cell under its lease and returns its outcome ("" when it was
// not fetched: another replica holds the cell, or the upstream or the asking channel no longer takes
// it). Spec 0053 phase 4b: the build lands in the catalogue as the upstream's, and the channels that
// take the upstream's name (the asking one among them) place it at once, so the caller's next request
// is served. Spec 0053 phase 5b-6 (the coordinator's reviews): a cell whose record holds a body is
// placed from the catalogue first, before any network I/O, so an unreachable upstream does not keep
// a tenant from a build the server holds; a lazy mirror's cell then fetches nothing (its run keeps it
// current, and no tenant's request costs a conditional GET), and no failure of a fetch that cannot
// start replaces the body its record holds.
func (p *Puller) fetch(ctx context.Context, m release.Miss) (string, error) {
	s := p.Service
	var u store.Upstream
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		u, err = tx.GetUpstreamByID(ctx, m.UpstreamID)
		return err
	}); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	e, ok := u.Entry(m.Name)
	listed := ok
	if _, any := u.Entry("*"); !ok && any && release.AnyTakes(pkgtype.DuckDBExtension, m.Name) { // an upstream's names are DuckDB's
		e, ok = store.UpstreamEntry{Name: m.Name}, true
	}
	lazy := u.Mode == store.ModeMirror && u.FetchMode == store.FetchLazy
	if u.Mode != store.ModePullThrough && !lazy || u.State != store.UpstreamActive || !ok || !slices.Contains(u.Platforms, m.Platform) {
		return "", nil
	}
	// spec 0053 phase 4b: the asking channel still takes the name from the upstream (its rule of the
	// name names it, or it has none and the channel follows the upstream: the snapshot's choice, made
	// again, "*" taking no name another upstream the channel follows lists by now)
	if takes, err := p.channelTakes(ctx, m, listed); err != nil || !takes {
		return "", err
	}
	var prev store.UpstreamCell
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		prev, err = tx.GetCell(ctx, u.ID, m.DuckDBVersion, m.Platform, m.Name)
		if errors.Is(err, store.ErrNotFound) {
			err = nil
		}
		return err
	}); err != nil {
		return "", err
	}
	if holds(prev) { // the catalogue's build first
		p.place(ctx, u, m)
		if lazy {
			return store.CellUnchanged, nil
		}
	}
	// failed keeps a lazy cell's body, as a run's failure does (fail): only a cell holding none is
	// recorded failed by a fetch that cannot start
	putFailed := func(detail string) {
		if lazy && !holds(prev) {
			p.putFailed(ctx, u, m, detail)
		}
	}
	versions, err := s.Store.MatrixVersions(ctx, u) // the matrix: the server's DuckDB versions, or the upstream's own list
	if err != nil {
		return "", err
	}
	if !slices.Contains(versions, m.DuckDBVersion) {
		putFailed("the DuckDB version is not in the upstream's matrix") // a first request is answered 404 now, not 503 while nothing comes (spec 0032)
		return store.CellFailed, nil
	}
	// one fetch of a cell at a time across replicas
	lctx, done, held, err := s.holdCell(ctx, p.Holder, u.ID, cell{m.DuckDBVersion, m.Platform, m.Name})
	if err != nil || !held {
		return "", err
	}
	defer done()
	ctx = lctx
	// spec 0044: a host off egress.hosts is a fetch that cannot start (a pull-through miss records
	// nothing; either is not tried again for a while)
	if err := egress.CheckHost(s.Hosts, s.prefix(u), s.Log, "upstream", u.Name); err != nil {
		putFailed(err.Error())
		return store.CellFailed, err
	}
	keys, err := p.upstreamKeys(ctx, u)
	if err != nil {
		putFailed("upstream: the repository's keys cannot be read") // spec 0032: a first request is answered 404 now, not 503 while nothing comes
		return store.CellFailed, err
	}
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error { // read again under the cell's lease
		var err error
		prev, err = tx.GetCell(ctx, u.ID, m.DuckDBVersion, m.Platform, m.Name)
		if errors.Is(err, store.ErrNotFound) {
			err = nil
		}
		return err
	}); err != nil {
		return "", err
	}
	base := s.prefix(u)
	pu, _ := url.Parse(base)
	actor := runActor(u)
	gate := s.gates().host(pu.Host, s.Config.maxPerHost())
	if lazy { // spec 0032: first requests have a gate of their own per host and asking tenant (spec 0053 phase 5b-6), so a run does not hold them back
		gate = s.gates().host("ask "+m.TenantID+" "+pu.Host, s.Config.lazyPerHost())
	}
	room, err := s.newBodyRoom(ctx, u) // spec 0038: checked before the download
	if err != nil {
		putFailed("the catalogue's use could not be read") // a fetch that cannot start, as above
		return store.CellFailed, err
	}
	var refusedVersion string
	rec := s.cell(ctx, actor, u, e, keys, base, gate, cell{m.DuckDBVersion, m.Platform, m.Name}, prev, false, triggerAsk, room, nil, &refusedVersion)
	if ctx.Err() != nil {
		return "", nil // stopping, or the lease was lost: nothing is recorded
	}
	if rec.Outcome == atLimit { // spec 0038: no room for a cell holding no body: not requested
		if prev.Outcome == "" { // a first request is answered 404 now, not 503 while nothing comes (spec 0032)
			putFailed(room.noRoom().Error())
		}
		return store.CellFailed, room.noRoom()
	}
	if rec.Outcome == "" { // the identity provider refuses kista's own client: logged, nothing recorded
		// but a lazy mirror's cell is failed (spec 0032), as above; a credential row says its own
		// words, with the outcome (spec 0049)
		putFailed(cmp.Or(rec.Detail, "upstream.auth: kista's client is refused"))
		return "", refused(rec.Detail)
	}
	if rec.FetchedAt.Equal(prev.FetchedAt) && prev.Outcome != "" {
		// a 304: the cell keeps its record, and the catalogue the build, which the asking channel may
		// not have taken yet (it took the upstream since, say)
		p.place(ctx, u, m)
		return store.CellUnchanged, nil
	}
	if taken[rec.Outcome] {
		defer p.place(ctx, u, m) // after the cell's record: a request the placement answers finds the cell recorded
	}
	// a "*" upstream records taken cells only: names probed by callers do not pile up
	if listed || taken[rec.Outcome] {
		wctx := context.WithoutCancel(ctx)
		if _, err := s.recordCell(wctx, rec, prev, refusedVersion, func(tx *store.Tx) error {
			// a cell turning into a refusal is an event (spec 0010), as in a run, the server's
			if refusal[rec.Outcome] && rec.Outcome != prev.Outcome {
				return tx.Event(wctx, "", actor.String(), "upstream.rejected", "upstream:"+u.Name,
					map[string]any{"upstream": u.Name, "duckdb_version": m.DuckDBVersion, "platform": m.Platform, "name": m.Name,
						"outcome": rec.Outcome})
			}
			return nil
		}); err != nil {
			return rec.Outcome, err
		}
	}
	// spec 0038: this cell refused by a limit (the room is the fetch's own): asked again within
	// NegativeTTL it would be refused again; any other failure is retried sooner
	if refused := room.refusal(); refused != nil && rec.Outcome == store.CellFailed {
		return rec.Outcome, refused
	}
	return rec.Outcome, nil
}

// channelTakes reports whether a miss's channel still takes its name from its upstream (spec 0053
// phase 4b), by the rule its snapshot decided by (release.Snapshot.PullThroughFor): its rule of the
// name names the upstream; or it has no rule of the name (or a removed source's: spec 0053 phase 4d,
// the owner's), and the upstream is the first
// it follows that lists the name for the cell (its platform, and a DuckDB version of its matrix), or,
// when none it follows lists the name, the upstream takes it by "*" (listed: it lists it).
func (p *Puller) channelTakes(ctx context.Context, m release.Miss, listed bool) (bool, error) {
	takes := false
	err := p.Service.Store.InTx(ctx, "", func(tx *store.Tx) error {
		src := store.UpstreamSource(m.UpstreamID)
		r, ruled, err := tx.ChannelSourceOf(ctx, m.ChannelID, m.Name)
		if err != nil {
			return err
		}
		if ruled && r.Source != src { // spec 0053 phase 4d (the owner's): a removed source's rule counts as none
			if ruled, err = tx.LiveSource(ctx, r.Source); err != nil {
				return err
			}
		}
		if ruled {
			takes = r.Source == src
			return nil
		}
		fs, err := tx.FollowsTx(ctx, m.ChannelID)
		if err != nil {
			return err
		}
		follows, anyLists := false, listed
		for _, f := range fs {
			id, ok := strings.CutPrefix(f.Source, store.SourceUpstreamPrefix)
			if !ok {
				continue
			}
			follows = follows || id == m.UpstreamID
			o, err := tx.GetUpstreamByID(ctx, id)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			_, lists := o.Entry(m.Name)
			anyLists = anyLists || lists
			if !lists || !slices.Contains(o.Platforms, m.Platform) {
				continue
			}
			versions, err := tx.MatrixVersions(ctx, o)
			if err != nil {
				return err
			}
			if slices.Contains(versions, m.DuckDBVersion) {
				takes = id == m.UpstreamID // the first that lists it for the cell decides
				return nil
			}
		}
		takes = follows && !anyLists // none the channel follows lists it: the upstream's "*"
		return nil
	})
	return takes, err
}

// place places what a miss's fetch brought into the asking channel (spec 0053 phase 4b; phase 5b-6,
// P22: and the passthrough channels that follow the upstream; the other channels that take it, of
// any tenant, are the placement pass's), while the fetch holds the cell's lease, so a request
// answered 503 meanwhile is served by its retry; a failure is logged (the pass tries again).
func (p *Puller) place(ctx context.Context, u store.Upstream, m release.Miss) {
	if err := p.Service.Releases.PlaceArrivals(ctx, store.UpstreamSource(u.ID), []string{m.Name}, m.ChannelID); err != nil {
		p.Log.Warn("upstream: placing what a fetch brought", "upstream", u.Name, "name", m.Name, "error", err)
	}
}

// putFailed records a lazy mirror's cell failed when its fetch cannot start (spec 0032): the cell
// was asked for and answered 503; the next run, or an ask after a minute, tries again.
func (p *Puller) putFailed(ctx context.Context, u store.Upstream, m release.Miss, detail string) {
	wctx := context.WithoutCancel(ctx)
	if err := p.Service.Store.InTxLocks(wctx, nil, func(tx *store.Tx) error {
		return tx.PutCell(wctx, store.UpstreamCell{UpstreamID: u.ID, DuckDBVersion: m.DuckDBVersion, Platform: m.Platform, Name: m.Name,
			Outcome: store.CellFailed, Detail: detail, FetchedAt: time.Now().UTC()})
	}); err != nil {
		p.Log.Warn("upstream: recording a failed cell", "upstream", u.ID, "name", m.Name, "error", err)
	}
}

// CellLease is the name of a cell's lease (spec 0009 phase 2, 0032).
func CellLease(upstreamID, duckdbVersion, platform, name string) string {
	return "kista/upstream/" + upstreamID + "/" + duckdbVersion + "/" + platform + "/" + name
}

// holdCell takes a cell's lease, so one fetch of a cell runs at a time across replicas (a
// pull-through or lazy fetch, and a lazy upstream's run), and renews it while the fetch runs: the
// context it answers ends when the lease is lost. done ends the context and deletes the lease.
func (s *Service) holdCell(ctx context.Context, holder, upstreamID string, c cell) (context.Context, func(), bool, error) {
	lease := CellLease(upstreamID, c.version, c.platform, c.name)
	held, err := s.Store.AcquireLease(ctx, lease, holder, cellLeaseTTL)
	if err != nil || !held {
		return ctx, func() {}, false, err
	}
	lctx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(cellLeaseTTL / 4)
		defer t.Stop()
		for {
			select {
			case <-lctx.Done():
				return
			case <-t.C:
				if ok, err := s.Store.AcquireLease(lctx, lease, holder, cellLeaseTTL); err != nil || !ok {
					cancel()
					return
				}
			}
		}
	}()
	return lctx, func() {
		cancel()
		_ = s.Store.DeleteLease(context.WithoutCancel(ctx), lease, holder)
	}, true, nil
}

// upstreamKeys caches an upstream's verification keys for a few minutes (a repository's
// .well-known file is read at most that often).
func (p *Puller) upstreamKeys(ctx context.Context, u store.Upstream) ([]*rsa.PublicKey, error) {
	p.mu.Lock()
	c, ok := p.keys[u.ID]
	p.mu.Unlock()
	switch {
	case ok && c.err != nil && time.Since(c.at) < keysFailedTTL:
		return nil, c.err // a failing .well-known is not read on every miss
	case ok && c.err == nil && time.Since(c.at) < keysTTL:
		return filterKeys(c.keys, u), nil
	}
	keys, err := p.Service.keys(ctx, u)
	if err != nil {
		p.mu.Lock()
		p.keys[u.ID] = cachedKeys{err: err, at: time.Now()}
		p.mu.Unlock()
		return nil, err
	}
	p.mu.Lock()
	p.keys[u.ID] = cachedKeys{keys: keys, at: time.Now()}
	p.mu.Unlock()
	return filterKeys(keys, u), nil
}

// filterKeys keeps a repository's keys that are pinned now.
func filterKeys(keys []*rsa.PublicKey, u store.Upstream) []*rsa.PublicKey {
	if u.Kind != store.UpstreamRepo {
		return keys
	}
	var out []*rsa.PublicKey
	for _, k := range keys {
		if slices.Contains(u.Keys, extfile.Fingerprint(k)) {
			out = append(out, k)
		}
	}
	return out
}

// Queued is how many misses wait on this replica (metrics).
func (p *Puller) Queued() int64 {
	p.init()
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, q := range p.queued {
		n += q
	}
	return int64(n)
}
