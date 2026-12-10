package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
)

// Spec 0031: a name's source in a channel.

// Sources of builds and releases, stored with the id (spec 0053: text labels, no foreign key) and
// shown by the form that reaches them (SourceLabelsOf).
const (
	// SourceTenantPrefix takes the tenant's id (spec 0053 phase 5a-3): the tenant itself, one source
	// for an administrator's upload, a tenant principal's publication and a build its keys publish.
	SourceTenantPrefix = "tenant:"
	// SourceUpstreamPrefix takes the upstream's id; an upstream source without an id is a removed
	// upstream's.
	SourceUpstreamPrefix = "upstream:"
	// SourceUpstreamIDPrefix names an upstream by its id where a caller names sources (spec 0053 phase
	// 5b-5): a removed upstream's only way, its name being free for a new upstream; upstream:<name>
	// names a live one (a name may look like an id).
	SourceUpstreamIDPrefix = "upstream-id:"
)

var sourceID = regexp.MustCompile(`^[A-Za-z0-9-]{0,36}$`)

// insertSource writes a source's row (spec 0053 phase 5a-4): a tenant's at its creation, an
// upstream's at its add. An upstream's name is unique among the server's live upstreams (ErrExists;
// phase 5b-5, ux_sources_upstream); a tenant's row bears its tenant's name, unique for good
// (tenants.name). No row names a tenant (phase 5b-6): a tenant's source is its tenant, by its id; an
// upstream's is the server's.
func (t *Tx) insertSource(ctx context.Context, kind, id, name string) error {
	_, err := t.exec(ctx, "INSERT INTO sources (id, kind, name) VALUES (?, ?, ?)", id, kind, name)
	return t.s.mapErr(err, kind+" "+name)
}

// SourceTenant is the tenant a source is (spec 0053 phase 5b-6): a tenant's own source's, by its id;
// "" for an upstream's, which is the server's, and for anything else.
func SourceTenant(source string) string {
	if id, ok := strings.CutPrefix(source, SourceTenantPrefix); ok {
		return id
	}
	return ""
}

// removeSources marks a source removed: an upstream's removal, or a tenant's deletion starting (spec
// 0053 phase 5a-4, the owner's Q11; phase 5b-6: its own source only, the server's upstreams are no
// tenant's): its row stays, with its builds and their releases; nothing arrives from it any more
// (SourceLive).
func (t *Tx) removeSources(ctx context.Context, kind, id string) error {
	_, err := t.exec(ctx, "UPDATE sources SET removed_at = ? WHERE kind = ? AND id = ? AND removed_at IS NULL", t.s.d.timeArg(t.Now()), kind, id)
	return err
}

// ValidSource says whether s is a source.
func ValidSource(s string) bool {
	if id, ok := strings.CutPrefix(s, SourceUpstreamPrefix); ok {
		return sourceID.MatchString(id)
	}
	if id, ok := strings.CutPrefix(s, SourceTenantPrefix); ok {
		return id != "" && sourceID.MatchString(id)
	}
	return false
}

// TenantSource is a tenant's own source (spec 0053 phase 5a-3).
func TenantSource(tenantID string) string { return SourceTenantPrefix + tenantID }

// UpstreamSource is an upstream's source.
func UpstreamSource(upstreamID string) string { return SourceUpstreamPrefix + upstreamID }

// Rule modes (spec 0033), an administrator's: auto places each new version of the rule's source the
// channel serves; manual places none, but completes the versions the channel holds (their builds
// that arrive later). A follow writes RuleFollow: auto while the channel follows the source, manual
// once it no longer does. Every rule has a mode (spec 0053 phase 4d: the rule without one, an
// arrival's on a channel's route, is removed with that route). RuleNone is no mode where one is
// optional: a follow's mode kept, a rule's mode kept, or a channel that does not follow a source.
const (
	RuleNone   = ""
	RuleAuto   = "auto"
	RuleManual = "manual"
	RuleFollow = "follow"
)

// ChannelSource is the source a channel serves a name from, and its rule (spec 0033): the mode, and
// the placement pass's last look (CheckedAt, zero for never) and outcome.
type ChannelSource struct {
	ChannelID, Name, Source string
	SetBy                   string
	SetAt                   time.Time
	Mode                    string
	CheckedAt               time.Time
	Outcome                 string
	OutcomeAt               time.Time
}

