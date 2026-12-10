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

// DueRules lists the rules of signed and passthrough channels of active tenants (spec 0053 phase 4b:
// a passthrough channel's one follow places too), that the placement pass should look at: every one
// (sweep), or those whose source has a build of the name made since the pass last looked (or never
// looked), or whose channel's delay the pass waits for has ended (spec 0033 phase A2); the tenant's
// own source's too (spec 0053 phase 5a-3: it follows and takes automatic rules as any source), and
// any other source's (phase 5b-5: every tenant reads every source).
func (s *Store) DueRules(ctx context.Context, sweep bool, sources ...string) ([]DueRule, error) {
	q := `SELECT c.tenant_id, cs.channel_id, cs.name, cs.source, cs.mode, c.package_type, cs.told_version FROM channel_sources cs
JOIN channels c ON c.id = cs.channel_id JOIN tenants t ON t.id = c.tenant_id
WHERE c.kind IN ('signed', 'passthrough') AND t.state = 'active' AND t.deleting_at IS NULL`
	var args []any
	if !sweep {
		// a build since the last look the channel serves and has no release of (as DueFollows)
		q += ` AND (cs.due_at <= ? OR EXISTS (SELECT 1 FROM builds b WHERE b.package_type = c.package_type
	AND b.source = cs.source AND b.name = cs.name AND b.purged_at IS NULL AND (cs.checked_at IS NULL OR b.created_at > cs.checked_at)
	AND NOT EXISTS (SELECT 1 FROM releases r WHERE r.build_id = b.id AND r.channel_id = cs.channel_id)
	AND ` + servable("cs.channel_id") + `))`
		args = append(args, s.d.timeArg(s.Now()))
	}
	of, args := namesIn("cs.source", sources, args) // a kicked pass: the arriving sources' rules only
	q += of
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

// MaxNamesIn is the most names (or sources) a read narrowed to them lists in one statement (namesIn);
// more read every one.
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

// SourceBuilds lists the builds of a package (type, name) from a source: its catalogue entry's (spec
// 0053 phase 5b-5: any source's, every tenant reading every source).
func (s *Store) SourceBuilds(ctx context.Context, packageType, source, name string) ([]Build, error) {
	return sourceBuilds(ctx, s.query, packageType, source, name)
}

// SourceBuilds is Store.SourceBuilds in the transaction (spec 0053 phase 4c: what orders an
// upstream's versions, read again under a channel's lock).
func (t *Tx) SourceBuilds(ctx context.Context, packageType, source, name string) ([]Build, error) {
	return sourceBuilds(ctx, t.query, packageType, source, name)
}

func sourceBuilds(ctx context.Context, query queryFn, packageType, source, name string) ([]Build, error) {
	// spec 0053 phase 5b-1: a purged build's tombstone is placed nowhere; a taken-back build's
	// reason is read with it
	rows, err := query(ctx, "SELECT "+prefixed("b.", buildCols)+", "+takenBackReason+" FROM builds b WHERE b.package_type = ? AND b.source = ? "+
		"AND b.name = ? AND b.purged_at IS NULL ORDER BY b.created_at, b.id", packageType, source, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Build
	for rows.Next() {
		var reason sql.NullString
		b, err := scanBuild(rows, &reason)
		if err != nil {
			return nil, err
		}
		if b.Withdrawn() {
			b.WithdrawnReason = reason.String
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

// ChannelRuleReads reads, for a channel's rules (of one name, or every name: ""), the catalogue
// builds of each rule's (source, name), those purged for good, and the releases and purged slots of
// those names in the channel: four statements, however many rules.
func (s *Store) ChannelRuleReads(ctx context.Context, ch Channel, name string) (RuleReads, error) {
	rr := RuleReads{Builds: map[[2]string][]Build{}, NeverPlaced: map[string]bool{}, Releases: map[[2]string][]Candidate{}, Slots: map[string][]Candidate{},
		Cells: map[[2]string]map[[2]string]string{}}
	of, args := "", []any{ch.ID, ch.PackageType}
	if name != "" {
		of, args = " AND cs.name = ?", append(args, name)
	}
	rules := ` FROM builds b JOIN channel_sources cs ON cs.source = b.source AND cs.name = b.name
WHERE cs.channel_id = ? AND b.package_type = ? AND b.purged_at IS NULL` + of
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
	if err := s.eachRow(ctx, "SELECT b.id"+rules+" AND "+neverPlaced, append(slices.Clone(args), ch.TenantID), func(sc func(...any) error) error {
		var id string
		err := sc(&id)
		rr.NeverPlaced[id] = err == nil
		return err
	}); err != nil {
		return rr, err
	}
	// the names of the channel's rules only
	on, rargs := " AND r.name IN (SELECT cs.name FROM channel_sources cs WHERE cs.channel_id = r.channel_id)", []any{ch.ID}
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

// neverPlaced holds for a build (b) no rule, follow or placement by hand places again in the reading
// tenant (its one placeholder; neverPlacedIn names the tenant by an expression): released nowhere,
// and its body purged out of some channel of its type (spec 0016: for good).
var neverPlaced = neverPlacedIn("?")

// neverPlacedIn is neverPlaced in the tenant an expression names (spec 0053 phase 5a-4: a build's
// tenant is no column; the reading tenant's).
func neverPlacedIn(tenant string) string {
	return `(NOT EXISTS (SELECT 1 FROM releases r WHERE r.build_id = b.id)
AND EXISTS (SELECT 1 FROM purged_slots p JOIN channels c ON c.id = p.channel_id WHERE c.tenant_id = ` + tenant + `
	AND c.package_type = b.package_type AND p.name = b.name AND p.package_version = b.package_version AND p.body_hash = b.body_hash
	AND p.source IN (b.source, '*')))`
}

// NeverPlaced are the builds of a package (type, name) from a source (any source's, spec 0053 phase
// 5b-5) that are never placed again in the tenant: purged for good (released nowhere, and a purge took
// the body out of some channel of the type, spec 0016).
func (s *Store) NeverPlaced(ctx context.Context, tenantID, packageType, source, name string) (map[string]bool, error) {
	out := map[string]bool{}
	err := s.eachRow(ctx, `SELECT b.id FROM builds b WHERE b.package_type = ? AND b.source = ? AND b.name = ?
AND b.purged_at IS NULL AND `+neverPlaced, []any{packageType, source, name, tenantID},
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

// SetLanded marks a build landed in the catalogue (spec 0033), kept from the collector: a tenant
// source's until its purge, an upstream's until the trim lets it go (spec 0053 phase 5b-1: a release
// no longer unlands it).
func (t *Tx) SetLanded(ctx context.Context, buildID string) error {
	_, err := t.exec(ctx, "UPDATE builds SET landed = ? WHERE id = ? AND purged_at IS NULL", true, buildID)
	return err
}

// ValidRuleMode says whether m is a mode an administrator sets.
func ValidRuleMode(m string) error {
	if m != RuleAuto && m != RuleManual {
		return fmt.Errorf("%w: a rule's mode is auto or manual", ErrInvalid)
	}
	return nil
}

// SourceVersions are the catalogue of a type (spec 0053 phase 5b-5: every source's, every tenant
// reading every source): the versions of each (source, name) with builds, in the order they arrived
// (by their earliest build; spec 0053 phase 4b: an upstream's versions are ordered so); of the sources
// given only and of the names given only (none of either, or more than MaxNamesIn: every one), the
// reads that name them seeking by source or by name. A purged build's tombstone lists no version (spec
// 0053 phase 5b-1).
func (s *Store) SourceVersions(ctx context.Context, packageType string, sources, names []string) (map[[2]string][]string, error) {
	out := map[[2]string][]string{}
	of, args := namesIn("source", sources, []any{packageType})
	ofNames, args := namesIn("name", names, args)
	err := s.eachRow(ctx, `SELECT source, name, package_version FROM builds WHERE package_type = ? AND purged_at IS NULL`+of+ofNames+`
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

// versionsWhere are the versions of a type, of every source (spec 0053 phase 5b-5), with a build
// matching cond (no placeholder), by (source, name); of the sources and names given only (none: every
// one).
func (s *Store) versionsWhere(ctx context.Context, packageType, cond string, sources, names []string) (map[[2]string][]string, error) {
	out := map[[2]string][]string{}
	of, args := namesIn("source", sources, []any{packageType})
	ofNames, args := namesIn("name", names, args)
	err := s.eachRow(ctx, `SELECT source, name, package_version FROM builds WHERE package_type = ? AND purged_at IS NULL
AND `+cond+of+ofNames+` GROUP BY source, name, package_version`, args, func(sc func(...any) error) error {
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

// PlacementsOf lists where a build is released in a tenant's channels, by channel name (spec 0053
// phase 4c: a publication's answer).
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

// BuildPlacements lists where the builds of a package (type, name) from one of a tenant's sources
// are released in its channels, by build id.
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

// ErrCatalogueFull is a build refused because its source holds as many bytes as it may (spec 0033:
// catalogue.max_bytes).
var ErrCatalogueFull = errors.New("store: the source's catalogue is full")

// SourceUsage is the bytes of a source's backlog in the catalogue (spec 0053 phase 5b-1,
// catalogue.max_bytes): the stored bodies of its builds no release holds, landed or not collected yet
// (a released build counts nothing, nor a purged build's tombstone); and its entries' icons (spec
// 0036: icon_bytes), whether or not the entries still have builds.
func (s *Store) SourceUsage(ctx context.Context, source string) (int64, error) {
	var n, icons sql.NullInt64
	err := s.db.QueryRowContext(ctx, s.d.rebind(`SELECT SUM(bl.body_len) FROM builds b
JOIN blobs bl ON bl.domain = ? AND bl.body_hash = b.body_hash WHERE b.source = ?
AND b.purged_at IS NULL AND NOT EXISTS (SELECT 1 FROM releases r WHERE r.build_id = b.id)`), DefaultDomain, source).Scan(&n)
	if err != nil {
		return 0, err
	}
	sum := "SUM(icon_bytes)"
	if s.d.Name == "sqlserver" {
		sum = "SUM(CAST(icon_bytes AS bigint))" // spec 0038: an int sum overflows at 2 GiB
	}
	err = s.db.QueryRowContext(ctx, s.d.rebind(`SELECT `+sum+` FROM entry_meta WHERE source = ?`), source).Scan(&icons)
	return n.Int64 + icons.Int64, err
}

// Evictable is a build the intake may delete for room (spec 0053 phase 5b-1), with its body's length.
type Evictable struct {
	ID  string
	Len int64
}

// evictable is the condition of a build (b) the intake may delete for room (spec 0053 phase 5b-1): an
// upstream's the trim let go (not landed: its body can be fetched again), neither taken back (the
// collector's, its rows keeping its body from arriving again) nor a tombstone, that no release holds.
const evictable = `b.source LIKE 'upstream:%' AND b.landed = ? AND b.withdrawn_at IS NULL AND b.purged_at IS NULL
AND NOT EXISTS (SELECT 1 FROM releases r WHERE r.build_id = b.id)`

// collectable is the condition of a build (b) the collector may take once it is neither landed nor
// released: not a tombstone, and not a tenant source's taken-back build (spec 0053 phase 5b-1: an
// upstream's is, its take-back's rows keeping its body from arriving again).
const collectable = "b.purged_at IS NULL AND (b.withdrawn_at IS NULL OR b.source LIKE 'upstream:%')"

// EvictableBuilds lists a source's builds the intake may delete for room (spec 0053 phase 5b-1: an
// upstream's the trim let go, not taken back, that no release holds and the collector has not
// deleted yet), least recently used first, at most limit, with their bodies' lengths (a body no
// longer stored is none of them: it counts nothing).
func (s *Store) EvictableBuilds(ctx context.Context, source string, limit int) ([]Evictable, error) {
	var out []Evictable
	err := s.eachRow(ctx, `SELECT b.id, bl.body_len FROM builds b JOIN blobs bl ON bl.domain = ? AND bl.body_hash = b.body_hash
WHERE b.source = ? AND `+evictable+` ORDER BY b.used_at, b.id`+s.limit(limit), []any{DefaultDomain, source, false}, func(sc func(...any) error) error {
		var e Evictable
		if err := sc(&e.ID, &e.Len); err != nil {
			return err
		}
		out = append(out, e)
		return nil
	})
	return out, err
}

// EvictableBytes is the bytes of a source's stored bodies EvictableBuilds lists (spec 0053 phase
// 5b-1: what a dry run counts as freed where a run would evict).
func (s *Store) EvictableBytes(ctx context.Context, source string) (int64, error) {
	var n sql.NullInt64
	err := s.db.QueryRowContext(ctx, s.d.rebind(`SELECT SUM(bl.body_len) FROM builds b JOIN blobs bl ON bl.domain = ? AND bl.body_hash = b.body_hash
WHERE b.source = ? AND `+evictable), DefaultDomain, source, false).Scan(&n)
	return n.Int64, err
}

// EvictBuild deletes a build the intake may delete for room now, whatever its last use (spec 0053
// phase 5b-1: an intake refused for room evicts its source's least recently used ones): the checks
// (evictable) are in the statement; a release inserted meanwhile leaves it, as does a lock the store
// could not get. It reports whether it was deleted.
func (s *Store) EvictBuild(ctx context.Context, id string) (bool, error) {
	return s.deleteBuild(ctx, id, time.Time{})
}

// LandedBuild is a build landed in the catalogue (TrimLanded's reads), with its arrival and whether
// it is taken back.
type LandedBuild struct {
	ID, PackageType, Source, Name, Version, Platform, Slot, BodyHash string
	CreatedAt                                                        time.Time
	Withdrawn                                                        bool
}

// UpstreamLanded lists, server-wide, the upstreams' landed builds of the registered types that no
// release holds (spec 0053 phase 5b-1: the trim takes upstream sources only, a tenant source's
// builds staying landed until purged; a released build is held, and takes no place among the newest
// kept), by source, type and name. An older binary does not unland a newer one's builds of a type it
// does not know (spec 0034).
func (s *Store) UpstreamLanded(ctx context.Context) ([]LandedBuild, error) {
	var out []LandedBuild
	err := s.eachRow(ctx, `SELECT id, package_type, source, name, package_version, platform, slot, body_hash, created_at, withdrawn_at FROM builds
WHERE landed = ? AND purged_at IS NULL AND source LIKE 'upstream:%' AND NOT EXISTS (SELECT 1 FROM releases r WHERE r.build_id = builds.id)
ORDER BY source, package_type, name, created_at, id`, []any{true},
		func(sc func(...any) error) error {
			var b LandedBuild
			var w time.Time
			if err := sc(&b.ID, &b.PackageType, &b.Source, &b.Name, &b.Version, &b.Platform, &b.Slot, &b.BodyHash, scanTime{&b.CreatedAt},
				scanTime{&w}); err != nil {
				return err
			}
			b.Withdrawn = !w.IsZero()
			if pkgtype.Known(b.PackageType) {
				out = append(out, b)
			}
			return nil
		})
	return out, err
}

// PlacingDelays are the delays of the channels that would place a source's builds by themselves
// (spec 0053 phase 5b-1: a channel's delay keeps an upstream's landed build only then): a channel
// with a delay that has an automatic rule of a name naming the source (auto, or follow while it
// follows the source automatically), or follows the source automatically and has no rule of the
// name (a named rule wins over a follow; one naming a removed source counts as none, spec 0053
// phase 4d: the follow takes the name).
type PlacingDelays struct {
	channels []delayChannel
}

type delayChannel struct {
	packageType string
	hold        time.Duration
	follows     bool              // follows the source automatically
	rules       map[string]string // its rules of names: name → "" (another source's, or manual) or the source's automatic mode
}

// Of is the longest delay of the channels of a type that would place a source's build of a name by
// themselves (0: none).
func (p PlacingDelays) Of(packageType, name string) time.Duration {
	var d time.Duration
	for _, c := range p.channels {
		if c.packageType != packageType {
			continue
		}
		mode, ruled := c.rules[name]
		if ruled && mode == "" || !ruled && !c.follows {
			continue
		}
		d = max(d, c.hold)
	}
	return d
}

// PlacingDelays reads the delays of the channels that would place a source's builds by themselves.
func (s *Store) PlacingDelays(ctx context.Context, source string) (PlacingDelays, error) {
	chans := map[string]*delayChannel{}
	var order []string
	err := s.eachRow(ctx, `SELECT c.id, c.package_type, c.hold_seconds, f.mode FROM channels c LEFT JOIN channel_follows f ON f.channel_id = c.id AND f.source = ?
WHERE c.hold_seconds > 0 AND (f.source IS NOT NULL OR c.id IN (SELECT cs.channel_id FROM channel_sources cs WHERE cs.source = ?)) ORDER BY c.id`,
		[]any{source, source}, func(sc func(...any) error) error {
			var id, typ string
			var sec int64
			var mode sql.NullString
			if err := sc(&id, &typ, &sec, &mode); err != nil {
				return err
			}
			chans[id] = &delayChannel{packageType: typ, hold: time.Duration(sec) * time.Second, follows: mode.String == RuleAuto, rules: map[string]string{}}
			order = append(order, id)
			return nil
		})
	if err != nil || len(chans) == 0 {
		return PlacingDelays{}, err
	}
	err = s.eachRow(ctx, `SELECT cs.channel_id, cs.name, cs.source, cs.mode, CASE WHEN EXISTS (SELECT 1 FROM sources so
WHERE so.kind `+s.d.concat+` ':' `+s.d.concat+` so.id = cs.source AND so.removed_at IS NULL) THEN 1 ELSE 0 END
FROM channel_sources cs JOIN channels c ON c.id = cs.channel_id
WHERE c.hold_seconds > 0 AND (cs.channel_id IN (SELECT f.channel_id FROM channel_follows f WHERE f.source = ?)
	OR cs.channel_id IN (SELECT o.channel_id FROM channel_sources o WHERE o.source = ?))`, []any{source, source},
		func(sc func(...any) error) error {
			var id, name, src, mode string
			var live int
			if err := sc(&id, &name, &src, &mode, &live); err != nil {
				return err
			}
			c := chans[id]
			if c == nil {
				return nil
			}
			switch {
			case live == 0 && src != source:
				// a rule naming a removed source counts as none: the channel's follow takes the name
			case src == source && (mode == RuleAuto || mode == RuleFollow && c.follows):
				c.rules[name] = mode
			default:
				c.rules[name] = "" // another source's, or not placing by itself
			}
			return nil
		})
	var out PlacingDelays
	for _, id := range order {
		out.channels = append(out.channels, *chans[id])
	}
	return out, err
}

// Unland lets the collector take builds landed in the catalogue that wait no more (spec 0033; spec
// 0053 phase 5b-1: an upstream's the trim lets go): their grace starts now. A build a release holds
// stays landed. An upstream's cells naming an unlanded build's body lose their ETags (a cell never
// claims a body without a build: its next run fetches it again rather than answer 304 for a body the
// collector may take). It returns how many it unlanded.
func (s *Store) Unland(ctx context.Context, ids []string) (int, error) {
	n := 0
	err := s.InTx(ctx, "", func(tx *Tx) error {
		n = 0
		for _, id := range ids {
			res, err := tx.exec(ctx, `UPDATE builds SET landed = ?, used_at = ? WHERE id = ? AND landed = ?
AND NOT EXISTS (SELECT 1 FROM releases r WHERE r.build_id = builds.id)`, false, tx.s.d.timeArg(tx.Now()), id, true)
			if err != nil {
				return err
			}
			m, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if m == 1 {
				if err := tx.forgetCellBody(ctx, id); err != nil {
					return err
				}
			}
			n += int(m)
		}
		return nil
	})
	return n, err
}

// forgetCellBody clears the ETags of the cells of a build's upstream that name its body (spec 0053
// phase 5b-1: a build unlanded or deleted; a tenant source's build has no cells), so their next run
// fetches it again and lands it (a 304 would bring nothing back).
func (t *Tx) forgetCellBody(ctx context.Context, buildID string) error {
	var source, name, body string
	err := t.queryRow(ctx, "SELECT source, name, body_hash FROM builds WHERE id = ?", buildID).Scan(&source, &name, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return t.forgetCells(ctx, source, name, body)
}

// forgetCells clears the ETags of an upstream source's cells of a name that hold a body: landed or
// unchanged, or failed keeping it (spec 0053 phase 5b-1, the post-PR review). A refusal's record
// (taken_back, conflict, blocked, rejected) names a body it never held: its ETag stays, so a
// taken-back body the collector took is not downloaded again while the source answers the same. A
// fetch in flight writes its record over the cleared one only while the ETag it started from is still
// stored (PutCellOver), so it never restores the ETag cleared here.
func (t *Tx) forgetCells(ctx context.Context, source, name, body string) error {
	uid, ok := strings.CutPrefix(source, SourceUpstreamPrefix)
	if !ok {
		return nil
	}
	_, err := t.exec(ctx, `UPDATE upstream_cells SET etag = NULL WHERE upstream_id = ? AND name = ? AND body_hash = ? AND etag IS NOT NULL
AND outcome IN (?, ?, ?)`, uid, name, body, CellLanded, CellUnchanged, CellFailed)
	return err
}

// UpstreamScope is what of an upstream's builds the trim keeps by their cells (spec 0053 phase 5b-1):
// whether its source is live, and the (name, platform) pairs its matrix still has a cell of (an entry,
// a discovered name or a platform removed takes its cells with it). A removed upstream's builds, and
// those of a name or platform it no longer has, are trimmed to none, as before 5b-1.
func (s *Store) UpstreamScope(ctx context.Context, source string) (live bool, cells map[[2]string]bool, err error) {
	uid, ok := strings.CutPrefix(source, SourceUpstreamPrefix)
	if !ok {
		return false, nil, fmt.Errorf("%w: %s is no upstream's", ErrInvalid, source)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT COUNT(*) FROM sources WHERE kind = ? AND id = ? AND removed_at IS NULL"),
		KeySourceUpstream, uid).Scan(&n); err != nil || n == 0 {
		return false, nil, err
	}
	cells = map[[2]string]bool{}
	err = s.eachRow(ctx, "SELECT DISTINCT name, platform FROM upstream_cells WHERE upstream_id = ?", []any{uid}, func(sc func(...any) error) error {
		var k [2]string
		if err := sc(&k[0], &k[1]); err != nil {
			return err
		}
		cells[k] = true
		return nil
	})
	return true, cells, err
}

// ErrReleased is a purge of a build a release holds (spec 0053 phase 5b-1): its releases are yanked
// and purged first (a taken-back build's, the server's purge drops); one only another tenant's
// channel holds, its tenant cannot purge: its version is taken back, after which a server
// administrator drops the releases (spec 0053 phase 5b-5, the coordinator's review).
var ErrReleased = errors.New("store: a release holds the build")

// PurgeBuild purges a build no release holds (spec 0053 phase 5b-1), in the caller's transaction: its
// row stays, a tombstone (purged_at, no longer landed), so its slot stays taken in its source (another
// body of the version is refused, in every tenant) and the same body arriving again revives it; its
// licence-key records go, the decisions of its (source, name) when no other build is left, and its
// body is the collector's once nothing else holds it. A once-released build and a taken-back one are
// purged too. A tenant (tenantID set) purges its own source's builds only (spec 0053 phase 5b-6);
// the server (tenantID "") any. ErrNotFound for none (a tombstone is none); ErrReleased while a release holds it. The row is
// updated before the releases are read: a release's insert reads its build with a row lock
// (InsertRelease) that this update waits for, so it either sees the tombstone or committed its
// release before this read.
func (t *Tx) PurgeBuild(ctx context.Context, tenantID, id string) (Build, error) {
	q, args := "SELECT "+buildCols+" FROM builds WHERE id = ? AND purged_at IS NULL", []any{id}
	if tenantID != "" {
		q, args = q+" AND source = ?", append(args, TenantSource(tenantID))
	}
	b, err := scanBuild(t.queryRow(ctx, q, args...))
	if err != nil {
		return Build{}, notFound(err, "build "+id)
	}
	now := t.Now()
	res, err := t.exec(ctx, "UPDATE builds SET purged_at = ?, landed = ?, used_at = ? WHERE id = ? AND purged_at IS NULL",
		t.s.d.timeArg(now), false, t.s.d.timeArg(now), id)
	if err != nil {
		return Build{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		if err == nil {
			err = fmt.Errorf("%w: build %s", ErrNotFound, id)
		}
		return Build{}, err
	}
	var n int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM releases WHERE build_id = ?", id).Scan(&n); err != nil {
		return Build{}, err
	}
	if n > 0 {
		var own int // the releases in the purging tenant's channels
		if tenantID != "" {
			if err := t.queryRow(ctx, "SELECT COUNT(*) FROM releases WHERE build_id = ? AND tenant_id = ?", id, tenantID).Scan(&own); err != nil {
				return Build{}, err
			}
		}
		if tenantID != "" && own == 0 {
			// spec 0053 phase 5b-5 (the coordinator's review): only another tenant's channel holds it
			return Build{}, fmt.Errorf("%w, in another tenant's channel: take the version back, after which a server "+
				"administrator drops its releases", ErrReleased)
		}
		return Build{}, fmt.Errorf("%w: yank and purge its releases first", ErrReleased)
	}
	if _, err := t.exec(ctx, "DELETE FROM build_license_keys WHERE build_id = ?", id); err != nil {
		return Build{}, err
	}
	// spec 0053 phase 5b-2: the source's own documents of the body go with it (a body is one build of
	// a source's entry), so the same body published again starts with none; the tombstone keeps the
	// server's. Their objects are collected as orphans.
	if _, err := t.exec(ctx, "DELETE FROM attachments WHERE source = ? AND package_type = ? AND name = ? AND body_hash = ? AND written_by = ?",
		b.Source, b.PackageType, b.Name, b.BodyHash, WriterSource); err != nil {
		return Build{}, err
	}
	// spec 0041: the last build of a (source, name) takes its decisions with it
	if err := t.dropEntryDecisions(ctx, b.PackageType, b.Source, b.Name); err != nil {
		return Build{}, err
	}
	// a mirror's cell that landed it fetches it again at its next run (and so revives it)
	if err := t.forgetCells(ctx, b.Source, b.Name, b.BodyHash); err != nil {
		return Build{}, err
	}
	b.PurgedAt, b.Landed = now, false
	return b, nil
}

// BuildReleases reads a build's releases, in every channel of every tenant (spec 0053 phase 5b-1: the
// dead releases of a taken-back build the server's purge drops first), with what their build says.
func (t *Tx) BuildReleases(ctx context.Context, buildID string) ([]Candidate, error) {
	rows, err := t.query(ctx, "SELECT "+candidateCols+" FROM releases r JOIN builds b ON b.id = r.build_id WHERE r.build_id = ? ORDER BY r.channel_id, r.id",
		buildID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Candidate
	for rows.Next() {
		c, err := scanCandidate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// BuildChannels are the channels holding a build's releases, and the source the build is of ("" for
// no build, or a tombstone), read outside a transaction (a purge's locks, taken before it reads them
// again).
func (s *Store) BuildChannels(ctx context.Context, buildID string) (source string, channels []string, err error) {
	err = s.db.QueryRowContext(ctx, s.d.rebind("SELECT source FROM builds WHERE id = ? AND purged_at IS NULL"), buildID).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	err = s.eachRow(ctx, "SELECT DISTINCT channel_id FROM releases WHERE build_id = ? ORDER BY channel_id", []any{buildID},
		func(sc func(...any) error) error {
			var id string
			if err := sc(&id); err != nil {
				return err
			}
			channels = append(channels, id)
			return nil
		})
	return source, channels, err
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

// BuildOf reads the build of a package (type, name) and body from a source (any source's, spec 0053
// phase 5b-5); ok is false when there is none (phase 5b-1: a purged build's tombstone is none).
func (s *Store) BuildOf(ctx context.Context, packageType, source, name, bodyHash string) (b Build, ok bool, err error) {
	b, err = scanBuild(s.db.QueryRowContext(ctx, s.d.rebind("SELECT "+buildCols+
		" FROM builds WHERE package_type = ? AND source = ? AND name = ? AND body_hash = ? AND purged_at IS NULL"),
		packageType, source, name, bodyHash))
	if errors.Is(err, sql.ErrNoRows) {
		return Build{}, false, nil
	}
	return b, err == nil, err
}

// SlotTaken refuses a build when its source's slot holds another body, among its builds or its purged
// slots in the channels of the source's tenant (spec 0033: a version is immutable within its source,
// even once its build is gone; spec 0053 phase 5a-3: the tenant's own source too; phase 5b-6: an
// upstream's source is no tenant's, tenantID ""; a tombstone keeps its slot server-wide). A slot
// purged before slots had a source ('*') stays a matter of its own channel.
func (t *Tx) SlotTaken(ctx context.Context, tenantID string, b Build) error {
	typ := b.PackageType
	if typ == "" {
		typ = pkgtype.Default
	}
	var n int
	err := t.queryRow(ctx, `SELECT COUNT(*) FROM builds WHERE package_type = ? AND source = ? AND name = ? AND package_version = ?
AND platform = ? AND slot = ? AND body_hash <> ?`, typ, b.Source, b.Name, b.PackageVersion, b.Platform, b.Slot(), b.BodyHash).Scan(&n)
	if err == nil && n == 0 {
		err = t.queryRow(ctx, `SELECT COUNT(*) FROM purged_slots p JOIN channels c ON c.id = p.channel_id WHERE c.tenant_id = ?
AND c.package_type = ? AND p.source = ? AND p.name = ? AND p.package_version = ? AND p.platform = ? AND p.slot = ? AND p.body_hash <> ?`,
			tenantID, typ, b.Source, b.Name, b.PackageVersion, b.Platform, b.Slot(), b.BodyHash).Scan(&n)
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
func (s *Store) SlotTaken(ctx context.Context, tenantID string, b Build) error {
	return s.InTx(ctx, "", func(tx *Tx) error { return tx.SlotTaken(ctx, tenantID, b) })
}
