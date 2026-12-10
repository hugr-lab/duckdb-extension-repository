package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
)

// How a licence arrived (spec 0012): a tenant's row is an import, a server row an upstream's (spec
// 0053 phase 5b-3: its relay, or a bundle imported through it). Each is the row's level.
const (
	LicenseImport   = "import"   // an administrator's import
	LicenseUpstream = "upstream" // relayed from an upstream, or brought by a bundle
)

// A licence's level (spec 0053 phase 5b-3): a tenant's own row, or a server row every tenant whose
// channel serves the entry serves, a tenant's own row of the entry winning there while it counts.
const (
	LevelTenant = "tenant"
	LevelServer = "server"
)

// License is a licence for a package (spec 0012; spec 0034: per type and name) in a catalogue entry
// (spec 0035: Entry, the entry's source, upstream:<id> or tenant:<id>): its verified claims, and the
// token as received. TenantID is the tenant whose row it is, "" for a server row (spec 0053 phase
// 5b-3), which is how it arrived (Source) and names the upstream it came through by its entry
// (Upstream).
type License struct {
	ID                              string
	TenantID, PackageType, Name     string
	Entry                           string
	LicenseID, Issuer               string
	HolderID, Holder, Plan          string
	Token, Key                      string
	IssuedAt, ExpiresAt, GraceUntil int64  // seconds since the epoch
	Visibility                      string // Private or Public
	Actor                           string
	UpdatedAt                       time.Time
	Version                         int64
}

// Level is the licence's level: LevelTenant or LevelServer.
func (l License) Level() string {
	if l.TenantID == "" {
		return LevelServer
	}
	return LevelTenant
}

// Source is how the licence arrived: an import (a tenant's row) or an upstream's (a server row).
func (l License) Source() string {
	if l.TenantID == "" {
		return LicenseUpstream
	}
	return LicenseImport
}

// Upstream is the id of the upstream a server row came through, its entry's; "" for a tenant's row.
func (l License) Upstream() string {
	if id, ok := strings.CutPrefix(l.Entry, SourceUpstreamPrefix); ok && l.TenantID == "" {
		return id
	}
	return ""
}

// LicenseLock orders the changes of a tenant's licences.
func LicenseLock(tenantID string) string { return "kista/licenses/" + tenantID }

// ServerLicenseLock orders the changes of an entry's server rows (spec 0053 phase 5b-3): every write
// of a server row touches one entry, and a relay or a bundle's target is one upstream's. A caller
// taking a tenant's licence lock too takes it first.
func ServerLicenseLock(entry string) string { return "kista/licenses/server/" + entry }

// LicenseSyncLock orders the writes of an upstream's relay state (a request and a run's end may
// both create its row).
func LicenseSyncLock(upstreamID string) string { return "kista/license-sync/" + upstreamID }

// LicenseRelayLease is the lease an upstream's relay run holds (spec 0012).
func LicenseRelayLease(upstreamID string) string { return "kista/licenses/upstream/" + upstreamID }

const licenseCols = `id, tenant_id, package_type, name, entry_source, license_id, issuer, holder_id, holder, plan_name, token, key_fp,
issued_at, expires_at, grace_until, visibility, actor, updated_at, version`

func scanLicense(r interface{ Scan(...any) error }) (License, error) {
	var l License
	var tid sql.NullString
	err := r.Scan(&l.ID, &tid, &l.PackageType, &l.Name, &l.Entry, &l.LicenseID, &l.Issuer, &l.HolderID, &l.Holder, &l.Plan, &l.Token, &l.Key,
		&l.IssuedAt, &l.ExpiresAt, &l.GraceUntil, &l.Visibility, &l.Actor, scanTime{&l.UpdatedAt}, &l.Version)
	l.TenantID = tid.String
	return l, err
}

// levelOf is the condition of a level's rows: a tenant's (tenant_id = ?, its one argument), or the
// server's for "" (tenant_id IS NULL, none).
func levelOf(tenantID string) (string, []any) {
	if tenantID == "" {
		return "tenant_id IS NULL", nil
	}
	return "tenant_id = ?", []any{tenantID}
}