const channelSourceCols = "name, source, set_by, set_at, mode, checked_at, outcome, outcome_at"

// Served is the source whose releases of a name a channel serves under its rule (spec 0053 phase
// 4d, post-PR review): the rule's source, or the removed source the rule replaced (ChannelReplaced)
// while that one is still removed (labels: SourceLabelsOf, which names it).
func Served(source, replaced string, labels map[string]SourceName) string {
	if replaced != "" && Removed(labels, replaced) {
		return replaced
	}
	return source
}

// Removed reports whether labels (SourceLabelsOf) say a source is removed; a source they do not name
// counts as removed (defensive: none is stored without a row; spec 0053 phase 5c-1, the coordinator's
// review).
func Removed(labels map[string]SourceName, source string) bool {
	l, ok := labels[source]
	return !ok || l.Removed
}

// ChannelReplaced are the removed sources a channel's rules replaced, by name (spec 0053 phase 4d,
// post-PR review: channel_sources.replaced): the channel serves that source's releases of the name,
// and no other source's, until the rule's source has a current release of the name; its first one
// clears it for good (ClearReplaced).
func (s *Store) ChannelReplaced(ctx context.Context, channelID string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, s.d.rebind("SELECT name, replaced FROM channel_sources WHERE channel_id = ? AND replaced <> ''"), channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, src string
		if err := rows.Scan(&name, &src); err != nil {
			return nil, err
		}
		out[name] = src
	}
	return out, rows.Err()
}

// ClearReplaced ends a rule's replacement for good (ChannelReplaced): a current release of the name
// from the rule's source was made (a not-current one does not end it). The caller holds the
// channel's lock.
func (t *Tx) ClearReplaced(ctx context.Context, channelID, name, source string) error {
	_, err := t.exec(ctx, "UPDATE channel_sources SET replaced = '' WHERE channel_id = ? AND name = ? AND source = ? AND replaced <> ''",
		channelID, name, source)
	return err
}

func scanChannelSource(r interface{ Scan(...any) error }, c *ChannelSource) error {
	var outcome sql.NullString
	err := r.Scan(&c.Name, &c.Source, &c.SetBy, scanTime{&c.SetAt}, &c.Mode, scanTime{&c.CheckedAt}, &outcome, scanTime{&c.OutcomeAt})
	c.Outcome = outcome.String
	return err
}

// ChannelSourceOf is a channel's source for a name; ok is false when it has none.
func (t *Tx) ChannelSourceOf(ctx context.Context, channelID, name string) (ChannelSource, bool, error) {
	c := ChannelSource{ChannelID: channelID}
	err := scanChannelSource(t.queryRow(ctx, `SELECT `+channelSourceCols+` FROM channel_sources WHERE channel_id = ? AND name = ?`,
		channelID, name), &c)
	if errors.Is(err, sql.ErrNoRows) {
		return ChannelSource{}, false, nil
	}
	return c, err == nil, err
}

// TakesLanded reports whether a channel can still take, by itself, a build a lazy mirror's cell holds
// (spec 0053 phase 5b-6, the coordinator's reviews: a first request is answered 503 only when its
// offer will place the build): the channel places a new build of the source's name by itself (its
// rule of the name auto, or follow under an auto follow; no rule, a removed source's counting as none,
// and an auto follow), and the build of the source, name, platform and body, live in the catalogue,
// is not withdrawn, has no release in the channel (in any state: one yanked or retired there is not
// placed again), is not purged for good in the tenant (neverPlaced), and its body is not blocked in
// the tenant. Plain reads, outside a transaction (the serve path's).
func (s *Store) TakesLanded(ctx context.Context, tenantID, channelID, source, name, platform, bodyHash string) (bool, error) {
	var mode, ruleSource sql.NullString
	err := s.queryRow(ctx, "SELECT source, mode FROM channel_sources WHERE channel_id = ? AND name = ?", channelID, name).Scan(&ruleSource, &mode)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, err
	case ruleSource.String != source:
		if live, err := s.LiveSource(ctx, ruleSource.String); err != nil || live {
			return false, err // another source holds the name
		}
		mode = sql.NullString{} // a removed source's rule counts as none
	}
	if !mode.Valid || mode.String == RuleFollow {
		err := s.queryRow(ctx, "SELECT mode FROM channel_follows WHERE channel_id = ? AND source = ?", channelID, source).Scan(&mode)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	if mode.String != RuleAuto {
		return false, nil
	}
	var n int
	err = s.queryRow(ctx, `SELECT COUNT(*) FROM builds b WHERE b.source = ? AND b.name = ? AND b.platform = ? AND b.body_hash = ?
AND b.purged_at IS NULL AND b.withdrawn_at IS NULL
AND NOT EXISTS (SELECT 1 FROM releases r WHERE r.build_id = b.id AND r.channel_id = ?)
AND NOT EXISTS (SELECT 1 FROM blocks bl WHERE bl.tenant_id = ? AND bl.body_hash = b.body_hash)
AND NOT `+neverPlaced, source, name, platform, bodyHash, channelID, tenantID, tenantID).Scan(&n)
	return n > 0, err
}

