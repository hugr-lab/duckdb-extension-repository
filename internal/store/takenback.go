package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Spec 0053 phase 5b-1: take-backs (spec 0033 phase B's withdrawals before). A take-back is a row of
// its own (taken_back), keyed by (source, package type, name, version, platform, body hash), with no
// foreign key to a build: it outlives the build's trim and purge. A version's take-back writes a row
// for each of its builds and the version's row (an empty platform and body hash), so no build of
// the version arrives again from its source; a build's withdrawn_at is the mark of its row, set with
// it and cleared by its lift, so every read of a build's state reads the mark.

// ErrWithdrawn is a taken-back build or version (spec 0033 phase B; spec 0053 phase 5b-1): it is
// served nowhere and never placed again, a release of it is never made active, current or public
// again, and no build of the version arrives again from its source.
var ErrWithdrawn = errors.New("store: the entry was withdrawn")

// MaxTakeBackReason bounds a take-back's reason.
const MaxTakeBackReason = 400

// Who wrote a take-back's row, and so whose lift it is (spec 0053 phase 5b-1): the source's (its
// tenant's administrators), or the server's (a server administrator, any source).
const (
	WrittenBySource = "source"
	WrittenByServer = "server"
)

// TakenBack is a take-back's row (spec 0053 phase 5b-1): a build of a source's version (its
// platform and body hash), or the version itself (both empty: no build of it arrives again).
type TakenBack struct {
	ID, Source, PackageType, Name, Version, Platform, BodyHash string
	By, WrittenBy, Reason                                      string
	At                                                         time.Time
	// FannedAt is when the events of the other tenants whose channels hold its build were written
	// (spec 0053 phase 5b-1: after the take-back's commit, or by the placement pass); zero: not yet.
	FannedAt time.Time
}

// VersionRow reports whether the row is its version's (an empty platform and body hash).
func (r TakenBack) VersionRow() bool { return r.Platform == "" && r.BodyHash == "" }

// HoldingRelease is a channel holding a release of a build (spec 0053 phase 5b-1: what a take-back
// or its lift bumps), with its tenant.
type HoldingRelease struct {
	ChannelID, TenantID, BuildID string
}

// TakeBackResult is what a take-back did: the rows it wrote (or made the server's), the builds it
// marked, the channels holding releases of them (whose release version it bumped), and whether it
// changed nothing.
type TakeBackResult struct {
	Rows     []TakenBack
	Builds   []Build
	Holding  []HoldingRelease
	Already  bool
	Channels int // how many channels it bumped
}

const takenBackCols = `id, source, package_type, name, package_version, platform, body_hash, taken_by, written_by, reason, taken_at,
fanned_at`

func scanTakenBack(r interface{ Scan(...any) error }) (TakenBack, error) {
	var x TakenBack
	err := r.Scan(&x.ID, &x.Source, &x.PackageType, &x.Name, &x.Version, &x.Platform, &x.BodyHash, &x.By, &x.WrittenBy, &x.Reason,
		scanTime{&x.At}, scanTime{&x.FannedAt})
	return x, err
}

func (t *Tx) takenBack(ctx context.Context, q string, args ...any) ([]TakenBack, error) {
	rows, err := t.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TakenBack
	for rows.Next() {
		x, err := scanTakenBack(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// takenBackOf is the condition that a row takes back a build of a source's version (?, ?, ?, ?:
// source, type, name, version), or exactly its build (?, ?: platform, body hash).
const takenBackOf = `source = ? AND package_type = ? AND name = ? AND package_version = ?
AND (platform = '' AND body_hash = '' OR platform = ? AND body_hash = ?)`

// TakenBack reports whether a build is taken back (spec 0053 phase 5b-1): its version's row, or its
// own (its platform and body), whatever its source. The intake refuses such a build (FindOrInsertBuild).
func (t *Tx) TakenBack(ctx context.Context, b Build) (bool, error) {
	var n int
	err := t.queryRow(ctx, "SELECT COUNT(*) FROM taken_back WHERE "+takenBackOf, b.Source, b.PackageType, b.Name, b.PackageVersion,
		b.Platform, b.BodyHash).Scan(&n)
	return n > 0, err
}

// TakenBack reads it outside a transaction (an intake's early refusal, before its body is stored).
func (s *Store) TakenBack(ctx context.Context, b Build) (bool, error) {
	var taken bool
	err := s.InTx(ctx, "", func(tx *Tx) error {
		var err error
		taken, err = tx.TakenBack(ctx, b)
		return err
	})
	return taken, err
}

func validTakeBack(name, version string) error {
	// the service checks the builds' grammars; the store keeps to printable text without separators
	if !validText(version, 64) || !validText(name, 64) || strings.ContainsAny(version+name, "/\\ ") {
		return fmt.Errorf("%w: a name and a version", ErrInvalid)
	}
	return nil
}

// TakeBack takes back a version of a name (of a type) from a source (spec 0053 phase 5b-1), in the
// caller's transaction, by actor with a reason (1 to MaxTakeBackReason bytes of printable text),
// written by the source or the server. It writes a row for each build of the version the source
// holds and the version's row, whether the source holds builds of it or not (purged, collected, or
// not arrived yet), so no build of it arrives again; a row that exists stays, but the server's
// take-back makes the source's rows of the version its own (its writer, by and reason), so the
// source can no longer lift them. The builds not marked yet are marked, and every channel holding a
// release of them, of any tenant not being deleted, gets its release version bumped, so its
// snapshot, which reads the build's mark, serves none of them from then on. The builds' rows are
// updated before the releases are read: a placement reads its build with a row lock
// (BuildWithdrawn) that this update waits for, so it either sees the build taken back or committed
// its release before this read. The caller holds the source's locks, which every intake of the
// source takes (the tenant's auth lock, an upstream's lock). Already says it changed nothing.
func (t *Tx) TakeBack(ctx context.Context, source, packageType, name, version, reason, actor, writtenBy string) (TakeBackResult, error) {
	var res TakeBackResult
	if !validText(reason, MaxTakeBackReason) {
		return res, fmt.Errorf("%w: reason: 1 to %d bytes of printable text", ErrInvalid, MaxTakeBackReason)
	}
	if err := validTakeBack(name, version); err != nil {
		return res, err
	}
	if !ValidSource(source) || writtenBy != WrittenBySource && writtenBy != WrittenByServer {
		return res, fmt.Errorf("%w: source %q written by %q", ErrInvalid, source, writtenBy)
	}
	builds, err := t.versionBuilds(ctx, source, packageType, name, version, "")
	if err != nil {
		return res, err
	}
	have, err := t.takenBack(ctx, "SELECT "+takenBackCols+` FROM taken_back WHERE source = ? AND package_type = ? AND name = ?
AND package_version = ?`, source, packageType, name, version)
	if err != nil {
		return res, err
	}
	rows := map[[2]string]TakenBack{}
	for _, r := range have {
		rows[[2]string{r.Platform, r.BodyHash}] = r
	}
	now := t.Now()
	keys := [][2]string{{"", ""}}
	for _, b := range builds {
		keys = append(keys, [2]string{b.Platform, b.BodyHash})
	}
	for _, k := range keys {
		r, ok := rows[k]
		switch {
		case !ok:
			r = TakenBack{ID: NewID(), Source: source, PackageType: packageType, Name: name, Version: version, Platform: k[0], BodyHash: k[1],
				By: actor, WrittenBy: writtenBy, Reason: reason, At: now}
			if _, err := t.exec(ctx, "INSERT INTO taken_back ("+takenBackCols+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)", r.ID, r.Source,
				r.PackageType, r.Name, r.Version, r.Platform, r.BodyHash, r.By, r.WrittenBy, r.Reason, t.s.d.timeArg(now),
				t.s.d.nullTimeArg(time.Time{})); err != nil {
				return res, t.s.mapErr(err, "take-back")
			}
		case writtenBy == WrittenByServer && r.WrittenBy == WrittenBySource:
			// the server's take-back of what the source took back: the server's to lift from then on
			if _, err := t.exec(ctx, "UPDATE taken_back SET written_by = ?, taken_by = ?, reason = ? WHERE id = ?", WrittenByServer, actor,
				reason, r.ID); err != nil {
				return res, err
			}
			r.WrittenBy, r.By, r.Reason = WrittenByServer, actor, reason
		default:
			continue
		}
		rows[k] = r
		res.Rows = append(res.Rows, r)
	}
	var marked []string
	for _, b := range builds {
		if b.Withdrawn() {
			continue
		}
		// a take-back committed meanwhile (the update waited for it) keeps its own time
		up, err := t.exec(ctx, "UPDATE builds SET withdrawn_at = ? WHERE id = ? AND withdrawn_at IS NULL", t.s.d.timeArg(now), b.ID)
		if err != nil {
			return res, err
		}
		if n, err := up.RowsAffected(); err != nil {
			return res, err
		} else if n == 1 {
			b.WithdrawnAt = now
			res.Builds = append(res.Builds, b)
			marked = append(marked, b.ID)
		}
	}
	if res.Holding, res.Channels, err = t.bumpHolding(ctx, marked); err != nil {
		return res, err
	}
	res.Already = len(res.Rows) == 0 && len(res.Builds) == 0
	return res, nil
}

// SourceVersion is a version of a source's name, of a type.
type SourceVersion struct{ PackageType, Name, Version string }

// KeyVersions are the versions of a source with a build a publisher key published at or after since
// (spec 0053 phase 5b-1: what a key's removal with take_back_since takes back), by type, name and
// version.
func (t *Tx) KeyVersions(ctx context.Context, source, keyID string, since time.Time) ([]SourceVersion, error) {
	rows, err := t.query(ctx, `SELECT DISTINCT package_type, name, package_version FROM builds WHERE source = ? AND publisher_key_id = ?
AND created_at >= ? ORDER BY package_type, name, package_version`, source, keyID, t.s.d.timeArg(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SourceVersion
	for rows.Next() {
		var v SourceVersion
		if err := rows.Scan(&v.PackageType, &v.Name, &v.Version); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// versionBuilds reads the builds of a source's version, cond narrowing them ("" for all).
func (t *Tx) versionBuilds(ctx context.Context, source, packageType, name, version, cond string) ([]Build, error) {
	rows, err := t.query(ctx, "SELECT "+buildCols+` FROM builds WHERE package_type = ? AND source = ? AND name = ? AND package_version = ?`+
		cond+" ORDER BY platform, slot, id", packageType, source, name, version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Build
	for rows.Next() {
		b, err := scanBuild(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// bumpHolding bumps every channel holding a release of the builds, of any tenant not being deleted
// (spec 0053 phase 5b-1: a take-back and its lift reach every tenant's channels), and returns the
// releases' channels and how many channels it bumped.
func (t *Tx) bumpHolding(ctx context.Context, buildIDs []string) ([]HoldingRelease, int, error) {
	if len(buildIDs) == 0 {
		return nil, 0, nil
	}
	args := make([]any, len(buildIDs))
	for i, id := range buildIDs {
		args[i] = id
	}
	rows, err := t.query(ctx, `SELECT DISTINCT r.channel_id, c.tenant_id, r.build_id FROM releases r JOIN channels c ON c.id = r.channel_id
JOIN tenants tn ON tn.id = c.tenant_id WHERE r.build_id IN (`+marks(len(args))+`) AND tn.deleting_at IS NULL
ORDER BY r.channel_id, r.build_id`, args...)
	if err != nil {
		return nil, 0, err
	}
	var out []HoldingRelease
	for rows.Next() {
		var h HoldingRelease
		if err := rows.Scan(&h.ChannelID, &h.TenantID, &h.BuildID); err != nil {
			rows.Close()
			return nil, 0, err
		}
		out = append(out, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	bumped := map[string]bool{}
	for _, h := range out {
		if bumped[h.ChannelID] {
			continue
		}
		bumped[h.ChannelID] = true
		if err := t.BumpReleaseVersion(ctx, h.ChannelID); err != nil {
			return nil, 0, err
		}
	}
	return out, len(bumped), nil
}

// LiftResult is what a lift did: the rows it deleted, the builds whose mark it cleared, and the
// channels holding releases of them (bumped, how many).
type LiftResult struct {
	Rows     []TakenBack
	Builds   []Build
	Holding  []HoldingRelease
	Channels int
}

// LiftTakeBack lifts the take-back of a source's version (spec 0053 phase 5b-1), in the caller's
// transaction: it deletes the version's rows (writtenBy "": every row; otherwise those it wrote),
// clears the mark of each build whose row it deleted, bumps every channel holding a release of them
// (of any tenant not being deleted), so their releases are served again, and makes the rules and
// follows of the source's name due in every tenant, so the placement pass places what it never
// placed. ErrNotFound when no row is deleted (another writer's rows are not told apart from none).
// The caller holds the source's locks.
func (t *Tx) LiftTakeBack(ctx context.Context, source, packageType, name, version, writtenBy string) (LiftResult, error) {
	var res LiftResult
	if err := validTakeBack(name, version); err != nil {
		return res, err
	}
	q, args := "SELECT "+takenBackCols+" FROM taken_back WHERE source = ? AND package_type = ? AND name = ? AND package_version = ?",
		[]any{source, packageType, name, version}
	if writtenBy != "" {
		q, args = q+" AND written_by = ?", append(args, writtenBy)
	}
	rows, err := t.takenBack(ctx, q+" ORDER BY platform, body_hash, id", args...)
	if err != nil {
		return res, err
	}
	if len(rows) == 0 {
		return res, fmt.Errorf("%w: a take-back of %s %s", ErrNotFound, name, version)
	}
	for _, r := range rows {
		if _, err := t.exec(ctx, "DELETE FROM taken_back WHERE id = ?", r.ID); err != nil {
			return res, err
		}
	}
	res.Rows = rows
	// the builds whose own row is gone: their mark goes with it
	open, err := t.versionBuilds(ctx, source, packageType, name, version, ` AND withdrawn_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM taken_back tb
WHERE tb.source = builds.source AND tb.package_type = builds.package_type AND tb.name = builds.name
AND tb.package_version = builds.package_version AND tb.platform = builds.platform AND tb.body_hash = builds.body_hash)`)
	if err != nil {
		return res, err
	}
	var cleared []string
	for _, b := range open {
		if _, err := t.exec(ctx, "UPDATE builds SET withdrawn_at = NULL WHERE id = ?", b.ID); err != nil {
			return res, err
		}
		b.WithdrawnAt = time.Time{}
		res.Builds = append(res.Builds, b)
		cleared = append(cleared, b.ID)
	}
	if res.Holding, res.Channels, err = t.bumpHolding(ctx, cleared); err != nil {
		return res, err
	}
	if len(cleared) > 0 {
		now := t.s.d.timeArg(t.Now())
		if _, err := t.exec(ctx, "UPDATE channel_sources SET checked_at = NULL, due_at = ? WHERE source = ? AND name = ?", now, source, name); err != nil {
			return res, err
		}
		if _, err := t.exec(ctx, "UPDATE channel_follows SET due_at = ? WHERE source = ?", now, source); err != nil {
			return res, err
		}
	}
	return res, nil
}

// TakeBackFilter narrows a list of take-backs: a source (stored form), a type, a name, a version, a
// writer ("" for any); after an id, at most Limit rows (0: every one).
type TakeBackFilter struct {
	Source, PackageType, Name, Version, WrittenBy string
	After                                         string
	Limit                                         int
}

// TakeBacks lists take-back rows by id (spec 0053 phase 5b-1).
func (s *Store) TakeBacks(ctx context.Context, f TakeBackFilter) ([]TakenBack, error) {
	var conds []string
	var args []any
	for _, c := range []struct{ col, v string }{{"source", f.Source}, {"package_type", f.PackageType}, {"name", f.Name},
		{"package_version", f.Version}, {"written_by", f.WrittenBy}} {
		if c.v != "" {
			conds, args = append(conds, c.col+" = ?"), append(args, c.v)
		}
	}
	if f.After != "" {
		conds, args = append(conds, "id > ?"), append(args, f.After)
	}
	q := "SELECT " + takenBackCols + " FROM taken_back"
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY id"
	if f.Limit > 0 {
		q += s.limit(f.Limit)
	}
	var out []TakenBack
	err := s.InTx(ctx, "", func(tx *Tx) error {
		var err error
		out, err = tx.takenBack(ctx, q, args...)
		return err
	})
	return out, err
}

// UnfannedTakeBacks are the rows whose other tenants' events are not written yet (spec 0053 phase
// 5b-1), taken before a time (the placement pass leaves a take-back's own fan-out its grace), at most
// limit, oldest first.
func (s *Store) UnfannedTakeBacks(ctx context.Context, before time.Time, limit int) ([]TakenBack, error) {
	var out []TakenBack
	err := s.InTx(ctx, "", func(tx *Tx) error {
		var err error
		out, err = tx.takenBack(ctx, "SELECT "+takenBackCols+" FROM taken_back WHERE fanned_at IS NULL AND taken_at < ? ORDER BY taken_at, id"+
			s.limit(limit), s.d.timeArg(before))
		return err
	})
	return out, err
}

// TakeBackHolders are the releases of the builds the rows take back (their own rows; a version's
// row names no build), in channels of tenants not being deleted (spec 0053 phase 5b-1).
func (s *Store) TakeBackHolders(ctx context.Context, rows []TakenBack) ([]HoldingRelease, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	args := make([]any, len(rows))
	for i, r := range rows {
		args[i] = r.ID
	}
	var out []HoldingRelease
	err := s.InTx(ctx, "", func(tx *Tx) error {
		rs, err := tx.query(ctx, `SELECT DISTINCT r.channel_id, c.tenant_id, r.build_id FROM taken_back tb
JOIN builds b ON b.source = tb.source AND b.package_type = tb.package_type AND b.name = tb.name AND b.package_version = tb.package_version
AND b.platform = tb.platform AND b.body_hash = tb.body_hash
JOIN releases r ON r.build_id = b.id JOIN channels c ON c.id = r.channel_id JOIN tenants tn ON tn.id = c.tenant_id
WHERE tb.id IN (`+marks(len(args))+`) AND tn.deleting_at IS NULL ORDER BY r.channel_id, r.build_id`, args...)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var h HoldingRelease
			if err := rs.Scan(&h.ChannelID, &h.TenantID, &h.BuildID); err != nil {
				return err
			}
			out = append(out, h)
		}
		return rs.Err()
	})
	return out, err
}

// MarkTakeBacksFanned records that the rows' other tenants' events are written.
func (s *Store) MarkTakeBacksFanned(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	args := []any{s.d.timeArg(s.Now())}
	for _, id := range ids {
		args = append(args, id)
	}
	return s.InTx(ctx, "", func(tx *Tx) error {
		_, err := tx.exec(ctx, "UPDATE taken_back SET fanned_at = ? WHERE fanned_at IS NULL AND id IN ("+marks(len(ids))+")", args...)
		return err
	})
}

// ServerSource reads a source as a server administrator names it (spec 0053 phase 5b-1, until 5b-5):
// tenant:<a tenant's name> (any tenant's: a tenant's name is never reused) or upstream:<id>, the
// stored form; it answers the stored form and the tenant the source is attributed to
// (sources.tenant_id until 5b). ErrNoSource for none.
func (s *Store) ServerSource(ctx context.Context, label string) (source, tenantID string, err error) {
	var q, prefix string
	var arg string
	if name, ok := strings.CutPrefix(label, SourceTenantPrefix); ok && name != "" {
		q, prefix, arg = "SELECT id, id FROM tenants WHERE name = ?", SourceTenantPrefix, name
	} else if id, ok := strings.CutPrefix(label, SourceUpstreamPrefix); ok && id != "" && ValidSource(label) {
		q, prefix, arg = "SELECT id, tenant_id FROM sources WHERE kind = 'upstream' AND id = ?", SourceUpstreamPrefix, id
	} else {
		return "", "", fmt.Errorf("%w: a source is tenant:<name> or upstream:<id>", ErrInvalid)
	}
	var id string
	var tid sql.NullString
	err = s.db.QueryRowContext(ctx, s.d.rebind(q), arg).Scan(&id, &tid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNoSource
	}
	if err != nil {
		return "", "", err
	}
	return prefix + id, tid.String, nil
}

// BuildWithdrawn reads whether a build is taken back (its mark), with a shared row lock its
// take-back's update waits for (spec 0033 phase B): a release's change that would make it active
// again checks it.
func (t *Tx) BuildWithdrawn(ctx context.Context, id string) (bool, error) {
	var w time.Time
	err := t.queryRow(ctx, t.lockedRowQuery("SELECT withdrawn_at FROM builds", "id = ?", false), id).Scan(scanTime{&w})
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("%w: %s", ErrBuildGone, id)
	}
	return !w.IsZero(), err
}

// WithdrawnVersions are the taken-back versions of a type of a tenant's sources (spec 0033 phase B;
// spec 0053 phase 5b-1): those of each (source, name) with a marked build.
func (s *Store) WithdrawnVersions(ctx context.Context, tenantID, packageType string) (map[[2]string][]string, error) {
	return s.versionsWhere(ctx, tenantID, packageType, "withdrawn_at IS NOT NULL")
}
