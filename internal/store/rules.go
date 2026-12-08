package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
)

// Spec 0033: the placement pass's reads and bookkeeping.

// DueRule is a channel's rule the placement pass looks at; its name is of the channel's package
// type (spec 0034).
type DueRule struct {
	TenantID, ChannelID, Name, Source, Mode string
	PackageType                             string
	// Told is the version the rule's last source.waiting named (spec 0041), as DueRules read it
	Told string
}

// DueRules lists the rules with a mode, of signed and passthrough channels of active tenants (spec
// 0053 phase 4b: a passthrough channel's one follow places too), that the placement pass should look
// at: every one (sweep), or those whose source has a build of the name made since the pass last
// looked (or never looked), or whose hold the pass waits for has ended (spec 0033 phase A2). A rule
// of the tenant's own source is never the pass's: it is everyone who may publish in the tenant. A
// rule without a mode is never the pass's (an arrival's on a channel's route: the channel serves
// what lands in it).
func (s *Store) DueRules(ctx context.Context, sweep bool) ([]DueRule, error) {
	q := `SELECT c.tenant_id, cs.channel_id, cs.name, cs.source, cs.mode, c.package_type, cs.told_version FROM channel_sources cs
JOIN channels c ON c.id = cs.channel_id JOIN tenants t ON t.id = c.tenant_id
WHERE c.kind IN ('signed', 'passthrough') AND t.state = 'active' AND t.deleting_at IS NULL AND cs.source <> 'tenant'
	AND cs.mode IN ('auto', 'manual', 'follow')`
	var args []any
	if !sweep {
		q += ` AND (cs.due_at <= ? OR EXISTS (SELECT 1 FROM builds b WHERE b.tenant_id = c.tenant_id AND b.package_type = c.package_type
	AND b.source = cs.source AND b.name = cs.name AND (cs.checked_at IS NULL OR b.created_at > cs.checked_at)))`
		args = append(args, s.d.timeArg(s.Now()))
	}
	var rules []DueRule
	err := s.eachRow(ctx, q+" ORDER BY c.tenant_id, cs.channel_id, cs.name", args, func(sc func(...any) error) error {
		var r DueRule
		var told sql.NullString
		if err := sc(&r.TenantID, &r.ChannelID, &r.Name, &r.Source, &r.Mode, &r.PackageType, &told); err != nil {
			return err
		}
		r.Told = told.String
		if pkgtype.Known(r.PackageType) { // spec 0034: a channel of a type this binary does not know places nothing
			rules = append(rules, r)
		}
		return nil
	})
	return rules, err
}

// MaxNamesIn is the most names a read narrowed to names lists in one statement (namesIn); more read
// every name.
const MaxNamesIn = 500

// namesIn narrows a statement to names (a column), appending them to args; none, or more than
// MaxNamesIn, narrows nothing.
func namesIn(column string, names []string, args []any) (string, []any) {
	if len(names) == 0 || len(names) > MaxNamesIn {
		return "", args
	}
	for _, n := range names {
		args = append(args, n)
	}
	return " AND " + column + " IN (?" + strings.Repeat(", ?", len(names)-1) + ")", args
}

// SourceBuilds lists a tenant's builds of a package (type, name) from a source: its catalogue
// entries.
func (s *Store) SourceBuilds(ctx context.Context, tenantID, packageType, source, name string) ([]Build, error) {
	return sourceBuilds(ctx, s.query, tenantID, packageType, source, name)
}

// SourceBuilds is Store.SourceBuilds in the transaction (spec 0053 phase 4c: what orders an
// upstream's versions, read again under a channel's lock).
func (t *Tx) SourceBuilds(ctx context.Context, tenantID, packageType, source, name string) ([]Build, error) {
	return sourceBuilds(ctx, t.query, tenantID, packageType, source, name)
}

