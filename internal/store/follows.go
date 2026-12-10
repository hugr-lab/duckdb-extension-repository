package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
)

// Spec 0033: a channel following a whole source.

// Follow is a channel following a source, with its mode (spec 0053: auto or manual, as a rule's).
type Follow struct {
	ChannelID, Source, SetBy string
	Mode                     string
	SetAt, CheckedAt         time.Time
}

// SetFollow makes a channel follow a source in a mode (RuleAuto or RuleManual; "" keeps a follow's,
// auto for a new one). It reports whether the follow is new, and the mode it had (none for a new
// one). A follow whose mode changes keeps when it was set (spec 0053: between two follows the first
// set wins), and the pass looks at it and its rules again (due now; its last look stays, so the
// names it lost are not told again).
func (t *Tx) SetFollow(ctx context.Context, channelID, source, mode, actor string) (created bool, before string, err error) {
	if !ValidSource(source) || mode != RuleNone && mode != RuleAuto && mode != RuleManual {
		return false, "", ErrInvalid
	}
	err = t.queryRow(ctx, "SELECT mode FROM channel_follows WHERE channel_id = ? AND source = ?", channelID, source).Scan(&before)
	switch {
	case err == nil:
		if mode == RuleNone || mode == before {
			return false, before, nil
		}
		if _, err := t.exec(ctx, "UPDATE channel_follows SET mode = ?, due_at = ? WHERE channel_id = ? AND source = ?",
			mode, t.s.d.timeArg(t.Now()), channelID, source); err != nil {
			return false, before, err
		}
		_, err = t.exec(ctx, "UPDATE channel_sources SET checked_at = NULL, due_at = ? WHERE channel_id = ? AND source = ? AND mode = ?",
			t.s.d.timeArg(t.Now()), channelID, source, RuleFollow)
		return false, before, err
	case !errors.Is(err, sql.ErrNoRows):
		return false, "", err
	}
	if mode == RuleNone {
		mode = RuleAuto
	}
	_, err = t.exec(ctx, "INSERT INTO channel_follows (channel_id, source, mode, set_by, set_at) VALUES (?, ?, ?, ?, ?)",
		channelID, source, mode, actor, t.s.d.timeArg(t.Now()))
	return err == nil, "", t.s.mapErr(err, "follow")
}

