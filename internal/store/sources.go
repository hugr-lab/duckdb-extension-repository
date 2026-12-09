package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
)

// Spec 0031: a name's source in a channel.

// Sources of builds and releases, stored with the id (spec 0053: text labels, no foreign key) and
// shown with the name (SourceLabels).
const (
	// SourceTenantPrefix takes the tenant's id (spec 0053 phase 5a-3): the tenant itself, one source
	// for an administrator's upload, a tenant principal's publication and a build its keys publish.
	SourceTenantPrefix = "tenant:"
	// SourceUpstreamPrefix takes the upstream's id; an upstream source without an id is a removed
	// upstream's.
	SourceUpstreamPrefix = "upstream:"
)

// Source kinds (spec 0053 phase 5a-4: sources.kind), a stored label's part before its colon.
const (
	SourceKindUpstream = "upstream"
	SourceKindTenant   = "tenant"
)

var sourceID = regexp.MustCompile(`^[A-Za-z0-9-]{0,36}$`)

// splitSource splits a stored label into its kind and id; ok is false for anything else.
func splitSource(source string) (kind, id string, ok bool) {
	if id, ok := strings.CutPrefix(source, SourceUpstreamPrefix); ok && id != "" {
		return SourceKindUpstream, id, true
	}
	if id, ok := strings.CutPrefix(source, SourceTenantPrefix); ok && id != "" {
		return SourceKindTenant, id, true
	}
	return "", "", false
}

// sourcesOf is the SQL of a tenant's sources as stored labels (kind:id), tenant an expression or a
// placeholder for the tenant's id (spec 0053 phase 5a-4: the rows of sources with its id, its own
// and its upstreams', removed ones included, until 5b): a build's tenant is no column, so a tenant
// reads the builds of its sources.
func (d *Dialect) sourcesOf(tenant string) string {
	return "(SELECT so.kind " + d.concat + " ':' " + d.concat + " so.id FROM sources so WHERE so.tenant_id = " + tenant + ")"
}

// ofTenant is sourcesOf with its tenant a placeholder.
func (d *Dialect) ofTenant() string { return d.sourcesOf("?") }

// insertSource writes a source's row (spec 0053 phase 5a-4): a tenant's at its creation, an
// upstream's at its add. A live source's name is unique among its kind, server-wide (ErrExists).
func (t *Tx) insertSource(ctx context.Context, kind, id, name, tenantID string) error {
	_, err := t.exec(ctx, "INSERT INTO sources (id, kind, name, tenant_id) VALUES (?, ?, ?, ?)", id, kind, name, tenantID)
	if t.s.d.unique(err) {
		return fmt.Errorf("%w: %s %s (a live source's name is unique on this server)", ErrExists, kind, name)
	}
	return err
}

// removeSources marks a source removed (an upstream's removal), or every source of a tenant (kind
// "": its deletion starting, spec 0053 phase 5a-4, the owner's Q11): its row stays, with its builds
// and their releases; nothing arrives from it any more (SourceLive).
func (t *Tx) removeSources(ctx context.Context, kind, id string) error {
	now := t.s.d.timeArg(t.Now())
	if kind == "" {
		_, err := t.exec(ctx, "UPDATE sources SET removed_at = ? WHERE tenant_id = ? AND removed_at IS NULL", now, id)
		return err
	}
	_, err := t.exec(ctx, "UPDATE sources SET removed_at = ? WHERE kind = ? AND id = ? AND removed_at IS NULL", now, kind, id)
	return err
}

