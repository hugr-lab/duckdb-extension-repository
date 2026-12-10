package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"
)

// The kinds of sources (spec 0053 phase 5a-4: sources.kind, a stored label's part before its colon),
// the trusted sources of a build's licence keys too (spec 0021).
const (
	KeySourceTenant   = "tenant"   // a tenant itself (spec 0053 phase 5a-3): its keys' publication or an administrator's upload
	KeySourceUpstream = "upstream" // an upstream's fetch, or a bundle import through one
)

// LicenseKey is a licence key a build declares in its key block: its kid and its PEM.
type LicenseKey struct{ Kid, PEM string }

// keySource is the source a key record's (kind, id) is: upstream:<id> or tenant:<id>.
func keySource(kind, id string) string { return kind + ":" + id }

// splitKeySource is keySource's inverse: false for anything but a source's label.
func splitKeySource(src string) (kind, id string, ok bool) {
	if id, ok := strings.CutPrefix(src, SourceUpstreamPrefix); ok {
		return KeySourceUpstream, id, true
	}
	if id, ok := strings.CutPrefix(src, SourceTenantPrefix); ok {
		return KeySourceTenant, id, true
	}
	return "", "", false
}

// sourceExists is the condition that key row k's source is live (spec 0053 phase 5a-4: its row in
// sources, not removed): a key recorded by an intake that raced its source's removal counts for
// nothing; a tenant's own source is live until its deletion starts.
const sourceExists = `EXISTS (SELECT 1 FROM sources sx WHERE sx.kind = k.source_kind AND sx.id = k.source_id AND sx.removed_at IS NULL)`

// releasedBuild is the condition that build b is live in the tenant an expression names (spec 0021;
// spec 0053 phase 5a-4: the reading tenant's, a build's tenant being no column): an active or
// deprecated release in a signed channel of the tenant that serves its source for the name (spec
// 0031; another source's releases stay stored, unserved), its body not blocked there, and it not
// withdrawn (spec 0033 phase B: served nowhere). Two placeholders when tenant is "?".
func releasedBuild(tenant string) string {
	return `b.withdrawn_at IS NULL AND EXISTS (SELECT 1 FROM releases r JOIN channels c ON c.id = r.channel_id
JOIN channel_sources cs ON cs.channel_id = r.channel_id AND cs.name = r.name AND cs.source = r.source
WHERE r.build_id = b.id AND r.tenant_id = ` + tenant + ` AND r.state IN ('active', 'deprecated') AND c.kind = 'signed')
AND NOT EXISTS (SELECT 1 FROM blocks x WHERE x.tenant_id = ` + tenant + ` AND x.body_hash = b.body_hash)`
}

// ReleasesEntry reports whether a tenant releases a build of an entry (a source's name; "": any of
// its names), as its keys count there (releasedBuild): a deleted tenant's entry takes a licence
// import, a visibility change and a keys' read where it does (spec 0053 phase 5b-5, the coordinator's
// review: the renewal path).
func (t *Tx) ReleasesEntry(ctx context.Context, tenantID, packageType, source, name string) (bool, error) {
	return releasesEntry(ctx, t.queryRow, tenantID, packageType, source, name)
}

// ReleasesEntry is Tx.ReleasesEntry outside a transaction.
func (s *Store) ReleasesEntry(ctx context.Context, tenantID, packageType, source, name string) (bool, error) {
	return releasesEntry(ctx, s.queryRow, tenantID, packageType, source, name)
}

func releasesEntry(ctx context.Context, queryRow func(context.Context, string, ...any) *sql.Row, tenantID, packageType, source, name string) (bool, error) {
	q, args := `SELECT COUNT(*) FROM builds b WHERE b.package_type = ? AND b.source = ?`, []any{packageType, source}
	if name != "" {
		q, args = q+` AND b.name = ?`, append(args, name)
	}
	var n int
	err := queryRow(ctx, q+` AND `+releasedBuild("?"), append(args, tenantID, tenantID)...).Scan(&n)
	return n > 0, err
}

