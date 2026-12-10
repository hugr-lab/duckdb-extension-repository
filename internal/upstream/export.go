package upstream

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bundle"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/layout"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// ExportOptions are a bundle export's (spec 0014).
type ExportOptions struct {
	Plan []byte             // the site's plan, as written
	Key  ed25519.PrivateKey // the bundle key; nil: an unsigned bundle, for kista bundle sign
	// Private names the plan's repository sources whose private releases may leave.
	Private []string
	Sync    bool   // run the matching mirror-mode upstreams first, and wait for them
	Holder  string // the runs' leases' holder, with Sync
	// Licenses agrees to carry the licences the plan asks for (spec 0021); without it none go.
	Licenses bool
	// PublicURL is serve.public_url and Version the exporter's version: both go to the manifest, for
	// the record.
	PublicURL, Version string
	// Layout reads a plan's repository source as this server's own channel (spec 0053 phase 5b-6: the
	// plan's prefix names it; spec 0051: in either form on a single-tenant server); its zero value
	// is the layout of PublicURL.
	Layout layout.Server
}

// ExportSource is one plan source's part of an export.
type ExportSource struct {
	Kind     string         `json:"kind"`
	Prefix   string         `json:"prefix,omitempty"`
	From     string         `json:"from,omitempty"` // the upstreams or the own channel the files came from
	Counts   map[string]int `json:"counts"`
	Bytes    int64          `json:"bytes"`              // its files' gzip entries
	Keys     []string       `json:"keys,omitempty"`     // the fingerprints its .well-known file lists
	Problems []CellNote     `json:"problems,omitempty"` // the first 20 cells not exported
	Error    string         `json:"error,omitempty"`    // it failed as a whole: it is not in the bundle
	// Licenses are the licences it carries (spec 0021); LicensesLeftOut those over the bound.
	Licenses        []ExportLicense `json:"licenses,omitempty"`
	LicensesLeftOut int             `json:"licenses_left_out,omitempty"`
}

