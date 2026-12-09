package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
)

// How a licence arrived (spec 0012): a tenant's row is an import, a server row an upstream's (spec
// 0053 phase 5b-3: its relay, or a bundle imported through it).
const (
	LicenseImport   = "import"   // an administrator's import
	LicenseUpstream = "upstream" // relayed from an upstream, or brought by a bundle
)

// A licence's level (spec 0053 phase 5b-3): a tenant's own row, or a server row every tenant whose
// channel serves the entry serves, a tenant's own row of the entry winning there.
const (
	LevelTenant = "tenant"
	LevelServer = "server"
)

// License is a licence for a package (spec 0012; spec 0034: per type and name) in a catalogue entry
// (spec 0035: Entry, the entry's source, upstream:<id> or tenant:<id>): its verified claims, and the
// token as received. TenantID is the tenant whose row it is, "" for a server row (spec 0053 phase
// 5b-3). Source is how it arrived.
type License struct {
	ID                              string
	TenantID, PackageType, Name     string
	Entry                           string
	LicenseID, Issuer               string
	HolderID, Holder, Plan          string
	Token, Key                      string
	IssuedAt, ExpiresAt, GraceUntil int64 // seconds since the epoch
	Source, UpstreamID              string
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

// LicenseLock orders the changes of a tenant's licences, or of the server rows ("", spec 0053 phase
// 5b-3).
func LicenseLock(tenantID string) string {
	if tenantID == "" {
		return "kista/licenses/server"
	}
	return "kista/licenses/" + tenantID
}

// LicenseSyncLock orders the writes of an upstream's relay state (a request and a run's end may
// both create its row).
func LicenseSyncLock(upstreamID string) string { return "kista/license-sync/" + upstreamID }

// LicenseRelayLease is the lease an upstream's relay run holds (spec 0012).
func LicenseRelayLease(upstreamID string) string { return "kista/licenses/upstream/" + upstreamID }

const licenseCols = `id, tenant_id, package_type, name, entry_source, license_id, issuer, holder_id, holder, plan_name, token, key_fp,
issued_at, expires_at, grace_until, source, upstream_id, visibility, actor, updated_at, version`

func scanLicense(r interface{ Scan(...any) error }) (License, error) {
	var l License
	var tid, up sql.NullString
	err := r.Scan(&l.ID, &tid, &l.PackageType, &l.Name, &l.Entry, &l.LicenseID, &l.Issuer, &l.HolderID, &l.Holder, &l.Plan, &l.Token, &l.Key,
		&l.IssuedAt, &l.ExpiresAt, &l.GraceUntil, &l.Source, &up, &l.Visibility, &l.Actor, scanTime{&l.UpdatedAt}, &l.Version)
	l.TenantID, l.UpstreamID = tid.String, up.String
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

// servedBy is the condition, on licenses l, of the licences a tenant serves (spec 0053 phase 5b-3):
// its own rows, and the server rows of its sources' entries (until 5b-6 its upstreams', the only
// sources a server row names) that no row of its own holds. Three placeholders, the tenant's id each.
func (d *Dialect) servedBy() string {
	return `(l.tenant_id = ? OR l.tenant_id IS NULL AND l.entry_source IN ` + d.sourcesOf("?") + ` AND NOT EXISTS (SELECT 1 FROM licenses o
WHERE o.tenant_id = ? AND o.package_type = l.package_type AND o.name = l.name AND o.entry_source = l.entry_source))`
}

// GetLicense reads a level's licence for a package (type, name) in an entry (spec 0035): the
// tenant's row, or the server row for tenantID "".
func (t *Tx) GetLicense(ctx context.Context, tenantID, packageType, name, entry string) (License, error) {
	lv, args := levelOf(tenantID)
	l, err := scanLicense(t.queryRow(ctx, "SELECT "+licenseCols+" FROM licenses WHERE "+lv+" AND package_type = ? AND name = ? AND entry_source = ?",
		append(args, packageType, name, entry)...))
	return l, notFound(err, "licence "+name)
}

// ServedLicense reads the licence a tenant serves for a package (type, name) in an entry, outside a
// transaction (the DuckDB routes: a channel serves its type's licences, of the entry it serves the
// name from): the tenant's own row, else the server row (spec 0053 phase 5b-3).
func (s *Store) ServedLicense(ctx context.Context, tenantID, packageType, name, entry string) (License, error) {
	l, err := scanLicense(s.db.QueryRowContext(ctx, s.d.rebind("SELECT "+licenseCols+" FROM licenses l WHERE "+s.d.servedBy()+
		" AND package_type = ? AND name = ? AND entry_source = ?"), tenantID, tenantID, tenantID, packageType, name, entry))
	return l, notFound(err, "licence "+name)
}

// NameLicenses lists the licences of a package (type, name) a level holds, one per entry, by entry:
// those a tenant serves (its rows and the server rows it serves), or the server rows for tenantID "".
func (t *Tx) NameLicenses(ctx context.Context, tenantID, packageType, name string) ([]License, error) {
	where, args := t.s.levelLicenses(tenantID)
	return t.licenses(ctx, "SELECT "+licenseCols+" FROM licenses l WHERE "+where+" AND package_type = ? AND name = ? ORDER BY entry_source",
		append(args, packageType, name)...)
}

// levelLicenses is the condition of the licences a level lists: those a tenant serves (servedBy), or
// the server rows for "".
func (s *Store) levelLicenses(tenantID string) (string, []any) {
	if tenantID == "" {
		return levelOf("")
	}
	return s.d.servedBy(), []any{tenantID, tenantID, tenantID}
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

// ListLicenses lists the licences of a type a level holds by name and entry: those a tenant serves
// (its rows and the server rows it serves, spec 0053 phase 5b-3), or the server rows for tenantID "".
func (s *Store) ListLicenses(ctx context.Context, tenantID, packageType string) ([]License, error) {
	where, args := s.levelLicenses(tenantID)
	rows, err := s.query(ctx, "SELECT "+licenseCols+" FROM licenses l WHERE "+where+" AND package_type = ? ORDER BY name, entry_source",
		append(args, packageType)...)
	if err != nil {
		return nil, err
	}
	return scanLicenses(rows)
}

// PutLicense stores a licence in its entry and level (spec 0035; spec 0053 phase 5b-3: a tenant's
// row, or a server row for an empty TenantID): a new row (its ID set), or a replacement of the row at
// version expected (ErrConflict otherwise; 0 when there is none). The caller holds the level's
// licence lock and has verified the licence.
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
		_, err := t.exec(ctx, "INSERT INTO licenses ("+licenseCols+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			l.ID, nullable(l.TenantID), l.PackageType, l.Name, l.Entry, l.LicenseID, l.Issuer, l.HolderID, l.Holder, l.Plan, l.Token, l.Key,
			l.IssuedAt, l.ExpiresAt, l.GraceUntil, l.Source, nullable(l.UpstreamID), l.Visibility, l.Actor, t.s.d.timeArg(l.UpdatedAt), l.Version)
		if err := t.s.mapErr(err, "licence "+l.Name); errors.Is(err, ErrExists) {
			return ErrConflict
		} else if err != nil {
			return err
		}
		return nil
	}
	lv, args := levelOf(l.TenantID)
	return t.cas(ctx, `UPDATE licenses SET license_id = ?, issuer = ?, holder_id = ?, holder = ?, plan_name = ?, token = ?, key_fp = ?,
issued_at = ?, expires_at = ?, grace_until = ?, source = ?, upstream_id = ?, visibility = ?, actor = ?, updated_at = ?, version = version + 1
WHERE `+lv+` AND package_type = ? AND name = ? AND entry_source = ? AND version = ?`,
		append([]any{l.LicenseID, l.Issuer, l.HolderID, l.Holder, l.Plan, l.Token, l.Key, l.IssuedAt, l.ExpiresAt, l.GraceUntil, l.Source,
			nullable(l.UpstreamID), l.Visibility, l.Actor, t.s.d.timeArg(l.UpdatedAt)}, append(args, l.PackageType, l.Name, l.Entry, expected)...),
		func() { l.Version = expected + 1 })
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
	return t.licenses(ctx, "SELECT "+licenseCols+" FROM licenses WHERE upstream_id = ? AND tenant_id IS NULL AND entry_source = ? ORDER BY name",
		upstreamID, UpstreamSource(upstreamID))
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

// LicenseSync is an upstream's licence relay state.
type LicenseSync struct {
	UpstreamID, TenantID   string
	RequestedAt, LastRunAt time.Time
	LastResult             string // JSON
}

// GetLicenseSync reads an upstream's relay state (zero LastRunAt: never run).
func (s *Store) GetLicenseSync(ctx context.Context, upstreamID string) (LicenseSync, error) {
	ls := LicenseSync{UpstreamID: upstreamID}
	var res sql.NullString
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT tenant_id, requested_at, last_run_at, last_result FROM license_syncs WHERE upstream_id = ?"),
		upstreamID).Scan(&ls.TenantID, scanTime{&ls.RequestedAt}, scanTime{&ls.LastRunAt}, &res)
	if errors.Is(err, sql.ErrNoRows) {
		return ls, nil
	}
	ls.LastResult = res.String
	return ls, err
}

// RequestLicenseSync asks for a relay run of an upstream now.
func (t *Tx) RequestLicenseSync(ctx context.Context, tenantID, upstreamID string) error {
	now := t.s.d.timeArg(t.Now())
	res, err := t.exec(ctx, "UPDATE license_syncs SET requested_at = ? WHERE upstream_id = ?", now, upstreamID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	_, err = t.exec(ctx, "INSERT INTO license_syncs (upstream_id, tenant_id, requested_at) VALUES (?, ?, ?)", upstreamID, tenantID, now)
	return t.s.mapErr(err, "licence sync")
}

const dueLicenseSyncs = `SELECT u.id FROM upstreams u JOIN tenants t ON t.id = u.tenant_id
LEFT JOIN license_syncs l ON l.upstream_id = u.id
WHERE u.kind = 'repository' AND u.mode <> 'bundle' AND u.state = 'active' AND u.credential IS NOT NULL
AND t.state = 'active' AND t.deleting_at IS NULL
AND (l.requested_at IS NOT NULL OR l.last_run_at IS NULL OR l.last_run_at <= ?)`

// DueLicenseSyncs lists the upstreams whose relay is due: a repository upstream with a credential,
// active, of an active tenant, whose run was requested or whose last run is older than interval
// (or never ran).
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
func (t *Tx) FinishLicenseSync(ctx context.Context, tenantID, upstreamID, result string, started time.Time) error {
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
	_, err = t.exec(ctx, "INSERT INTO license_syncs (upstream_id, tenant_id, last_run_at, last_result) VALUES (?, ?, ?, ?)",
		upstreamID, tenantID, now, result)
	return t.s.mapErr(err, "licence sync")
}