// SetChannelRule sets a channel's rule for a name: its source and mode (RuleNone: the rule's mode,
// which a new rule must name), and returns the rule it had (Source "": none). A changed source or
// mode is looked at again by the placement pass, and tells of what waits under it afresh (spec 0041:
// told_version cleared); an unchanged rule is left as it is. A changed source records the removed
// source the rule replaces (replacedBy). The caller holds the channel's lock.
func (t *Tx) SetChannelRule(ctx context.Context, channelID, name, source, mode, actor string) (ChannelSource, error) {
	if !ValidSource(source) || mode != RuleNone && mode != RuleAuto && mode != RuleManual && mode != RuleFollow {
		return ChannelSource{}, ErrInvalid
	}
	before, had, err := t.ChannelSourceOf(ctx, channelID, name)
	if err != nil {
		return ChannelSource{}, err
	}
	if mode == RuleNone {
		if !had {
			return ChannelSource{}, fmt.Errorf("%w: a new rule names its mode", ErrInvalid)
		}
		mode = before.Mode
	}
	if had && before.Source == source && before.Mode == mode {
		return before, nil
	}
	now := t.s.d.timeArg(t.Now())
	if had && before.Source == source { // the mode only
		_, err = t.exec(ctx, `UPDATE channel_sources SET mode = ?, set_by = ?, set_at = ?, checked_at = NULL, outcome = NULL,
outcome_at = NULL, due_at = NULL, told_version = NULL WHERE channel_id = ? AND name = ?`, mode, actor, now, channelID, name)
	} else if had {
		replaced, err := t.replacedBy(ctx, channelID, name, source, before)
		if err != nil {
			return ChannelSource{}, err
		}
		_, err = t.exec(ctx, `UPDATE channel_sources SET source = ?, mode = ?, set_by = ?, set_at = ?, checked_at = NULL, outcome = NULL,
outcome_at = NULL, due_at = NULL, told_version = NULL, replaced = ? WHERE channel_id = ? AND name = ?`, source, mode, actor, now, replaced, channelID, name)
		if err != nil {
			return ChannelSource{}, t.s.mapErr(err, "channel source")
		}
	} else {
		_, err = t.exec(ctx, `INSERT INTO channel_sources (channel_id, name, source, mode, set_by, set_at) VALUES (?, ?, ?, ?, ?, ?)`,
			channelID, name, source, mode, actor, now)
	}
	return before, t.s.mapErr(err, "channel source")
}

// replacedBy is the removed source a rule replaces when its source changes from before's (spec 0053
// phase 4d, post-PR review): the one the rule served until then, before's own (when removed, with a
// current release of the name in the channel) or the one before replaced (before's source never had
// one); none when the new source has had a current release of the name in the channel, and none in
// a passthrough channel (it serves nothing of the names until its new upstream places them). Only
// one removed source is ever served.
func (t *Tx) replacedBy(ctx context.Context, channelID, name, source string, before ChannelSource) (string, error) {
	var kind string
	if err := t.queryRow(ctx, "SELECT kind FROM channels WHERE id = ?", channelID).Scan(&kind); err != nil {
		return "", err
	}
	if kind == ChannelPassthrough {
		return "", nil
	}
	if had, err := t.hadRelease(ctx, channelID, name, source); err != nil || had {
		return "", err
	}
	var cur string
	if err := t.queryRow(ctx, "SELECT replaced FROM channel_sources WHERE channel_id = ? AND name = ?", channelID, name).Scan(&cur); err != nil {
		return "", err
	}
	if cur != "" {
		return cur, nil
	}
	if live, err := t.LiveSource(ctx, before.Source); err != nil || live {
		return "", err
	}
	if had, err := t.hadRelease(ctx, channelID, name, before.Source); err != nil || !had {
		return "", err
	}
	return before.Source, nil
}