func sourceBuilds(ctx context.Context, query queryFn, tenantID, packageType, source, name string) ([]Build, error) {
	rows, err := query(ctx, "SELECT "+buildCols+" FROM builds WHERE tenant_id = ? AND package_type = ? AND source = ? AND name = ? ORDER BY created_at, id",
		tenantID, packageType, source, name)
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

// rowScanner adapts eachRow's scan function to scanBuild's.
type rowScanner func(...any) error

func (f rowScanner) Scan(dst ...any) error { return f(dst...) }

// SourceReleases lists a source's releases of a name in a channel, every version and state, with
// what their builds say, and its purged slots (state ReleasePurged: the source's, and those
// purged before slots had a source).
func (t *Tx) SourceReleases(ctx context.Context, channelID, source, name string) ([]Candidate, error) {
	rows, err := t.query(ctx, "SELECT "+candidateCols+" FROM releases r JOIN builds b ON b.id = r.build_id"+
		" WHERE r.channel_id = ? AND r.source = ? AND r.name = ?", channelID, source, name)
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for rows.Next() {
		c, err := scanCandidate(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	purged, err := t.query(ctx, "SELECT release_id, package_version, platform, slot, abi, body_hash, seq FROM purged_slots"+
		" WHERE channel_id = ? AND source IN (?, '*') AND name = ?", channelID, source, name)
	if err != nil {
		return nil, err
	}
	defer purged.Close()
	for purged.Next() {
		c := Candidate{Release: Release{ChannelID: channelID, Source: source, Name: name, State: ReleasePurged}}
		var seq sql.NullInt64
		if err := purged.Scan(&c.ID, &c.PackageVersion, &c.Platform, &c.Slot, &c.ABI, &c.BodyHash, &seq); err != nil {
			return nil, err
		}
		c.Seq = seq.Int64
		out = append(out, c)
	}
	return out, purged.Err()
}

// RuleReads are what the placement pass reads of a rule (SourceBuilds, NeverPlaced and
// SourceReleases), for many rules of a channel at once, by (source, name) (spec 0041: the sources
// answer looks at every rule of a channel).
type RuleReads struct {
	Builds      map[[2]string][]Build
	NeverPlaced map[string]bool // build ids
	Releases    map[[2]string][]Candidate
	// Slots are the channel's purged slots by name, Source "*" for one purged before slots had a
	// source (it is every source's)
	Slots map[string][]Candidate
	// Cells are, for an upstream source's names, the bodies its cells hold now (CellBodies)
	Cells map[[2]string]map[[2]string]string
}

// CellBodies are the bodies an upstream's cells of a name ("": every name) hold now, by name, each
// cell's by its (DuckDB version, platform) (spec 0053 phase 4b: what orders an upstream's versions,
// per channel cell).
func (s *Store) CellBodies(ctx context.Context, upstreamID, name string) (map[string]map[[2]string]string, error) {
	return cellBodies(ctx, s.query, upstreamID, name)
}

// CellBodies is Store.CellBodies in the transaction.
func (t *Tx) CellBodies(ctx context.Context, upstreamID, name string) (map[string]map[[2]string]string, error) {
	return cellBodies(ctx, t.query, upstreamID, name)
}

func cellBodies(ctx context.Context, query queryFn, upstreamID, name string) (map[string]map[[2]string]string, error) {
	q, args := "SELECT name, duckdb_version, platform, body_hash FROM upstream_cells WHERE upstream_id = ? AND body_hash IS NOT NULL", []any{upstreamID}
	if name != "" {
		q, args = q+" AND name = ?", append(args, name)
	}
	rows, err := query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[[2]string]string{}
	for rows.Next() {
		var n, v, p, h string
		if err := rows.Scan(&n, &v, &p, &h); err != nil {
			return nil, err
		}
		if out[n] == nil {
			out[n] = map[[2]string]string{}
		}
		out[n][[2]string{v, p}] = h
	}
	return out, rows.Err()
}

// Of are a (source, name)'s builds, and its releases and purged slots in the channel, as
// SourceBuilds and SourceReleases answer them.
func (rr RuleReads) Of(source, name string) ([]Build, []Candidate) {
	rels := slices.Clone(rr.Releases[[2]string{source, name}])
	for _, c := range rr.Slots[name] {
		if c.Source == source || c.Source == "*" {
			c.Source = source
			rels = append(rels, c)
		}
	}
	return rr.Builds[[2]string{source, name}], rels
}

// ChannelRuleReads reads, for a channel's rules with a mode (of one name, or every name: ""), the
// catalogue builds of each rule's (source, name), those purged for good, and the releases and purged
// slots of those names in the channel: four statements, however many rules. A rule without a mode
// (an arrival's: a mirror's names in its own channel) waits for nothing, and is not read.
func (s *Store) ChannelRuleReads(ctx context.Context, ch Channel, name string) (RuleReads, error) {
	rr := RuleReads{Builds: map[[2]string][]Build{}, NeverPlaced: map[string]bool{}, Releases: map[[2]string][]Candidate{}, Slots: map[string][]Candidate{},
		Cells: map[[2]string]map[[2]string]string{}}
	of, args := "", []any{ch.ID, ch.TenantID, ch.PackageType}
	if name != "" {
		of, args = " AND cs.name = ?", append(args, name)
	}
	rules := ` FROM builds b JOIN channel_sources cs ON cs.source = b.source AND cs.name = b.name
WHERE cs.channel_id = ? AND cs.mode <> '' AND b.tenant_id = ? AND b.package_type = ?` + of
	if err := s.eachRow(ctx, "SELECT "+prefixed("b.", buildCols)+rules+" ORDER BY b.created_at, b.id", args, func(sc func(...any) error) error {
		b, err := scanBuild(rowScanner(sc))
		if err == nil {
			k := [2]string{b.Source, b.Name}
			rr.Builds[k] = append(rr.Builds[k], b)
		}
		return err
	}); err != nil {
		return rr, err
	}
	if err := s.eachRow(ctx, "SELECT b.id"+rules+" AND "+neverPlaced, args, func(sc func(...any) error) error {
		var id string
		err := sc(&id)
		rr.NeverPlaced[id] = err == nil
		return err
	}); err != nil {
		return rr, err
	}
	// the names of the channel's rules with a mode only
	on, rargs := " AND r.name IN (SELECT cs.name FROM channel_sources cs WHERE cs.channel_id = r.channel_id AND cs.mode <> '')", []any{ch.ID}
	if name != "" {
		on, rargs = on+" AND r.name = ?", append(rargs, name)
	}
	if err := s.eachRow(ctx, "SELECT "+candidateCols+" FROM releases r JOIN builds b ON b.id = r.build_id WHERE r.channel_id = ?"+on, rargs,
		func(sc func(...any) error) error {
			c, err := scanCandidate(rowScanner(sc))
			if err == nil {
				k := [2]string{c.Source, c.Name}
				rr.Releases[k] = append(rr.Releases[k], c)
			}
			return err
		}); err != nil {
		return rr, err
	}
	// spec 0053 phase 4b: the bodies an upstream source's cells hold now, which order its versions;
	// one read per upstream
	read := map[string]map[string]map[[2]string]string{}
	for k := range rr.Builds {
		id, ok := strings.CutPrefix(k[0], SourceUpstreamPrefix)
		if !ok {
			continue
		}
		if _, done := read[id]; !done {
			cells, err := s.CellBodies(ctx, id, name)
			if err != nil {
				return rr, err
			}
			read[id] = cells
		}
		rr.Cells[k] = read[id][k[1]]
	}
	on = strings.ReplaceAll(on, "r.", "p.")
	err := s.eachRow(ctx, "SELECT p.release_id, p.package_version, p.platform, p.slot, p.abi, p.body_hash, p.seq, p.source, p.name FROM purged_slots p WHERE p.channel_id = ?"+on,
		rargs, func(sc func(...any) error) error {
			c := Candidate{Release: Release{ChannelID: ch.ID, State: ReleasePurged}}
			var seq sql.NullInt64
			if err := sc(&c.ID, &c.PackageVersion, &c.Platform, &c.Slot, &c.ABI, &c.BodyHash, &seq, &c.Source, &c.Name); err != nil {
				return err
			}
			c.Seq = seq.Int64
			rr.Slots[c.Name] = append(rr.Slots[c.Name], c)
			return nil
		})
	return rr, err
}

// SetRuleChecked records the placement pass's look at a rule, begun at start: when (builds made
// after it are looked at next time), its outcome ("" for none), and when the first hold it waits for
// ends (spec 0033 phase A2: due, zero for none). A rule changed since the look began (its source,
// its mode), or made to be looked at again since (RecheckRules at or after start: times are of
// microseconds in every dialect, and a recheck in the look's own microsecond counts as after), is
// left alone, to be looked at again.
func (s *Store) SetRuleChecked(ctx context.Context, r DueRule, start, at time.Time, outcome string, due time.Time) error {
	if len(outcome) > 400 {
		outcome = strings.ToValidUTF8(outcome[:400], "")
	}
	return s.InTx(ctx, "", func(tx *Tx) error {
		var o, oat any
		if outcome != "" {
			o, oat = outcome, tx.s.d.timeArg(tx.Now())
		}
		_, err := tx.exec(ctx, `UPDATE channel_sources SET checked_at = ?, outcome = ?, outcome_at = ?, due_at = ?
WHERE channel_id = ? AND name = ? AND source = ? AND mode = ? AND set_at <= ? AND (checked_at IS NOT NULL OR due_at IS NULL OR due_at < ?)`,
			tx.s.d.timeArg(at), o, oat, tx.s.d.nullTimeArg(due), r.ChannelID, r.Name, r.Source, r.Mode, tx.s.d.timeArg(start), tx.s.d.timeArg(start))
		return err
	})
}

// SetRuleOutcome records a look at a rule that failed (an error, not a placement's refusal): its
// outcome only. When the pass looked and what it waits for stay as they were, so the rule is looked
// at again by the next pass (spec 0033 phase A2). A rule changed since the look began is left alone.
func (s *Store) SetRuleOutcome(ctx context.Context, r DueRule, start time.Time, outcome string) error {
	if len(outcome) > 400 {
		outcome = strings.ToValidUTF8(outcome[:400], "")
	}
	return s.InTx(ctx, "", func(tx *Tx) error {
		_, err := tx.exec(ctx, `UPDATE channel_sources SET outcome = ?, outcome_at = ?
WHERE channel_id = ? AND name = ? AND source = ? AND mode = ? AND set_at <= ?`,
			outcome, tx.s.d.timeArg(tx.Now()), r.ChannelID, r.Name, r.Source, r.Mode, tx.s.d.timeArg(start))
		return err
	})
}

// TellWaiting records that a look at a rule, begun at start, found version waiting under it (spec
// 0041): told_version and the event (event, in the same transaction), by an update that requires
// what the look read: the rule's source and mode unchanged, set_at not after start, and told_version
// still r.Told. Of two looks that read the same told_version only the first to commit tells; told
// reports whether this one did.
func (s *Store) TellWaiting(ctx context.Context, r DueRule, start time.Time, version string, event func(*Tx) error) (told bool, err error) {
	err = s.InTx(ctx, "", func(tx *Tx) error {
		told = false
		q, args := `UPDATE channel_sources SET told_version = ? WHERE channel_id = ? AND name = ? AND source = ? AND mode = ? AND set_at <= ?`,
			[]any{version, r.ChannelID, r.Name, r.Source, r.Mode, tx.s.d.timeArg(start)}
		if r.Told == "" {
			q += " AND told_version IS NULL"
		} else {
			q, args = q+" AND told_version = ?", append(args, r.Told)
		}
		res, err := tx.exec(ctx, q, args...)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return err
		}
		told = true
		return event(tx)
	})
	return told && err == nil, err
}

// upstreamYanked holds for a build (b) its upstream yanked (spec 0039: an applied revocation of
// state yanked) that no administrator lifted: spec 0053 phase 4b, no channel places it from then on.
const upstreamYanked = `EXISTS (SELECT 1 FROM upstream_revocations v WHERE v.build_id = b.id AND v.applied_state = 'yanked'
	AND COALESCE(v.lifted_state, '') = '')`

// neverPlaced holds for a build (b) no rule, follow or placement by hand places again: released
// nowhere, its body purged out of some channel of its type (spec 0016: for good), or yanked by its
// upstream until a lift.
const neverPlaced = `(NOT EXISTS (SELECT 1 FROM releases r WHERE r.build_id = b.id)
AND EXISTS (SELECT 1 FROM purged_slots p JOIN channels c ON c.id = p.channel_id WHERE c.tenant_id = b.tenant_id
	AND c.package_type = b.package_type AND p.name = b.name AND p.package_version = b.package_version AND p.body_hash = b.body_hash
	AND p.source IN (b.source, '*')) OR ` + upstreamYanked + `)`

// UpstreamYanked reports whether a build's upstream yanked it and no administrator lifted the yank
// (spec 0039; spec 0053 phase 4b: no channel places it from then on).
func (t *Tx) UpstreamYanked(ctx context.Context, buildID string) (bool, error) {
	var n int
	err := t.queryRow(ctx, "SELECT COUNT(*) FROM builds b WHERE b.id = ? AND "+upstreamYanked, buildID).Scan(&n)
	return n > 0, err
}

// MakeSourceDue makes the placement pass look again at a tenant's rules of a source's name and at
// its follows of the source (spec 0053 phase 4b: a lifted yank lets its build be placed again).
func (t *Tx) MakeSourceDue(ctx context.Context, tenantID, source, name string) error {
	now := t.s.d.timeArg(t.Now())
	if _, err := t.exec(ctx, `UPDATE channel_sources SET checked_at = NULL, due_at = ? WHERE source = ? AND name = ?
AND channel_id IN (SELECT id FROM channels WHERE tenant_id = ?)`, now, source, name, tenantID); err != nil {
		return err
	}
	_, err := t.exec(ctx, "UPDATE channel_follows SET due_at = ? WHERE source = ? AND channel_id IN (SELECT id FROM channels WHERE tenant_id = ?)",
		now, source, tenantID)
	return err
}

// NeverPlaced are a tenant's builds of a package (type, name) from a source that are never placed
// again: purged for good (released nowhere, and a purge took the body out of some channel of the
// type, spec 0016), or yanked by their upstream and not lifted (spec 0039; spec 0053 phase 4b: the
// yank reaches the channels placing later).
func (s *Store) NeverPlaced(ctx context.Context, tenantID, packageType, source, name string) (map[string]bool, error) {
	out := map[string]bool{}
	err := s.eachRow(ctx, `SELECT b.id FROM builds b WHERE b.tenant_id = ? AND b.package_type = ? AND b.source = ? AND b.name = ?
AND `+neverPlaced, []any{tenantID, packageType, source, name},
		func(sc func(...any) error) error {
			var id string
			if err := sc(&id); err != nil {
				return err
			}
			out[id] = true
			return nil
		})
	return out, err
}

// SetLanded marks a build landed in the catalogue without a release (spec 0033), kept from the
// collector until a release takes it; one with a release is left as it is.
func (t *Tx) SetLanded(ctx context.Context, buildID string) error {
	if err := t.keepRoom(ctx, buildID); err != nil { // spec 0038: kept within the tenant's bytes limit
		return err
	}
	_, err := t.exec(ctx, "UPDATE builds SET landed = ? WHERE id = ? AND NOT EXISTS (SELECT 1 FROM releases r WHERE r.build_id = builds.id)", true, buildID)
	return err
}

// ValidRuleMode says whether m is a mode an administrator sets.
func ValidRuleMode(m string) error {
	if m != RuleAuto && m != RuleManual {
		return fmt.Errorf("%w: a rule's mode is auto or manual", ErrInvalid)
	}
	return nil
}

// SourceVersions are a tenant's catalogue of a type: the versions of each (source, name) it has
// builds of, in the order they arrived (by their earliest build; spec 0053 phase 4b: an upstream's
// versions are ordered so); of the names given only (none: every name).
func (s *Store) SourceVersions(ctx context.Context, tenantID, packageType string, names ...string) (map[[2]string][]string, error) {
	out := map[[2]string][]string{}
	of, args := namesIn("name", names, []any{tenantID, packageType})
	err := s.eachRow(ctx, `SELECT source, name, package_version FROM builds WHERE tenant_id = ? AND package_type = ?`+of+`
GROUP BY source, name, package_version ORDER BY MIN(created_at), package_version`, args, func(sc func(...any) error) error {
		var src, name, v string
		if err := sc(&src, &name, &v); err != nil {
			return err
		}
		k := [2]string{src, name}
		out[k] = append(out[k], v)
		return nil
	})
	return out, err
}

// HeldVersions are a tenant's catalogue of a type's held versions (spec 0033 phase A2): those of each
// (source, name) with a build held now, each with the latest end of hold of its builds held now, the
// moment it leaves held (spec 0041: held_until).
func (s *Store) HeldVersions(ctx context.Context, tenantID, packageType string) (map[[2]string]map[string]time.Time, error) {
	out := map[[2]string]map[string]time.Time{}
	err := s.eachRow(ctx, `SELECT source, name, package_version, MAX(available_at) FROM builds WHERE tenant_id = ? AND package_type = ?
AND available_at > ? GROUP BY source, name, package_version`, []any{tenantID, packageType, s.d.timeArg(s.Now())},
		func(sc func(...any) error) error {
			var src, name, v string
			var until time.Time
			if err := sc(&src, &name, &v, scanTime{&until}); err != nil {
				return err
			}
			k := [2]string{src, name}
			if out[k] == nil {
				out[k] = map[string]time.Time{}
			}
			out[k][v] = until
			return nil
		})
	return out, err
}

// RevokedVersions are a tenant's catalogue of a type's revoked versions (spec 0033 phase A2): those of
// each (source, name) with a revoked build.
func (s *Store) RevokedVersions(ctx context.Context, tenantID, packageType string) (map[[2]string][]string, error) {
	return s.versionsWhere(ctx, tenantID, packageType, "revoked_at IS NOT NULL")
}

// versionsWhere are a tenant's catalogue of a type's versions with a build matching cond, by (source,
// name).
func (s *Store) versionsWhere(ctx context.Context, tenantID, packageType, cond string, args ...any) (map[[2]string][]string, error) {
	out := map[[2]string][]string{}
	err := s.eachRow(ctx, `SELECT source, name, package_version FROM builds WHERE tenant_id = ? AND package_type = ? AND `+cond+`
GROUP BY source, name, package_version`, append([]any{tenantID, packageType}, args...), func(sc func(...any) error) error {
		var src, name, v string
		if err := sc(&src, &name, &v); err != nil {
			return err
		}
		k := [2]string{src, name}
		out[k] = append(out[k], v)
		return nil
	})
	return out, err
}

// Rule is a channel's rule, by the channel's name (TenantRules).
type Rule struct {
	Channel, Name, Source, Mode string
}

// TenantRules lists every rule of a tenant's channels of a type (a rule's name is of its channel's
// type).
func (s *Store) TenantRules(ctx context.Context, tenantID, packageType string) ([]Rule, error) {
	var out []Rule
	err := s.eachRow(ctx, `SELECT c.name, cs.name, cs.source, cs.mode FROM channel_sources cs JOIN channels c ON c.id = cs.channel_id
WHERE c.tenant_id = ? AND c.package_type = ? ORDER BY c.name, cs.name`, []any{tenantID, packageType}, func(sc func(...any) error) error {
		var r Rule
		if err := sc(&r.Channel, &r.Name, &r.Source, &r.Mode); err != nil {
			return err
		}
		out = append(out, r)
		return nil
	})
	return out, err
}

// Placed is a release of a build, by its channel's name and its state (BuildPlacements), and its
// visibility (spec 0053: a promote holder's placement keeps the previous channel's privacy; not in
// answers).
type Placed struct {
	Channel    string `json:"channel"`
	State      string `json:"state"`
	Visibility string `json:"-"`
}

// PlacementsOf lists where one of a tenant's builds is released, by channel name (spec 0053 phase
// 4c: a publication's answer).
func (s *Store) PlacementsOf(ctx context.Context, tenantID, buildID string) ([]Placed, error) {
	out := []Placed{}
	err := s.eachRow(ctx, `SELECT c.name, r.state, r.visibility FROM releases r JOIN channels c ON c.id = r.channel_id
WHERE r.tenant_id = ? AND r.build_id = ? ORDER BY c.name`, []any{tenantID, buildID},
		func(sc func(...any) error) error {
			var p Placed
			if err := sc(&p.Channel, &p.State, &p.Visibility); err != nil {
				return err
			}
			out = append(out, p)
			return nil
		})
	return out, err
}

// BuildPlacements lists where a tenant's builds of a package (type, name) from a source are
// released, by build id.
func (s *Store) BuildPlacements(ctx context.Context, tenantID, packageType, source, name string) (map[string][]Placed, error) {
	out := map[string][]Placed{}
	err := s.eachRow(ctx, `SELECT r.build_id, c.name, r.state, r.visibility FROM releases r JOIN channels c ON c.id = r.channel_id
WHERE r.tenant_id = ? AND c.package_type = ? AND r.source = ? AND r.name = ? ORDER BY c.name`, []any{tenantID, packageType, source, name},
		func(sc func(...any) error) error {
			var id string
			var p Placed
			if err := sc(&id, &p.Channel, &p.State, &p.Visibility); err != nil {
				return err
			}
			out[id] = append(out[id], p)
			return nil
		})
	return out, err
}

// ErrCatalogueSlot is a build refused because its source has another body of the version in the
// slot (spec 0033: a version is immutable within its source in the whole tenant).
var ErrCatalogueSlot = errors.New("store: the source's slot holds another body; a fix is a new version")

// ErrCatalogueFull is a build refused because its source holds as many entries or bytes as it may
// (spec 0033: catalogue.max_entries, catalogue.max_bytes).
var ErrCatalogueFull = errors.New("store: the source's catalogue is full")

// SourceUsage is how many builds a tenant's source holds placed nowhere (its catalogue's backlog:
// released builds are the channels'), and their bodies' bytes. A withdrawn entry counts, released or
// not (spec 0033 phase B: kept for good, its body with it): a source that publishes and withdraws
// does not grow a tenant's storage without bound. The source's entries' icons count in bytes too
// (spec 0036: icon_bytes), whether or not the entries still have builds.
func (s *Store) SourceUsage(ctx context.Context, tenantID, source string) (entries int, bytes int64, err error) {
	var n, icons sql.NullInt64
	err = s.db.QueryRowContext(ctx, s.d.rebind(`SELECT COUNT(*), SUM(bl.body_len) FROM builds b JOIN tenants t ON t.id = b.tenant_id
LEFT JOIN blobs bl ON bl.domain = t.storage_domain AND bl.body_hash = b.body_hash WHERE b.tenant_id = ? AND b.source = ?
AND (b.withdrawn_at IS NOT NULL OR NOT EXISTS (SELECT 1 FROM releases r WHERE r.build_id = b.id))`), tenantID, source).Scan(&entries, &n)
	if err != nil {
		return 0, 0, err
	}
	sum := "SUM(icon_bytes)"
	if s.d.Name == "sqlserver" {
		sum = "SUM(CAST(icon_bytes AS bigint))" // spec 0038: an int sum overflows at 2 GiB
	}
	err = s.db.QueryRowContext(ctx, s.d.rebind(`SELECT `+sum+` FROM entry_meta WHERE tenant_id = ? AND source = ?`), tenantID,
		source).Scan(&icons)
	return entries, n.Int64 + icons.Int64, err
}

// LandedBuild is a build landed in the catalogue without a release (TrimLanded's reads), with its
// arrival and when it becomes available (zero: on arrival).
type LandedBuild struct {
	ID, TenantID, PackageType, Source, Name, Version, Platform, Slot, BodyHash string
	CreatedAt, AvailableAt                                                     time.Time
}

const landedCols = "id, tenant_id, package_type, source, name, package_version, platform, slot, body_hash, created_at, available_at"

func scanLanded(out *[]LandedBuild) func(sc func(...any) error) error {
	return func(sc func(...any) error) error {
		var b LandedBuild
		if err := sc(&b.ID, &b.TenantID, &b.PackageType, &b.Source, &b.Name, &b.Version, &b.Platform, &b.Slot, &b.BodyHash,
			scanTime{&b.CreatedAt}, scanTime{&b.AvailableAt}); err != nil {
			return err
		}
		*out = append(*out, b)
		return nil
	}
}

// knownLanded keeps the builds of the types this binary registers (spec 0034: an older binary does
// not unland a newer one's builds of a type it does not know).
func knownLanded(bs []LandedBuild) []LandedBuild {
	return slices.DeleteFunc(bs, func(b LandedBuild) bool { return !pkgtype.Known(b.PackageType) })
}

// CrowdedLanded lists the landed builds of a publisher's or the tenant's (tenant, type, source, name,
// platform, slot) that has more than keep landed versions; of the registered types only. A withdrawn
// build is neither (spec 0033 phase B: never collected, it takes no landed version's place).
func (s *Store) CrowdedLanded(ctx context.Context, keep int) ([]LandedBuild, error) {
	var out []LandedBuild
	err := s.eachRow(ctx, "SELECT "+landedCols+` FROM builds b WHERE landed = ? AND source NOT LIKE 'upstream:%' AND withdrawn_at IS NULL AND EXISTS (
SELECT 1 FROM builds o WHERE o.landed = ? AND o.withdrawn_at IS NULL AND o.tenant_id = b.tenant_id AND o.package_type = b.package_type AND o.source = b.source
	AND o.name = b.name AND o.platform = b.platform AND o.slot = b.slot GROUP BY o.tenant_id HAVING COUNT(DISTINCT o.package_version) > ?)`,
		[]any{true, true, keep}, scanLanded(&out))
	return knownLanded(out), err
}

// StaleMirrorLanded lists a mirror's landed builds whose cell holds another body now (the cell moved
// on), or whose upstream is gone; of the registered types only. A build still held is kept, whatever
// its cell holds now: within the delay of a channel that takes its upstream's builds (spec 0053 phase
// 4b: one following the upstream, or with a rule naming it), for the placement pass to place when it
// ends, or held by its upstream's hold, which no longer delays the pass (spec 0053), kept the longer
// conservatively until source holds go in its phase 4d.
func (s *Store) StaleMirrorLanded(ctx context.Context) ([]LandedBuild, error) {
	var out []LandedBuild
	err := s.eachRow(ctx, "SELECT "+landedCols+" FROM builds b WHERE landed = ? AND source LIKE 'upstream:%'", []any{true}, scanLanded(&out))
	if err != nil {
		return nil, err
	}
	holds := map[string]*time.Duration{} // upstream source → the longest delay of the channels taking it (nil: the upstream is gone)
	now := s.Now()
	var stale []LandedBuild
	for _, b := range knownLanded(out) {
		id := strings.TrimPrefix(b.Source, SourceUpstreamPrefix)
		h, ok := holds[b.Source]
		if !ok {
			var n int
			if err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT COUNT(*) FROM upstreams WHERE id = ?"), id).Scan(&n); err != nil {
				return nil, err
			}
			if n > 0 {
				var sec sql.NullInt64
				if err := s.db.QueryRowContext(ctx, s.d.rebind(`SELECT MAX(c.hold_seconds) FROM channels c
WHERE c.id IN (SELECT f.channel_id FROM channel_follows f WHERE f.source = ?) OR c.id IN (SELECT cs.channel_id FROM channel_sources cs WHERE cs.source = ?)`),
					b.Source, b.Source).Scan(&sec); err != nil {
					return nil, err
				}
				d := time.Duration(sec.Int64) * time.Second
				h = &d
			}
			holds[b.Source] = h
		}
		if h != nil && (Build{CreatedAt: b.CreatedAt, AvailableAt: b.AvailableAt}).AvailableIn(*h).After(now) {
			continue // held: the pass places it in the channels taking it when the delay ends
		}
		var n int
		if err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT COUNT(*) FROM upstream_cells WHERE upstream_id = ? AND name = ? AND body_hash = ?"),
			id, b.Name, b.BodyHash).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			stale = append(stale, b)
		}
	}
	return stale, nil
}

