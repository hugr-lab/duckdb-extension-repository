package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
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
// set wins), and the pass looks at it and its rules again.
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
		if _, err := t.exec(ctx, "UPDATE channel_follows SET mode = ?, checked_at = NULL WHERE channel_id = ? AND source = ?",
			mode, channelID, source); err != nil {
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

// RemoveFollow stops a channel following a source, with its skipped names; the rules it wrote stay
// (their mode follow then acts as manual). ErrNotFound when it did not follow it.
func (t *Tx) RemoveFollow(ctx context.Context, channelID, source string) error {
	res, err := t.exec(ctx, "DELETE FROM channel_follows WHERE channel_id = ? AND source = ?", channelID, source)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	_, err = t.exec(ctx, "DELETE FROM follow_skips WHERE channel_id = ? AND source = ?", channelID, source)
	return err
}

// dropFollows removes every follow of a source, with its skipped names, and the decisions on its
// names (spec 0041): the source is gone. The rules they wrote stay (mode follow, acting as manual).
func (t *Tx) dropFollows(ctx context.Context, source string) error {
	for _, q := range []string{"DELETE FROM follow_skips WHERE source = ?", "DELETE FROM channel_follows WHERE source = ?",
		"DELETE FROM decisions WHERE source = ?"} {
		if _, err := t.exec(ctx, q, source); err != nil {
			return err
		}
	}
	return nil
}

// Followers lists the channels that follow a source.
func (t *Tx) Followers(ctx context.Context, source string) ([]Channel, error) {
	rows, err := t.query(ctx, "SELECT channel_id FROM channel_follows WHERE source = ? ORDER BY channel_id", source)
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

// FollowSkips are the names a follow skips, with the reason, by name.
func (s *Store) FollowSkips(ctx context.Context, channelID, source string) (map[string]string, error) {
	out := map[string]string{}
	err := s.eachRow(ctx, "SELECT name, reason FROM follow_skips WHERE channel_id = ? AND source = ?", []any{channelID, source},
		func(sc func(...any) error) error {
			var n, r string
			if err := sc(&n, &r); err != nil {
				return err
			}
			out[n] = r
			return nil
		})
	return out, err
}

// DueFollow is a follow the placement pass looks at, with its tenant and its channel's package type
// (spec 0034: a follow takes its source's names of that type only), and when the pass last looked at
// it (zero: never; spec 0053: a name it loses is told of once per new build).
type DueFollow struct {
	TenantID, ChannelID, Source string
	PackageType                 string
	CheckedAt                   time.Time
}

// DueFollows lists the follows of signed channels of active tenants the placement pass should look
// at: every one (sweep), or those whose source has a build made since the pass last looked.
func (s *Store) DueFollows(ctx context.Context, sweep bool) ([]DueFollow, error) {
	q := `SELECT c.tenant_id, f.channel_id, f.source, c.package_type, f.checked_at FROM channel_follows f JOIN channels c ON c.id = f.channel_id
JOIN tenants t ON t.id = c.tenant_id WHERE c.kind = 'signed' AND t.state = 'active' AND t.deleting_at IS NULL`
	if !sweep {
		q += ` AND EXISTS (SELECT 1 FROM builds b WHERE b.tenant_id = c.tenant_id AND b.package_type = c.package_type AND b.source = f.source
	AND (f.checked_at IS NULL OR b.created_at > f.checked_at))`
	}
	var out []DueFollow
	err := s.eachRow(ctx, q+" ORDER BY c.tenant_id, f.channel_id, f.source", nil, func(sc func(...any) error) error {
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

// FollowLook records the placement pass's look at a follow, begun at start: when (builds made after
// it are looked at next time) and the names it skipped, with the reason (transitional: the skip rows
// go in spec 0053 phase 4d, a loss being an event, follow.skip). A follow set again since the look
// began is left alone.
func (s *Store) FollowLook(ctx context.Context, f DueFollow, start, at time.Time, skips map[string]string) error {
	return s.InTx(ctx, "", func(tx *Tx) error {
		res, err := tx.exec(ctx, "UPDATE channel_follows SET checked_at = ? WHERE channel_id = ? AND source = ? AND set_at <= ?",
			tx.s.d.timeArg(at), f.ChannelID, f.Source, tx.s.d.timeArg(start))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		if _, err := tx.exec(ctx, "DELETE FROM follow_skips WHERE channel_id = ? AND source = ?", f.ChannelID, f.Source); err != nil {
			return err
		}
		for name, reason := range skips {
			if len(reason) > 200 {
				reason = strings.ToValidUTF8(reason[:200], "")
			}
			if _, err := tx.exec(ctx, "INSERT INTO follow_skips (channel_id, source, name, reason) VALUES (?, ?, ?, ?)",
				f.ChannelID, f.Source, name, reason); err != nil {
				return err
			}
		}
		return nil
	})
}

// SourceNames lists the names of a type a tenant's source has builds of.
func (s *Store) SourceNames(ctx context.Context, tenantID, packageType, source string) ([]string, error) {
	var out []string
	err := s.eachRow(ctx, "SELECT DISTINCT name FROM builds WHERE tenant_id = ? AND package_type = ? AND source = ? ORDER BY name",
		[]any{tenantID, packageType, source},
		func(sc func(...any) error) error {
			var n string
			if err := sc(&n); err != nil {
				return err
			}
			out = append(out, n)
			return nil
		})
	return out, err
}

// SourceNamesSince lists the names of a type a tenant's source has a build of made after since (spec
// 0053: a name a follow loses is told of once per new build).
func (s *Store) SourceNamesSince(ctx context.Context, tenantID, packageType, source string, since time.Time) (map[string]bool, error) {
	out := map[string]bool{}
	err := s.eachRow(ctx, "SELECT DISTINCT name FROM builds WHERE tenant_id = ? AND package_type = ? AND source = ? AND created_at > ?",
		[]any{tenantID, packageType, source, s.d.timeArg(since)},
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
