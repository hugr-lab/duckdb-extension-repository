package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Spec 0033 phase B part 1: withdrawals.

// ErrWithdrawn is a withdrawn entry (spec 0033 phase B): it is served nowhere and never placed
// again, a release of it is never made active, current or public again, its body never arrives again
// in its source, and the record stays (never purged).
var ErrWithdrawn = errors.New("store: the entry was withdrawn")

// MaxWithdrawReason bounds a withdrawal's reason.
const MaxWithdrawReason = 400

// validText says whether s is 1 to max bytes of printable text (a reason).
func validText(s string, max int) bool {
	return s != "" && len(s) <= max && utf8.ValidString(s) && strings.IndexFunc(s, func(c rune) bool { return !unicode.IsPrint(c) }) < 0
}

// TenantActive reports, inside a transaction, whether a tenant is active (not suspended, its deletion
// not started), reading its row with a shared lock held until commit (as WritableTenant).
func (t *Tx) TenantActive(ctx context.Context, id string) (bool, error) {
	var state string
	var at time.Time
	if err := t.queryRow(ctx, t.lockedTenantQuery("SELECT state, deleting_at FROM tenants", "id = ?", false), id).Scan(&state, scanTime{&at}); err != nil {
		return false, notFound(err, "tenant")
	}
	return state == TenantActive && at.IsZero(), nil
}

// Withdrawn is a withdrawal's result: the entries it withdrew (those withdrawn already are left as
// they were), and the ids of the tenant's channels holding a release of them, whose release version
// it bumped.
type Withdrawn struct {
	Builds   []Build
	Channels []string
}

// VersionWithdrawn reports whether a version of a name (of a type) is withdrawn from a source in a
// tenant (spec 0033 phase B: withdrawn_versions).
func (t *Tx) VersionWithdrawn(ctx context.Context, tenantID, packageType, source, name, version string) (bool, error) {
	var n int
	err := t.queryRow(ctx, `SELECT COUNT(*) FROM withdrawn_versions WHERE tenant_id = ? AND package_type = ? AND source = ? AND name = ?
AND package_version = ?`, tenantID, packageType, source, name, version).Scan(&n)
	return n > 0, err
}

// VersionWithdrawn reads it outside a transaction.
func (s *Store) VersionWithdrawn(ctx context.Context, tenantID, packageType, source, name, version string) (bool, error) {
	var w bool
	err := s.InTx(ctx, "", func(tx *Tx) error {
		var err error
		w, err = tx.VersionWithdrawn(ctx, tenantID, packageType, source, name, version)
		return err
	})
	return w, err
}

// Withdraw withdraws a version of a name (of a type) from a source in a tenant (spec 0033 phase B),
// in the caller's transaction, by actor with a reason (1 to MaxWithdrawReason bytes of printable
// text). The version itself is withdrawn (withdrawn_versions), whether the source holds entries of it
// or not (purged, collected, or not arrived yet): no build of it arrives again in the source
// (FindOrInsertBuild). Its entries not withdrawn yet are marked withdrawn, and every channel of the
// tenant holding a release of any of them gets its release version bumped, so its snapshot, which
// reads the entry's state, serves none of them from then on. The entries' rows are updated before the
// releases are read: a placement reads its entry with a row lock (BuildWithdrawn) that this update
// waits for, so it either sees the entry withdrawn or committed its release before this read (and the
// caller holds the tenant's upstream lock, which every release into its signed channels takes, and
// its auth lock, which a publication's build transaction takes). already says the version was
// withdrawn already.
func (t *Tx) Withdraw(ctx context.Context, tenantID, packageType, source, name, version, reason, actor string) (w Withdrawn, already bool, err error) {
	if !validText(reason, MaxWithdrawReason) {
		return w, false, fmt.Errorf("%w: reason: 1 to %d bytes of printable text", ErrInvalid, MaxWithdrawReason)
	}
	// the service checks the builds' grammars; the store keeps to printable text without separators
	if !validText(version, 64) || !validText(name, 64) || strings.ContainsAny(version+name, "/\\ ") {
		return w, false, fmt.Errorf("%w: a name and a version", ErrInvalid)
	}
	if already, err = t.VersionWithdrawn(ctx, tenantID, packageType, source, name, version); err != nil {
		return w, false, err
	}
	now := t.Now()
	if !already {
		if _, err := t.exec(ctx, `INSERT INTO withdrawn_versions (tenant_id, package_type, source, name, package_version, reason, withdrawn_by,
withdrawn_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, tenantID, packageType, source, name, version, reason, actor, t.s.d.timeArg(now)); err != nil {
			return w, false, t.s.mapErr(err, "withdrawn version")
		}
	}
	rows, err := t.query(ctx, "SELECT "+buildCols+` FROM builds WHERE tenant_id = ? AND package_type = ? AND source = ? AND name = ?
AND package_version = ? AND withdrawn_at IS NULL ORDER BY platform, slot, id`, tenantID, packageType, source, name, version)
	if err != nil {
		return w, false, err
	}
	var open []Build
	for rows.Next() {
		b, err := scanBuild(rows)
		if err != nil {
			rows.Close()
			return w, false, err
		}
		open = append(open, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return w, false, err
	}
	for _, b := range open {
		// a withdrawal committed meanwhile (the update waited for it) keeps its own time and reason
		res, err := t.exec(ctx, "UPDATE builds SET withdrawn_at = ?, withdrawn_reason = ? WHERE id = ? AND withdrawn_at IS NULL",
			t.s.d.timeArg(now), reason, b.ID)
		if err != nil {
			return w, false, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return w, false, err
		} else if n == 1 {
			b.WithdrawnAt, b.WithdrawnReason = now, reason
			w.Builds = append(w.Builds, b)
		}
	}
	if len(w.Builds) == 0 {
		return w, already, nil
	}
	chs, err := t.strings(ctx, `SELECT DISTINCT r.channel_id FROM releases r JOIN builds b ON b.id = r.build_id WHERE b.tenant_id = ?
AND b.package_type = ? AND b.source = ? AND b.name = ? AND b.package_version = ? ORDER BY r.channel_id`, tenantID, packageType, source, name, version)
	if err != nil {
		return w, false, err
	}
	for _, c := range chs {
		if err := t.BumpReleaseVersion(ctx, c); err != nil {
			return w, false, err
		}
	}
	w.Channels = chs
	return w, false, nil
}

// BuildWithdrawn reads whether a build is withdrawn, with a shared row lock its withdrawal's update
// waits for (spec 0033 phase B): a release's change that would make it active again checks it.
func (t *Tx) BuildWithdrawn(ctx context.Context, id string) (bool, error) {
	var w time.Time
	err := t.queryRow(ctx, t.lockedRowQuery("SELECT withdrawn_at FROM builds", "id = ?", false), id).Scan(scanTime{&w})
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("%w: %s", ErrBuildGone, id)
	}
	return !w.IsZero(), err
}

// WithdrawnVersions are a tenant's catalogue of a type's withdrawn versions (spec 0033 phase B): those
// of each (source, name) with a withdrawn build.
func (s *Store) WithdrawnVersions(ctx context.Context, tenantID, packageType string) (map[[2]string][]string, error) {
	return s.versionsWhere(ctx, tenantID, packageType, "withdrawn_at IS NOT NULL")
}