// Unland lets the collector take builds landed in the catalogue that wait no more (spec 0033: an
// older version than those a source's name keeps): their grace starts now.
func (s *Store) Unland(ctx context.Context, ids []string) error {
	return s.InTx(ctx, "", func(tx *Tx) error {
		for _, id := range ids {
			if _, err := tx.exec(ctx, `UPDATE builds SET landed = ?, used_at = ? WHERE id = ? AND landed = ?
AND NOT EXISTS (SELECT 1 FROM releases r WHERE r.build_id = builds.id)`, false, tx.s.d.timeArg(tx.Now()), id, true); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteEntry deletes a tenant's build that no release holds (spec 0033: an entry purged from the
// catalogue; its slot is free, since no one could have installed it), with its licence-key records;
// the collector removes the body. It returns the build.
func (t *Tx) DeleteEntry(ctx context.Context, tenantID, id string) (Build, error) {
	b, err := scanBuild(t.queryRow(ctx, "SELECT "+buildCols+" FROM builds WHERE id = ? AND tenant_id = ?", id, tenantID))
	if err != nil {
		return Build{}, notFound(err, "build "+id)
	}
	if b.Withdrawn() { // spec 0033 phase B: its record keeps its body from arriving again
		return Build{}, fmt.Errorf("%w: a withdrawn entry stays in the catalogue", ErrWithdrawn)
	}
	if err := t.entryPlaced(ctx, b); err != nil {
		return Build{}, err
	}
	if _, err := t.exec(ctx, "DELETE FROM build_license_keys WHERE build_id = ?", id); err != nil {
		return Build{}, err
	}
	if _, err := t.exec(ctx, "DELETE FROM builds WHERE id = ?", id); err != nil {
		if t.s.d.foreignKey(err) { // a placement released it meanwhile
			return Build{}, fmt.Errorf("%w: the build was just released", ErrConflict)
		}
		return Build{}, err
	}
	// spec 0041: the last build of a (source, name) takes its decisions with it
	if err := t.dropEntryDecisions(ctx, b.TenantID, b.PackageType, b.Source, b.Name); err != nil {
		return Build{}, err
	}
	// a mirror's cell that landed it fetches it again at its next run
	if id, ok := strings.CutPrefix(b.Source, SourceUpstreamPrefix); ok {
		if _, err := t.exec(ctx, "UPDATE upstream_cells SET etag = NULL WHERE upstream_id = ? AND name = ? AND body_hash = ?", id, b.Name, b.BodyHash); err != nil {
			return Build{}, err
		}
	}
	return b, nil
}

// entryPlaced refuses (ErrConflict) a tenant's build that a release holds, or that was released once
// (its release purged since: it was installable, and stays with its slot taken).
func (t *Tx) entryPlaced(ctx context.Context, b Build) error {
	var n int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM releases WHERE build_id = ?", b.ID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: the build is released; yank and purge its releases first", ErrConflict)
	}
	if err := t.queryRow(ctx, `SELECT COUNT(*) FROM purged_slots p JOIN channels c ON c.id = p.channel_id WHERE c.tenant_id = ?
AND c.package_type = ? AND p.source = ? AND p.name = ? AND p.package_version = ? AND p.platform = ? AND p.slot = ? AND p.body_hash = ?`,
		b.TenantID, b.PackageType, b.Source, b.Name, b.PackageVersion, b.Platform, b.Slot(), b.BodyHash).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: the build was released (its release purged since): it stays in the catalogue", ErrConflict)
	}
	return nil
}

// DuckDBVersionKind is a DuckDB version's kind on the server (release, dev), "" when it is not
// registered.
func (s *Store) DuckDBVersionKind(ctx context.Context, name string) (string, error) {
	var kind string
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT kind FROM duckdb_versions WHERE name = ?"), name).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return kind, err
}

// DuckDBVersionKnown reports whether a DuckDB version is registered on the server.
func (s *Store) DuckDBVersionKnown(ctx context.Context, name string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT COUNT(*) FROM duckdb_versions WHERE name = ?"), name).Scan(&n)
	return n > 0, err
}

// BuildOf reads a tenant's build of a package (type, name) and body from a source; ok is false when
// there is none.
func (s *Store) BuildOf(ctx context.Context, tenantID, packageType, source, name, bodyHash string) (b Build, ok bool, err error) {
	b, err = scanBuild(s.db.QueryRowContext(ctx, s.d.rebind("SELECT "+buildCols+
		" FROM builds WHERE tenant_id = ? AND package_type = ? AND source = ? AND name = ? AND body_hash = ?"),
		tenantID, packageType, source, name, bodyHash))
	if errors.Is(err, sql.ErrNoRows) {
		return Build{}, false, nil
	}
	return b, err == nil, err
}

// SlotTaken refuses a build of a source other than the tenant's own when the source's slot holds
// another body, among its builds (legacy duplicates included) or its purged slots in the tenant's
// channels (spec 0033: a version is immutable within its source, even once its build is gone). A
// slot purged before slots had a source ('*') stays a matter of its own channel.
func (t *Tx) SlotTaken(ctx context.Context, b Build) error {
	if b.Source == SourceTenant || b.Source == "" {
		return nil // everyone who may publish in the tenant: the rule stays per channel
	}
	typ := b.PackageType
	if typ == "" {
		typ = pkgtype.Default
	}
	var n int
	err := t.queryRow(ctx, `SELECT COUNT(*) FROM builds WHERE tenant_id = ? AND package_type = ? AND source = ? AND name = ? AND package_version = ?
AND platform = ? AND slot = ? AND body_hash <> ?`, b.TenantID, typ, b.Source, b.Name, b.PackageVersion, b.Platform, b.Slot(), b.BodyHash).Scan(&n)
	if err == nil && n == 0 {
		err = t.queryRow(ctx, `SELECT COUNT(*) FROM purged_slots p JOIN channels c ON c.id = p.channel_id WHERE c.tenant_id = ?
AND c.package_type = ? AND p.source = ? AND p.name = ? AND p.package_version = ? AND p.platform = ? AND p.slot = ? AND p.body_hash <> ?`,
			b.TenantID, typ, b.Source, b.Name, b.PackageVersion, b.Platform, b.Slot(), b.BodyHash).Scan(&n)
	}
	if err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: %s %s %s %s", ErrCatalogueSlot, b.Name, b.PackageVersion, b.Platform, b.Slot())
	}
	return nil
}

// SlotTaken is the read before a body is stored (the insert checks again).
func (s *Store) SlotTaken(ctx context.Context, b Build) error {
	return s.InTx(ctx, "", func(tx *Tx) error { return tx.SlotTaken(ctx, b) })
}