// upstreamAvailable is the condition that upstream build b is in the catalogue for placements in the
// tenant an expression names (spec 0053 phase 4d, post-PR review; phase 5a-4: the reading tenant's):
// not taken back (spec 0053 phase 5b-1: its mark), its body not blocked in the tenant, and placed
// again by someone (not neverPlaced: purged for good and released nowhere).
func upstreamAvailable(tenant string) string {
	return `b.source LIKE 'upstream:%' AND b.withdrawn_at IS NULL AND b.purged_at IS NULL
AND NOT EXISTS (SELECT 1 FROM blocks x WHERE x.tenant_id = ` + tenant + ` AND x.body_hash = b.body_hash)
AND NOT ` + neverPlacedIn(tenant)
}

// countedBuild is the condition that build b's licence keys, as key row k records them, count (spec
// 0053 phase 4d, post-PR review): the tenant's own build once it is released (releasedBuild: a
// channel's delay covers a stolen publisher key; spec 0053 phase 5a-3), an upstream's once it is in
// the catalogue (upstreamAvailable: its bytes are the source's, by the source's signature). A record
// counts only on its own source's build, so k's source is b's. In the reading tenant, rt.tid (the
// statement joins (SELECT ? AS tid) rt: readingTenant).
var countedBuild = `((k.source_kind = 'upstream' AND ` + upstreamAvailable("rt.tid") + `) OR (k.source_kind = 'tenant' AND ` +
	releasedBuild("rt.tid") + `))`

// sourceCounts is the condition that key row k's source still vouches for its keys: a live source
// (sourceExists), or a tenant's whatever its state (spec 0053 phase 5b-5, the coordinator's review: a
// deleted tenant's versions stay in the channels that took them, so a paid extension keeps working
// where a reading tenant still releases its build, countedBuild's rule); a removed upstream's count
// for nothing.
const sourceCounts = `(k.source_kind = 'tenant' OR ` + sourceExists + `)`

// liveBuild is countedBuild, and key row k's source counts (sourceCounts).
var liveBuild = sourceCounts + " AND " + countedBuild

// readingTenant is the join that names the reading tenant once, rt.tid, its one placeholder.
const readingTenant = " CROSS JOIN (SELECT CAST(? AS varchar(36)) AS tid) rt"

// RecordLicenseKeys records the keys of a build that a trusted source's intake carried, those not
// recorded for that source yet. When it records any, it bumps the release version of each channel
// holding the build, so served snapshots pick them up. It reports whether it recorded any.
func (t *Tx) RecordLicenseKeys(ctx context.Context, buildID, kind, sourceID string, keys []LicenseKey) (bool, error) {
	if len(keys) == 0 {
		return false, nil
	}
	// the source as it is now, its row (which the intake's SourceLive locked first: one lock order
	// with a removal): an upstream removed, or a tenant being deleted, since the intake began records
	// nothing
	var n int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM sources WHERE kind = ? AND id = ? AND removed_at IS NULL", kind, sourceID).Scan(&n); err != nil || n == 0 {
		return false, err
	}
	rows, err := t.query(ctx, "SELECT kid FROM build_license_keys WHERE build_id = ? AND source_kind = ? AND source_id = ?",
		buildID, kind, sourceID)
	if err != nil {
		return false, err
	}
	have, err := scanStrings(rows)
	if err != nil {
		return false, err
	}
	added := false
	for _, k := range keys {
		if slices.Contains(have, k.Kid) {
			continue
		}
		have = append(have, k.Kid)
		if _, err := t.exec(ctx, `INSERT INTO build_license_keys (build_id, kid, pem, source_kind, source_id, recorded_at)
VALUES (?, ?, ?, ?, ?, ?)`, buildID, k.Kid, k.PEM, kind, sourceID, t.s.d.timeArg(t.Now())); err != nil {
			return false, err
		}
		added = true
	}
	if !added {
		return false, nil
	}
	return true, t.bumpBuildChannels(ctx, "SELECT DISTINCT channel_id FROM releases WHERE build_id = ? ORDER BY channel_id", buildID)
}