// RemoveFollow stops a channel following a source; the rules it wrote stay (their mode follow then
// acts as manual). ErrNotFound when it did not follow it.
func (t *Tx) RemoveFollow(ctx context.Context, channelID, source string) error {
	res, err := t.exec(ctx, "DELETE FROM channel_follows WHERE channel_id = ? AND source = ?", channelID, source)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// dropFollows removes every follow of a source, and the decisions on its names (spec 0041): the
// source is gone. The rules they wrote stay (mode follow, acting as manual).
func (t *Tx) dropFollows(ctx context.Context, source string) error {
	for _, q := range []string{"DELETE FROM channel_follows WHERE source = ?", "DELETE FROM decisions WHERE source = ?"} {
		if _, err := t.exec(ctx, q, source); err != nil {
			return err
		}
	}
	return nil
}

// RecheckFollows makes the placement pass look at every follow of a channel again (spec 0053: a
// DuckDB version added to the channel, or a C API maximum to one it serves, may let a follow offer a
// name it could not), as RecheckRules does its rules.
func (t *Tx) RecheckFollows(ctx context.Context, channelID string) error {
	_, err := t.exec(ctx, "UPDATE channel_follows SET due_at = ? WHERE channel_id = ?", t.s.d.timeArg(t.Now()), channelID)
	return err
}

// Followers lists the channels that follow a source, of any tenant; live, of the tenants whose
// deletion has not started only (spec 0053 phase 5b-6: what an upstream's change tells).
func (t *Tx) Followers(ctx context.Context, source string, live ...bool) ([]Channel, error) {
	q := "SELECT channel_id FROM channel_follows WHERE source = ? ORDER BY channel_id"
	if len(live) > 0 && live[0] {
		q = `SELECT f.channel_id FROM channel_follows f JOIN channels c ON c.id = f.channel_id JOIN tenants tn ON tn.id = c.tenant_id
WHERE f.source = ? AND tn.deleting_at IS NULL ORDER BY f.channel_id`
	}
	rows, err := t.query(ctx, q, source)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Channel, 0, len(ids))
	for _, id := range ids {
		c, err := t.ChannelByID(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// SourceChannels lists, by id, the channels of active tenants that place a source's names at once
// when they arrive (spec 0053 phase 4b; phase 5b-6, P22): those that follow the source, and those
// with a rule of one of names that names it, narrowed to the arrival's: a tenant's own source's, its
// tenant's channels (a publication; another tenant's are the placement pass's); an upstream's, the
// passthrough channels that follow it and, for a lazy fetch, the asking channel (only; "" for none),
// every other channel being the placement pass's, which skips suspended and deleting tenants.
func (t *Tx) SourceChannels(ctx context.Context, source string, names []string, only string) ([]string, error) {
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	seen := map[string]bool{}
	var out []string
	// which channels: the source's tenant's, or (an upstream) the asking one and, for a follow, a
	// passthrough one
	follow, rule, by := "c.tenant_id = ?", "c.tenant_id = ?", []any{SourceTenant(source)}
	if by[0] == "" {
		follow, rule, by = "(c.kind = 'passthrough' OR c.id = ?)", "c.id = ?", []any{only}
	}
	of, args := namesIn("cs.name", names, append(append(append([]any{source}, by...), source), by...)) // past MaxNamesIn: filtered below
	rows, err := t.query(ctx, `SELECT f.channel_id, '' FROM channel_follows f JOIN channels c ON c.id = f.channel_id
JOIN tenants tn ON tn.id = c.tenant_id WHERE f.source = ? AND `+follow+` AND tn.state = 'active' AND tn.deleting_at IS NULL
UNION ALL SELECT cs.channel_id, cs.name FROM channel_sources cs JOIN channels c ON c.id = cs.channel_id
JOIN tenants tn ON tn.id = c.tenant_id WHERE cs.source = ? AND `+rule+` AND tn.state = 'active' AND tn.deleting_at IS NULL`+of,
		args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		if (name == "" || want[name]) && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, rows.Err()
}

// FollowModeTx is, in a transaction, the mode of a channel's follow of a source ("": it does not
// follow it).
func (t *Tx) FollowModeTx(ctx context.Context, channelID, source string) (string, error) {
	var mode string
	err := t.queryRow(ctx, "SELECT mode FROM channel_follows WHERE channel_id = ? AND source = ?", channelID, source).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return mode, err
}

// FollowsTx lists a channel's follows in a transaction, in their order (spec 0053: the first set
// first, then by source).
func (t *Tx) FollowsTx(ctx context.Context, channelID string) ([]Follow, error) {
	rows, err := t.query(ctx, "SELECT "+followCols+" FROM channel_follows WHERE channel_id = ? ORDER BY set_at, source", channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Follow
	for rows.Next() {
		var f Follow
		if err := rows.Scan(&f.ChannelID, &f.Source, &f.Mode, &f.SetBy, scanTime{&f.SetAt}, scanTime{&f.CheckedAt}); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

const followCols = "channel_id, source, mode, set_by, set_at, checked_at"

// Follows lists a channel's follows, by source.
func (s *Store) Follows(ctx context.Context, channelID string) ([]Follow, error) {
	var out []Follow
	err := s.eachRow(ctx, "SELECT "+followCols+" FROM channel_follows WHERE channel_id = ? ORDER BY source",
		[]any{channelID}, func(sc func(...any) error) error {
			var f Follow
			if err := sc(&f.ChannelID, &f.Source, &f.Mode, &f.SetBy, scanTime{&f.SetAt}, scanTime{&f.CheckedAt}); err != nil {
				return err
			}
			out = append(out, f)
			return nil
		})
	return out, err
}

// FollowMode is the mode of a channel's follow of a source ("": it does not follow it).
func (s *Store) FollowMode(ctx context.Context, channelID, source string) (mode string, err error) {
	err = s.InTx(ctx, "", func(tx *Tx) error {
		mode, err = tx.FollowModeTx(ctx, channelID, source)
		return err
	})
	return mode, err
}

// DueFollow is a follow the placement pass looks at, with its tenant and its channel's package type
// (spec 0034: a follow takes its source's names of that type only), and when the pass last looked at
// it (zero: never; spec 0053: a name it loses is told of once per new build).
type DueFollow struct {
	TenantID, ChannelID, Source string
	PackageType                 string
	CheckedAt                   time.Time
}

// DueFollows lists the follows of signed and passthrough channels (spec 0053 phase 4b: a
// passthrough channel's one follow places its upstream's builds) of active tenants the placement
// pass should look at: every one (sweep), or those whose source has a build made since the pass last looked, or made
// due (spec 0053: due_at, a DuckDB version or a C API maximum added to the channel, the mode
// changed).
func (s *Store) DueFollows(ctx context.Context, sweep bool, sources ...string) ([]DueFollow, error) {
	q := `SELECT c.tenant_id, f.channel_id, f.source, c.package_type, f.checked_at FROM channel_follows f JOIN channels c ON c.id = f.channel_id
JOIN tenants t ON t.id = c.tenant_id WHERE c.kind IN ('signed', 'passthrough') AND t.state = 'active' AND t.deleting_at IS NULL`
	var args []any
	if !sweep {
		// a build since the last look (which records its start less the skew a late commit needs) the
		// channel serves and has no release of: once placed, or one the channel cannot serve, a follow
		// is not looked at again for it, so a pass with nothing new looks at nothing (spec 0053 phase
		// 5b-6, the coordinator's reviews)
		q += ` AND (f.due_at <= ? OR EXISTS (SELECT 1 FROM builds b WHERE b.package_type = c.package_type
	AND b.source = f.source AND b.purged_at IS NULL AND (f.checked_at IS NULL OR b.created_at > f.checked_at)
	AND NOT EXISTS (SELECT 1 FROM releases r WHERE r.build_id = b.id AND r.channel_id = f.channel_id)
	AND ` + servable("f.channel_id") + `))`
		args = append(args, s.d.timeArg(s.Now()))
	}
	// a kicked pass: the arriving sources' follows only (spec 0053 phase 5b-6, the coordinator's review)
	of, args := namesIn("f.source", sources, args)
	q += of
	var out []DueFollow
	// a channel's follows in the order they were set: the first set takes a free name (spec 0053's
	// precedence), so the pass looks at them in that order
	err := s.eachRow(ctx, q+" ORDER BY c.tenant_id, f.channel_id, f.set_at, f.source", args, func(sc func(...any) error) error {
		var f DueFollow
		if err := sc(&f.TenantID, &f.ChannelID, &f.Source, &f.PackageType, scanTime{&f.CheckedAt}); err != nil {
			return err
		}
		if pkgtype.Known(f.PackageType) { // spec 0034: a channel of a type this binary does not know places nothing
			out = append(out, f)
		}
		return nil
	})
	return out, err
}

// LookAgain makes a channel's follow of a source and its rules naming the source looked at afresh by
// the next pass, every build of the source (spec 0053 phase 5b-6, P25, the coordinator's review: a
// passthrough channel's upstream fits it again, and what arrived while it did not is placed then).
func (t *Tx) LookAgain(ctx context.Context, channelID, source string) error {
	if _, err := t.exec(ctx, "UPDATE channel_follows SET checked_at = NULL WHERE channel_id = ? AND source = ?", channelID, source); err != nil {
		return err
	}
	_, err := t.exec(ctx, "UPDATE channel_sources SET checked_at = NULL WHERE channel_id = ? AND source = ?", channelID, source)
	return err
}

// servable holds for a build (b) a channel (an expression naming its id) can serve: an exact build
// of a DuckDB version the channel serves, or a C API build some version it serves accepts (a version
// whose C API rows are not recorded, its legacy column only, is taken as accepting: the look decides).
func servable(channel string) string {
	return `(b.abi <> 'c_struct' AND EXISTS (SELECT 1 FROM channel_duckdb_versions cv JOIN duckdb_versions v ON v.id = cv.duckdb_version_id
	WHERE cv.channel_id = ` + channel + ` AND v.name = b.duckdb_version)
OR b.abi = 'c_struct' AND EXISTS (SELECT 1 FROM channel_duckdb_versions cv LEFT JOIN duckdb_version_c_apis a ON a.duckdb_version_id = cv.duckdb_version_id
	WHERE cv.channel_id = ` + channel + ` AND (a.major IS NULL OR a.major = b.c_api_major
	AND (b.c_api_minor < a.max_minor OR b.c_api_minor = a.max_minor AND b.c_api_patch <= a.max_patch))))`
}

// FollowLook records the placement pass's look at a follow, begun at start: when (builds made after
// it are looked at next time; spec 0053: a name it lost is an event, follow.skip, not a row). It is
// due no more, unless made due since the look began (due_at after start: looked at again). A follow
// set again since the look began is left alone.
func (s *Store) FollowLook(ctx context.Context, f DueFollow, start, at time.Time) error {
	return s.InTx(ctx, "", func(tx *Tx) error {
		_, err := tx.exec(ctx, `UPDATE channel_follows SET checked_at = ?, due_at = CASE WHEN due_at > ? THEN due_at ELSE NULL END
WHERE channel_id = ? AND source = ? AND set_at <= ?`,
			tx.s.d.timeArg(at), tx.s.d.timeArg(start), f.ChannelID, f.Source, tx.s.d.timeArg(start))
		return err
	})
}

// SourceNamesSince lists the names of a type a source (any source's, spec 0053 phase 5b-5) has a
// build of made after since (spec 0053: a name a follow loses is told of once per new build).
func (s *Store) SourceNamesSince(ctx context.Context, packageType, source string, since time.Time) (map[string]bool, error) {
	out := map[string]bool{}
	err := s.eachRow(ctx, "SELECT DISTINCT name FROM builds WHERE package_type = ? AND source = ? AND purged_at IS NULL AND created_at > ?",
		[]any{packageType, source, s.d.timeArg(since)},
		func(sc func(...any) error) error {
			var n string
			if err := sc(&n); err != nil {
				return err
			}
			out[n] = true
			return nil
		})
	return out, err
}

// FollowOffers lists what a channel's followed sources could place there (spec 0053: what a follow
// offers; phase 5b-5: any source's), one read for a look: each distinct (source, name, ABI, DuckDB
// version, C API) of their builds of the channel's type that are checked, not taken back, never placed
// again in the tenant (purged for good: NeverPlaced), whose body is not blocked in the tenant. The
// caller checks which of them the channel can serve.
func (s *Store) FollowOffers(ctx context.Context, tenantID, packageType, channelID string, names ...string) ([]Build, error) {
	q := `SELECT DISTINCT b.source, b.name, b.abi, b.duckdb_version, b.c_api_major, b.c_api_minor, b.c_api_patch FROM builds b
WHERE b.package_type = ? AND b.checked = ? AND b.withdrawn_at IS NULL AND b.purged_at IS NULL
AND b.source IN (SELECT f.source FROM channel_follows f WHERE f.channel_id = ?)
AND NOT EXISTS (SELECT 1 FROM blocks bl WHERE bl.tenant_id = ? AND bl.body_hash = b.body_hash)
AND NOT ` + neverPlaced
	args := []any{packageType, true, channelID, tenantID, tenantID}
	of, args := namesIn("b.name", names, args)
	q += of
	var out []Build
	err := s.eachRow(ctx, q, args, func(sc func(...any) error) error {
		var b Build
		var dv sql.NullString
		var ma, mi, pa sql.NullInt64
		if err := sc(&b.Source, &b.Name, &b.ABI, &dv, &ma, &mi, &pa); err != nil {
			return err
		}
		b.DuckDBVersion = dv.String
		if ma.Valid {
			b.CAPI = &CAPI{int(ma.Int64), int(mi.Int64), int(pa.Int64)}
		}
		out = append(out, b)
		return nil
	})
	return out, err
}