// GetLicense reads a level's licence for a package (type, name) in an entry (spec 0035): the
// tenant's row, or the server row for tenantID "".
func (t *Tx) GetLicense(ctx context.Context, tenantID, packageType, name, entry string) (License, error) {
	lv, args := levelOf(tenantID)
	l, err := scanLicense(t.queryRow(ctx, "SELECT "+licenseCols+" FROM licenses WHERE "+lv+" AND package_type = ? AND name = ? AND entry_source = ?",
		append(args, packageType, name, entry)...))
	return l, notFound(err, "licence "+name)
}

// candidates reads the licences a tenant may serve of a package type (spec 0053 phase 5b-3): its own
// rows, and the server rows (phase 5b-6: every one, an upstream being the server's, which any tenant's
// channel may serve), two reads joined by UNION ALL, each by its level's index; filter (with its
// args) narrows both. They come by name and entry, the tenant's row of an entry before the server
// row: which of them a tenant serves is the first that counts, the caller's to decide.
func candidates(ctx context.Context, query queryFn, tenantID, packageType, filter string, args ...any) ([]License, error) {
	all := append([]any{tenantID, packageType}, args...)
	all = append(append(all, packageType), args...)
	rows, err := query(ctx, "SELECT "+licenseCols+" FROM licenses WHERE tenant_id = ? AND package_type = ?"+filter+
		" UNION ALL SELECT "+licenseCols+" FROM licenses WHERE tenant_id IS NULL AND package_type = ?"+filter, all...)
	if err != nil {
		return nil, err
	}
	ls, err := scanLicenses(rows)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(ls, func(a, b License) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Entry, b.Entry), strings.Compare(b.TenantID, a.TenantID))
	})
	return ls, nil
}

// EntryLicenses reads, outside a transaction, the licences a tenant may serve of a package (type,
// name) in an entry (the DuckDB routes: a channel serves its type's licences, of the entry it serves
// the name from): its own row first, then the entry's server row (spec 0053 phase 5b-3).
func (s *Store) EntryLicenses(ctx context.Context, tenantID, packageType, name, entry string) ([]License, error) {
	return candidates(ctx, s.query, tenantID, packageType, " AND name = ? AND entry_source = ?", name, entry)
}

// NameLicenses lists the licences of a package (type, name) a tenant may serve, by entry: its
// candidates (its rows, and the server rows, its own first).
func (t *Tx) NameLicenses(ctx context.Context, tenantID, packageType, name string) ([]License, error) {
	return candidates(ctx, t.query, tenantID, packageType, " AND name = ?", name)
}

// LaterLicenses lists a level's licences (a tenant's rows, or the server rows for "") of a package
// (type, name) in an entry, from issuer for holderID, issued later than issuedAt (spec 0053: what
// makes a licence older, within its entry and level). It compares the issuer and the holder here,
// byte for byte: SQL Server's comparison ignores trailing spaces. Whether each still counts (its key,
// its grace) is the caller's to decide.
func (t *Tx) LaterLicenses(ctx context.Context, tenantID, packageType, name, entry, issuer, holderID string, issuedAt int64) ([]License, error) {
	lv, args := levelOf(tenantID)
	ls, err := t.licenses(ctx, "SELECT "+licenseCols+" FROM licenses WHERE "+lv+` AND package_type = ? AND name = ? AND entry_source = ?
AND issued_at > ?`, append(args, packageType, name, entry, issuedAt)...)
	if err != nil {
		return nil, err
	}
	out := ls[:0]
	for _, l := range ls {
		if l.Issuer == issuer && l.HolderID == holderID {
			out = append(out, l)
		}
	}
	return out, nil
}

func (t *Tx) licenses(ctx context.Context, q string, args ...any) ([]License, error) {
	rows, err := t.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return scanLicenses(rows)
}