// SourceTenant is the tenant a source is attributed to (spec 0053 phase 5a-4: sources.tenant_id until
// 5b): the tenant itself for its own, its tenant for an upstream's, removed or not; ErrNotFound for
// a source with no row.
func (s *Store) SourceTenant(ctx context.Context, source string) (string, error) {
	kind, id, ok := splitSource(source)
	if !ok {
		return "", fmt.Errorf("%w: source %q", ErrNotFound, source)
	}
	var tenantID sql.NullString
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT tenant_id FROM sources WHERE kind = ? AND id = ?"), kind, id).Scan(&tenantID)
	if err != nil {
		return "", notFound(err, "source "+source)
	}
	return tenantID.String, nil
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

// TenantOwnSource reports whether a source is a tenant itself (spec 0053: a tenant publishes as
// itself, its source tenant:<id>); an upstream is not.
func TenantOwnSource(source string) bool { return strings.HasPrefix(source, SourceTenantPrefix) }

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
// while that one is still removed (labels: SourceLabels).
func Served(source, replaced string, labels map[string]string) string {
	if _, live := labels[replaced]; replaced != "" && !live {
		return replaced
	}
	return source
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
	var tenantID, kind string
	if err := t.queryRow(ctx, "SELECT tenant_id, kind FROM channels WHERE id = ?", channelID).Scan(&tenantID, &kind); err != nil {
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
	if live, err := t.LiveSource(ctx, tenantID, before.Source); err != nil || live {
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

// LicenseEntrySource reads a source as a tenant's licence entry (spec 0035): live reports that the
// tenant has the upstream, or is the source (spec 0053 phase 5a-3) and is not being deleted, and
// upstreamKind is a live upstream's kind ("" for the tenant's own).
func (t *Tx) LicenseEntrySource(ctx context.Context, tenantID, source string) (live bool, upstreamKind string, err error) {
	kind, id, ok := splitKeySource(source)
	if !ok {
		return false, "", nil
	}
	q := "SELECT kind FROM upstreams WHERE id = ? AND tenant_id = ?"
	if kind == KeySourceTenant {
		q = "SELECT '' FROM tenants WHERE id = ? AND id = ? AND deleting_at IS NULL"
	}
	err = t.queryRow(ctx, q, id, tenantID).Scan(&upstreamKind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	return err == nil, upstreamKind, err
}

// LicenseEntrySource reads a source as a tenant's licence entry outside a transaction.
func (s *Store) LicenseEntrySource(ctx context.Context, tenantID, source string) (live bool, upstreamKind string, err error) {
	err = s.InTx(ctx, "", func(tx *Tx) error {
		live, upstreamKind, err = tx.LicenseEntrySource(ctx, tenantID, source)
		return err
	})
	return live, upstreamKind, err
}

// SourceLabels name a tenant's sources as answers show them (spec 0031): upstream:<name>, and the
// tenant itself as tenant:<name> (spec 0053 phase 5a-3); a source missing from the map is a removed
// upstream's.
func (s *Store) SourceLabels(ctx context.Context, tenantID string) (map[string]string, error) {
	out := map[string]string{}
	for _, q := range []struct{ query, prefix string }{{"SELECT id, name FROM upstreams WHERE tenant_id = ?", SourceUpstreamPrefix},
		{"SELECT id, name FROM tenants WHERE id = ?", SourceTenantPrefix}} {
		rows, err := s.db.QueryContext(ctx, s.d.rebind(q.query), tenantID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, name string
			if err := rows.Scan(&id, &name); err != nil {
				rows.Close()
				return nil, err
			}
			out[q.prefix+id] = q.prefix + name
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Label is a source as answers show it, by labels (SourceLabels): a removed upstream's is
// "upstream:(removed)", and a tenant's not in the labels "tenant:(removed)".
func Label(labels map[string]string, source string) string {
	if l, ok := labels[source]; ok {
		return l
	}
	if strings.HasPrefix(source, SourceUpstreamPrefix) {
		return SourceUpstreamPrefix + "(removed)"
	}
	if strings.HasPrefix(source, SourceTenantPrefix) {
		return SourceTenantPrefix + "(removed)"
	}
	return source
}

// SourceLabel is one source as answers show it (Label).
func (t *Tx) SourceLabel(ctx context.Context, source string) (string, error) {
	q, prefix := `SELECT name FROM upstreams WHERE id = ?`, SourceUpstreamPrefix
	id, ok := strings.CutPrefix(source, SourceUpstreamPrefix)
	if !ok {
		if id, ok = strings.CutPrefix(source, SourceTenantPrefix); !ok {
			return source, nil
		}
		q, prefix = `SELECT name FROM tenants WHERE id = ?`, SourceTenantPrefix
	}
	var name string
	err := t.queryRow(ctx, q, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return prefix + "(removed)", nil
	}
	return prefix + name, err
}

// SourceLabel is one source as answers show it, outside a transaction.
func (s *Store) SourceLabel(ctx context.Context, source string) (label string, err error) {
	err = s.InTx(ctx, "", func(tx *Tx) error {
		label, err = tx.SourceLabel(ctx, source)
		return err
	})
	return label, err
}

// ErrNoSource: the source named is not one of the tenant's (an upstream, the tenant itself).
var ErrNoSource = errors.New("store: no such source for the channel")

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

// ResolveSource reads a source as a caller names it (tenant:<the tenant's name>, upstream:<name>)
// into the stored form: the tenant itself or one of its upstreams.
func (s *Store) ResolveSource(ctx context.Context, tenantID, label string) (string, error) {
	var q string
	var args []any
	prefix := SourceUpstreamPrefix
	if name, ok := strings.CutPrefix(label, SourceUpstreamPrefix); ok {
		q, args = `SELECT id FROM upstreams WHERE tenant_id = ? AND name = ?`, []any{tenantID, name}
	} else if name, ok := strings.CutPrefix(label, SourceTenantPrefix); ok {
		q, args, prefix = `SELECT id FROM tenants WHERE id = ? AND name = ?`, []any{tenantID, name}, SourceTenantPrefix
	} else {
		return "", ErrNoSource
	}
	var id string
	err := s.db.QueryRowContext(ctx, s.d.rebind(q), args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNoSource
	}
	if err != nil {
		return "", err
	}
	return prefix + id, nil
}
