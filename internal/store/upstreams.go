package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Upstream kinds, modes, states and cell outcomes (spec 0009).
const (
	UpstreamCore      = "duckdb-core"
	UpstreamCommunity = "duckdb-community"
	UpstreamRepo      = "repository"

	ModeMirror      = "mirror"
	ModePullThrough = "pull-through"
	ModeBundle      = "bundle" // filled only by bundle imports; never contacts its source (spec 0014)

	// a mirror's fetch mode (spec 0032): its whole matrix at every run, or only the cells asked for
	// and its eager entries
	FetchEager = "eager"
	FetchLazy  = "lazy"

	UpstreamActive = "active"
	UpstreamPaused = "paused"

	OriginUpstream = "upstream"

	// A cell's outcome is the catalogue's (spec 0053 phase 4b): CellLanded, a new build of the upstream
	// in the catalogue, which the channels taking it place by their rules; CellUnchanged, a body the
	// catalogue holds already.
	CellLanded    = "landed"
	CellUnchanged = "unchanged"
	CellConflict  = "conflict"
	CellMissing   = "missing"
	CellRejected  = "rejected"
	CellFailed    = "failed" // the fetch failed (network, size, rate): retried by the next run
	// CellTakenBack is a body the intake refused because its version or the body is taken back from
	// the source (spec 0053 phase 5b-1): recorded with its ETag, so the next run asks conditionally
	// and does not download it again while the source answers the same.
	CellTakenBack = "taken_back"
)

// Limits (spec 0009): ceilings the configuration sets (limits.ceilings, SetCeilings).
var (
	MaxUpstreams       = 100
	MaxUpstreamEntries = 1000
	MaxEntryVersions   = 100
	MaxUpstreamKeys    = 10
	MaxUpstreamCells   = 20000
)

// Upstream is a source the server mirrors from into the catalogue (spec 0053 phase 4b: channels take
// its builds by their rules and follows; phase 4d: it has no home channel; phase 5b-6: it is the
// server's, a server administrator's, and any tenant's channels take it).
type Upstream struct {
	ID, Name, Kind, Prefix  string
	Mode, Visibility, State string
	Version                 int64
	RequestedAt             time.Time // zero: no run requested
	RequestDryRun           bool
	NextRunAt, LastRunAt    time.Time
	LastRun                 string // JSON
	CreatedAt               time.Time
	CreatedBy               string
	Credential              string // a configured credential's name (spec 0009 phase 3), or tenant:<name> (spec 0049); "": none
	FetchMode               string // FetchEager or FetchLazy (spec 0032)
	// RemoteKista says a repository upstream's remote answered kista's names route (spec 0039: what
	// "*" on a mirror takes; spec 0053 phase 5b-1: a remote's revocations are never read).
	RemoteKista bool

	// bundle mode's freshness mark (spec 0014): the last imported manifest
	BundleID, BundleManifestSHA256 string
	BundleCreatedAt                time.Time

	Keys      []string // fingerprints
	Platforms []string
	Entries   []UpstreamEntry
	// Discovered are the names a mirror's "*" took from its kista remote (spec 0039), by name.
	Discovered []string
	// DuckDBVersions is the upstream's own list of DuckDB versions (spec 0053 phase 4b), set by the
	// server administrator: its matrix's versions; none: the DuckDB versions registered on the server
	// (MatrixVersions).
	DuckDBVersions []string
}

// MaxDiscoveredNames is the most names a mirror's "*" keeps (spec 0039; a ceiling).
var MaxDiscoveredNames = 1000

// AnyMirror reports whether u is a mirror whose allowlist holds "*": its names are discovered from
// its kista remote (spec 0039), not taken at a miss as a pull-through "*" takes them.
func (u Upstream) AnyMirror() bool {
	return u.Mode != ModePullThrough && slices.ContainsFunc(u.Entries, func(e UpstreamEntry) bool { return e.Name == "*" })
}

// Names are the entries a mirror's runs fetch: its explicit entries and, with "*", the names it
// discovered, each as a listed name (eager as the "*" entry is). A pull-through upstream's are its
// entries, "*" included.
func (u Upstream) Names() []UpstreamEntry {
	if !u.AnyMirror() {
		return u.Entries
	}
	var star UpstreamEntry
	out := make([]UpstreamEntry, 0, len(u.Entries)+len(u.Discovered))
	for _, e := range u.Entries {
		if e.Name == "*" {
			star = e
			continue
		}
		out = append(out, e)
	}
	for _, n := range u.Discovered {
		if !slices.ContainsFunc(u.Entries, func(e UpstreamEntry) bool { return e.Name == n }) { // listed: its entry rules
			out = append(out, UpstreamEntry{Name: n, Eager: star.Eager})
		}
	}
	return out
}

// Discovers reports whether name is one the mirror's "*" discovered, not one it lists (spec 0039).
func (u Upstream) Discovers(name string) bool {
	return u.AnyMirror() && slices.Contains(u.Discovered, name) && !slices.ContainsFunc(u.Entries, func(e UpstreamEntry) bool { return e.Name == name })
}

// Entry is the entry a run or an ask of name takes (one of Names), if any.
func (u Upstream) Entry(name string) (UpstreamEntry, bool) {
	for _, e := range u.Names() {
		if e.Name == name {
			return e, true
		}
	}
	return UpstreamEntry{}, false
}

// UpstreamEntry is an allowlist entry: a name and the extension versions accepted (none: any).
type UpstreamEntry struct {
	Name     string
	Versions []string
	Eager    bool // a lazy upstream's runs fetch its cells unasked (spec 0032)
}

// UpstreamCell is the last outcome of one cell of an upstream's matrix.
type UpstreamCell struct {
	UpstreamID, DuckDBVersion, Platform, Name string
	ETag, BodyHash, Outcome, Detail           string
	FetchedAt                                 time.Time
}

// UpstreamLock is an upstream's one lock (spec 0053 phase 5b-1; phase 5b-6: it replaces the tenant's
// upstream lock), before any channel lock: exclusive for every change of the upstream, a take-back
// of its source, a lift and its removal; shared (Shared) for every intake of its builds, an insert
// of its builds into channels (sorted, when several), a passthrough channel's follow of it and
// creation, which read what a change writes and do not wait for each other (the coordinator's review
// of 5b-6: one upstream's arrivals placed into many channels at once); a signed channel's follow
// takes no upstream lock. No lock spans the server's upstreams but UpstreamsAddLock.
func UpstreamLock(upstreamID string) string { return "kista/upstream/" + upstreamID }

// UpstreamsAddLock is the lock an upstream's add takes (spec 0053 phase 5b-6, the coordinator's
// review): adds one at a time, so limits.ceilings.upstreams, counted in the add's transaction, holds
// under concurrent adds. Nothing else takes it.
const UpstreamsAddLock = "kista/upstreams-add"

const upstreamCols = `id, name, kind, prefix, mode, visibility, state, version, requested_at,
request_dry_run, next_run_at, last_run_at, last_run, created_at, created_by, credential, bundle_id, bundle_created_at,
bundle_manifest_sha256, fetch_mode, remote_kista`

func scanUpstream(r interface{ Scan(...any) error }) (Upstream, error) {
	var u Upstream
	var prefix, lastRun, cred, bundleID, bundleSHA sql.NullString
	err := r.Scan(&u.ID, &u.Name, &u.Kind, &prefix, &u.Mode, &u.Visibility, &u.State, &u.Version,
		scanTime{&u.RequestedAt}, &u.RequestDryRun, scanTime{&u.NextRunAt}, scanTime{&u.LastRunAt}, &lastRun,
		scanTime{&u.CreatedAt}, &u.CreatedBy, &cred, &bundleID, scanTime{&u.BundleCreatedAt}, &bundleSHA, &u.FetchMode,
		&u.RemoteKista)
	u.Prefix, u.LastRun, u.Credential = prefix.String, lastRun.String, cred.String
	u.BundleID, u.BundleManifestSHA256 = bundleID.String, bundleSHA.String
	return u, err
}