func scanLicenses(rows *sql.Rows) ([]License, error) {
	defer rows.Close()
	var out []License
	for rows.Next() {
		l, err := scanLicense(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ListLicenses lists the licences of a type a tenant may serve, by name and entry: its candidates
// (spec 0053 phase 5b-3: its rows and the server rows of its sources' entries, its own first in an
// entry). The server rows alone are ServerLicenses.
func (s *Store) ListLicenses(ctx context.Context, tenantID, packageType string) ([]License, error) {
	return candidates(ctx, s.query, tenantID, packageType, "")
}

// ServerLicenses lists the server rows of a package type (spec 0053 phase 5b-3), of one entry
// ("": every entry), by entry and name, as ux_licenses_server orders them.
func (s *Store) ServerLicenses(ctx context.Context, packageType, entry string) ([]License, error) {
	q, args := "SELECT "+licenseCols+" FROM licenses WHERE tenant_id IS NULL", []any{}
	if entry != "" {
		q, args = q+" AND entry_source = ?", append(args, entry)
	}
	rows, err := s.query(ctx, q+" AND package_type = ? ORDER BY entry_source, name", append(args, packageType)...)
	if err != nil {
		return nil, err
	}
	return scanLicenses(rows)
}

// PutLicense stores a licence in its entry and level (spec 0035; spec 0053 phase 5b-3: a tenant's
// row, or a server row for an empty TenantID): a new row, or a replacement of the row at version
// expected (ErrConflict otherwise; 0 when there is none), its ID set either way. The caller holds
// the level's licence lock (LicenseLock, ServerLicenseLock) and has verified the licence.
func (t *Tx) PutLicense(ctx context.Context, l *License, expected int64) error {
	if l.PackageType == "" {
		l.PackageType = pkgtype.Default
	}
	if !pkgtype.Known(l.PackageType) {
		return fmt.Errorf("%w: package type %q", ErrInvalid, l.PackageType)
	}
	if !ValidLicenseEntry(l.Entry) {
		return fmt.Errorf("%w: a licence's entry %q", ErrInvalid, l.Entry)
	}
	l.UpdatedAt = t.Now()
	if expected == 0 {
		l.ID, l.Version = NewID(), 1
		_, err := t.exec(ctx, "INSERT INTO licenses ("+licenseCols+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			l.ID, nullable(l.TenantID), l.PackageType, l.Name, l.Entry, l.LicenseID, l.Issuer, l.HolderID, l.Holder, l.Plan, l.Token, l.Key,
			l.IssuedAt, l.ExpiresAt, l.GraceUntil, l.Visibility, l.Actor, t.s.d.timeArg(l.UpdatedAt), l.Version)
		if err := t.s.mapErr(err, "licence "+l.Name); errors.Is(err, ErrExists) {
			return ErrConflict
		} else if err != nil {
			return err
		}
		return nil
	}
	lv, args := levelOf(l.TenantID)
	key := append(args, l.PackageType, l.Name, l.Entry)
	if err := t.cas(ctx, `UPDATE licenses SET license_id = ?, issuer = ?, holder_id = ?, holder = ?, plan_name = ?, token = ?, key_fp = ?,
issued_at = ?, expires_at = ?, grace_until = ?, visibility = ?, actor = ?, updated_at = ?, version = version + 1
WHERE `+lv+` AND package_type = ? AND name = ? AND entry_source = ? AND version = ?`,
		append([]any{l.LicenseID, l.Issuer, l.HolderID, l.Holder, l.Plan, l.Token, l.Key, l.IssuedAt, l.ExpiresAt, l.GraceUntil, l.Visibility,
			l.Actor, t.s.d.timeArg(l.UpdatedAt)}, append(key, expected)...),
		func() { l.Version = expected + 1 }); err != nil {
		return err
	}
	// the replaced row's id: l is built anew from the licence it stores
	return t.queryRow(ctx, "SELECT id FROM licenses WHERE "+lv+" AND package_type = ? AND name = ? AND entry_source = ?", key...).Scan(&l.ID)
}

// SetLicenseVisibility changes a licence's visibility (compare-and-set on its version).
func (t *Tx) SetLicenseVisibility(ctx context.Context, l *License, visibility, actor string, expected int64) error {
	now := t.Now()
	return t.cas(ctx, `UPDATE licenses SET visibility = ?, actor = ?, updated_at = ?, version = version + 1 WHERE id = ? AND version = ?`,
		[]any{visibility, actor, t.s.d.timeArg(now), l.ID, expected},
		func() { l.Visibility, l.Actor, l.UpdatedAt, l.Version = visibility, actor, now, expected+1 })
}

// DeleteLicense removes a licence (compare-and-set on its version; 0 skips the check).
func (t *Tx) DeleteLicense(ctx context.Context, l License, expected int64) error {
	if expected == 0 {
		expected = l.Version
	}
	return t.cas(ctx, "DELETE FROM licenses WHERE id = ? AND version = ?", []any{l.ID, expected}, func() {})
}

// UpstreamLicenses lists the server rows an upstream governs (spec 0035; spec 0053 phase 5b-3): those
// of its own entry, written by its relay or a bundle imported through it. A tenant's import there is
// the tenant's, and another entry's row that entry's.
func (t *Tx) UpstreamLicenses(ctx context.Context, upstreamID string) ([]License, error) {
	return t.licenses(ctx, "SELECT "+licenseCols+" FROM licenses WHERE tenant_id IS NULL AND entry_source = ? ORDER BY package_type, name",
		UpstreamSource(upstreamID))
}

// ExpiredLicenses lists, in every level (a tenant's rows and the server rows), the licences whose
// grace ended before now (seconds), of the types this binary knows.
func (s *Store) ExpiredLicenses(ctx context.Context, now int64) ([]License, error) {
	rows, err := s.query(ctx, "SELECT "+licenseCols+" FROM licenses WHERE grace_until <= ? ORDER BY tenant_id, package_type, name, entry_source", now)
	if err != nil {
		return nil, err
	}
	ls, err := scanLicenses(rows)
	out := ls[:0]
	for _, l := range ls {
		if pkgtype.Known(l.PackageType) {
			out = append(out, l)
		}
	}
	return out, err
}

// SourceTenantOf is the tenant a source is (SourceTenant: a tenant's own source's, spec 0053 phase
// 5b-6; "" for an upstream's, the server's), deleted or not, and whether it is writable (not being
// deleted), the tenant's row read with a shared lock as a write in it would.
func (t *Tx) SourceTenantOf(ctx context.Context, source string) (tenantID string, writable bool, err error) {
	tid := SourceTenant(source)
	if tid == "" {
		return "", false, nil
	}
	switch err := t.WritableTenant(ctx, tid, false); {
	case errors.Is(err, ErrDeleting), errors.Is(err, ErrNotFound):
		return tid, false, nil
	case err != nil:
		return "", false, err
	}
	return tid, true, nil
}

// TenantsServing lists, by id, the tenants whose channels take an entry's name (spec 0053 phase 5b-6:
// where a server licence row's changes are told): a channel of the type that follows the source, has
// a rule of the name naming it, or holds a release of it; a tenant whose deletion started left out.
func (t *Tx) TenantsServing(ctx context.Context, packageType, source, name string) ([]string, error) {
	return t.strings(ctx, `SELECT DISTINCT c.tenant_id FROM channels c JOIN tenants tn ON tn.id = c.tenant_id
WHERE tn.deleting_at IS NULL AND c.package_type = ? AND (
 EXISTS (SELECT 1 FROM channel_follows f WHERE f.channel_id = c.id AND f.source = ?)
 OR EXISTS (SELECT 1 FROM channel_sources cs WHERE cs.channel_id = c.id AND cs.source = ? AND cs.name = ?)
 OR EXISTS (SELECT 1 FROM releases r WHERE r.channel_id = c.id AND r.source = ? AND r.name = ?)) ORDER BY c.tenant_id`,
		packageType, source, source, name, source, name)
}

// LicenseSync is an upstream's licence relay state.
type LicenseSync struct {
	UpstreamID             string
	RequestedAt, LastRunAt time.Time
	LastResult             string // JSON
}

// GetLicenseSync reads an upstream's relay state (zero LastRunAt: never run).
func (s *Store) GetLicenseSync(ctx context.Context, upstreamID string) (LicenseSync, error) {
	ls := LicenseSync{UpstreamID: upstreamID}
	var res sql.NullString
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT requested_at, last_run_at, last_result FROM license_syncs WHERE upstream_id = ?"),
		upstreamID).Scan(scanTime{&ls.RequestedAt}, scanTime{&ls.LastRunAt}, &res)
	if errors.Is(err, sql.ErrNoRows) {
		return ls, nil
	}
	ls.LastResult = res.String
	return ls, err
}

// RequestLicenseSync asks for a relay run of an upstream now.
func (t *Tx) RequestLicenseSync(ctx context.Context, upstreamID string) error {
	now := t.s.d.timeArg(t.Now())
	res, err := t.exec(ctx, "UPDATE license_syncs SET requested_at = ? WHERE upstream_id = ?", now, upstreamID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	_, err = t.exec(ctx, "INSERT INTO license_syncs (upstream_id, requested_at) VALUES (?, ?)", upstreamID, now)
	return t.s.mapErr(err, "licence sync")
}

const dueLicenseSyncs = `SELECT u.id FROM upstreams u LEFT JOIN license_syncs l ON l.upstream_id = u.id
WHERE u.kind = 'repository' AND u.mode <> 'bundle' AND u.state = 'active' AND u.credential IS NOT NULL
AND (l.requested_at IS NOT NULL OR l.last_run_at IS NULL OR l.last_run_at <= ?)`

// DueLicenseSyncs lists the upstreams whose relay is due: a repository upstream with a credential,
// active (spec 0053 phase 5b-6: the server's, of no tenant), whose run was requested or whose last
// run is older than interval (or never ran).
func (s *Store) DueLicenseSyncs(ctx context.Context, now time.Time, interval time.Duration) ([]string, error) {
	rows, err := s.query(ctx, dueLicenseSyncs+" ORDER BY u.id", s.d.timeArg(now.Add(-interval)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// LicenseSyncDue reports whether one upstream's relay is due (DueLicenseSyncs' rule): a run checks
// again once it holds the lease, so a run another replica just finished is not repeated.
func (s *Store) LicenseSyncDue(ctx context.Context, upstreamID string, now time.Time, interval time.Duration) (bool, error) {
	var id string
	err := s.db.QueryRowContext(ctx, s.d.rebind(dueLicenseSyncs+" AND u.id = ?"), s.d.timeArg(now.Add(-interval)), upstreamID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// FinishLicenseSync records a relay run's end: its result, and a request made before it started
// cleared.
func (t *Tx) FinishLicenseSync(ctx context.Context, upstreamID, result string, started time.Time) error {
	now := t.s.d.timeArg(t.Now())
	res, err := t.exec(ctx, `UPDATE license_syncs SET last_run_at = ?, last_result = ?,
requested_at = CASE WHEN requested_at <= ? THEN NULL ELSE requested_at END WHERE upstream_id = ?`,
		now, result, t.s.d.timeArg(started), upstreamID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	_, err = t.exec(ctx, "INSERT INTO license_syncs (upstream_id, last_run_at, last_result) VALUES (?, ?, ?)",
		upstreamID, now, result)
	return t.s.mapErr(err, "licence sync")
}

// UpstreamName is an upstream source's name, as a server row's answers name its upstream (spec 0053
// phase 5b-3), and whether it is removed (phase 5b-5: its name may be another upstream's now).
type UpstreamName struct {
	Name    string
	Removed bool
}

// UpstreamNames reads the names of upstream sources by id, removed ones included (their rows stay),
// in one query per 500 ids: a server rows' answer names each row's upstream without a read per row.
func (s *Store) UpstreamNames(ctx context.Context, ids []string) (map[string]UpstreamName, error) {
	out := map[string]UpstreamName{}
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	for len(ids) > 0 {
		n := min(len(ids), 500)
		args := make([]any, n)
		for i, id := range ids[:n] {
			args[i] = id
		}
		rows, err := s.query(ctx, "SELECT so.id, so.name, CASE WHEN so.removed_at IS NULL THEN 0 ELSE 1 END "+
			"FROM sources so WHERE so.kind = 'upstream' AND so.id IN ("+marks(n)+")", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			var un UpstreamName
			var removed int
			if err := rows.Scan(&id, &un.Name, &removed); err != nil {
				rows.Close()
				return nil, err
			}
			un.Removed = removed == 1
			out[id] = un
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		ids = ids[n:]
	}
	return out, nil
}