// DeleteLicenseKeysOf drops the keys a source brought, from every build, and bumps the release
// version of each channel holding one of those builds: the source's entries have no live key from
// then on (spec 0035).
func (t *Tx) DeleteLicenseKeysOf(ctx context.Context, kind, sourceID string) error {
	if err := t.bumpBuildChannels(ctx, `SELECT DISTINCT r.channel_id FROM releases r
WHERE r.build_id IN (SELECT build_id FROM build_license_keys WHERE source_kind = ? AND source_id = ?) ORDER BY r.channel_id`, kind, sourceID); err != nil {
		return err
	}
	_, err := t.exec(ctx, "DELETE FROM build_license_keys WHERE source_kind = ? AND source_id = ?", kind, sourceID)
	return err
}

// bumpBuildChannels bumps the channels q lists, in id order (no deadlock between two of them).
func (t *Tx) bumpBuildChannels(ctx context.Context, q string, args ...any) error {
	rows, err := t.query(ctx, q, args...)
	if err != nil {
		return err
	}
	channels, err := scanStrings(rows)
	if err != nil {
		return err
	}
	for _, c := range channels {
		if err := t.BumpReleaseVersion(ctx, c); err != nil {
			return err
		}
	}
	return nil
}

// LiveLicenseKeys are the live keys of a catalogue entry (spec 0035): of a package (type, name) of
// one source, upstream:<id> or tenant:<id>, the keys that source recorded on its own builds of the
// name, while it exists (spec 0021), from the builds that count (countedBuild): the tenant's own
// released in a signed channel of the tenant that serves its source for the name (so a channel's
// delay covers a stolen publisher key, as a source's hold did), an upstream's in the catalogue; their
// bodies not blocked, not withdrawn. A record one source made on another source's build counts for
// neither.
func (t *Tx) LiveLicenseKeys(ctx context.Context, tenantID, packageType, name, source string) ([]LicenseKey, error) {
	kind, id, ok := splitKeySource(source)
	if !ok {
		return nil, nil
	}
	keys := map[string]string{}
	rows, err := t.query(ctx, `SELECT DISTINCT k.kid, k.pem FROM build_license_keys k JOIN builds b ON b.id = k.build_id`+readingTenant+`
WHERE b.package_type = ? AND b.name = ? AND b.source = ? AND k.source_kind = ? AND k.source_id = ? AND `+liveBuild,
		tenantID, packageType, name, source, kind, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var kid, pem string
		if err := rows.Scan(&kid, &pem); err != nil {
			rows.Close()
			return nil, err
		}
		keys[kid] = pem
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]LicenseKey, 0, len(keys))
	for kid, pem := range keys {
		out = append(out, LicenseKey{Kid: kid, PEM: pem})
	}
	slices.SortFunc(out, func(a, b LicenseKey) int { return strings.Compare(a.Kid, b.Kid) })
	return out, nil
}

// upstreamInCatalogue is the condition that upstream build b is in the catalogue, server-wide (spec
// 0053 phase 5b-6: what a server licence row's keys are read from, no tenant's view): not taken back
// (its mark) and not a purged build's tombstone.
const upstreamInCatalogue = `b.source LIKE 'upstream:%' AND b.withdrawn_at IS NULL AND b.purged_at IS NULL`

// SuppliedBy reports whether an upstream supplies a name of a type (spec 0012: an upstream hands out
// licences only for names it supplies; spec 0033 phase B: through the catalogue; spec 0053 phase
// 5b-6: server-wide): a build of the name the upstream brought in the catalogue (upstreamInCatalogue:
// whatever a channel's delay, a yank or a tenant's block), not taken back.
func (t *Tx) SuppliedBy(ctx context.Context, u Upstream, packageType, name string) (bool, error) {
	var n int
	err := t.queryRow(ctx, `SELECT COUNT(*) FROM builds b WHERE b.package_type = ? AND b.name = ? AND b.source = ? AND `+upstreamInCatalogue,
		packageType, name, UpstreamSource(u.ID)).Scan(&n)
	return n > 0, err
}