// hadRelease reports whether a source has, or had, a current release of a name in a channel (one
// placed current, with a sequence number: a not-current placement is not): one in any state, or a
// purged one (its slot stays taken).
func (t *Tx) hadRelease(ctx context.Context, channelID, name, source string) (bool, error) {
	var n int
	err := t.queryRow(ctx, `SELECT (SELECT COUNT(*) FROM releases WHERE channel_id = ? AND name = ? AND source = ? AND seq IS NOT NULL)
+ (SELECT COUNT(*) FROM purged_slots WHERE channel_id = ? AND name = ? AND source = ? AND seq IS NOT NULL)`,
		channelID, name, source, channelID, name, source).Scan(&n)
	return n > 0, err
}

// RecheckRules makes the placement pass look at every rule of a channel again (a DuckDB version
// added: the builds for it are placed by the rules; a channel's hold changed, spec 0033 phase A2).
// The rule is due now (due_at), which also tells a look begun before it not to record itself
// (SetRuleChecked): the next look sees the change.
func (t *Tx) RecheckRules(ctx context.Context, channelID string) error {
	_, err := t.exec(ctx, "UPDATE channel_sources SET checked_at = NULL, due_at = ? WHERE channel_id = ?", t.s.d.timeArg(t.Now()), channelID)
	return err
}

// ClearChannelSource removes a channel's source for a name, and returns the one it had ("": none).
func (t *Tx) ClearChannelSource(ctx context.Context, channelID, name string) (string, error) {
	before, had, err := t.ChannelSourceOf(ctx, channelID, name)
	if err != nil || !had {
		return "", err
	}
	_, err = t.exec(ctx, `DELETE FROM channel_sources WHERE channel_id = ? AND name = ?`, channelID, name)
	return before.Source, err
}

// ChannelSources are a channel's sources, by name: of names only, when given (past MaxNamesIn,
// every name's).
func (s *Store) ChannelSources(ctx context.Context, channelID string, names ...string) (map[string]ChannelSource, error) {
	of, args := namesIn("name", names, []any{channelID})
	rows, err := s.db.QueryContext(ctx, s.d.rebind(`SELECT `+channelSourceCols+` FROM channel_sources WHERE channel_id = ?`+of), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ChannelSource{}
	for rows.Next() {
		c := ChannelSource{ChannelID: channelID}
		if err := scanChannelSource(rows, &c); err != nil {
			return nil, err
		}
		out[c.Name] = c
	}
	return out, rows.Err()
}

// ChannelReleaseSources are the sources that have releases in a channel (any state), by name, each
// with its count of releases.
func (s *Store) ChannelReleaseSources(ctx context.Context, channelID string) (map[string]map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, s.d.rebind(`SELECT name, source, COUNT(*) FROM releases WHERE channel_id = ? GROUP BY name, source`),
		channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]int{}
	for rows.Next() {
		var name, src string
		var n int
		if err := rows.Scan(&name, &src, &n); err != nil {
			return nil, err
		}
		if out[name] == nil {
			out[name] = map[string]int{}
		}
		out[name][src] = n
	}
	return out, rows.Err()
}

// ValidLicenseEntry says whether s is a licence's entry (spec 0035): an upstream's or a tenant's
// source (upstream:<id>, tenant:<id>), the sources whose builds record licence keys.
func ValidLicenseEntry(s string) bool {
	_, id, ok := splitKeySource(s)
	return ok && id != "" && sourceID.MatchString(id)
}