func (d *Dialect) nullTimeArg(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return d.timeArg(t)
}

// SetUpstreamRemote records that a repository upstream's remote is a kista (spec 0039: its names
// route answered kista's shape). It is not the administrators' change: the version stays.
func (t *Tx) SetUpstreamRemote(ctx context.Context, upstreamID string, kista bool) error {
	_, err := t.exec(ctx, "UPDATE upstreams SET remote_kista = ? WHERE id = ?", kista, upstreamID)
	return err
}

// ErrUpstreamName is an upstream refused a name another live upstream has (spec 0053 phase 5b-5:
// an upstream's name is unique among the server's live upstreams, whatever their tenants); it is
// always wrapped with ErrExists.
var ErrUpstreamName = errors.New("an upstream of the name exists on the server")

// idShaped is a name that reads as a source's id (a UUID): upstream-id:<id> names an upstream by its
// id, and a name never looks like one (spec 0053 phase 5b-5, the coordinator's review).
var idShaped = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidUpstreamName checks an upstream's name: a name (ValidName) that is not shaped as an id.
func ValidUpstreamName(name string) error {
	if err := ValidName(name); err != nil {
		return err
	}
	if idShaped.MatchString(name) {
		return fmt.Errorf("%w: an upstream's name %q is shaped as an id (a UUID): choose another", ErrInvalid, name)
	}
	return nil
}

// InsertUpstream adds an upstream with its keys, platforms and entries. The caller has validated
// the fields. A name another upstream has is ErrExists with ErrUpstreamName (spec 0053 phase 5b-6:
// ux_upstreams_name; a removed upstream's row is gone, its source's row kept).
func (t *Tx) InsertUpstream(ctx context.Context, u *Upstream) error {
	if err := ValidUpstreamName(u.Name); err != nil {
		return err
	}
	var n int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM upstreams").Scan(&n); err != nil {
		return err
	}
	if n >= MaxUpstreams { // limits.ceilings.upstreams: the server's upstreams (spec 0053 phase 5b-6, P23)
		return fmt.Errorf("%w: the server holds at most %d upstreams", ErrInvalid, MaxUpstreams)
	}
	u.ID, u.CreatedAt, u.Version = NewID(), t.Now(), 1
	if u.FetchMode == "" {
		u.FetchMode = FetchEager
	}
	_, err := t.exec(ctx, "INSERT INTO upstreams ("+upstreamCols+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		u.ID, u.Name, u.Kind, nullable(u.Prefix), u.Mode, u.Visibility, u.State, u.Version,
		t.s.d.nullTimeArg(u.RequestedAt), u.RequestDryRun, t.s.d.nullTimeArg(u.NextRunAt), nil, nil,
		t.s.d.timeArg(u.CreatedAt), u.CreatedBy, nullable(u.Credential), nil, nil, nil, u.FetchMode,
		u.RemoteKista)
	if err := t.s.mapErr(err, "upstream "+u.Name); errors.Is(err, ErrExists) {
		return fmt.Errorf("%w: upstream %s: %w", ErrExists, u.Name, ErrUpstreamName)
	} else if err != nil {
		return err
	}
	// spec 0053 phase 5a-4: its source's row; phase 5b-5: its name unique among the server's live
	// upstreams
	if err := t.insertSource(ctx, KeySourceUpstream, u.ID, u.Name); errors.Is(err, ErrExists) {
		return fmt.Errorf("%w: upstream %s: %w", ErrExists, u.Name, ErrUpstreamName)
	} else if err != nil {
		return err
	}
	for _, k := range u.Keys {
		if err := t.AddUpstreamKey(ctx, u.ID, k); err != nil {
			return err
		}
	}
	for _, p := range u.Platforms {
		if err := t.AddUpstreamPlatform(ctx, u.ID, p); err != nil {
			return err
		}
	}
	for _, e := range u.Entries {
		if err := t.PutUpstreamEntry(ctx, u.ID, e); err != nil {
			return err
		}
	}
	return t.putDuckDBVersions(ctx, u.ID, u.DuckDBVersions)
}

// SetUpstreamDuckDBVersions replaces an upstream's own list of DuckDB versions (spec 0053 phase 4b;
// none: the server's registered versions are its matrix). The caller has checked each is registered
// and moves the upstream's version (BumpUpstream).
func (t *Tx) SetUpstreamDuckDBVersions(ctx context.Context, u *Upstream, versions []string) error {
	if _, err := t.exec(ctx, "DELETE FROM upstream_duckdb_versions WHERE upstream_id = ?", u.ID); err != nil {
		return err
	}
	if err := t.putDuckDBVersions(ctx, u.ID, versions); err != nil {
		return err
	}
	u.DuckDBVersions = slices.SortedFunc(slices.Values(versions), CompareVersions)
	return nil
}

func (t *Tx) putDuckDBVersions(ctx context.Context, upstreamID string, versions []string) error {
	for _, v := range versions {
		if _, err := t.exec(ctx, "INSERT INTO upstream_duckdb_versions (upstream_id, duckdb_version) VALUES (?, ?)", upstreamID, v); err != nil {
			return t.s.mapErr(err, "DuckDB version "+v)
		}
	}
	return nil
}

// GetUpstream reads an upstream by name, with its keys, platforms and entries.
func (t *Tx) GetUpstream(ctx context.Context, name string) (Upstream, error) {
	u, err := scanUpstream(t.queryRow(ctx, "SELECT "+upstreamCols+" FROM upstreams WHERE name = ?", name))
	if err != nil {
		return u, notFound(err, "upstream "+name)
	}
	return u, t.upstreamChildren(ctx, &u)
}

// GetUpstreamByID reads an upstream by id, with its children.
func (t *Tx) GetUpstreamByID(ctx context.Context, id string) (Upstream, error) {
	u, err := scanUpstream(t.queryRow(ctx, "SELECT "+upstreamCols+" FROM upstreams WHERE id = ?", id))
	if err != nil {
		return u, notFound(err, "upstream "+id)
	}
	return u, t.upstreamChildren(ctx, &u)
}

func (t *Tx) upstreamChildren(ctx context.Context, u *Upstream) error {
	if err := t.upstreamLists(ctx, u); err != nil {
		return err
	}
	// spec 0053 phase 4b: its own matrix's DuckDB versions
	var err error
	if u.DuckDBVersions, err = t.strings(ctx, "SELECT duckdb_version FROM upstream_duckdb_versions WHERE upstream_id = ?", u.ID); err != nil {
		return err
	}
	slices.SortFunc(u.DuckDBVersions, CompareVersions)
	return nil
}