// ExportLicense is a licence a bundle carries, as the exporter is shown it.
type ExportLicense struct {
	Name      string    `json:"name"`
	HolderID  string    `json:"holder_id"`
	Holder    string    `json:"holder,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ExportResult is an export's summary.
type ExportResult struct {
	ID             string         `json:"id"`
	CreatedAt      time.Time      `json:"created_at"`
	PlanSHA256     string         `json:"plan_sha256"`
	ManifestSHA256 string         `json:"manifest_sha256"`
	BundleKey      string         `json:"bundle_key,omitempty"` // none: unsigned
	SHA256         string         `json:"sha256"`               // the bundle's, as the import computes it
	Files          int            `json:"files"`
	Bytes          int64          `json:"bytes"`
	Sources        []ExportSource `json:"sources"`
	// LicenseNote says why no licences were carried although the plan or the exporter asked.
	LicenseNote string `json:"license_note,omitempty"`
}

// Failed reports whether a source failed as a whole.
func (r ExportResult) Failed() bool {
	return slices.ContainsFunc(r.Sources, func(s ExportSource) bool { return s.Error != "" })
}

// Export errors.
var (
	// ErrExportKey is a bundle key the plan does not list: the export stops before reading anything.
	ErrExportKey = errors.New("upstream: the bundle key is not among the plan's bundle keys")
	// ErrExportPrivate is a -private prefix that names no repository source of the plan.
	ErrExportPrivate = errors.New("upstream: -private names no repository source of the plan")
)

// The export's reasons for cells it does not export.
const (
	whyWithdrawn   = "withdrawn on the exporting kista" // a channel's release yanked or deprecated
	whyTakenBack   = "taken back on the exporting kista"
	whyPullThrough = "never fetched by pull-through"
	whyMatrix      = "outside the exporting matrix"
	whyPrivate     = "private on the exporting kista"
	whyNoOrigin    = "no original signature on the exporting kista"
	whyNoBody      = "the body is not available on the exporting kista"
	whyVersions    = "no release of the plan's versions on the exporting kista"
)

// takenBack is a taken-back build's detail (spec 0053 phase 5b-1: the reason goes with the mark
// wherever it is shown, never who took it back).
func takenBack(reason string) string {
	if reason == "" {
		return whyTakenBack
	}
	return whyTakenBack + ": " + reason
}

// xsource is a plan source being exported.
type xsource struct {
	plan    *bundle.PlanSource
	out     ExportSource
	ups     []*xupstream // matching upstreams, by name
	ch      *xchannel    // or an own channel
	keys    []*rsa.PublicKey
	wk      []byte
	private bool
	cells   []bundle.Cell
	files   map[int]*xfile         // by index into cells: fetched cells' files
	filters map[[3]string][]string // the plan cells' versions
}

// entries are the entries whose licences of a name the source carries (spec 0035: a licence is of
// the name's catalogue entry): its mirrors', in their order, or the one its own channel serves the
// name from.
func (src *xsource) entries(name string) []string {
	if src.ch != nil {
		if s, ok := src.ch.snap.Selected[name]; ok {
			return []string{s}
		}
		return nil
	}
	out := make([]string, 0, len(src.ups))
	for _, u := range src.ups {
		out = append(out, store.UpstreamSource(u.u.ID))
	}
	return out
}

type xupstream struct {
	u      store.Upstream
	cells  map[[3]string]store.UpstreamCell
	matrix []string // its DuckDB versions (MatrixVersions)
}

type xchannel struct {
	ch   store.Channel
	snap *release.Snapshot
	sign []store.Key // keys both pinned and listed, the serving key first
}

// xfile is a file the bundle carries: a stored body and the signature that follows it.
type xfile struct {
	rec     store.Blob
	sig     []byte
	path    string
	sha     string
	size    int64 // the gzip entry
	inflate int64 // body ‖ signature
	md      extfile.Metadata
	err     error // the stored body could not be read
	hashed  bool
}

// Export writes a bundle answering a site's plan to w (spec 0014, Exporting a bundle; spec 0053 phase
// 5b-6, P26: the server's, no tenant named): for each plan source, the files the server's upstreams
// of the source, or the channel its prefix names on this server (<public_url>/<tenant>/<channel>),
// hold for its cells, each with the
// signature its source made, checked with the plan's pins as the import will check them. Nothing
// is re-signed: the bundle key signs only the manifest. The error is a refusal or a failure
// before the bundle was complete; a source that fails as a whole is reported in the result and
// left out. Exporting is a server administrator's act.
func (s *Service) Export(ctx context.Context, a authz.Actor, w io.Writer, o ExportOptions) (ExportResult, error) {
	var res ExportResult
	if err := s.server(ctx, a); err != nil {
		return res, err
	}
	var plan bundle.Plan
	if err := bundle.Decode(o.Plan, &plan); err != nil {
		return res, err
	}
	if err := plan.Validate(); err != nil {
		return res, err
	}
	sum := sha256.Sum256(o.Plan)
	res.PlanSHA256 = hex.EncodeToString(sum[:])
	if o.Key != nil {
		res.BundleKey = bundle.Fingerprint(o.Key.Public().(ed25519.PublicKey))
		if !slices.Contains(plan.BundleKeys, res.BundleKey) {
			return res, fmt.Errorf("%w: %s", ErrExportKey, res.BundleKey)
		}
	}
	private := map[string]bool{}
	for _, p := range o.Private {
		p = strings.TrimSuffix(p, "/")
		if !slices.ContainsFunc(plan.Sources, func(ps bundle.PlanSource) bool {
			return ps.Kind == store.UpstreamRepo && ps.Prefix == p && !bundle.UnknownType(ps.PackageType)
		}) {
			return res, fmt.Errorf("%w: %s", ErrExportPrivate, p)
		}
		private[p] = true
	}
	if s.Blob == nil {
		return res, errors.New("upstream: the export needs a blob service")
	}
	var ups []store.Upstream
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		ups, err = tx.ListUpstreams(ctx)
		return err
	}); err != nil {
		return res, err
	}
	if o.Sync {
		if err := s.exportSync(ctx, a, ups, &plan, o.Holder); err != nil {
			return res, err
		}
	}
	now := s.Store.Now().UTC()
	snaps := &release.Snapshots{Store: s.Store}
	x := &exporter{s: s, now: now, snaps: snaps, ups: map[string]*xupstream{}, files: map[string]*xfile{}}
	own := o.Layout
	if own.Base() == "" {
		own = layout.New(o.PublicURL)
	}
	var srcs []*xsource
	for i := range plan.Sources {
		ps := &plan.Sources[i]
		src := &xsource{plan: ps, private: private[ps.Prefix], files: map[int]*xfile{},
			out: ExportSource{Kind: ps.Kind, Prefix: ps.Prefix, Counts: map[string]int{}}}
		srcs = append(srcs, src)
		if bundle.UnknownType(ps.PackageType) {
			// spec 0046: a source of a type this kista does not know is left out by itself
			src.out.Kind, src.out.Prefix = bundle.Text(ps.Kind, 64), bundle.Text(ps.Prefix, 256)
			src.out.Error = "package type " + bundle.Text(ps.PackageType, 64) + " is not known here: upgrade the exporting kista"
			continue
		}
		if err := x.source(ctx, src, ups, own); err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			src.out.Error = err.Error()
			continue
		}
		if err := x.cells(ctx, src); err != nil {
			return res, err
		}
	}

	// the manifest: every fetched file read once to hash and check it
	m := bundle.Manifest{Format: bundle.ManifestFormat, ID: store.NewID(), CreatedAt: now,
		Exporter: bundle.Exporter{Version: bundle.Text(o.Version, bundle.MaxExporter), PublicURL: bundle.Text(o.PublicURL, bundle.MaxExporter)},
		Plan: bundle.PlanRef{Tenant: plan.Tenant, CreatedAt: plan.CreatedAt, SHA256: res.PlanSHA256, Licenses: plan.Licenses,
			LicenseHolder: plan.LicenseHolder}}
	held, err := s.exportable(ctx, &plan, o, &res)
	if err != nil {
		return res, err
	}
	carried := 0
	wellKnown := map[string][]byte{}
	byPath := map[string]*xfile{}
	for _, src := range srcs {
		if src.out.Error != "" {
			continue
		}
		bs := bundle.Source{Kind: src.plan.Kind, Prefix: src.plan.Prefix, Cells: []bundle.Cell{}}
		counted := map[string]bool{}
		if src.wk != nil {
			p := fmt.Sprintf("sources/%d/well-known.json", len(wellKnown)+1)
			ws := sha256.Sum256(src.wk)
			bs.WellKnown = &bundle.FileRef{Path: p, SHA256: hex.EncodeToString(ws[:]), Size: int64(len(src.wk))}
			wellKnown[p] = src.wk
		}
		for i, c := range src.cells {
			if f := src.files[i]; f != nil {
				if err := x.hash(ctx, f); err != nil {
					return res, err
				}
				c = x.check(src, c, f)
				if c.Outcome == bundle.Fetched {
					byPath[f.path] = f
					if !counted[f.path] { // each file once per source, as the bundle holds it
						counted[f.path] = true
						src.out.Bytes += f.size
					}
				}
			}
			src.out.Counts[c.Outcome]++
			if (c.Outcome == bundle.Missing || c.Outcome == bundle.Rejected) && len(src.out.Problems) < maxProblems {
				src.out.Problems = append(src.out.Problems, CellNote{DuckDBVersion: c.DuckDBVersion, Platform: c.Platform, Name: c.Name,
					Outcome: c.Outcome, Detail: c.Detail})
			}
			bs.Cells = append(bs.Cells, c)
		}
		if held != nil && bs.Kind == store.UpstreamRepo {
			// spec 0053 phase 5b-6: a channel's source carries what its tenant serves, an upstream's the
			// server rows
			tenantID := ""
			if src.ch != nil {
				tenantID = src.ch.ch.TenantID
			}
			ls, err := held(tenantID)
			if err != nil {
				return res, err
			}
			bs.Licenses, src.out.Licenses, src.out.LicensesLeftOut = carry(bs.Cells, ls, src.entries)
			carried += len(bs.Licenses)
		}
		// spec 0053 phase 5b-1 (the owner's): a bundle carries no revocations (the manifest's member
		// stays for the format until phase 6c), whatever the plan accepts
		m.Sources = append(m.Sources, bs)
	}
	if m.Sources == nil {
		m.Sources = []bundle.Source{}
	}
	bundle.Canonical(m.Sources)
	if err := m.Validate(time.Time{}); err != nil {
		return res, fmt.Errorf("upstream: the export made an invalid manifest: %w", err)
	}
	md, err := json.Marshal(m)
	if err != nil {
		return res, err
	}
	ms := sha256.Sum256(md)
	res.ID, res.CreatedAt, res.ManifestSHA256 = m.ID, m.CreatedAt, hex.EncodeToString(ms[:])

	// the bundle: the head, the sources' .well-known files, then the files in canonical order,
	// straight from the stored streams
	bw := bundle.NewWriter(w)
	if err := bundle.WriteHead(bw, md, o.Key); err != nil {
		return res, err
	}
	for _, src := range m.Sources {
		if src.WellKnown != nil {
			data := wellKnown[src.WellKnown.Path]
			if err := bw.Entry(src.WellKnown.Path, int64(len(data)), strings.NewReader(string(data))); err != nil {
				return res, err
			}
		}
	}
	for _, p := range m.FileOrder() {
		f := byPath[p]
		gz, err := s.Blob.OpenGzip(ctx, f.rec, f.sig)
		if err != nil {
			return res, fmt.Errorf("upstream: %s: %w", p, err)
		}
		r := gz.NewReader(ctx)
		err = bw.Entry(p, gz.Size, r)
		_ = r.Close()
		if err != nil {
			return res, fmt.Errorf("upstream: %s: %w", p, err)
		}
		res.Files++
		res.Bytes += gz.Size
	}
	if err := bw.Close(); err != nil {
		return res, err
	}
	res.SHA256 = bw.SHA256()
	for _, src := range srcs {
		res.Sources = append(res.Sources, src.out)
	}
	counts := map[string]int{}
	for _, src := range res.Sources {
		for k, n := range src.Counts {
			counts[k] += n
		}
		if src.Error != "" {
			counts["failed_sources"]++
		}
	}
	if carried > 0 {
		counts["licenses"] = carried
	} else if held != nil {
		res.LicenseNote = "no licence in force for the bundle's names"
		if plan.LicenseHolder != "" {
			res.LicenseNote += fmt.Sprintf(" of holder %q", plan.LicenseHolder)
		}
	}
	err = s.Store.InTxLocks(ctx, nil, func(tx *store.Tx) error {
		return tx.Event(ctx, "", a.String(), "bundle.export", "manifest:"+res.ID, map[string]any{"plan": res.PlanSHA256,
			"manifest": res.ID, "manifest_sha256": res.ManifestSHA256, "bundle_key": res.BundleKey, "counts": counts})
	})
	return res, err
}

// exportable is the licences an export may carry (spec 0021), by the tenant a source's channel is
// of ("": an upstream's source, the server rows; spec 0053 phase 5b-6: licences.Exportable), each
// read once: only when the plan asks and the exporter agrees, and licensing is on here; nil carries
// none, and the result says why.
func (s *Service) exportable(ctx context.Context, plan *bundle.Plan, o ExportOptions, res *ExportResult) (func(tenantID string) ([]store.License, error), error) {
	switch {
	case plan.Licenses && !o.Licenses:
		res.LicenseNote = "the plan asks for licences: none carried (export -licenses carries them)"
		return nil, nil
	case !plan.Licenses && o.Licenses:
		res.LicenseNote = "the plan asks for no licences: none carried"
		return nil, nil
	case !plan.Licenses:
		return nil, nil
	case s.Licenses == nil || !s.Licenses.Enabled:
		res.LicenseNote = "licensing is off here: none carried"
		return nil, nil
	}
	read := map[string][]store.License{}
	return func(tenantID string) ([]store.License, error) {
		if held, ok := read[tenantID]; ok {
			return held, nil
		}
		held, err := s.Licenses.Exportable(ctx, tenantID, pkgtype.DuckDBExtension, plan.LicenseHolder) // a bundle's sources are DuckDB's
		if errors.Is(err, licenses.ErrOff) {
			held, err = nil, nil
		}
		if held == nil {
			held = []store.License{}
		}
		read[tenantID] = held
		return held, err
	}, nil
}

// carry picks a source's licences: those of names whose files it carries or the site holds, by
// name, at most bundle.MaxLicenses; left are the ones over.
func carry(cells []bundle.Cell, held []store.License, entries func(name string) []string) (out []bundle.License, shown []ExportLicense, left int) {
	names := map[string]bool{}
	for _, c := range cells {
		if c.Outcome == bundle.Fetched || c.Outcome == bundle.Unchanged {
			names[c.Name] = true
		}
	}
	// spec 0035: a name's licence of the entry the files come from, the first of them that holds one
	// (a name once); the choice made the same every time (spec 0053 phase 5b-3: held is one licence an
	// entry, the one the tenant serves; a tie still breaks by level, the tenant's own first, then by
	// the licence's id)
	rank := func(l store.License) int { return slices.Index(entries(l.Name), l.Entry) }
	ls := slices.Clone(held)
	slices.SortStableFunc(ls, func(a, b store.License) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(rank(a), rank(b)), strings.Compare(b.TenantID, a.TenantID),
			strings.Compare(a.LicenseID, b.LicenseID))
	})
	for i, l := range ls {
		if !names[l.Name] || rank(l) < 0 || i > 0 && ls[i-1].Name == l.Name && rank(ls[i-1]) >= 0 {
			continue
		}
		if len(out) == bundle.MaxLicenses {
			left++
			continue
		}
		out = append(out, bundle.License{Name: l.Name, Token: l.Token})
		shown = append(shown, ExportLicense{Name: l.Name, HolderID: l.HolderID, Holder: bundle.Text(l.Holder, 200),
			ExpiresAt: time.Unix(l.ExpiresAt, 0).UTC()})
	}
	return out, shown, left
}

// ownPrefix reports the tenant and the channel a repository source's prefix names on this server, by
// the layout's exact parser (spec 0051): the server's own address, a tenant, one channel's name and
// nothing after it. A source of another kind carries no prefix (a plan's validation), so the caller's
// check of the kind is a second guard, not the one that decides.
func ownPrefix(own layout.Server, prefix string) (tenant, channel string, ok bool) {
	return own.ParsePrefix(prefix)
}

type exporter struct {
	s     *Service
	now   time.Time
	snaps *release.Snapshots
	ups   map[string]*xupstream // by upstream id
	files map[string]*xfile     // by body hash and signature: each read once
}

// source finds where a plan source's files come from and its keys: the server's active mirror or
// pull-through upstreams of the source, or the signed channel its prefix names on this server (spec
// 0053 phase 5b-6, P26: <public_url>/<tenant>/<channel>). An error fails the source.
func (x *exporter) source(ctx context.Context, src *xsource, ups []store.Upstream, own layout.Server) error {
	ps := src.plan
	same := func(u store.Upstream) bool {
		return u.Kind == ps.Kind && (ps.Kind != store.UpstreamRepo || u.Prefix == ps.Prefix)
	}
	var names []string
	for _, u := range ups {
		if !same(u) {
			continue
		}
		if u.State != store.UpstreamActive || u.Mode != store.ModeMirror && u.Mode != store.ModePullThrough {
			continue
		}
		xu, err := x.upstream(ctx, u)
		if err != nil {
			return err
		}
		src.ups = append(src.ups, xu)
		names = append(names, u.Name)
	}
	slices.SortFunc(src.ups, func(a, b *xupstream) int { return strings.Compare(a.u.Name, b.u.Name) })
	slices.Sort(names)
	if len(src.ups) > 0 {
		src.out.From = "upstreams " + strings.Join(names, ",")
	} else if tenant, name, ok := ownPrefix(own, ps.Prefix); ok && ps.Kind == store.UpstreamRepo {
		sc, err := x.s.Store.GetServeChannel(ctx, tenant, name) // a deleting tenant's is none
		switch {
		case errors.Is(err, store.ErrNotFound) || err == nil && !pkgtype.Known(sc.Channel.PackageType):
			// spec 0034: a type this binary does not know is exported by none
		case err != nil:
			return err
		case sc.Channel.Kind == store.ChannelPassthrough:
			return errors.New("a passthrough channel has no key of its own and is never a source")
		default:
			snap, err := x.snaps.Get(ctx, sc.Channel)
			if err != nil {
				return err
			}
			src.ch = &xchannel{ch: sc.Channel, snap: snap}
			src.out.From = "channel " + tenant + "/" + name
		}
	}
	if len(src.ups) == 0 && src.ch == nil {
		return errors.New("not mirrored here")
	}
	switch {
	case ps.Kind != store.UpstreamRepo:
		src.keys = x.s.duckdbKeys(ps.Kind)
		return nil
	case src.ch != nil:
		wk, _, err := (&keys.Service{Store: x.s.Store}).WellKnownOf(ctx, src.ch.ch)
		if err != nil {
			return err
		}
		src.wk = wk
	default:
		// as a mirror's key check fetches it: public by design, through egress (and egress.hosts,
		// spec 0044)
		if err := egress.CheckHost(x.s.Hosts, ps.Prefix, x.s.Log, "source", ps.Prefix); err != nil {
			return fmt.Errorf("the .well-known file: %w", err)
		}
		wk, _, err := x.s.Fetch.Get(ctx, ps.Prefix+"/.well-known/duckdb-extension-repo.json")
		if err != nil {
			return fmt.Errorf("the .well-known file: %w", err)
		}
		if len(wk) > bundle.MaxWellKnown {
			return fmt.Errorf("the .well-known file is over %d bytes", bundle.MaxWellKnown)
		}
		src.wk = wk
	}
	var doc struct {
		Keys []string `json:"signature_keys"`
	}
	if err := json.Unmarshal(src.wk, &doc); err != nil {
		return fmt.Errorf("the .well-known file is not valid: %w", err)
	}
	for _, k := range doc.Keys {
		pub, err := extfile.ParsePublicKey(k)
		if err != nil {
			continue
		}
		fp := extfile.Fingerprint(pub)
		if !slices.Contains(src.out.Keys, fp) {
			src.out.Keys = append(src.out.Keys, fp)
		}
		if slices.Contains(ps.Keys, fp) {
			src.keys = append(src.keys, pub)
		}
	}
	src.keys = extfile.DedupKeys(src.keys)
	if len(src.keys) == 0 {
		return errors.New("the .well-known file lists none of the plan's keys")
	}
	if src.ch != nil {
		// a site that still pins a key the channel rotated away from receives files it can verify
		for _, k := range src.ch.snap.Keys {
			if (k.State == store.KeyActive || k.State == store.KeyTrusted) && slices.Contains(ps.Keys, k.Fingerprint) &&
				slices.Contains(src.out.Keys, k.Fingerprint) {
				src.ch.sign = append(src.ch.sign, k)
			}
		}
		slices.SortStableFunc(src.ch.sign, func(a, b store.Key) int {
			switch {
			case a.ID == src.ch.ch.ServingKeyID:
				return -1
			case b.ID == src.ch.ch.ServingKeyID:
				return 1
			}
			return 0
		})
	}
	return nil
}

// upstream reads an exporting upstream's cell records and matrix, once per export: an export from an
// upstream reads its builds in the catalogue, no channel involved (spec 0053 phase 4d; until phase
// 6c, when a bundle carries the index), and no tenant's blocks (phase 5b-6: the server's).
func (x *exporter) upstream(ctx context.Context, u store.Upstream) (*xupstream, error) {
	if xu := x.ups[u.ID]; xu != nil {
		return xu, nil
	}
	xu := &xupstream{u: u}
	if err := x.s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		if xu.cells, err = tx.Cells(ctx, u.ID); err != nil {
			return err
		}
		xu.matrix, err = tx.MatrixVersions(ctx, u)
		return err
	}); err != nil {
		return nil, err
	}
	x.ups[u.ID] = xu
	return xu, nil
}

// cells decides each plan cell's outcome on the exporting side.
func (x *exporter) cells(ctx context.Context, src *xsource) error {
	src.filters = map[[3]string][]string{}
	for _, pc := range src.plan.Cells {
		src.filters[[3]string{pc.DuckDBVersion, pc.Platform, pc.Name}] = pc.Versions
		var c bundle.Cell
		var f *xfile
		var err error
		if src.ch != nil {
			c, f, err = x.fromChannel(ctx, src, pc)
		} else {
			c, f, err = x.fromUpstreams(ctx, src, pc)
		}
		if err != nil {
			return err
		}
		c.DuckDBVersion, c.Platform, c.Name = pc.DuckDBVersion, pc.Platform, pc.Name
		c.Detail = bundle.Text(c.Detail, bundle.MaxDetail)
		if f != nil {
			src.files[len(src.cells)] = f
		}
		src.cells = append(src.cells, c)
	}
	return nil
}

// view is the releases a cell may take: the plan's versions, and private ones only with -private.
func view(pc bundle.PlanCell, private bool) (all, allowed release.Visible) {
	all = func(c *store.Candidate) bool {
		return len(pc.Versions) == 0 || slices.Contains(pc.Versions, c.PackageVersion)
	}
	return all, func(c *store.Candidate) bool { return all(c) && (private || c.Visibility == store.Public) }
}

// unservable explains a cell the channel serves nothing for in the view: a private release, a
// release of a taken-back build (with its reason; a private one without -private is private), a
// yanked or deprecated one, or none of the plan's versions; missing with no reason otherwise.
func unservable(snap *release.Snapshot, pc bundle.PlanCell, all release.Visible, private bool) (bundle.Cell, bool) {
	if snap.Flat(pc.DuckDBVersion, pc.Platform, pc.Name, all) != nil {
		return rejected(whyPrivate), true
	}
	for i := range snap.Withdrawn { // spec 0053 phase 5b-1
		c := &snap.Withdrawn[i]
		if c.Name == pc.Name && c.Platform == pc.Platform && all(c) && release.Serves(c, pc.DuckDBVersion, snap.CAPIs) {
			if !private && c.Visibility != store.Public {
				return rejected(whyPrivate), true
			}
			return rejected(takenBack(c.WithdrawnReason)), true
		}
	}
	for _, c := range snap.Group(pc.Name, pc.Platform) {
		if all(c) && release.Serves(c, pc.DuckDBVersion, snap.CAPIs) && (c.State == store.ReleaseYanked || c.State == store.ReleaseDeprecated) {
			return rejected(whyWithdrawn), true
		}
	}
	if len(pc.Versions) > 0 && snap.Flat(pc.DuckDBVersion, pc.Platform, pc.Name, release.Everything) != nil {
		return missing(whyVersions), true
	}
	return missing(""), false
}

func missing(why string) bundle.Cell  { return bundle.Cell{Outcome: bundle.Missing, Detail: why} }
func rejected(why string) bundle.Cell { return bundle.Cell{Outcome: bundle.Rejected, Detail: why} }

// fromUpstreams takes a cell from the first upstream whose build for it may leave; otherwise it
// reports the first upstream whose matrix holds the cell.
func (x *exporter) fromUpstreams(ctx context.Context, src *xsource, pc bundle.PlanCell) (bundle.Cell, *xfile, error) {
	var first *bundle.Cell
	for _, xu := range src.ups {
		c, f, err := x.fromUpstream(ctx, src, xu, pc)
		if err != nil || c.Outcome == bundle.Fetched || c.Outcome == bundle.Unchanged {
			return c, f, err
		}
		if first == nil && c.Detail != whyMatrix {
			first = &c
		}
	}
	if first != nil {
		return *first, nil, nil
	}
	return missing(whyMatrix), nil, nil
}

// fromUpstream takes a cell from the upstream's own build in the catalogue (spec 0053 phase 4d: no
// channel involved, until phase 6c): the build of the body its cell record holds, with the original
// signature, unless the build is taken back, private without
// -private, or not of the plan's versions.
func (x *exporter) fromUpstream(ctx context.Context, src *xsource, xu *xupstream, pc bundle.PlanCell) (bundle.Cell, *xfile, error) {
	u := xu.u
	_, listed := u.Entry(pc.Name) // listed, or discovered by a mirror's "*" (spec 0039)
	if !slices.Contains(u.Platforms, pc.Platform) || !listed && !slices.ContainsFunc(u.Entries, func(e store.UpstreamEntry) bool {
		return e.Name == "*" && u.Mode == store.ModePullThrough
	}) || !slices.Contains(xu.matrix, pc.DuckDBVersion) {
		return missing(whyMatrix), nil, nil
	}
	rec, ok := xu.cells[[3]string{pc.DuckDBVersion, pc.Platform, pc.Name}]
	var b store.Build
	found := false
	switch {
	case !ok && u.Mode == store.ModePullThrough:
		return missing(whyPullThrough), nil, nil
	case !ok:
		return missing(""), nil, nil
	case !src.private && u.Visibility != store.Public:
		// private first (post-PR review): a private upstream's cells leave only with -private, and
		// nothing else of what it fetched is told without it (its records' refusals neither)
		return rejected(whyPrivate), nil, nil
	case rec.Outcome == store.CellConflict:
		// another body of a version the catalogue holds: the cell exports the body the catalogue kept
		// for it, the upstream's build that serves the cell (post-PR review: as before phase 4d)
		var err error
		if b, found, err = x.kept(ctx, src, xu, pc); err != nil {
			return bundle.Cell{}, nil, err
		}
		if !found {
			return rejected(cmpOr(rec.Detail, rec.Outcome)), nil, nil
		}
	case refusal[rec.Outcome]:
		return rejected(cmpOr(rec.Detail, rec.Outcome)), nil, nil
	case !holds(rec) && rec.Outcome == store.CellFailed:
		return missing("the last fetch failed"), nil, nil // the fetch's own error stays on the exporting side
	case !holds(rec):
		return missing(rec.Detail), nil, nil
	default:
		var err error
		if b, found, err = x.s.Store.BuildOf(ctx, pkgtype.DuckDBExtension, store.UpstreamSource(u.ID), pc.Name, rec.BodyHash); err != nil {
			return bundle.Cell{}, nil, err
		}
	}
	switch {
	case !found:
		return missing(whyNoBody), nil, nil
	case !src.private && b.Visibility != store.Public: // a private build: nothing else of it is told either
		return rejected(whyPrivate), nil, nil
	case len(pc.Versions) > 0 && !slices.Contains(pc.Versions, b.PackageVersion):
		return missing(whyVersions), nil, nil
	case b.Withdrawn(): // spec 0053 phase 5b-1: with its take-back's reason
		reason, err := x.s.Store.TakenBackReason(ctx, b)
		if err != nil {
			return bundle.Cell{}, nil, err
		}
		return rejected(takenBack(reason)), nil, nil
	}
	var prov struct {
		Credential string `json:"credential"`
		FetchedAt  string `json:"fetched_at"`
	}
	_ = json.Unmarshal([]byte(b.Provenance), &prov)
	// authenticated: it came through a credential, or it is private here (-private let it leave)
	c := bundle.Cell{BodyHash: b.BodyHash,
		Authenticated: (prov.Credential != "" || b.Visibility == store.Private) && src.plan.Kind == store.UpstreamRepo}
	// fetched_at is when the source last confirmed this body for the cell: the cell record when it took
	// the body (unchanged runs keep it fresh), else when the build was fetched. A failed fetch keeps the
	// body the cell held (spec 0038) but confirmed nothing.
	if conditional[rec.Outcome] && rec.Outcome != store.CellConflict && !rec.FetchedAt.IsZero() { // a conflict's record is of the other body
		c.FetchedAt, c.ETag = rec.FetchedAt, bundle.Text(rec.ETag, bundle.MaxETag)
	} else if ft, err := time.Parse(time.RFC3339, prov.FetchedAt); err == nil {
		c.FetchedAt = ft
	} else {
		c.FetchedAt = b.CreatedAt
	}
	c.FetchedAt = x.clamp(c.FetchedAt)
	if pc.BodyHash == b.BodyHash { // the plan's ETag alone never decides
		c.Outcome = bundle.Unchanged
		return c, nil, nil
	}
	if len(b.OriginSignature) != extfile.SignatureSize {
		return rejected(whyNoOrigin), nil, nil
	}
	return x.file(ctx, c, b.BodyHash, b.OriginSignature)
}

// kept is the upstream's build the catalogue kept for a conflict cell (another body of a version it
// holds; the cell record names no version): among its builds of the cell's name and platform
// serving the cell's DuckDB version that may leave (not taken back, public unless
// -private, of the plan's versions), the newest landed.
func (x *exporter) kept(ctx context.Context, src *xsource, xu *xupstream, pc bundle.PlanCell) (store.Build, bool, error) {
	bs, err := x.s.Store.SourceBuilds(ctx, pkgtype.DuckDBExtension, store.UpstreamSource(xu.u.ID), pc.Name)
	if err != nil {
		return store.Build{}, false, err
	}
	capis, err := x.s.Store.DuckDBVersionCAPIs(ctx, pc.DuckDBVersion)
	if err != nil {
		return store.Build{}, false, err
	}
	var out store.Build
	found := false
	for _, b := range bs {
		c := store.Candidate{ABI: b.ABI, DuckDBVersion: b.DuckDBVersion, CAPI: b.CAPI}
		switch {
		case b.Platform != pc.Platform || !release.Serves(&c, pc.DuckDBVersion, map[string][]store.CAPI{pc.DuckDBVersion: capis}),
			b.Withdrawn(),
			!src.private && b.Visibility != store.Public,
			len(pc.Versions) > 0 && !slices.Contains(pc.Versions, b.PackageVersion):
			continue
		}
		if !found || b.CreatedAt.After(out.CreatedAt) {
			out, found = b, true
		}
	}
	return out, found, nil
}

// fromChannel takes a cell from an own signed channel: its servable release with a signature by a
// key the plan pins.
func (x *exporter) fromChannel(ctx context.Context, src *xsource, pc bundle.PlanCell) (bundle.Cell, *xfile, error) {
	snap := src.ch.snap
	if _, served := snap.CAPIs[pc.DuckDBVersion]; !served {
		return missing(whyMatrix), nil, nil
	}
	all, allowed := view(pc, src.private)
	best := snap.Flat(pc.DuckDBVersion, pc.Platform, pc.Name, allowed)
	if best == nil {
		c, _ := unservable(snap, pc, all, src.private)
		return c, nil, nil
	}
	c := bundle.Cell{BodyHash: best.BodyHash, FetchedAt: x.clamp(best.CreatedAt), Authenticated: best.Visibility == store.Private}
	if pc.BodyHash == best.BodyHash {
		c.Outcome = bundle.Unchanged
		return c, nil, nil
	}
	for _, k := range src.ch.sign {
		sig, err := x.s.Store.Signature(ctx, best.ID, k.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return bundle.Cell{}, nil, err
		}
		return x.file(ctx, c, best.BodyHash, sig)
	}
	return rejected("no signature by a key the plan pins"), nil, nil
}

// clamp keeps a time at or before the manifest's created_at, as validation requires.
func (x *exporter) clamp(t time.Time) time.Time {
	if t.After(x.now) {
		return x.now
	}
	return t.UTC()
}

// file names the stored body a fetched cell carries, shared by every cell with the same body and
// signature.
func (x *exporter) file(ctx context.Context, c bundle.Cell, bodyHash string, sig []byte) (bundle.Cell, *xfile, error) {
	k := bodyHash + "/" + hex.EncodeToString(sig)
	f := x.files[k]
	if f == nil {
		rec, err := x.s.Store.GetBlob(ctx, store.DefaultDomain, bodyHash)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return rejected(whyNoBody), nil, nil
		case err != nil:
			return bundle.Cell{}, nil, err
		case !rec.CorruptAt.IsZero():
			return rejected(whyNoBody), nil, nil
		}
		f = &xfile{rec: rec, sig: sig}
		x.files[k] = f
	}
	c.Outcome = bundle.Fetched
	return c, f, nil
}

// hash reads a file once, inflated from its verified stored stream: its SHA-256 and size, and the
// footer the checks need. A body that cannot be read is the cell's refusal, not the export's.
func (x *exporter) hash(ctx context.Context, f *xfile) error {
	if f.hashed {
		return nil
	}
	f.hashed = true
	plain, err := x.s.Blob.OpenPlain(ctx, f.rec, f.sig)
	if err != nil {
		f.err = err
		return nil
	}
	gz, err := x.s.Blob.OpenGzip(ctx, f.rec, f.sig)
	if err != nil {
		f.err = err
		return nil
	}
	r := plain.NewReader(ctx)
	defer func() { _ = r.Close() }()
	h := sha256.New()
	tail := &tailWriter{n: extfile.FooterSize}
	n, err := io.Copy(io.MultiWriter(h, tail), r)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || n != plain.Size || len(tail.b) < extfile.FooterSize {
		f.err = fmt.Errorf("reading the stored body: %v", err)
		return nil
	}
	var block [extfile.MetadataSize]byte
	copy(block[:], tail.b[:extfile.MetadataSize])
	if f.md, err = extfile.ParseMetadata(block); err != nil {
		f.err = err
		return nil
	}
	f.sha = hex.EncodeToString(h.Sum(nil))
	f.path, f.size, f.inflate = "files/"+f.sha+".gz", gz.Size, n
	return nil
}

// check runs the import's checks on a fetched cell's file with the plan's pins: the signature,
// the footer against the cell, the version filter. A failure leaves the file out.
func (x *exporter) check(src *xsource, c bundle.Cell, f *xfile) bundle.Cell {
	refuse := func(why string) bundle.Cell {
		r := rejected(bundle.Text(why, bundle.MaxDetail))
		r.DuckDBVersion, r.Platform, r.Name = c.DuckDBVersion, c.Platform, c.Name
		return r
	}
	if f.err != nil {
		return refuse(whyNoBody)
	}
	var hash extfile.BodyHash
	if b, err := hex.DecodeString(f.rec.BodyHash); err == nil && len(b) == len(hash) {
		copy(hash[:], b)
	}
	ef := &extfile.File{BodySize: f.rec.BodyLen, Metadata: f.md, Hash: hash, Signature: f.sig}
	c.File, c.SHA256, c.Size, c.InflatedSize = f.path, f.sha, f.size, f.inflate
	errs := bundle.CheckFile(ef, []bundle.Ref{{Source: &bundle.Source{Kind: src.plan.Kind, Prefix: src.plan.Prefix}, Cell: c}},
		bundle.CheckOptions{
			Keys: func(*bundle.Source) []*rsa.PublicKey { return src.keys },
			Versions: func(r bundle.Ref) []string {
				return src.filters[[3]string{r.Cell.DuckDBVersion, r.Cell.Platform, r.Cell.Name}]
			},
		})
	if len(errs) > 0 {
		return refuse(errs[0].Error())
	}
	return c
}

// tailWriter keeps the last n bytes written.
type tailWriter struct {
	n int
	b []byte
}

func (t *tailWriter) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.n {
		t.b = append(t.b[:0], t.b[len(t.b)-t.n:]...)
	}
	return len(p), nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// exportSync runs the server's active mirror-mode upstreams of the plan's sources on this process
// and waits for them; a run another replica holds is waited for, then requested again. A lazy
// upstream's run fetches the cells the plan asks of its source (spec 0032).
func (s *Service) exportSync(ctx context.Context, a authz.Actor, ups []store.Upstream, plan *bundle.Plan, holder string) error {
	for _, u := range ups {
		if u.Mode != store.ModeMirror || u.State != store.UpstreamActive {
			continue
		}
		var only map[[3]string]bool
		found := false
		for _, ps := range plan.Sources {
			if ps.Kind != u.Kind || u.Kind == store.UpstreamRepo && ps.Prefix != u.Prefix || bundle.UnknownType(ps.PackageType) {
				continue
			}
			found = true
			if u.FetchMode == store.FetchLazy {
				if only == nil {
					only = map[[3]string]bool{}
				}
				for _, pc := range ps.Cells {
					only[[3]string{pc.DuckDBVersion, pc.Platform, pc.Name}] = true
				}
			}
		}
		if !found {
			continue
		}
		if err := s.runNow(ctx, a, u, holder, only); err != nil {
			return fmt.Errorf("upstream %s: %w", u.Name, err)
		}
	}
	return nil
}

// syncPoll is how often runNow looks again while another replica runs the upstream.
var syncPoll = 2 * time.Second

// runNow requests a run of an upstream and runs it here under its lease; only, for a lazy upstream,
// is the cells it fetches besides those asked for and its eager entries. A request another replica
// takes first runs as a sync: the whole matrix.
func (s *Service) runNow(ctx context.Context, a authz.Actor, u store.Upstream, holder string, only map[[3]string]bool) error {
	if _, err := s.Sync(ctx, a, u.Name, false); err != nil {
		return err
	}
	lease := "kista/upstream/" + u.ID
	for {
		held, err := s.Store.AcquireLease(ctx, lease, holder, leaseTTL)
		if err != nil {
			return err
		}
		if held {
			renew := func(ctx context.Context) error { // renewed, never taken again, as a scheduled run's
				if ok, err := s.Store.RenewLease(ctx, lease, holder, leaseTTL); err != nil || !ok {
					return errors.New("upstream: the run's lease was lost")
				}
				return nil
			}
			res, err := s.runUpstream(ctx, u.ID, renew, only)
			_ = s.Store.ReleaseLease(context.WithoutCancel(ctx), lease, holder)
			switch {
			case errors.Is(err, ErrNotDue): // another replica took the request and finished it, or a pause
				if paused, err := s.paused(ctx, u.ID); err != nil || paused {
					return cmpErr(err, ErrPaused)
				}
				return nil
			case err != nil:
				return err
			case res.Error != "":
				return fmt.Errorf("the run stopped: %s", res.Error)
			case res.Counts[busy] > 0: // a plan's cell another fetch held is not current yet
				return fmt.Errorf("%d cells were being fetched meanwhile; export again", res.Counts[busy])
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(syncPoll):
		}
	}
}

func cmpErr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}