// LicenseEntrySource reads a source as a licence's entry (spec 0035): live reports that the source
// is live, an upstream or a tenant (spec 0053 phase 5a-3) whose deletion has not started, any tenant's
// (phase 5b-5: an entry is the server's, and any tenant may serve it), and upstreamKind is a live
// upstream's kind ("" for a tenant's).
func (t *Tx) LicenseEntrySource(ctx context.Context, source string) (live bool, upstreamKind string, err error) {
	kind, id, ok := splitKeySource(source)
	if !ok || id == "" {
		return false, "", nil
	}
	q := "SELECT u.kind FROM upstreams u JOIN sources so ON so.kind = 'upstream' AND so.id = u.id AND so.removed_at IS NULL WHERE u.id = ?"
	if kind == KeySourceTenant {
		q = "SELECT '' FROM sources WHERE kind = 'tenant' AND id = ? AND removed_at IS NULL"
	}
	err = t.queryRow(ctx, q, id).Scan(&upstreamKind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	return err == nil, upstreamKind, err
}

// LicenseEntrySource reads a source as a licence's entry outside a transaction.
func (s *Store) LicenseEntrySource(ctx context.Context, source string) (live bool, upstreamKind string, err error) {
	err = s.InTx(ctx, "", func(tx *Tx) error {
		live, upstreamKind, err = tx.LicenseEntrySource(ctx, source)
		return err
	})
	return live, upstreamKind, err
}

// SourceName is a source as answers and events name it (SourceLabelsOf; spec 0053 phase 5c-1, Q13):
// Label is the form that reaches it (a live upstream upstream:<name>, a removed one upstream-id:<id>,
// a tenant's tenant:<name>, a deleted tenant's too: a tenant's name is never reused), and Removed says
// whether the source is removed (an upstream's removal, a tenant's deletion).
type SourceName struct {
	Label   string
	Removed bool
}

// SourceLabelsOf names the sources an answer names (spec 0031; spec 0053 phase 5b-5: those only,
// never every source; phase 5c-1: removed ones too, by the form that reaches them, Removed telling
// which). A source with no row is missing from the map (Label: no label; Removed: removed). A read
// per kind and 500 sources, by the sources' key.
func (s *Store) SourceLabelsOf(ctx context.Context, sources ...string) (map[string]SourceName, error) {
	return sourceLabelsOf(ctx, s.query, sources)
}

// SourceLabelsOf is Store.SourceLabelsOf in the transaction.
func (t *Tx) SourceLabelsOf(ctx context.Context, sources ...string) (map[string]SourceName, error) {
	return sourceLabelsOf(ctx, t.query, sources)
}

func sourceLabelsOf(ctx context.Context, query queryFn, sources []string) (map[string]SourceName, error) {
	out := map[string]SourceName{}
	byKind := map[string][]string{}
	for _, src := range sources {
		if kind, id, ok := splitKeySource(src); ok && id != "" {
			byKind[kind] = append(byKind[kind], id)
		}
	}
	for kind, ids := range byKind {
		ids = slices.Compact(slices.Sorted(slices.Values(ids)))
		for len(ids) > 0 {
			n := min(len(ids), MaxNamesIn)
			args := []any{kind}
			for _, id := range ids[:n] {
				args = append(args, id)
			}
			rows, err := query(ctx, "SELECT id, name, CASE WHEN removed_at IS NULL THEN 0 ELSE 1 END FROM sources WHERE kind = ? AND id IN ("+marks(n)+")", args...)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var id, name string
				var removed int
				if err := rows.Scan(&id, &name, &removed); err != nil {
					rows.Close()
					return nil, err
				}
				out[kind+":"+id] = sourceName(kind, id, name, removed == 1)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return nil, err
			}
			ids = ids[n:]
		}
	}
	return out, nil
}

// sourceName names a source's row: a removed upstream by its id (its name may be another upstream's
// now), every other by its name.
func sourceName(kind, id, name string, removed bool) SourceName {
	if removed && kind == KeySourceUpstream {
		return SourceName{Label: SourceUpstreamIDPrefix + id, Removed: true}
	}
	return SourceName{Label: kind + ":" + name, Removed: removed}
}

// Label is a source as answers and events show it, by labels (SourceLabelsOf); "" for a source with
// no row (none is stored without one): an event then omits its source (spec 0053 phase 5c-1, the
// coordinator's review: one fallback, wherever a label read can fail).
func Label(labels map[string]SourceName, source string) string {
	return labels[source].Label
}