// ServerLicenseKeys are the live keys of an upstream's entry server-wide (spec 0053 phase 5b-6: what a
// server licence row verifies against, the relay's, a bundle's and the dead-key check's, read in no
// tenant): the keys the upstream recorded on its own builds of the name in the catalogue
// (upstreamInCatalogue), while it exists. A tenant's own source has none here: its keys count only
// where a tenant releases its build (LiveLicenseKeys).
func (t *Tx) ServerLicenseKeys(ctx context.Context, packageType, name, source string) ([]LicenseKey, error) {
	kind, id, ok := splitKeySource(source)
	if !ok || kind != KeySourceUpstream {
		return nil, nil
	}
	rows, err := t.query(ctx, `SELECT DISTINCT k.kid, k.pem FROM build_license_keys k JOIN builds b ON b.id = k.build_id
WHERE b.package_type = ? AND b.name = ? AND b.source = ? AND k.source_kind = ? AND k.source_id = ? AND `+sourceExists+` AND `+
		upstreamInCatalogue+` ORDER BY k.kid`, packageType, name, source, kind, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LicenseKey
	for rows.Next() {
		var k LicenseKey
		if err := rows.Scan(&k.Kid, &k.PEM); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// NameKey is a live licence key of a tenant's package (LiveLicenseKeys' rule), with the entries for
// which it is live (spec 0035).
type NameKey struct {
	Name, Kid string
	Sources   []KeySource
}

// KeySource is an entry a key is live for: its source by kind and name, and the number of the
// entry's builds declaring the key that count (countedBuild).
type KeySource struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Builds int    `json:"builds"`
	// Source is the entry's source as stored: upstream:<id> or tenant:<id>
	Source string `json:"-"`
}

const keySourceName = "COALESCE(st.name, u.name, k.source_id)"

// TenantLicenseKeys lists the live keys of a tenant's packages of a type (of one name, or of all:
// name ""), by name and kid, with the entries for which each is live (of one source, or of all:
// source "", every entry the tenant has to do with: its own sources, its licences' entries and the
// sources its channels take): what an import into an entry verifies against (LiveLicenseKeys, every
// entry read at once).
func (s *Store) TenantLicenseKeys(ctx context.Context, tenantID, packageType, name, source string) (out []NameKey, err error) {
	err = s.InTx(ctx, "", func(tx *Tx) error {
		out, err = tx.tenantLicenseKeys(ctx, tenantID, packageType, name, source)
		return err
	})
	return out, err
}

func (t *Tx) tenantLicenseKeys(ctx context.Context, tenantID, packageType, name, source string) ([]NameKey, error) {
	sources := []string{source}
	if source == "" {
		// spec 0053 phase 5b-5 (the coordinator's review): of every entry the tenant has to do with, not
		// of every source: its own sources, the entries its licences name, and the sources its channels
		// take (a rule, a follow, a release). Read first, so the keys' read names its sources by value
		// (PostgreSQL then plans it by the builds' index, below its JIT's cost: 2026-12-10, 162k builds).
		rows, err := t.query(ctx, `SELECT 'tenant:' `+t.s.d.concat+` ?
UNION SELECT l.entry_source FROM licenses l WHERE l.tenant_id = ?
UNION SELECT cs.source FROM channel_sources cs JOIN channels c ON c.id = cs.channel_id WHERE c.tenant_id = ?
UNION SELECT f.source FROM channel_follows f JOIN channels c ON c.id = f.channel_id WHERE c.tenant_id = ?
UNION SELECT r.source FROM releases r JOIN channels c ON c.id = r.channel_id WHERE c.tenant_id = ?`,
			tenantID, tenantID, tenantID, tenantID, tenantID)
		if err != nil {
			return nil, err
		}
		if sources, err = scanStrings(rows); err != nil || len(sources) == 0 {
			return nil, err
		}
	}
	type rec struct {
		name, kid, build, buildSource string
		src                           KeySource
		srcID                         string
	}
	var recs []rec
	chunks := 0
	for chunk := range chunked(sources, MaxNamesIn) {
		chunks++
		filter := " AND b.source IN (" + marks(len(chunk)) + ")"
		args := []any{tenantID, packageType}
		for _, src := range chunk {
			args = append(args, src)
		}
		if name != "" {
			filter += " AND b.name = ?"
			args = append(args, name)
		}
		rows, err := t.query(ctx, `SELECT b.name, k.kid, k.build_id, b.source, k.source_kind, k.source_id, `+keySourceName+`
FROM build_license_keys k JOIN builds b ON b.id = k.build_id`+readingTenant+`
LEFT JOIN tenants st ON k.source_kind = 'tenant' AND st.id = k.source_id
LEFT JOIN upstreams u ON k.source_kind = 'upstream' AND u.id = k.source_id
WHERE b.package_type = ? AND `+liveBuild+filter+`
ORDER BY b.name, k.kid, k.source_kind, `+keySourceName+`, k.build_id`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var r rec
			if err := rows.Scan(&r.name, &r.kid, &r.build, &r.buildSource, &r.src.Kind, &r.srcID, &r.src.Name); err != nil {
				rows.Close()
				return nil, err
			}
			recs = append(recs, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if chunks > 1 { // each chunk is in order; together, in the same order
		slices.SortStableFunc(recs, func(x, y rec) int {
			return cmp.Or(cmp.Compare(x.name, y.name), cmp.Compare(x.kid, y.kid), cmp.Compare(x.src.Kind, y.src.Kind),
				cmp.Compare(x.src.Name, y.src.Name), cmp.Compare(x.build, y.build))
		})
	}
	var out []NameKey
	var builds []string // of the last entry
	for _, r := range recs {
		src := keySource(r.src.Kind, r.srcID)
		if r.buildSource != src { // a record on another source's build counts for neither
			continue
		}
		if len(out) == 0 || out[len(out)-1].Name != r.name || out[len(out)-1].Kid != r.kid {
			out = append(out, NameKey{Name: r.name, Kid: r.kid})
		}
		last := &out[len(out)-1]
		if n := len(last.Sources); n == 0 || last.Sources[n-1].Source != src {
			ks := r.src
			ks.Source = src
			last.Sources = append(last.Sources, ks)
			builds = builds[:0]
		}
		if !slices.Contains(builds, r.build) {
			builds = append(builds, r.build)
			last.Sources[len(last.Sources)-1].Builds++
		}
	}
	return out, nil
}

// BuildKids are the kids recorded for each of a channel's builds (by build id), each by the build's
// own source (spec 0035: a record one source made on another source's build counts for neither):
// what a served snapshot carries.
func (s *Store) BuildKids(ctx context.Context, channelID string) (map[string][]string, error) {
	rows, err := s.query(ctx, `SELECT DISTINCT k.build_id, k.kid, k.source_kind, k.source_id, b.source FROM build_license_keys k
JOIN builds b ON b.id = k.build_id
WHERE k.build_id IN (SELECT build_id FROM releases WHERE channel_id = ?) AND `+sourceCounts+` ORDER BY k.build_id, k.kid`, channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var b, kid, kind, id, src string
		if err := rows.Scan(&b, &kid, &kind, &id, &src); err != nil {
			return nil, err
		}
		if src == keySource(kind, id) {
			out[b] = append(out[b], kid)
		}
	}
	return out, rows.Err()
}

func scanStrings(rows *sql.Rows) ([]string, error) {
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