// upstreamLists reads an upstream's keys, platforms, entries and discovered names.
func (t *Tx) upstreamLists(ctx context.Context, u *Upstream) error {
	var err error
	if u.Keys, err = t.strings(ctx, "SELECT fingerprint FROM upstream_keys WHERE upstream_id = ? ORDER BY fingerprint", u.ID); err != nil {
		return err
	}
	if u.Platforms, err = t.strings(ctx, "SELECT platform FROM upstream_platforms WHERE upstream_id = ? ORDER BY platform", u.ID); err != nil {
		return err
	}
	rows, err := t.query(ctx, "SELECT name, eager FROM upstream_entries WHERE upstream_id = ? ORDER BY name", u.ID)
	if err != nil {
		return err
	}
	u.Entries = nil
	for rows.Next() {
		var e UpstreamEntry
		if err := rows.Scan(&e.Name, &e.Eager); err != nil {
			rows.Close()
			return err
		}
		u.Entries = append(u.Entries, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	vrows, err := t.query(ctx, "SELECT name, package_version FROM upstream_versions WHERE upstream_id = ? ORDER BY name, package_version", u.ID)
	if err != nil {
		return err
	}
	defer vrows.Close()
	idx := map[string]int{}
	for i, e := range u.Entries {
		idx[e.Name] = i
	}
	for vrows.Next() {
		var n, v string
		if err := vrows.Scan(&n, &v); err != nil {
			return err
		}
		if i, ok := idx[n]; ok {
			u.Entries[i].Versions = append(u.Entries[i].Versions, v)
		}
	}
	if err := vrows.Err(); err != nil {
		return err
	}
	vrows.Close()
	// spec 0039: the names a "*" mirror discovered
	u.Discovered, err = t.strings(ctx, "SELECT name FROM upstream_names WHERE upstream_id = ? ORDER BY name", u.ID)
	return err
}

// DiscoveryRoom is how many names a "*" mirror may keep (spec 0039): at most MaxDiscoveredNames, and
// no more than its matrix holds beside its explicit entries (spec 0053 phase 5b-6: no tenant's room
// shared with other upstreams). The one decision the run, the asks and UpstreamCells follow, as only
// kept names are stored.
func (t *Tx) DiscoveryRoom(ctx context.Context, u Upstream) (int, error) {
	var versions int
	if err := t.queryRow(ctx, "SELECT "+matrixCount+" FROM upstreams u WHERE u.id = ?", u.ID).Scan(&versions); err != nil {
		return 0, notFound(err, "upstream "+u.Name)
	}
	per := versions * len(u.Platforms)
	if per == 0 {
		return MaxDiscoveredNames, nil
	}
	explicit := 0
	for _, e := range u.Entries {
		if e.Name != "*" {
			explicit++
		}
	}
	return max(0, min(MaxDiscoveredNames, MaxUpstreamCells/per-explicit)), nil
}

// SetUpstreamNames records the names a "*" mirror discovered (spec 0039) from the names its remote
// lists that "*" takes, within room: the names it keeps stay first, then new ones by name; past room,
// the rest are left out (over counts them). With complete (the remote's whole listing read), a kept
// name absent from names is removed with its cells and asks (its releases stay); without, nothing is
// removed. It reports whether anything changed.
func (t *Tx) SetUpstreamNames(ctx context.Context, u Upstream, names []string, complete bool, room int) (changed bool, over int, err error) {
	have, listed := map[string]bool{}, map[string]bool{}
	for _, n := range u.Discovered {
		have[n] = true
	}
	for _, n := range names {
		listed[n] = true
	}
	var keep []string // the stored names that stay, by name
	for _, n := range u.Discovered {
		if listed[n] || !complete {
			keep = append(keep, n)
		}
	}
	if len(keep) > room { // the room shrank (the channel's versions, say): the last names go
		keep = keep[:room]
	}
	kept := map[string]bool{}
	for _, n := range keep {
		kept[n] = true
	}
	for _, n := range u.Discovered {
		if !kept[n] {
			if err := t.forgetName(ctx, u, n); err != nil {
				return changed, over, err
			}
			changed = true
		}
	}
	free := room - len(keep)
	for _, n := range names {
		if have[n] {
			continue
		}
		if free == 0 {
			over++
			continue
		}
		if _, err := t.exec(ctx, "INSERT INTO upstream_names (upstream_id, name, discovered_at) VALUES (?, ?, ?)", u.ID, n,
			t.s.d.timeArg(t.Now())); err != nil {
			return changed, over, t.s.mapErr(err, "extension "+n)
		}
		free--
		changed = true
	}
	return changed, over, nil
}

// ClearUpstreamNames forgets every name a mirror discovered (its "*" removed): their cells and asks
// go, their releases stay. A name it also lists explicitly keeps its cells.
func (t *Tx) ClearUpstreamNames(ctx context.Context, u Upstream) error {
	for _, n := range u.Discovered {
		if err := t.forgetName(ctx, u, n); err != nil {
			return err
		}
	}
	return nil
}

// forgetName removes a discovered name of u, and its cells and asks unless u lists it explicitly.
func (t *Tx) forgetName(ctx context.Context, u Upstream, name string) error {
	if _, err := t.exec(ctx, "DELETE FROM upstream_names WHERE upstream_id = ? AND name = ?", u.ID, name); err != nil {
		return err
	}
	if slices.ContainsFunc(u.Entries, func(e UpstreamEntry) bool { return e.Name == name }) {
		return nil
	}
	if _, err := t.exec(ctx, "DELETE FROM upstream_asks WHERE upstream_id = ? AND name = ?", u.ID, name); err != nil {
		return err
	}
	_, err := t.exec(ctx, "DELETE FROM upstream_cells WHERE upstream_id = ? AND name = ?", u.ID, name)
	return err
}

func (t *Tx) strings(ctx context.Context, q string, args ...any) ([]string, error) {
	rows, err := t.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ListUpstreams lists the server's upstreams by name, with their children.
func (t *Tx) ListUpstreams(ctx context.Context) ([]Upstream, error) {
	rows, err := t.query(ctx, "SELECT "+upstreamCols+" FROM upstreams ORDER BY name")
	if err != nil {
		return nil, err
	}
	var out []Upstream
	for rows.Next() {
		u, err := scanUpstream(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if err := t.upstreamChildren(ctx, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// DeleteUpstream removes an upstream (compare-and-set on its version; 0 skips the check) with its
// children and cells. Its releases stay.
func (t *Tx) DeleteUpstream(ctx context.Context, u Upstream, expected int64) error {
	if expected != 0 && expected != u.Version {
		return ErrConflict
	}
	// spec 0053 phase 5a-4: its source's row first (the lock order of an arrival, which reads it
	// first: SourceLive), kept, marked removed; nothing arrives from it any more (a caller that marked
	// it already, RemoveUpstreamSource, finds it marked)
	if err := t.RemoveUpstreamSource(ctx, u.ID); err != nil {
		return err
	}
	// its leases' rows, held or not (spec 0053 phase 5b-6, the coordinator's reviews): its runs', its
	// cells' and its relay's. A run renews its lease with RenewLease, which finds the row gone: the run
	// ends at its next renewal, re-inserting nothing; whatever it writes meanwhile of the upstream finds
	// its rows gone, its source removed
	if _, err := t.exec(ctx, "DELETE FROM leases WHERE name = ? OR name LIKE ? OR name = ?",
		UpstreamLock(u.ID), UpstreamLock(u.ID)+"/%", LicenseRelayLease(u.ID)); err != nil {
		return err
	}
	if err := t.DeleteLicenseKeysOf(ctx, KeySourceUpstream, u.ID); err != nil {
		return err // spec 0021: the keys it brought go with it
	}
	for _, c := range []string{"upstream_names", "upstream_asks", "upstream_cells", "upstream_versions",
		"upstream_entries", "upstream_platforms", "upstream_keys", "upstream_duckdb_versions"} {
		if _, err := t.exec(ctx, "DELETE FROM "+c+" WHERE upstream_id = ?", u.ID); err != nil {
			return err
		}
	}
	if err := t.cas(ctx, "DELETE FROM upstreams WHERE id = ? AND version = ?", []any{u.ID, u.Version}, func() {}); err != nil {
		return err
	}
	// spec 0033: nothing follows a gone source; spec 0041: its decisions after its row, which a
	// decision being written holds (LiveSource), so that decision is deleted too
	return t.dropFollows(ctx, UpstreamSource(u.ID))
}

// RemoveUpstreamSource marks an upstream's source removed (its row kept; spec 0053 phase 5a-4), the
// first write of its removal: what reads the source live (an arrival, a follow) sees it removed from
// then on, and the removal reads its followers and the channels taking it after it.
func (t *Tx) RemoveUpstreamSource(ctx context.Context, upstreamID string) error {
	return t.removeSources(ctx, KeySourceUpstream, upstreamID)
}

// SetUpstream changes an upstream's visibility or state (compare-and-set; expected 0 skips the
// check). An empty value leaves the field.
func (t *Tx) SetUpstream(ctx context.Context, u *Upstream, visibility, state string, expected int64) error {
	if visibility == "" {
		visibility = u.Visibility
	}
	if state == "" {
		state = u.State
	}
	if expected == 0 {
		expected = u.Version
	}
	return t.cas(ctx, "UPDATE upstreams SET visibility = ?, state = ?, version = version + 1 WHERE id = ? AND version = ?",
		[]any{visibility, state, u.ID, expected}, func() { u.Visibility, u.State, u.Version = visibility, state, expected+1 })
}

// SetUpstreamCredential sets or clears an upstream's credential (expected: its version).
func (t *Tx) SetUpstreamCredential(ctx context.Context, u *Upstream, credential string, expected int64) error {
	if expected == 0 {
		expected = u.Version
	}
	return t.cas(ctx, "UPDATE upstreams SET credential = ?, version = version + 1 WHERE id = ? AND version = ?",
		[]any{nullable(credential), u.ID, expected}, func() { u.Credential, u.Version = credential, expected+1 })
}

// SetUpstreamFetchMode sets a mirror's fetch mode (spec 0032; expected: its version).
func (t *Tx) SetUpstreamFetchMode(ctx context.Context, u *Upstream, mode string, expected int64) error {
	if mode != FetchEager && mode != FetchLazy {
		return fmt.Errorf("%w: fetch is %s or %s", ErrInvalid, FetchEager, FetchLazy)
	}
	if expected == 0 {
		expected = u.Version
	}
	return t.cas(ctx, "UPDATE upstreams SET fetch_mode = ?, version = version + 1 WHERE id = ? AND version = ?",
		[]any{mode, u.ID, expected}, func() { u.FetchMode, u.Version = mode, expected+1 })
}

// BumpUpstream moves an upstream's version: its keys, platforms or entries changed.
func (t *Tx) BumpUpstream(ctx context.Context, u *Upstream) error {
	return t.cas(ctx, "UPDATE upstreams SET version = version + 1 WHERE id = ? AND version = ?", []any{u.ID, u.Version},
		func() { u.Version++ })
}

// AddUpstreamKey pins a key fingerprint.
func (t *Tx) AddUpstreamKey(ctx context.Context, upstreamID, fingerprint string) error {
	var n int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM upstream_keys WHERE upstream_id = ?", upstreamID).Scan(&n); err != nil {
		return err
	}
	if n >= MaxUpstreamKeys {
		return fmt.Errorf("%w: an upstream pins at most %d keys", ErrInvalid, MaxUpstreamKeys)
	}
	_, err := t.exec(ctx, "INSERT INTO upstream_keys (upstream_id, fingerprint) VALUES (?, ?)", upstreamID, fingerprint)
	return t.s.mapErr(err, "key "+fingerprint)
}

// RemoveUpstreamKey unpins a key.
func (t *Tx) RemoveUpstreamKey(ctx context.Context, upstreamID, fingerprint string) error {
	return t.deleteOne(ctx, "DELETE FROM upstream_keys WHERE upstream_id = ? AND fingerprint = ?", "key "+fingerprint, upstreamID, fingerprint)
}

// AddUpstreamPlatform adds a platform.
func (t *Tx) AddUpstreamPlatform(ctx context.Context, upstreamID, platform string) error {
	_, err := t.exec(ctx, "INSERT INTO upstream_platforms (upstream_id, platform) VALUES (?, ?)", upstreamID, platform)
	return t.s.mapErr(err, "platform "+platform)
}

// RemoveUpstreamPlatform removes a platform.
func (t *Tx) RemoveUpstreamPlatform(ctx context.Context, upstreamID, platform string) error {
	if err := t.deleteOne(ctx, "DELETE FROM upstream_platforms WHERE upstream_id = ? AND platform = ?", "platform "+platform, upstreamID, platform); err != nil {
		return err
	}
	if _, err := t.exec(ctx, "DELETE FROM upstream_asks WHERE upstream_id = ? AND platform = ?", upstreamID, platform); err != nil {
		return err
	}
	_, err := t.exec(ctx, "DELETE FROM upstream_cells WHERE upstream_id = ? AND platform = ?", upstreamID, platform)
	return err
}

// PutUpstreamEntry adds an allowlist entry or replaces its versions and eager. It
// reports nothing about whether it existed; callers read first when they need to.
func (t *Tx) PutUpstreamEntry(ctx context.Context, upstreamID string, e UpstreamEntry) error {
	if len(e.Versions) > MaxEntryVersions {
		return fmt.Errorf("%w: an entry lists at most %d versions", ErrInvalid, MaxEntryVersions)
	}
	if _, err := t.exec(ctx, "DELETE FROM upstream_versions WHERE upstream_id = ? AND name = ?", upstreamID, e.Name); err != nil {
		return err
	}
	if _, err := t.exec(ctx, "DELETE FROM upstream_entries WHERE upstream_id = ? AND name = ?", upstreamID, e.Name); err != nil {
		return err
	}
	// spec 0039: a name the upstream's "*" discovered is now its entry's, counted once; its cells stay
	if _, err := t.exec(ctx, "DELETE FROM upstream_names WHERE upstream_id = ? AND name = ?", upstreamID, e.Name); err != nil {
		return err
	}
	var n int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM upstream_entries WHERE upstream_id = ?", upstreamID).Scan(&n); err != nil {
		return err
	}
	if n >= MaxUpstreamEntries {
		return fmt.Errorf("%w: an upstream lists at most %d extensions", ErrInvalid, MaxUpstreamEntries)
	}
	if _, err := t.exec(ctx, "INSERT INTO upstream_entries (upstream_id, name, eager) VALUES (?, ?, ?)",
		upstreamID, e.Name, e.Eager); err != nil {
		return t.s.mapErr(err, "extension "+e.Name)
	}
	for _, v := range e.Versions {
		if _, err := t.exec(ctx, "INSERT INTO upstream_versions (upstream_id, name, package_version) VALUES (?, ?, ?)",
			upstreamID, e.Name, v); err != nil {
			return t.s.mapErr(err, "version "+v)
		}
	}
	return nil
}

// RemoveUpstreamEntry removes an allowlist entry and its versions.
func (t *Tx) RemoveUpstreamEntry(ctx context.Context, upstreamID, name string) error {
	if _, err := t.exec(ctx, "DELETE FROM upstream_versions WHERE upstream_id = ? AND name = ?", upstreamID, name); err != nil {
		return err
	}
	if err := t.deleteOne(ctx, "DELETE FROM upstream_entries WHERE upstream_id = ? AND name = ?", "extension "+name, upstreamID, name); err != nil {
		return err
	}
	if _, err := t.exec(ctx, "DELETE FROM upstream_asks WHERE upstream_id = ? AND name = ?", upstreamID, name); err != nil {
		return err
	}
	_, err := t.exec(ctx, "DELETE FROM upstream_cells WHERE upstream_id = ? AND name = ?", upstreamID, name)
	return err
}

func (t *Tx) deleteOne(ctx context.Context, q, what string, args ...any) error {
	res, err := t.exec(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, what)
	}
	return nil
}

// matrixCount is, in a statement over upstreams u, how many DuckDB versions u's matrix has (spec
// 0053 phase 4b, MatrixVersions): its own list's, or the DuckDB versions registered on the server.
const matrixCount = `(CASE WHEN EXISTS (SELECT 1 FROM upstream_duckdb_versions o WHERE o.upstream_id = u.id)
 THEN (SELECT COUNT(*) FROM upstream_duckdb_versions o WHERE o.upstream_id = u.id)
 ELSE (SELECT COUNT(*) FROM duckdb_versions dv WHERE u.kind = 'repository' OR dv.kind <> 'dev') END)`

// MatrixVersions are the DuckDB versions of an upstream's matrix (spec 0053 phase 4b: no tenant or
// channel drives it), in version order: its own list (DuckDBVersions), or every DuckDB version
// registered on the server, a development build's only for a repository upstream (DuckDB publishes
// nothing for one; another kista may serve one).
func (s *Store) MatrixVersions(ctx context.Context, u Upstream) (out []string, err error) {
	err = s.InTx(ctx, "", func(tx *Tx) error {
		out, err = tx.MatrixVersions(ctx, u)
		return err
	})
	return out, err
}

// MatrixVersions is Store.MatrixVersions in a transaction.
func (t *Tx) MatrixVersions(ctx context.Context, u Upstream) ([]string, error) {
	if len(u.DuckDBVersions) > 0 {
		return slices.Clone(u.DuckDBVersions), nil
	}
	rows, err := t.query(ctx, "SELECT name, kind FROM duckdb_versions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return nil, err
		}
		if kind != "dev" || u.Kind == UpstreamRepo {
			out = append(out, name)
		}
	}
	slices.SortFunc(out, CompareVersions)
	return out, rows.Err()
}

// matrixCells is, in a statement over upstreams u, the cells of u's matrix: entries × platforms ×
// the matrix's DuckDB versions (spec 0053 phase 4b: matrixCount); a mirror's "*" is the names it
// discovered (spec 0039).
const matrixCells = `((SELECT COUNT(*) FROM upstream_entries e WHERE e.upstream_id = u.id AND NOT (e.name = '*' AND u.mode <> 'pull-through')) +
  (SELECT COUNT(*) FROM upstream_names d WHERE d.upstream_id = u.id)) *
 (SELECT COUNT(*) FROM upstream_platforms p WHERE p.upstream_id = u.id) *
 ` + matrixCount

// UpstreamCells counts the cells of an upstream's matrix as stored (spec 0053 phase 5b-6, P23: the
// cap is per upstream, limits.ceilings.upstream_cells; no tenant's sum).
func (t *Tx) UpstreamCells(ctx context.Context, upstreamID string) (int, error) {
	var n int
	err := t.queryRow(ctx, "SELECT "+matrixCells+" FROM upstreams u WHERE u.id = ?", upstreamID).Scan(&n)
	return n, notFound(err, "upstream")
}

// RequestUpstreamRun asks for a run; a real request pending with a dry one makes one real run.
func (t *Tx) RequestUpstreamRun(ctx context.Context, u *Upstream, dryRun bool) error {
	if !u.RequestedAt.IsZero() {
		dryRun = dryRun && u.RequestDryRun
	} else {
		u.RequestedAt = t.Now()
	}
	u.RequestDryRun = dryRun
	_, err := t.exec(ctx, "UPDATE upstreams SET requested_at = ?, request_dry_run = ? WHERE id = ?",
		t.s.d.timeArg(u.RequestedAt), dryRun, u.ID)
	return err
}

// DueUpstreams lists the ids of active upstreams with a run requested or, when scheduled, mirrors due
// by their schedule (a mirror never run is due).
func (s *Store) DueUpstreams(ctx context.Context, now time.Time, scheduled bool) ([]string, error) {
	var out []string
	err := s.InTx(ctx, "", func(tx *Tx) error {
		var err error
		if !scheduled {
			out, err = tx.strings(ctx, "SELECT id FROM upstreams WHERE state = ? AND mode <> ? AND requested_at IS NOT NULL ORDER BY id",
				UpstreamActive, ModeBundle)
			return err
		}
		// requested runs first, then the longest due
		// a bundle-mode upstream is never run, even with a request (spec 0014)
		out, err = tx.strings(ctx, `SELECT id FROM upstreams WHERE state = ? AND mode <> ? AND (requested_at IS NOT NULL OR
(mode = ? AND (next_run_at IS NULL OR next_run_at <= ?)))
ORDER BY CASE WHEN requested_at IS NULL THEN 1 ELSE 0 END, CASE WHEN next_run_at IS NULL THEN 0 ELSE 1 END, next_run_at, id`,
			UpstreamActive, ModeBundle, ModeMirror, s.d.timeArg(now))
		return err
	})
	return out, err
}

// AskRefresh is how old an ask is before a new one renews its time (spec 0032): retries and polls
// cost a read.
const AskRefresh = time.Hour

// Ask records that a cell of a lazy upstream was asked for (spec 0032): inserted when absent, its
// time renewed when older than refresh (AskRefresh, or less to reopen a first request's window). It
// reports whether it wrote.
func (t *Tx) Ask(ctx context.Context, upstreamID, duckdbVersion, platform, name string, refresh time.Duration) (bool, error) {
	var at time.Time
	err := t.queryRow(ctx, "SELECT asked_at FROM upstream_asks WHERE upstream_id = ? AND duckdb_version = ? AND platform = ? AND name = ?",
		upstreamID, duckdbVersion, platform, name).Scan(scanTime{&at})
	now := t.Now()
	switch {
	case errors.Is(err, sql.ErrNoRows): // inserted unless another request did meanwhile
		var res sql.Result
		if t.s.d.Name == "sqlserver" {
			res, err = t.exec(ctx, `MERGE upstream_asks WITH (HOLDLOCK) AS a
USING (SELECT ? AS upstream_id, ? AS duckdb_version, ? AS platform, ? AS name) AS n
ON a.upstream_id = n.upstream_id AND a.duckdb_version = n.duckdb_version AND a.platform = n.platform AND a.name = n.name
WHEN NOT MATCHED THEN INSERT (upstream_id, duckdb_version, platform, name, asked_at) VALUES (?, ?, ?, ?, ?);`,
				upstreamID, duckdbVersion, platform, name, upstreamID, duckdbVersion, platform, name, t.s.d.timeArg(now))
		} else {
			res, err = t.exec(ctx, `INSERT INTO upstream_asks (upstream_id, duckdb_version, platform, name, asked_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (upstream_id, duckdb_version, platform, name) DO NOTHING`, upstreamID, duckdbVersion, platform, name, t.s.d.timeArg(now))
		}
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	case err != nil:
		return false, err
	case now.Sub(at) < refresh:
		return false, nil
	}
	_, err = t.exec(ctx, "UPDATE upstream_asks SET asked_at = ? WHERE upstream_id = ? AND duckdb_version = ? AND platform = ? AND name = ?",
		t.s.d.timeArg(now), upstreamID, duckdbVersion, platform, name)
	return err == nil, err
}

// AskState is what a lazy mirror's first request reads of a cell (spec 0032), outside any write
// transaction: when it was last asked for (zero: never), whether it has a record, whether a fetch
// holds its lease, and the body its record holds ("" for none: a record holds a body when it is
// landed or unchanged, or failed keeping the body it had; spec 0053 phase 5b-6, the coordinator's
// review: a cell another tenant's ask or a run brought, which the asking channel has not placed yet).
type AskState struct {
	AskedAt          time.Time
	Recorded, Leased bool
	BodyHash         string
}

// ReadAsk reads a cell's AskState; lease is its lease's name.
func (s *Store) ReadAsk(ctx context.Context, upstreamID, duckdbVersion, platform, name, lease string) (AskState, error) {
	var st AskState
	err := s.db.QueryRowContext(ctx, s.d.rebind(`SELECT asked_at FROM upstream_asks WHERE upstream_id = ? AND duckdb_version = ?
AND platform = ? AND name = ?`), upstreamID, duckdbVersion, platform, name).Scan(scanTime{&st.AskedAt})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return st, err
	}
	var outcome string
	var body sql.NullString
	switch err := s.db.QueryRowContext(ctx, s.d.rebind(`SELECT outcome, body_hash FROM upstream_cells WHERE upstream_id = ? AND duckdb_version = ?
AND platform = ? AND name = ?`), upstreamID, duckdbVersion, platform, name).Scan(&outcome, &body); {
	case err == nil:
		st.Recorded = true
		if outcome == CellLanded || outcome == CellUnchanged || outcome == CellFailed {
			st.BodyHash = body.String
		}
	case !errors.Is(err, sql.ErrNoRows):
		return st, err
	}
	_, until, found, err := s.LeaseState(ctx, lease)
	st.Leased = found && until.After(s.Now())
	return st, err
}

// Asks reads a lazy upstream's asks, by (DuckDB version, platform, name).
func (t *Tx) Asks(ctx context.Context, upstreamID string) (map[[3]string]time.Time, error) {
	rows, err := t.query(ctx, "SELECT duckdb_version, platform, name, asked_at FROM upstream_asks WHERE upstream_id = ?", upstreamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[3]string]time.Time{}
	for rows.Next() {
		var k [3]string
		var at time.Time
		if err := rows.Scan(&k[0], &k[1], &k[2], scanTime{&at}); err != nil {
			return nil, err
		}
		out[k] = at
	}
	return out, rows.Err()
}

// DeleteAsk removes an ask (one that left the matrix).
func (t *Tx) DeleteAsk(ctx context.Context, upstreamID, duckdbVersion, platform, name string) error {
	_, err := t.exec(ctx, "DELETE FROM upstream_asks WHERE upstream_id = ? AND duckdb_version = ? AND platform = ? AND name = ?",
		upstreamID, duckdbVersion, platform, name)
	return err
}

// AskFilled records an ask for each cell of an upstream that was fetched and found (spec 0032: an
// upstream turning lazy keeps its releases current), with the cell's time: every recorded cell but
// a missing one, a failed fetch's too, since a failed record keeps the body it held (spec 0038) and
// a cell that failed is one to keep asking for. An ask recorded meanwhile is kept.
func (t *Tx) AskFilled(ctx context.Context, upstreamID string) error {
	const cells = `SELECT c.upstream_id, c.duckdb_version, c.platform, c.name, c.fetched_at FROM upstream_cells c
WHERE c.upstream_id = ? AND c.outcome <> ?`
	if t.s.d.Name == "sqlserver" {
		_, err := t.exec(ctx, `MERGE upstream_asks WITH (HOLDLOCK) AS a USING (`+cells+`) AS n (upstream_id, duckdb_version, platform, name, asked_at)
ON a.upstream_id = n.upstream_id AND a.duckdb_version = n.duckdb_version AND a.platform = n.platform AND a.name = n.name
WHEN NOT MATCHED THEN INSERT (upstream_id, duckdb_version, platform, name, asked_at)
VALUES (n.upstream_id, n.duckdb_version, n.platform, n.name, n.asked_at);`, upstreamID, CellMissing)
		return err
	}
	_, err := t.exec(ctx, `INSERT INTO upstream_asks (upstream_id, duckdb_version, platform, name, asked_at) `+cells+`
ON CONFLICT (upstream_id, duckdb_version, platform, name) DO NOTHING`, upstreamID, CellMissing)
	return err
}

// MakeDue makes a mirror due now (its matrix grew).
func (t *Tx) MakeDue(ctx context.Context, upstreamID string) error {
	_, err := t.exec(ctx, "UPDATE upstreams SET next_run_at = ? WHERE id = ? AND mode = ?", t.s.d.timeArg(t.Now()), upstreamID, ModeMirror)
	return err
}

// MatrixOver lists what a DuckDB version just registered (dev: a development build) takes past the
// matrix cap (spec 0053 phase 4b): it joins the matrix of every upstream without a list of its own (a
// development build only a repository upstream's), so each such upstream over MaxUpstreamCells, as
// "<upstream> (N cells)" (phase 5b-6, P23: no tenant's sum). Called in the version's transaction,
// after its insert.
func (t *Tx) MatrixOver(ctx context.Context, dev bool) ([]string, error) {
	rows, err := t.query(ctx, `SELECT u.name, u.kind, (SELECT COUNT(*) FROM upstream_duckdb_versions o WHERE o.upstream_id = u.id),
 `+matrixCells+`
FROM upstreams u ORDER BY u.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var over []string
	for rows.Next() {
		var name, kind string
		var own, cells int
		if err := rows.Scan(&name, &kind, &own, &cells); err != nil {
			return nil, err
		}
		if own == 0 && (!dev || kind == UpstreamRepo) && cells > MaxUpstreamCells {
			over = append(over, fmt.Sprintf("%s (%d cells)", name, cells))
		}
	}
	return over, rows.Err()
}

// MakeMatrixDue makes due now every mirror whose matrix is the DuckDB versions registered on the
// server (spec 0053 phase 4b: one was registered), those without a list of their own; a development
// build (dev) joins a repository upstream's matrix only, so only those are made due.
func (t *Tx) MakeMatrixDue(ctx context.Context, dev bool) error {
	q, args := `UPDATE upstreams SET next_run_at = ? WHERE mode = ?
AND NOT EXISTS (SELECT 1 FROM upstream_duckdb_versions o WHERE o.upstream_id = upstreams.id)`, []any{t.s.d.timeArg(t.Now()), ModeMirror}
	if dev {
		q, args = q+" AND kind = ?", append(args, UpstreamRepo)
	}
	_, err := t.exec(ctx, q, args...)
	return err
}

// OriginSignature reads an upstream release's original signature (spec 0009: what a passthrough
// channel serves).
func (s *Store) OriginSignature(ctx context.Context, releaseID string) ([]byte, error) {
	var sig []byte
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT origin_signature FROM releases WHERE id = ?"), releaseID).Scan(&sig)
	if err == nil && len(sig) == 0 {
		err = sql.ErrNoRows
	}
	return sig, notFound(err, "original signature")
}

// StartUpstreamRun takes the pending request of an upstream that is active and requested or due
// (runnable false otherwise: paused, or run by another replica meanwhile). It reports whether the
// run is a dry one and whether it was requested, and clears the request, so one that arrives
// during the run is served by the next.
func (t *Tx) StartUpstreamRun(ctx context.Context, id string, scheduled bool) (runnable, dryRun, requested bool, err error) {
	u, err := scanUpstream(t.queryRow(ctx, "SELECT "+upstreamCols+" FROM upstreams WHERE id = ?", id))
	if err != nil {
		return false, false, false, notFound(err, "upstream "+id)
	}
	requested = !u.RequestedAt.IsZero()
	due := scheduled && u.Mode == ModeMirror && !u.NextRunAt.After(t.Now()) // a zero next run: never run
	if u.State != UpstreamActive || u.Mode == ModeBundle || !requested && !due {
		return false, false, false, nil
	}
	_, err = t.exec(ctx, "UPDATE upstreams SET requested_at = NULL, request_dry_run = ? WHERE id = ?", false, id)
	return true, requested && u.RequestDryRun, requested, err
}

// FinishUpstreamRun records a run's result and, when schedule is set, the next scheduled run
// (zero: none), unless the upstream was made due during the run (after started); a dry run leaves
// the schedule.
func (t *Tx) FinishUpstreamRun(ctx context.Context, id, result string, schedule bool, started, next time.Time) error {
	if _, err := t.exec(ctx, "UPDATE upstreams SET last_run = ?, last_run_at = ? WHERE id = ?", result, t.s.d.timeArg(t.Now()), id); err != nil {
		return err
	}
	if !schedule {
		return nil
	}
	_, err := t.exec(ctx, "UPDATE upstreams SET next_run_at = ? WHERE id = ? AND (next_run_at IS NULL OR next_run_at <= ?)",
		t.s.d.nullTimeArg(next), id, t.s.d.timeArg(started))
	return err
}

// Cells reads an upstream's cells, by (DuckDB version, platform, name).
func (t *Tx) Cells(ctx context.Context, upstreamID string) (map[[3]string]UpstreamCell, error) {
	rows, err := t.query(ctx, `SELECT upstream_id, duckdb_version, platform, name, etag, body_hash, outcome, detail, fetched_at
FROM upstream_cells WHERE upstream_id = ?`, upstreamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[3]string]UpstreamCell{}
	for rows.Next() {
		c, err := scanCell(rows)
		if err != nil {
			return nil, err
		}
		out[[3]string{c.DuckDBVersion, c.Platform, c.Name}] = c
	}
	return out, rows.Err()
}

func scanCell(r interface{ Scan(...any) error }) (UpstreamCell, error) {
	var c UpstreamCell
	var etag, hash, detail sql.NullString
	err := r.Scan(&c.UpstreamID, &c.DuckDBVersion, &c.Platform, &c.Name, &etag, &hash, &c.Outcome, &detail, scanTime{&c.FetchedAt})
	c.ETag, c.BodyHash, c.Detail = etag.String, hash.String, detail.String
	return c, err
}

// PutCell records a cell's outcome, whatever its record was (a lazy mirror's cell failed before its
// fetch started: a record without an ETag undoes nothing; a fetch's record is PutCellOver's).
func (t *Tx) PutCell(ctx context.Context, c UpstreamCell) error {
	c = cellBounds(c)
	if _, err := t.exec(ctx, "DELETE FROM upstream_cells WHERE upstream_id = ? AND duckdb_version = ? AND platform = ? AND name = ?",
		c.UpstreamID, c.DuckDBVersion, c.Platform, c.Name); err != nil {
		return err
	}
	_, err := t.exec(ctx, `INSERT INTO upstream_cells (upstream_id, duckdb_version, platform, name, etag, body_hash, outcome, detail, fetched_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.UpstreamID, c.DuckDBVersion, c.Platform, c.Name, nullable(c.ETag), nullable(c.BodyHash),
		c.Outcome, nullable(c.Detail), t.s.d.timeArg(c.FetchedAt))
	return err
}

// cellBounds keeps a record within its columns: an ETag past 256 bytes is not kept (the next fetch
// is unconditional), a detail is cut at 1000 bytes.
func cellBounds(c UpstreamCell) UpstreamCell {
	if len(c.ETag) > 256 {
		c.ETag = ""
	}
	if len(c.Detail) > 1000 {
		c.Detail = strings.ToValidUTF8(c.Detail[:1000], "")
	}
	return c
}

// PutCellOver records a fetch's outcome of a cell over the record the fetch started from (prev; its
// zero value: the cell had none), a compare-and-set on the record's ETag (spec 0053 phase 5b-1, the
// post-PR review): when the stored ETag is no longer prev's (a lift, the trim, the collector, an
// eviction or a purge cleared it meanwhile, or another fetch recorded the cell), or a record appeared
// where prev had none, the newer record stays and nothing is written. A 304 written back so never
// restores an ETag cleared during the fetch. It reports whether it wrote.
func (t *Tx) PutCellOver(ctx context.Context, c, prev UpstreamCell) (bool, error) {
	c = cellBounds(c)
	var res sql.Result
	var err error
	if prev.Outcome == "" {
		res, err = t.exec(ctx, `INSERT INTO upstream_cells (upstream_id, duckdb_version, platform, name, etag, body_hash, outcome, detail, fetched_at)
SELECT ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM upstream_cells WHERE upstream_id = ? AND duckdb_version = ? AND platform = ?
AND name = ?)`, c.UpstreamID, c.DuckDBVersion, c.Platform, c.Name, nullable(c.ETag), nullable(c.BodyHash), c.Outcome, nullable(c.Detail),
			t.s.d.timeArg(c.FetchedAt), c.UpstreamID, c.DuckDBVersion, c.Platform, c.Name)
	} else {
		// the ETag compared NULL-safely: a record without one is matched by IS NULL (prev's was read
		// back from the column, so an ETag the bounds dropped is "" there too)
		q, args := `UPDATE upstream_cells SET etag = ?, body_hash = ?, outcome = ?, detail = ?, fetched_at = ?
WHERE upstream_id = ? AND duckdb_version = ? AND platform = ? AND name = ? AND etag `, []any{nullable(c.ETag), nullable(c.BodyHash), c.Outcome,
			nullable(c.Detail), t.s.d.timeArg(c.FetchedAt), c.UpstreamID, c.DuckDBVersion, c.Platform, c.Name}
		if prev.ETag == "" {
			q += "IS NULL"
		} else {
			q, args = q+"= ?", append(args, prev.ETag)
		}
		res, err = t.exec(ctx, q, args...)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DeleteCell removes a cell (one that left the matrix).
func (t *Tx) DeleteCell(ctx context.Context, upstreamID, duckdbVersion, platform, name string) error {
	_, err := t.exec(ctx, "DELETE FROM upstream_cells WHERE upstream_id = ? AND duckdb_version = ? AND platform = ? AND name = ?",
		upstreamID, duckdbVersion, platform, name)
	return err
}

// ListCells pages an upstream's cells by (DuckDB version, platform, name) after a cursor key,
// optionally of one outcome.
func (t *Tx) ListCells(ctx context.Context, upstreamID, outcome string, after [3]string, limit int) ([]UpstreamCell, error) {
	q := `SELECT upstream_id, duckdb_version, platform, name, etag, body_hash, outcome, detail, fetched_at FROM upstream_cells
WHERE upstream_id = ? AND (duckdb_version > ? OR duckdb_version = ? AND (platform > ? OR platform = ? AND name > ?))`
	args := []any{upstreamID, after[0], after[0], after[1], after[1], after[2]}
	if outcome != "" {
		q += " AND outcome = ?"
		args = append(args, outcome)
	}
	q += " ORDER BY duckdb_version, platform, name"
	rows, err := t.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UpstreamCell
	for len(out) < limit && rows.Next() {
		c, err := scanCell(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ServeChannelByID reads a channel and its tenant by the channel's id.
func (s *Store) ServeChannelByID(ctx context.Context, channelID string) (ServeChannel, error) {
	var tenant, channel string
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT t.name, c.name FROM channels c JOIN tenants t ON t.id = c.tenant_id WHERE c.id = ?"),
		channelID).Scan(&tenant, &channel)
	if err != nil {
		return ServeChannel{}, notFound(err, "channel")
	}
	return s.GetServeChannel(ctx, tenant, channel)
}

// TenantChannelIDs lists the ids of a tenant's channels.
func (t *Tx) TenantChannelIDs(ctx context.Context, tenantID string) ([]string, error) {
	return t.strings(ctx, "SELECT id FROM channels WHERE tenant_id = ? ORDER BY id", tenantID)
}

// ChannelsTaking lists the ids of the channels that take a source, whatever their tenant (spec 0053
// phase 5b-6: an upstream's change renews their snapshots): those that follow it, have a rule naming
// it, or hold a release of it; a deleting tenant's left out. By id.
func (t *Tx) ChannelsTaking(ctx context.Context, source string) ([]string, error) {
	return t.strings(ctx, `SELECT c.id FROM channels c JOIN tenants tn ON tn.id = c.tenant_id WHERE tn.deleting_at IS NULL AND `+
		takingSource+` ORDER BY c.id`, source, source, source)
}

// takingSource is the condition that a channel c takes a source (three arguments, the source each
// time): it follows it, has a rule naming it, or holds a release of it.
const takingSource = `(EXISTS (SELECT 1 FROM channel_follows f WHERE f.channel_id = c.id AND f.source = ?)
 OR EXISTS (SELECT 1 FROM channel_sources cs WHERE cs.channel_id = c.id AND cs.source = ?)
 OR EXISTS (SELECT 1 FROM releases r WHERE r.channel_id = c.id AND r.source = ?))`

// UpstreamChannel is a channel that takes an upstream (UpstreamChannels): its tenant's and its own
// name, its follow's mode (RuleAuto or RuleManual; "" when it does not follow the upstream), and its
// counts of the rules naming the upstream that are its own (RuleAuto or RuleManual; a follow's, mode
// RuleFollow, only once the channel no longer follows the source: RemoveFollow keeps them, acting as
// manual) and of its releases of it (any state).
type UpstreamChannel struct {
	ChannelID, Tenant, Channel string
	Follow                     string
	Rules, Releases            int64
}

// UpstreamChannels lists the channels of any tenant that take an upstream's source (spec 0053 phase
// 5c-2, P35: ChannelsTaking's three clauses, with names and counts), a deleting tenant's left out:
// by channel id, after the id after ("" for the first), at most limit. A removed upstream's source
// has rules and releases still, no follow (its removal dropped them).
func (s *Store) UpstreamChannels(ctx context.Context, source, after string, limit int) ([]UpstreamChannel, error) {
	var out []UpstreamChannel
	err := s.eachRow(ctx, `SELECT c.id, tn.name, c.name,
 (SELECT f.mode FROM channel_follows f WHERE f.channel_id = c.id AND f.source = ?),
 (SELECT COUNT(*) FROM channel_sources cs WHERE cs.channel_id = c.id AND cs.source = ? AND (cs.mode <> ?
  OR NOT EXISTS (SELECT 1 FROM channel_follows f2 WHERE f2.channel_id = c.id AND f2.source = cs.source))),
 (SELECT COUNT(*) FROM releases r WHERE r.channel_id = c.id AND r.source = ?)
 FROM channels c JOIN tenants tn ON tn.id = c.tenant_id WHERE tn.deleting_at IS NULL AND c.id > ? AND `+takingSource+
		` ORDER BY c.id`+s.limit(limit), []any{source, source, RuleFollow, source, after, source, source, source},
		func(sc func(...any) error) error {
			var c UpstreamChannel
			var mode sql.NullString
			if err := sc(&c.ChannelID, &c.Tenant, &c.Channel, &mode, &c.Rules, &c.Releases); err != nil {
				return err
			}
			c.Follow = mode.String
			out = append(out, c)
			return nil
		})
	return out, err
}

// PullThrough is what serving needs about an upstream a channel takes names from, to offer a miss to
// a pull-through upstream (spec 0009 phase 2) or a lazy mirror (spec 0032), decided without the
// database (it is part of the channel's snapshot). Spec 0053 phase 4b: an upstream fills the
// catalogue, and a channel asks one it follows, or one a rule of the channel names.
type PullThrough struct {
	UpstreamID       string
	Platforms, Names map[string]bool
	Any              bool // "*": any name no upstream the channel follows lists, but an alias
	Lazy             bool // a lazy mirror: a miss is an ask
	// Asks says a miss may be offered to it: an active pull-through upstream or lazy mirror. An eager
	// mirror, a bundle-mode or a paused upstream the channel follows is listed too: the first upstream
	// the channel follows that lists a name decides it, and when that one does not ask, nothing is
	// asked.
	Asks bool
	// Followed says the channel follows the upstream; Ruled are the names a rule of the channel with a
	// mode names it for.
	Followed bool
	Ruled    map[string]bool
	// Versions are the DuckDB versions of the upstream's matrix (spec 0053 phase 4b: its own list, or
	// the server's registered versions, a development build's for a repository upstream only)
	Versions map[string]bool
}

// Fetches reports whether the upstream fetches the cell: a platform and a DuckDB version of its
// matrix.
func (p PullThrough) Fetches(version, platform string) bool {
	return p.Platforms[platform] && p.Versions[version]
}

// ChannelPullThrough reads the upstreams a channel takes names from (spec 0053 phase 4b): those it
// follows, in the follows' order (the first set first), then the active pull-through upstreams and
// lazy mirrors only a rule of the channel names; and every name an upstream the channel
// follows lists or discovered (an explicit entry wins over "*"). A channel with a hold asks none
// (spec 0033: what they fetch would wait for the hold).
func (s *Store) ChannelPullThrough(ctx context.Context, channelID string) ([]PullThrough, map[string]bool, error) {
	var out []PullThrough
	listed := map[string]bool{}
	err := s.InTx(ctx, "", func(tx *Tx) error {
		out, listed = nil, map[string]bool{}
		var hold int64
		if err := tx.queryRow(ctx, "SELECT hold_seconds FROM channels WHERE id = ?", channelID).Scan(&hold); err != nil || hold > 0 {
			return err
		}
		follows, err := tx.FollowsTx(ctx, channelID)
		if err != nil {
			return err
		}
		ruled := map[string]map[string]bool{} // source → the names its rules name
		rows, err := tx.query(ctx, "SELECT source, name FROM channel_sources WHERE channel_id = ? AND source LIKE ?",
			channelID, SourceUpstreamPrefix+"%")
		if err != nil {
			return err
		}
		for rows.Next() {
			var src, name string
			if err := rows.Scan(&src, &name); err != nil {
				rows.Close()
				return err
			}
			if ruled[src] == nil {
				ruled[src] = map[string]bool{}
			}
			ruled[src][name] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		followed := map[string]bool{}
		var sources []string
		for _, f := range follows {
			if strings.HasPrefix(f.Source, SourceUpstreamPrefix) {
				followed[f.Source] = true
				sources = append(sources, f.Source)
			}
		}
		for _, src := range slices.Sorted(maps.Keys(ruled)) {
			if !followed[src] {
				sources = append(sources, src)
			}
		}
		for _, src := range sources {
			u, err := tx.GetUpstreamByID(ctx, strings.TrimPrefix(src, SourceUpstreamPrefix))
			if errors.Is(err, ErrNotFound) {
				continue // a removed upstream's rule
			}
			if err != nil {
				return err
			}
			asks := u.State == UpstreamActive && (u.Mode == ModePullThrough || u.Mode == ModeMirror && u.FetchMode == FetchLazy)
			if !followed[src] && !asks {
				continue
			}
			p := PullThrough{UpstreamID: u.ID, Platforms: map[string]bool{}, Names: map[string]bool{},
				Lazy: u.Mode == ModeMirror, Asks: asks, Followed: followed[src], Ruled: ruled[src], Versions: map[string]bool{}}
			for _, x := range u.Platforms {
				p.Platforms[x] = true
			}
			versions, err := tx.MatrixVersions(ctx, u) // never a development build to DuckDB's repositories
			if err != nil {
				return err
			}
			for _, v := range versions {
				p.Versions[v] = true
			}
			// a mirror's "*" is the names it discovered (spec 0039); a pull-through's, any name
			for _, e := range u.Names() {
				if e.Name == "*" {
					p.Any = true
					continue
				}
				p.Names[e.Name] = true
				if followed[src] {
					listed[e.Name] = true
				}
			}
			out = append(out, p)
		}
		return nil
	})
	return out, listed, err
}

// GetCell reads one cell (ErrNotFound for none).
func (t *Tx) GetCell(ctx context.Context, upstreamID, duckdbVersion, platform, name string) (UpstreamCell, error) {
	c, err := scanCell(t.queryRow(ctx, `SELECT upstream_id, duckdb_version, platform, name, etag, body_hash, outcome, detail, fetched_at
FROM upstream_cells WHERE upstream_id = ? AND duckdb_version = ? AND platform = ? AND name = ?`, upstreamID, duckdbVersion, platform, name))
	return c, notFound(err, "cell")
}

// CellOutcomes counts the upstream cells per outcome (metrics).
func (s *Store) CellOutcomes(ctx context.Context) (map[string]int64, error) {
	out := map[string]int64{}
	err := s.eachRow(ctx, "SELECT outcome, COUNT(*) FROM upstream_cells GROUP BY outcome", nil, func(sc func(...any) error) error {
		var o string
		var n int64
		if err := sc(&o, &n); err != nil {
			return err
		}
		out[o] = n
		return nil
	})
	return out, err
}

// UpstreamVisibility is an upstream's visibility now; ok is false for a removed one (spec 0053: a
// mirror's build is as its upstream is now).
func (s *Store) UpstreamVisibility(ctx context.Context, id string) (vis string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, s.d.rebind("SELECT visibility FROM upstreams WHERE id = ?"), id).Scan(&vis)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return vis, err == nil, err
}

// UpstreamVisibility is the transactional form.
func (t *Tx) UpstreamVisibility(ctx context.Context, id string) (vis string, ok bool, err error) {
	err = t.queryRow(ctx, "SELECT visibility FROM upstreams WHERE id = ?", id).Scan(&vis)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return vis, err == nil, err
}

// PassthroughUpstream checks that an upstream may be a passthrough channel's one follow (spec 0053):
// a duckdb-core upstream (DuckDB checks a core-typed repository against its core keys only), an eager
// mirror or a bundle-mode one (a passthrough channel's callers carry no token: none would ask a lazy
// mirror or a pull-through upstream), public.
func PassthroughUpstream(u Upstream) error {
	switch {
	case u.Kind != UpstreamCore:
		return fmt.Errorf("%w: a passthrough channel follows a duckdb-core upstream, not %s", ErrInvalid, u.Kind)
	case u.Mode == ModePullThrough || u.Mode == ModeMirror && u.FetchMode == FetchLazy:
		return fmt.Errorf("%w: a passthrough channel follows an eager mirror or a bundle-mode upstream: its requests carry no token, so no one could ask", ErrInvalid)
	case u.Visibility != Public:
		return fmt.Errorf("%w: a passthrough channel's releases are public: its upstream must be", ErrInvalid)
	}
	return nil
}