// SourceLabel is one source as answers, events and errors name it (SourceName.Label): the form that
// reaches it, a removed upstream's upstream-id:<id>, a deleted tenant's tenant:<name>.
func (t *Tx) SourceLabel(ctx context.Context, source string) (string, error) {
	return sourceLabel(ctx, t.query, source)
}

// SourceLabel is one source as answers show it, outside a transaction.
func (s *Store) SourceLabel(ctx context.Context, source string) (string, error) {
	return sourceLabel(ctx, s.query, source)
}

func sourceLabel(ctx context.Context, query queryFn, source string) (string, error) {
	labels, err := sourceLabelsOf(ctx, query, []string{source})
	if err != nil {
		return "", err
	}
	return Label(labels, source), nil
}

// ErrNoSource: no source of the name (an upstream, a tenant).
var ErrNoSource = errors.New("store: no such source")

// SourceType is the package type a source's names are of (spec 0034): an upstream's are DuckDB
// extensions (spec 0053 phase 4d: it has no home channel; every source kista fetches from serves
// DuckDB extensions); "" for a source of any type (the tenant) or an upstream removed.
func (s *Store) SourceType(ctx context.Context, source string) (string, error) {
	id, ok := strings.CutPrefix(source, SourceUpstreamPrefix)
	if !ok {
		return "", nil
	}
	var n int
	if err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT COUNT(*) FROM upstreams WHERE id = ?"), id).Scan(&n); err != nil || n == 0 {
		return "", err
	}
	return pkgtype.DuckDBExtension, nil
}

// SourceForm says whether a caller's name for a source has one of the forms ResolveSource reads:
// tenant:<name> or upstream:<name> (a tenant's or an upstream's name: [a-z0-9][a-z0-9-]{0,62}), or
// upstream-id:<id>.
func SourceForm(label string) bool {
	if id, ok := strings.CutPrefix(label, SourceUpstreamIDPrefix); ok {
		return id != "" && sourceID.MatchString(id)
	}
	for _, p := range []string{SourceTenantPrefix, SourceUpstreamPrefix} {
		if name, ok := strings.CutPrefix(label, p); ok {
			return nameRule.MatchString(name)
		}
	}
	return false
}

// ResolveSource reads a source as a caller names it into the stored form, server-wide (spec 0053
// phase 5b-5: every tenant reads every source): tenant:<a tenant's name> (any tenant's but a deleted
// one's, which answers as an unknown name: ResolveAnySource, ResolveListedSource), upstream:<name> (a
// live upstream: names are unique among live upstreams), upstream-id:<id> (an upstream by its id, a
// removed one too). ErrNoSource for none, and for anything else. The routes that make a release of a
// source (a follow, a rule, a placement, a decision) resolve with it: a deleted tenant "is no source".
func (s *Store) ResolveSource(ctx context.Context, label string) (string, error) {
	return s.resolveSource(ctx, label, resolveLive)
}

// ResolveAnySource is ResolveSource that resolves a deleted tenant's name too (a tenant's name is
// never reused): a server administrator's (the server's routes, and the catalogue's reads in the
// server's view of a tenant: spec 0053 phase 5c-1), and a licence's entry where its tenant has to do
// with it (the renewal path).
func (s *Store) ResolveAnySource(ctx context.Context, label string) (string, error) {
	return s.resolveSource(ctx, label, resolveAny)
}

// ResolveListedSource is ResolveSource that resolves a deleted tenant's name too while the catalogue's
// sources list names it (CatalogueSources: a build of it, not purged, is in the catalogue): the
// catalogue's reads by a tenant's principals (spec 0053 phase 5c-1), so a deleted tenant's entry the
// list shows is read by the name the list gives it, and deletion history is not read by typing names.
func (s *Store) ResolveListedSource(ctx context.Context, label string) (string, error) {
	return s.resolveSource(ctx, label, resolveListed)
}

// Which deleted tenants a resolution reads (resolveSource): none, those the sources list names, any.
const (
	resolveLive = iota
	resolveListed
	resolveAny
)

func (s *Store) resolveSource(ctx context.Context, label string, deleted int) (string, error) {
	if !SourceForm(label) {
		return "", ErrNoSource
	}
	var q, arg, prefix string
	switch {
	case strings.HasPrefix(label, SourceTenantPrefix):
		q, arg, prefix = `SELECT id FROM tenants WHERE name = ? AND deleting_at IS NULL`, strings.TrimPrefix(label, SourceTenantPrefix), SourceTenantPrefix
		switch deleted {
		case resolveListed:
			q = `SELECT t.id FROM tenants t WHERE t.name = ? AND (t.deleting_at IS NULL OR EXISTS (SELECT 1 FROM builds b
WHERE b.source = '` + SourceTenantPrefix + `' ` + s.d.concat + ` t.id AND b.purged_at IS NULL))`
		case resolveAny:
			q = `SELECT id FROM tenants WHERE name = ?`
		}
	case strings.HasPrefix(label, SourceUpstreamIDPrefix):
		q, arg, prefix = `SELECT id FROM sources WHERE kind = 'upstream' AND id = ?`, strings.TrimPrefix(label, SourceUpstreamIDPrefix), SourceUpstreamPrefix
	case strings.HasPrefix(label, SourceUpstreamPrefix):
		q, arg, prefix = `SELECT id FROM sources WHERE kind = 'upstream' AND name = ? AND removed_at IS NULL`, strings.TrimPrefix(label, SourceUpstreamPrefix),
			SourceUpstreamPrefix
	}
	var id string
	err := s.db.QueryRowContext(ctx, s.d.rebind(q), arg).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNoSource
	}
	if err != nil {
		return "", err
	}
	return prefix + id, nil
}

// CatalogueSource is a source as a tenant reads it (spec 0053 phase 5b-5, P24): its kind, id and
// name, whether it is removed, whether it is the reading tenant's own (its own source; phase 5b-6: an
// upstream is the server's, no tenant's own), and a live upstream's kind, mode, fetch mode and
// visibility (what a follow and a passthrough channel depend on), never its prefix, credential, keys,
// platforms, entries or cells.
type CatalogueSource struct {
	Kind, ID, Name string
	Removed, Own   bool
	// a live upstream's ("" for a tenant, or a removed upstream)
	UpstreamKind, Mode, FetchMode, Visibility string
}

// CatalogueSources lists, by kind and name, the sources a tenant reads (spec 0053 phase 5b-5; the
// owner's, 2026-12-10): those with a build in the catalogue (a tombstone is none), removed ones
// included, the tenant's own source, marked Own, and (phase 5b-6) every live upstream, the server's,
// which any channel may follow before its first build (*(drafting)*: they are few, under
// limits.ceilings.upstreams). Another tenant's source listed nowhere is still named by typing its
// name.
func (s *Store) CatalogueSources(ctx context.Context, tenantID string) ([]CatalogueSource, error) {
	var out []CatalogueSource
	label := "so.kind " + s.d.concat + " ':' " + s.d.concat + " so.id"
	err := s.eachRow(ctx, `SELECT so.kind, so.id, so.name, CASE WHEN so.removed_at IS NULL THEN 0 ELSE 1 END,
CASE WHEN so.kind = 'tenant' AND so.id = ? THEN 1 ELSE 0 END, u.kind, u.mode, u.fetch_mode, u.visibility
FROM sources so LEFT JOIN upstreams u ON so.kind = 'upstream' AND so.removed_at IS NULL AND u.id = so.id
WHERE so.kind = 'tenant' AND so.id = ? OR u.id IS NOT NULL OR EXISTS (SELECT 1 FROM builds b WHERE b.source = `+label+` AND b.purged_at IS NULL)
ORDER BY so.kind, so.name, so.id`, []any{tenantID, tenantID},
		func(sc func(...any) error) error {
			var c CatalogueSource
			var removed, own int
			var kind, mode, fetch, vis sql.NullString
			if err := sc(&c.Kind, &c.ID, &c.Name, &removed, &own, &kind, &mode, &fetch, &vis); err != nil {
				return err
			}
			c.Removed, c.Own = removed == 1, own == 1
			c.UpstreamKind, c.Mode, c.FetchMode, c.Visibility = kind.String, mode.String, fetch.String, vis.String
			out = append(out, c)
			return nil
		})
	return out, err
}

// Label is the source as a tenant's routes name it: a live one kind:name, a removed upstream by its
// id (upstream-id:<id>, its name being free for another), a deleted tenant by its name (never
// reused).
func (c CatalogueSource) Label() string {
	return sourceName(c.Kind, c.ID, c.Name, c.Removed).Label
}
