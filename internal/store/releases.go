package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
)

// Build ABIs, release states and visibilities (spec 0006).
const (
	ABICPP             = "cpp"
	ABICStruct         = "c_struct"
	ABICStructUnstable = "c_struct_unstable"

	ReleaseActive     = "active"
	ReleaseDeprecated = "deprecated"
	ReleaseYanked     = "yanked"
	// ReleaseRetired is a release its channel's retention retired (spec 0042): served nowhere,
	// restored to the state it came from, or purged after the grace.
	ReleaseRetired = "retired"
	// ReleasePurged is a slot candidate whose release was purged (spec 0016 phase 2): its slot stays
	// taken. It is never a release's stored state.
	ReleasePurged = "purged"

	Public  = "public"
	Private = "private"
)

// CAPI is a C API version: for a Build the version it was built for, for a DuckDB version the
// maximum it accepts for that major.
type CAPI struct{ Major, Minor, Patch int }

func (c CAPI) String() string { return fmt.Sprintf("v%d.%d.%d", c.Major, c.Minor, c.Patch) }

// Accepts reports whether a DuckDB whose maximum for c.Major is c accepts a build for b: the same
// major and (minor, patch) lexicographically at most the maximum (src/main/extension.cpp:118-139).
func (c CAPI) Accepts(b CAPI) bool {
	if b.Major != c.Major {
		return false
	}
	return b.Minor < c.Minor || b.Minor == c.Minor && b.Patch <= c.Patch
}

var capiRe = regexp.MustCompile(`^v(\d{1,9})\.(\d{1,9})\.(\d{1,9})$`)

// ParseCAPI parses "vM.m.p" as DuckDB's ParseSemver does (numeric parts only).
func ParseCAPI(s string) (CAPI, error) {
	m := capiRe.FindStringSubmatch(s)
	if m == nil {
		return CAPI{}, fmt.Errorf("%w: C API version %q is not v<major>.<minor>.<patch>", ErrInvalid, s)
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	c, _ := strconv.Atoi(m[3])
	return CAPI{a, b, c}, nil
}

// Build is a body as a named extension from a source (spec 0033: upstream:<id> or a tenant itself,
// tenant:<id>, as a release's): the server's (spec 0053 phase 5a-4), no tenant's; a tenant reads the
// builds of its sources.
type Build struct {
	ID, Source, Name, PackageVersion, Platform, ABI string
	// PackageType is the build's type (spec 0034): its identity and its slot are within the type.
	PackageType      string
	DuckDBVersion    string // cpp, c_struct_unstable
	CAPI             *CAPI  // c_struct
	BodyHash, Origin string
	// BodyLen is the body's length (a retention plan's bytes); 0 for a row an older replica inserted,
	// until the collector fills it
	BodyLen         int64
	OriginSignature []byte
	Checked         bool // passed spec 0008's file checks; set once, never cleared
	CreatedAt       time.Time
	CreatedBy       string
	// Visibility and Provenance are as its arrival made its release (spec 0033): the widest a
	// placement serves it with, and the facts a placement's release carries (a credential).
	Visibility, Provenance string
	// Inserted is set by FindOrInsertBuild when it inserted the build (not found it).
	Inserted bool
	// PublisherKeyID is the tenant's publisher key a publication was signed with (spec 0023; spec 0053
	// phase 5a-3): removing it with take_back_since takes back the versions it published since then
	// (spec 0053 phase 5b-1). "": none.
	PublisherKeyID string
	// Landed is a build kept in the catalogue placed nowhere (spec 0033), as read.
	Landed bool
	// WithdrawnAt is when it was taken back (spec 0033 phase B; spec 0053 phase 5b-1: the mark of its
	// take-back's row, which holds the reason): served nowhere, never placed again, its body never
	// arriving again in its source. Zero: not taken back.
	WithdrawnAt time.Time
	// PurgedAt is when it was purged (spec 0053 phase 5b-1): its row stays, a tombstone without its
	// body, keeping its slot taken in its source; offered, placed, served and counted nowhere until
	// the same body arrives again and revives it. Zero: not purged.
	PurgedAt time.Time
	// WithdrawnReason is a taken-back build's reason, its row's (spec 0053 phase 5b-1: the reason
	// goes with the mark wherever it is shown, never who took it back), as the reads that show
	// builds read it (SourceBuilds); every other read leaves it empty.
	WithdrawnReason string
}

// Purged reports whether the build is a tombstone (spec 0053 phase 5b-1: PurgedAt).
func (b Build) Purged() bool { return !b.PurgedAt.IsZero() }

// Withdrawn reports whether the build is taken back (spec 0033 phase B; spec 0053 phase 5b-1:
// WithdrawnAt, its row's mark).
func (b Build) Withdrawn() bool { return !b.WithdrawnAt.IsZero() }

// DelayedIn is when an automatic placement into a channel may take the entry (spec 0053: the one
// delay, the channel's): its arrival plus the channel's delay.
func (b Build) DelayedIn(channelDelay time.Duration) time.Time { return b.CreatedAt.Add(channelDelay) }

// Release is a Build in a channel.
type Release struct {
	ID, TenantID, ChannelID, BuildID     string
	Name, PackageVersion, Platform, Slot string
	State, Visibility                    string
	Seq                                  int64 // 0: not current-eligible (served on the versioned path only)
	CreatedAt, StateChangedAt            time.Time
	CreatedBy, StateChangedBy            string
	Version                              int64
	Origin                               string // placement (spec 0033) | upstream (spec 0009); admin, publication, promotion (spec 0008) until spec 0053 phase 4d
	// Source is whose release it is (spec 0031): upstream:<id> or tenant:<id>, its
	// build's (spec 0033). Set at insert,
	// never changed: a slot is a source's.
	Source     string
	Provenance string // JSON, at most 4,000 bytes; "" when none
	// OriginSignature is an upstream release's original signature (spec 0009), written at insert;
	// list reads leave it empty.
	OriginSignature []byte
	// RetiredFrom and RetiredAt are, for a retired release (spec 0042), the state it came from (active
	// or deprecated) and when it was retired (the grace's clock); kept through an upstream's yank of it
	// (spec 0039), so its lift returns it to retired. "" and zero otherwise.
	RetiredFrom string
	RetiredAt   time.Time
}

// Origins of builds and releases.
const (
	OriginAdmin       = "admin"
	OriginPublication = "publication"
	// OriginPlacement is a release placed from the catalogue (spec 0033): by a rule, or by hand.
	OriginPlacement = "placement"
)

// Slot is a build's slot in a channel: the exact DuckDB version, or capi:<major>.
func (b Build) Slot() string {
	if b.ABI == ABICStruct && b.CAPI != nil {
		return "capi:" + strconv.Itoa(b.CAPI.Major)
	}
	return b.DuckDBVersion
}

const buildCols = `id, source, name, package_version, platform, abi, duckdb_version, c_api_major, c_api_minor,
c_api_patch, body_hash, origin, origin_signature, created_at, created_by, checked, visibility, provenance, package_type,
publisher_key_id, landed, withdrawn_at, body_len, purged_at`

// takenBackReason is the select-list member of a taken-back build's (b) reason, its own row's (spec
// 0053 phase 5b-1: the reason goes with the mark wherever it is shown; at most one row, the row's
// key being the build's); NULL for a build not taken back.
const takenBackReason = `CASE WHEN b.withdrawn_at IS NULL THEN NULL ELSE (SELECT tb.reason FROM taken_back tb WHERE tb.source = b.source
AND tb.package_type = b.package_type AND tb.name = b.name AND tb.package_version = b.package_version AND tb.platform = b.platform
AND tb.body_hash = b.body_hash) END`

func scanBuild(r interface{ Scan(...any) error }, extra ...any) (Build, error) {
	var b Build
	var dv sql.NullString
	var ma, mi, pa sql.NullInt64
	var prov, key sql.NullString
	var n sql.NullInt64
	err := r.Scan(append([]any{&b.ID, &b.Source, &b.Name, &b.PackageVersion, &b.Platform, &b.ABI, &dv, &ma, &mi, &pa,
		&b.BodyHash, &b.Origin, &b.OriginSignature, scanTime{&b.CreatedAt}, &b.CreatedBy, &b.Checked, &b.Visibility, &prov, &b.PackageType,
		&key, &b.Landed, scanTime{&b.WithdrawnAt}, &n, scanTime{&b.PurgedAt}}, extra...)...)
	b.DuckDBVersion, b.Provenance, b.PublisherKeyID = dv.String, prov.String, key.String
	b.BodyLen = n.Int64
	if ma.Valid {
		b.CAPI = &CAPI{int(ma.Int64), int(mi.Int64), int(pa.Int64)}
	}
	return b, err
}

const releaseCols = `r.id, r.tenant_id, r.channel_id, r.build_id, r.name, r.package_version, r.platform, r.slot, r.state,
r.visibility, r.seq, r.created_at, r.created_by, r.state_changed_at, r.state_changed_by, r.version, r.origin, r.provenance,
r.source, r.retired_from, r.retired_at`

func scanRelease(r interface{ Scan(...any) error }, extra ...any) (Release, error) {
	var x Release
	var seq sql.NullInt64
	var prov, from sql.NullString
	dst := []any{&x.ID, &x.TenantID, &x.ChannelID, &x.BuildID, &x.Name, &x.PackageVersion, &x.Platform, &x.Slot,
		&x.State, &x.Visibility, &seq, scanTime{&x.CreatedAt}, &x.CreatedBy, scanTime{&x.StateChangedAt},
		&x.StateChangedBy, &x.Version, &x.Origin, &prov, &x.Source, &from, scanTime{&x.RetiredAt}}
	err := r.Scan(append(dst, extra...)...)
	x.Seq, x.Provenance = seq.Int64, prov.String
	x.RetiredFrom = from.String
	return x, err
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// marks is n placeholders for an IN list.
func marks(n int) string { return strings.TrimSuffix(strings.Repeat("?, ", n), ", ") }

// --- builds ---

// FindOrInsertBuild inserts b, or, if its source already has a build of that name and body, loads it
// into b (the footer fields then must agree, which they do for one body). A checked b marks an
// existing unchecked build checked. Its source must be live and the tenant's it arrives in, read with
// a lock its removal waits for (spec 0053 phase 5a-4, the deletion fence: SourceLive; another
// tenant's source is ErrInvalid). A build taken back, by its version's row or its own, never arrives
// again, whatever its source (spec 0053 phase 5b-1: ErrWithdrawn; the caller holds the source's
// lock, which its take-back takes too). A purged build's tombstone of the body is revived (spec 0053
// phase 5b-1): the body arrives again, as a new arrival of its row (Inserted set).
func (t *Tx) FindOrInsertBuild(ctx context.Context, tenantID string, b *Build) error {
	if b.Visibility == "" {
		b.Visibility = Private
	}
	if len(b.Provenance) > 4000 {
		return fmt.Errorf("%w: provenance is too long", ErrInvalid)
	}
	if !ValidSource(b.Source) {
		return fmt.Errorf("%w: source %q", ErrInvalid, b.Source)
	}
	if b.PackageType == "" {
		b.PackageType = pkgtype.Default
	}
	if !pkgtype.Known(b.PackageType) {
		return fmt.Errorf("%w: package type %q", ErrInvalid, b.PackageType)
	}
	owner, err := t.SourceLive(ctx, b.Source)
	if err != nil {
		return err
	}
	if owner != tenantID {
		return fmt.Errorf("%w: source %s is not the tenant's", ErrInvalid, b.Source)
	}
	// spec 0053 phase 5b-1: no build of a version taken back from its source arrives again, nor a
	// taken-back build's body (the take-back holds the source's lock, which the caller's intake
	// takes: one sees the other)
	if taken, err := t.TakenBack(ctx, *b); err != nil {
		return err
	} else if taken {
		return fmt.Errorf("%w: %s %s %s was taken back from this source", ErrWithdrawn, b.Name, b.PackageVersion, b.Platform)
	}
	cur, err := scanBuild(t.queryRow(ctx, "SELECT "+buildCols+" FROM builds WHERE package_type = ? AND source = ? AND name = ? AND body_hash = ?",
		b.PackageType, b.Source, b.Name, b.BodyHash))
	if err == nil && cur.Withdrawn() {
		// its row's mark (its row names its own version and platform)
		return fmt.Errorf("%w: %s %s %s was taken back from this source", ErrWithdrawn, cur.Name, cur.PackageVersion, cur.Platform)
	}
	if err == nil && cur.Purged() {
		return t.reviveBuild(ctx, cur, b)
	}
	if err == nil {
		// its last use (spec 0016): a Build an intake found is not collected under it; an update that
		// finds no row (collected since the select) inserts it again below
		res, err := t.exec(ctx, "UPDATE builds SET used_at = ?, checked = ? WHERE id = ?", t.s.d.timeArg(t.Now()), b.Checked || cur.Checked, cur.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 1 {
			if err != nil {
				return err
			}
			cur.Checked = b.Checked || cur.Checked
			*b = cur
			return nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	b.ID = NewID()
	b.CreatedAt = t.Now()
	var ma, mi, pa any
	if b.CAPI != nil {
		ma, mi, pa = b.CAPI.Major, b.CAPI.Minor, b.CAPI.Patch
	}
	var sig []byte // a typed nil: SQL Server refuses an untyped NULL for varbinary
	if len(b.OriginSignature) > 0 {
		sig = b.OriginSignature
	}
	if err := t.SlotTaken(ctx, tenantID, *b); err != nil {
		return err
	}
	b.Landed = false
	b.WithdrawnAt = time.Time{}
	var bodyLen any // NULL when unknown (a test's build): a retention plan counts it as 0
	if b.BodyLen > 0 {
		bodyLen = b.BodyLen
	}
	_, err = t.exec(ctx, "INSERT INTO builds ("+buildCols+", slot, used_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		b.ID, b.Source, b.Name, b.PackageVersion, b.Platform, b.ABI, nullable(b.DuckDBVersion), ma, mi, pa,
		b.BodyHash, b.Origin, sig, t.s.d.timeArg(b.CreatedAt), b.CreatedBy, b.Checked, b.Visibility, nullable(b.Provenance),
		b.PackageType, nullable(b.PublisherKeyID), false, t.s.d.nullTimeArg(time.Time{}),
		bodyLen, t.s.d.nullTimeArg(time.Time{}), b.Slot(),
		t.s.d.timeArg(t.Now()))
	b.Inserted = err == nil
	return t.s.mapErr(err, "build "+b.Name)
}

// reviveBuild revives a purged build's tombstone with the same body (spec 0053 phase 5b-1): its row,
// its id and slot kept, takes the arrival's facts (when and by whom, its origin and signature, its
// visibility, provenance and publisher key) and is a build again, landed by the caller as a new
// arrival (Inserted). The caller holds the source's lock, so no other intake revives it meanwhile;
// one that did (no row updated) is ErrExists, and the intake reads the build again.
func (t *Tx) reviveBuild(ctx context.Context, cur Build, b *Build) error {
	now := t.Now()
	var sig []byte // a typed nil: SQL Server refuses an untyped NULL for varbinary
	if len(b.OriginSignature) > 0 {
		sig = b.OriginSignature
	}
	var bodyLen any
	if b.BodyLen > 0 {
		bodyLen = b.BodyLen
	} else if cur.BodyLen > 0 {
		bodyLen = cur.BodyLen
	}
	res, err := t.exec(ctx, `UPDATE builds SET purged_at = NULL, landed = ?, used_at = ?, created_at = ?, created_by = ?, origin = ?,
origin_signature = ?, checked = ?, visibility = ?, provenance = ?, publisher_key_id = ?, body_len = ? WHERE id = ? AND purged_at IS NOT NULL`,
		false, t.s.d.timeArg(now), t.s.d.timeArg(now), b.CreatedBy, b.Origin, sig, b.Checked, b.Visibility, nullable(b.Provenance),
		nullable(b.PublisherKeyID), bodyLen, cur.ID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		if err == nil {
			err = fmt.Errorf("%w: build %s was revived meanwhile", ErrExists, cur.ID)
		}
		return err
	}
	// the row as stored now: the tombstone's own members (its id, slot, version, platform and
	// footer), the arrival's facts the update wrote
	rv := cur
	rv.CreatedAt, rv.CreatedBy, rv.Origin, rv.OriginSignature, rv.Checked = now, b.CreatedBy, b.Origin, sig, b.Checked
	rv.Visibility, rv.Provenance, rv.PublisherKeyID = b.Visibility, b.Provenance, b.PublisherKeyID
	rv.Landed, rv.PurgedAt, rv.WithdrawnAt = false, time.Time{}, time.Time{}
	if b.BodyLen > 0 {
		rv.BodyLen = b.BodyLen
	}
	rv.Inserted = true
	*b = rv
	return nil
}

// GetBuild reads a build by id.
func (t *Tx) GetBuild(ctx context.Context, id string) (Build, error) {
	b, err := scanBuild(t.queryRow(ctx, "SELECT "+buildCols+" FROM builds WHERE id = ?", id))
	return b, notFound(err, "build")
}

// --- releases ---

// SlotCandidates reads a source's releases in a channel of one (name, extension version, platform),
// in every slot and state, with what their builds say, and its purged slots (state ReleasePurged:
// the source's, and those purged before slots had a source, spec 0033).
func (t *Tx) SlotCandidates(ctx context.Context, channelID, source, name, extVersion, platform string) ([]Candidate, error) {
	rows, err := t.query(ctx, "SELECT "+candidateCols+" FROM releases r JOIN builds b ON b.id = r.build_id"+
		" WHERE r.channel_id = ? AND r.source = ? AND r.name = ? AND r.package_version = ? AND r.platform = ?", channelID, source, name, extVersion, platform)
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	purged, err := t.query(ctx, "SELECT release_id, slot, abi, body_hash, seq FROM purged_slots"+
		" WHERE channel_id = ? AND source IN (?, '*') AND name = ? AND package_version = ? AND platform = ?", channelID, source, name, extVersion, platform)
	if err != nil {
		return nil, err
	}
	defer purged.Close()
	for purged.Next() {
		c := Candidate{Release: Release{ChannelID: channelID, Source: source, Name: name, PackageVersion: extVersion, Platform: platform, State: ReleasePurged}}
		var seq sql.NullInt64
		if err := purged.Scan(&c.ID, &c.Slot, &c.ABI, &c.BodyHash, &seq); err != nil {
			return nil, err
		}
		c.Seq = seq.Int64
		out = append(out, c)
	}
	return out, purged.Err()
}

// PurgedSlot is a purged release's slot (spec 0016 phase 2): its version, platform, slot and ABI.
type PurgedSlot struct {
	PackageVersion, Platform, Slot, ABI string
}

// PurgedSlots reads a channel's purged slots of a name from a source (and those purged before slots
// had a source, spec 0033), by version, platform and slot: what a channel had of the name and no
// longer holds (spec 0043: the pipeline counts them as had).
func (s *Store) PurgedSlots(ctx context.Context, channelID, source, name string) ([]PurgedSlot, error) {
	var out []PurgedSlot
	err := s.eachRow(ctx, "SELECT package_version, platform, slot, abi FROM purged_slots WHERE channel_id = ? AND source IN (?, '*') AND name = ?",
		[]any{channelID, source, name}, func(sc func(...any) error) error {
			var p PurgedSlot
			if err := sc(&p.PackageVersion, &p.Platform, &p.Slot, &p.ABI); err != nil {
				return err
			}
			out = append(out, p)
			return nil
		})
	slices.SortFunc(out, func(a, b PurgedSlot) int {
		return strings.Compare(a.PackageVersion+"\x00"+a.Platform+"\x00"+a.Slot, b.PackageVersion+"\x00"+b.Platform+"\x00"+b.Slot)
	})
	return out, err
}

// PurgeRelease deletes a release and its signatures, keeping its slot taken in purged_slots (spec
// 0016 phase 2); call it under the channel's lock, with the release as read there.
func (t *Tx) PurgeRelease(ctx context.Context, c Candidate) error {
	if _, err := t.exec(ctx, "DELETE FROM release_signatures WHERE release_id = ?", c.ID); err != nil {
		return err
	}
	var seq any
	if c.Seq > 0 {
		seq = c.Seq
	}
	if _, err := t.exec(ctx, "INSERT INTO purged_slots (channel_id, source, name, package_version, platform, slot, abi, body_hash, seq, release_id, purged_at) "+
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)", c.ChannelID, c.Source, c.Name, c.PackageVersion, c.Platform, c.Slot, c.ABI, c.BodyHash, seq, c.ID,
		t.s.d.timeArg(t.Now())); err != nil {
		return t.s.mapErr(err, "purged slot")
	}
	res, err := t.exec(ctx, "DELETE FROM releases WHERE id = ? AND version = ?", c.ID, c.Version)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		if err == nil {
			err = ErrConflict
		}
		return err
	}
	// the Build's last use: the collector removes it a grace after the purge
	_, err = t.exec(ctx, "UPDATE builds SET used_at = ? WHERE id = ?", t.s.d.timeArg(t.Now()), c.BuildID)
	return err
}

// UnyankedReleases reports which of ids are releases of the channel that are not yanked.
func (t *Tx) UnyankedReleases(ctx context.Context, channelID string, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	args := []any{channelID}
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := t.query(ctx, "SELECT id FROM releases WHERE channel_id = ? AND state <> 'yanked' AND id IN ("+
		strings.TrimSuffix(strings.Repeat("?, ", len(ids)), ", ")+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// GetCandidate reads a release by id within a channel, with what its build says.
func (t *Tx) GetCandidate(ctx context.Context, channelID, id string) (Candidate, error) {
	c, err := scanCandidate(t.queryRow(ctx, "SELECT "+candidateCols+" FROM releases r JOIN builds b ON b.id = r.build_id"+
		" WHERE r.id = ? AND r.channel_id = ?", id, channelID))
	return c, notFound(err, "release "+id)
}

// GetRelease reads a release by id within a channel.
func (t *Tx) GetRelease(ctx context.Context, channelID, id string) (Release, error) {
	r, err := scanRelease(t.queryRow(ctx, "SELECT "+releaseCols+" FROM releases r WHERE r.id = ? AND r.channel_id = ?", id, channelID))
	return r, notFound(err, "release "+id)
}

// NextSeq is the channel's next release sequence number; call it under the channel lock.
func (t *Tx) NextSeq(ctx context.Context, channelID string) (int64, error) {
	var max sql.NullInt64
	// a purged release's number is never given again (spec 0016 phase 2)
	if err := t.queryRow(ctx, "SELECT MAX(seq) FROM (SELECT seq FROM releases WHERE channel_id = ? UNION ALL "+
		"SELECT seq FROM purged_slots WHERE channel_id = ?) x", channelID, channelID).Scan(&max); err != nil {
		return 0, err
	}
	return max.Int64 + 1, nil
}

// InsertRelease inserts a release (ID, times and version are set here).
func (t *Tx) InsertRelease(ctx context.Context, r *Release, actor string) error {
	now := t.Now()
	r.ID, r.CreatedAt, r.StateChangedAt, r.CreatedBy, r.StateChangedBy, r.Version = NewID(), now, now, actor, actor, 1
	var seq any
	if r.Seq > 0 {
		seq = r.Seq
	}
	if r.Origin == "" {
		r.Origin = OriginAdmin
	}
	if r.Source == "" {
		r.Source = TenantSource(r.TenantID)
	}
	if !ValidSource(r.Source) {
		return fmt.Errorf("%w: source %q", ErrInvalid, r.Source)
	}
	if len(r.Provenance) > 4000 {
		return fmt.Errorf("%w: provenance is too long", ErrInvalid)
	}
	// spec 0053 phase 5b-5: a release takes a build of any source, its own source, but no build of
	// another tenant's upstream (ForeignUpstream: the interim until 5b-6); phase 5b-1: never a purged
	// build's tombstone, read with a shared row lock its purge's update waits for (Tx.PurgeBuild), so
	// the purge either sees this release or this read sees the tombstone
	var src string
	var purged time.Time
	if err := t.queryRow(ctx, t.lockedRowQuery("SELECT source, purged_at FROM builds", "id = ?", false), r.BuildID).
		Scan(&src, scanTime{&purged}); errors.Is(err, sql.ErrNoRows) || err == nil && !purged.IsZero() {
		return fmt.Errorf("%w: %s", ErrBuildGone, r.BuildID)
	} else if err != nil {
		return err
	}
	if src != r.Source {
		return fmt.Errorf("%w: the build's source %s is not the release's", ErrInvalid, src)
	}
	if foreign, err := t.ForeignUpstream(ctx, r.TenantID, src); err != nil {
		return err
	} else if foreign {
		label, err := t.SourceLabel(ctx, src)
		if err != nil {
			return err
		}
		return fmt.Errorf("%w: the build's source %s is another tenant's upstream", ErrInvalid, label)
	}
	_, err := t.exec(ctx, `INSERT INTO releases (id, tenant_id, channel_id, build_id, name, package_version, platform, slot, state,
visibility, seq, created_at, created_by, state_changed_at, state_changed_by, version, origin, provenance, origin_signature,
source) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.TenantID, r.ChannelID, r.BuildID, r.Name, r.PackageVersion, r.Platform, r.Slot, r.State, r.Visibility, seq,
		t.s.d.timeArg(now), actor, t.s.d.timeArg(now), actor, r.Version, r.Origin, nullable(r.Provenance), nullBytes(r.OriginSignature),
		r.Source)
	if t.s.d.foreignKey(err) { // the channel is never deleted: the Build was collected (spec 0016)
		return fmt.Errorf("%w: %s", ErrBuildGone, r.BuildID)
	}
	// a build stays landed under its release (spec 0053 phase 5b-1: a release never unlands its build;
	// the trim lets an upstream's go, a purge a tenant's)
	return t.s.mapErr(err, "release")
}

// SetReleaseState changes a release's state (compare-and-set). A release set back to retired (spec
// 0042: an upstream's yank of a retired release lifted, spec 0039) keeps the state it came from and is
// retired from now on: a new grace. A retirement is RetireRelease's, a restore RestoreRelease's.
func (t *Tx) SetReleaseState(ctx context.Context, r *Release, state, actor string) error {
	now := t.Now()
	if state == ReleaseRetired {
		if r.RetiredFrom == "" {
			return fmt.Errorf("%w: release %s was never retired", ErrInvalid, r.ID)
		}
		return t.cas(ctx, "UPDATE releases SET state = ?, retired_at = ?, state_changed_at = ?, state_changed_by = ?, version = version + 1 WHERE id = ? AND version = ?",
			[]any{state, t.s.d.timeArg(now), t.s.d.timeArg(now), actor, r.ID, r.Version},
			func() { r.State, r.RetiredAt, r.StateChangedAt, r.StateChangedBy = state, now, now, actor; r.Version++ })
	}
	return t.cas(ctx, "UPDATE releases SET state = ?, state_changed_at = ?, state_changed_by = ?, version = version + 1 WHERE id = ? AND version = ?",
		[]any{state, t.s.d.timeArg(now), actor, r.ID, r.Version},
		func() { r.State, r.StateChangedAt, r.StateChangedBy = state, now, actor; r.Version++ })
}

// RetireRelease retires an active or deprecated release (spec 0042; compare-and-set): it keeps the
// state it came from and when, the grace's clock.
func (t *Tx) RetireRelease(ctx context.Context, r *Release, actor string) error {
	if r.State != ReleaseActive && r.State != ReleaseDeprecated {
		return fmt.Errorf("%w: a %s release is not retired", ErrInvalid, r.State)
	}
	now, from := t.Now(), r.State
	return t.cas(ctx, "UPDATE releases SET state = ?, retired_from = ?, retired_at = ?, state_changed_at = ?, state_changed_by = ?, "+
		"version = version + 1 WHERE id = ? AND version = ?",
		[]any{ReleaseRetired, from, t.s.d.timeArg(now), t.s.d.timeArg(now), actor, r.ID, r.Version},
		func() {
			r.State, r.RetiredFrom, r.RetiredAt, r.StateChangedAt, r.StateChangedBy = ReleaseRetired, from, now, now, actor
			r.Version++
		})
}

// RestoreRelease returns a retired release to the state it came from (spec 0042; compare-and-set),
// keeping its seq: it is current again only if nothing newer is.
func (t *Tx) RestoreRelease(ctx context.Context, r *Release, actor string) error {
	if r.State != ReleaseRetired || r.RetiredFrom != ReleaseActive && r.RetiredFrom != ReleaseDeprecated {
		return fmt.Errorf("%w: a %s release is not restored", ErrInvalid, r.State)
	}
	now, to := t.Now(), r.RetiredFrom
	return t.cas(ctx, "UPDATE releases SET state = ?, retired_from = NULL, retired_at = NULL, state_changed_at = ?, state_changed_by = ?, "+
		"version = version + 1 WHERE id = ? AND version = ?",
		[]any{to, t.s.d.timeArg(now), actor, r.ID, r.Version},
		func() {
			r.State, r.RetiredFrom, r.RetiredAt, r.StateChangedAt, r.StateChangedBy = to, "", time.Time{}, now, actor
			r.Version++
		})
}

// SetReleaseSeq gives a release a sequence number (compare-and-set).
func (t *Tx) SetReleaseSeq(ctx context.Context, r *Release, seq int64, actor string) error {
	now := t.Now()
	return t.cas(ctx, "UPDATE releases SET seq = ?, state_changed_at = ?, state_changed_by = ?, version = version + 1 WHERE id = ? AND version = ?",
		[]any{seq, t.s.d.timeArg(now), actor, r.ID, r.Version},
		func() { r.Seq, r.StateChangedAt, r.StateChangedBy = seq, now, actor; r.Version++ })
}

// SetReleaseVisibility changes a release's visibility (compare-and-set). The build's stays as its
// arrival made it (spec 0053: a release made private no longer narrows its build).
func (t *Tx) SetReleaseVisibility(ctx context.Context, r *Release, visibility, actor string) error {
	now := t.Now()
	return t.cas(ctx, "UPDATE releases SET visibility = ?, state_changed_at = ?, state_changed_by = ?, version = version + 1 WHERE id = ? AND version = ?",
		[]any{visibility, t.s.d.timeArg(now), actor, r.ID, r.Version},
		func() { r.Visibility, r.StateChangedAt, r.StateChangedBy = visibility, now, actor; r.Version++ })
}

// BumpReleaseVersion increments a channel's release_version: caches of resolutions see the change.
func (t *Tx) BumpReleaseVersion(ctx context.Context, channelID string) error {
	_, err := t.exec(ctx, "UPDATE channels SET release_version = release_version + 1 WHERE id = ?", channelID)
	return err
}

// SetServingKey moves a channel's serving key from old (empty: none) to key, a key of the channel
// (checked here too: SQLite has no composite foreign key on the column).
func (t *Tx) SetServingKey(ctx context.Context, channelID, old, key string) error {
	var n int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM channel_keys WHERE id = ? AND channel_id = ?", key, channelID).Scan(&n); err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%w: the key is not a key of the channel", ErrInvalid)
	}
	if old == "" {
		return t.cas(ctx, "UPDATE channels SET serving_key_id = ? WHERE id = ? AND serving_key_id IS NULL",
			[]any{key, channelID}, func() {})
	}
	return t.cas(ctx, "UPDATE channels SET serving_key_id = ? WHERE id = ? AND serving_key_id = ?",
		[]any{key, channelID, old}, func() {})
}

// ChannelByID reads a channel inside the transaction.
func (t *Tx) ChannelByID(ctx context.Context, id string) (Channel, error) {
	c, err := scanChannel(t.queryRow(ctx, "SELECT "+channelCols+" FROM channels c WHERE c.id = ?", id))
	if err == nil {
		err = t.WritableTenant(ctx, c.TenantID, false) // spec 0019: the tenant held open until commit
	}
	return c, notFound(err, "channel")
}

// --- signatures ---

// InsertSignature records a release's signature by a key; one that exists is left as it is.
func (t *Tx) InsertSignature(ctx context.Context, releaseID, channelID, keyID string, sig []byte) error {
	if len(sig) != 256 {
		return fmt.Errorf("%w: a signature is 256 bytes", ErrInvalid)
	}
	var n int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM release_signatures WHERE release_id = ? AND key_id = ?", releaseID, keyID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := t.exec(ctx, "INSERT INTO release_signatures (release_id, channel_id, key_id, signature, created_at) VALUES (?, ?, ?, ?, ?)",
		releaseID, channelID, keyID, sig, t.s.d.timeArg(t.Now()))
	return t.s.mapErr(err, "signature")
}

// SignatureKeys lists the keys a release has signatures by.
func (t *Tx) SignatureKeys(ctx context.Context, releaseID string) (map[string]bool, error) {
	rows, err := t.query(ctx, "SELECT key_id FROM release_signatures WHERE release_id = ?", releaseID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out[k] = true
	}
	return out, rows.Err()
}

const unsignedQuery = "SELECT " + releaseCols + ", b.body_hash FROM releases r JOIN builds b ON b.id = r.build_id" +
	" WHERE r.channel_id = ? AND r.state <> 'yanked' AND NOT EXISTS (SELECT 1 FROM release_signatures s" +
	" WHERE s.release_id = r.id AND s.key_id = ?) ORDER BY r.created_at, r.id"

// UnsignedReleases lists up to limit (0: all) non-yanked releases of a channel without a signature
// by key, with their body hashes.
func (t *Tx) UnsignedReleases(ctx context.Context, channelID, keyID string, limit int) ([]Release, []string, error) {
	rows, err := t.query(ctx, unsignedQuery, channelID, keyID)
	return collectWithHash(rows, err, limit)
}

// CountUnsigned counts a channel's non-yanked releases without a signature by key.
func (s *Store) CountUnsigned(ctx context.Context, channelID, keyID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, s.d.rebind(`SELECT COUNT(*) FROM releases r WHERE r.channel_id = ? AND r.state <> 'yanked'
AND NOT EXISTS (SELECT 1 FROM release_signatures s WHERE s.release_id = r.id AND s.key_id = ?)`), channelID, keyID).Scan(&n)
	return n, err
}

// UnsignedReleases is the read-only form, outside a transaction.
func (s *Store) UnsignedReleases(ctx context.Context, channelID, keyID string, limit int) ([]Release, []string, error) {
	rows, err := s.db.QueryContext(ctx, s.d.rebind(unsignedQuery), channelID, keyID)
	return collectWithHash(rows, err, limit)
}

func collectWithHash(rows *sql.Rows, err error, limit int) ([]Release, []string, error) {
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []Release
	var hashes []string
	for rows.Next() && (limit <= 0 || len(out) < limit) {
		var h string
		r, err := scanRelease(rows, &h)
		if err != nil {
			return nil, nil, err
		}
		out, hashes = append(out, r), append(hashes, h)
	}
	return out, hashes, rows.Err()
}

// Signature reads a release's signature by a key.
func (s *Store) Signature(ctx context.Context, releaseID, keyID string) ([]byte, error) {
	var sig []byte
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT signature FROM release_signatures WHERE release_id = ? AND key_id = ?"),
		releaseID, keyID).Scan(&sig)
	return sig, notFound(err, "signature")
}

// --- reads for serving and listing ---

// ServeChannel is what serving needs about a tenant and channel, in one query.
type ServeChannel struct {
	Tenant  Tenant
	Channel Channel
}

// GetServeChannel reads a tenant and channel by name.
func (s *Store) GetServeChannel(ctx context.Context, tenant, channel string) (ServeChannel, error) {
	var sc ServeChannel
	var serving sql.NullString
	var hold int64
	t, c := &sc.Tenant, &sc.Channel
	err := s.db.QueryRowContext(ctx, s.d.rebind(`SELECT t.id, t.name, t.state, t.auth_version, c.id, c.tenant_id,
c.name, c.kind, c.version, c.serving_key_id, c.release_version, c.package_type, c.hold_seconds, c.info_version
FROM channels c JOIN tenants t ON t.id = c.tenant_id
WHERE t.name = ? AND c.name = ? AND t.deleting_at IS NULL`), tenant, channel).Scan(&t.ID, &t.Name, &t.State, &t.AuthVersion, &c.ID, &c.TenantID,
		&c.Name, &c.Kind, &c.Version, &serving, &c.ReleaseVersion, &c.PackageType, &hold, &c.InfoVersion)
	c.ServingKeyID, c.Hold = serving.String, time.Duration(hold)*time.Second
	if err == nil && !pkgtype.Known(c.PackageType) {
		err = sql.ErrNoRows // spec 0034: a channel of a type this binary does not know serves nothing
	}
	return sc, s.closedOr(ctx, tenant, notFound(err, "channel "+tenant+"/"+channel))
}

// Candidate is a release with what resolution needs from its build.
type Candidate struct {
	Release
	ABI, DuckDBVersion, BodyHash string
	CAPI                         *CAPI
	// Withdrawn says its build was taken back (spec 0033 phase B; spec 0053 phase 5b-1): the release
	// is served nowhere, and shown as taken back, with its take-back's reason (WithdrawnReason, which
	// every read of a release reads: the reason goes with the mark wherever it is shown).
	Withdrawn       bool
	WithdrawnReason string
}

const candidateCols = releaseCols + ", b.abi, b.duckdb_version, b.c_api_major, b.c_api_minor, b.c_api_patch, b.body_hash, b.withdrawn_at, " +
	takenBackReason

func scanCandidate(r interface{ Scan(...any) error }, extra ...any) (Candidate, error) {
	var c Candidate
	var dv, reason sql.NullString
	var ma, mi, pa sql.NullInt64
	var withdrawn time.Time
	rel, err := scanRelease(r, append([]any{&c.ABI, &dv, &ma, &mi, &pa, &c.BodyHash, scanTime{&withdrawn}, &reason}, extra...)...)
	c.Release, c.DuckDBVersion, c.Withdrawn = rel, dv.String, !withdrawn.IsZero()
	if c.Withdrawn {
		c.WithdrawnReason = reason.String
	}
	if ma.Valid {
		c.CAPI = &CAPI{int(ma.Int64), int(mi.Int64), int(pa.Int64)}
	}
	return c, err
}

func (s *Store) candidates(ctx context.Context, q string, args ...any) ([]Candidate, error) {
	rows, err := s.db.QueryContext(ctx, s.d.rebind(q), args...)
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

// ChannelReleases lists every release of a channel (every state and visibility) with its build: the
// snapshot the DuckDB routes and the index resolve on (spec 0007). A release of a withdrawn entry is
// left out (spec 0033 phase B: served nowhere; the withdrawal bumps the channel).
func (s *Store) ChannelReleases(ctx context.Context, channelID string) ([]Candidate, error) {
	return s.candidates(ctx, "SELECT "+candidateCols+" FROM releases r JOIN builds b ON b.id = r.build_id"+
		" WHERE r.channel_id = ? AND b.withdrawn_at IS NULL ORDER BY r.created_at, r.id", channelID)
}

// RevokedReleases lists a channel's releases of every source that are revoked (spec 0039): of a
// taken-back build, or yanked. A snapshot keeps them apart from ChannelReleases, for the routes that
// show them (-/revocations, the index's withdrawn rows); nothing serves from them. A taken-back
// build's reason is its row's (spec 0053 phase 5b-1: the reason goes with the mark wherever it is
// shown; who took it back does not).
func (s *Store) RevokedReleases(ctx context.Context, channelID string) ([]Candidate, error) {
	return s.candidates(ctx, "SELECT "+candidateCols+` FROM releases r JOIN builds b ON b.id = r.build_id
WHERE r.channel_id = ? AND (b.withdrawn_at IS NOT NULL OR r.state = 'yanked') ORDER BY r.created_at, r.id`, channelID)
}

// ListReleases lists a channel's releases (optionally of one name), newest first.
func (s *Store) ListReleases(ctx context.Context, channelID, name string) ([]Candidate, error) {
	q := "SELECT " + candidateCols + " FROM releases r JOIN builds b ON b.id = r.build_id WHERE r.channel_id = ?"
	args := []any{channelID}
	if name != "" {
		q += " AND r.name = ?"
		args = append(args, name)
	}
	return s.candidates(ctx, q+" ORDER BY r.created_at DESC, r.id", args...)
}

// ChannelServes reports whether a channel serves a DuckDB version.
func (t *Tx) ChannelServes(ctx context.Context, channelID, version string) (bool, error) {
	var n int
	err := t.queryRow(ctx, `SELECT COUNT(*) FROM channel_duckdb_versions cv JOIN duckdb_versions v ON v.id = cv.duckdb_version_id
WHERE cv.channel_id = ? AND v.name = ?`, channelID, version).Scan(&n)
	return n > 0, err
}

// ChannelsToResign lists signed channels whose active key is not their serving key, or that have a
// non-yanked release without a signature by the active key.
func (s *Store) ChannelsToResign(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id FROM channels c JOIN channel_keys k ON k.channel_id = c.id AND k.state = 'active'
WHERE c.kind = 'signed' AND c.tenant_id IN (SELECT id FROM tenants WHERE deleting_at IS NULL) AND (c.serving_key_id <> k.id OR EXISTS (SELECT 1 FROM releases r WHERE r.channel_id = c.id
AND r.state <> 'yanked' AND NOT EXISTS (SELECT 1 FROM release_signatures x WHERE x.release_id = r.id AND x.key_id = k.id)))`)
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

// --- DuckDB versions' C APIs ---

// AddCAPI records a DuckDB version's maximum C API for a major. Rows are facts about the engine:
// an existing major is refused (ErrExists), never changed.
func (t *Tx) AddCAPI(ctx context.Context, versionID string, c CAPI) error {
	_, err := t.exec(ctx, "INSERT INTO duckdb_version_c_apis (duckdb_version_id, major, max_minor, max_patch) VALUES (?, ?, ?, ?)",
		versionID, c.Major, c.Minor, c.Patch)
	return t.s.mapErr(err, "C API major "+strconv.Itoa(c.Major))
}

// BumpChannelsServing bumps channels.version of every channel serving a DuckDB version, and makes
// their rules and follows due (spec 0053: a C API maximum added lets them take what fits it).
func (t *Tx) BumpChannelsServing(ctx context.Context, versionID string) error {
	const serving = "(SELECT channel_id FROM channel_duckdb_versions WHERE duckdb_version_id = ?)"
	if _, err := t.exec(ctx, "UPDATE channels SET version = version + 1 WHERE id IN "+serving, versionID); err != nil {
		return err
	}
	now := t.s.d.timeArg(t.Now())
	if _, err := t.exec(ctx, "UPDATE channel_sources SET checked_at = NULL, due_at = ? WHERE channel_id IN "+serving, now, versionID); err != nil {
		return err
	}
	_, err := t.exec(ctx, "UPDATE channel_follows SET due_at = ? WHERE channel_id IN "+serving, now, versionID)
	return err
}

// ChannelCAPIs returns, for each DuckDB version a channel serves, the C API maxima. A version added
// by an older binary has only the legacy c_api_version column, which is used when it parses.
func (s *Store) ChannelCAPIs(ctx context.Context, channelID string) (map[string][]CAPI, error) {
	return channelCAPIs(s.db.QueryContext(ctx, s.d.rebind(channelCAPIsQuery), channelID))
}

// ChannelCAPIs is the transactional form (under the channel lock).
func (t *Tx) ChannelCAPIs(ctx context.Context, channelID string) (map[string][]CAPI, error) {
	return channelCAPIs(t.query(ctx, channelCAPIsQuery, channelID))
}

const channelCAPIsQuery = `SELECT v.name, v.c_api_version, a.major, a.max_minor, a.max_patch
FROM channel_duckdb_versions cv JOIN duckdb_versions v ON v.id = cv.duckdb_version_id
LEFT JOIN duckdb_version_c_apis a ON a.duckdb_version_id = v.id WHERE cv.channel_id = ?`

func channelCAPIs(rows *sql.Rows, err error) (map[string][]CAPI, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]CAPI{}
	legacy := map[string]string{}
	for rows.Next() {
		var name string
		var leg sql.NullString
		var ma, mi, pa sql.NullInt64
		if err := rows.Scan(&name, &leg, &ma, &mi, &pa); err != nil {
			return nil, err
		}
		if _, ok := out[name]; !ok {
			out[name] = nil
		}
		if ma.Valid {
			out[name] = append(out[name], CAPI{int(ma.Int64), int(mi.Int64), int(pa.Int64)})
		} else if leg.Valid {
			legacy[name] = leg.String
		}
	}
	for name, l := range legacy {
		if len(out[name]) == 0 {
			if c, err := ParseCAPI(strings.TrimSpace(l)); err == nil {
				out[name] = []CAPI{c}
			}
		}
	}
	return out, rows.Err()
}

// VersionCAPIs returns one DuckDB version's C API rows (without the legacy column).
func (t *Tx) VersionCAPIs(ctx context.Context, versionID string) ([]CAPI, error) {
	rows, err := t.query(ctx, "SELECT major, max_minor, max_patch FROM duckdb_version_c_apis WHERE duckdb_version_id = ? ORDER BY major", versionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CAPI
	for rows.Next() {
		var c CAPI
		if err := rows.Scan(&c.Major, &c.Minor, &c.Patch); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// --- leases ---

// AcquireLease takes or renews the lease name for holder until now+ttl; it reports whether holder
// holds it. A lease held by another holder and not expired is not taken.
func (s *Store) AcquireLease(ctx context.Context, name, holder string, ttl time.Duration) (bool, error) {
	held := false
	err := s.tx(ctx, nil, func(t *Tx) error {
		now := t.Now()
		until := t.s.d.timeArg(now.Add(ttl))
		var cur string
		var exp time.Time
		var version int64
		err := t.queryRow(ctx, "SELECT holder, expires_at, version FROM leases WHERE name = ?", name).Scan(&cur, scanTime{&exp}, &version)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err := t.exec(ctx, "INSERT INTO leases (name, holder, expires_at, version) VALUES (?, ?, ?, 1)", name, holder, until)
			if t.s.d.unique(err) {
				return errLeaseTaken // another holder won the insert; the transaction is rolled back
			}
			held = err == nil
			return err
		case err != nil:
			return err
		case cur != holder && exp.After(now):
			return nil
		}
		err = t.cas(ctx, "UPDATE leases SET holder = ?, expires_at = ?, version = version + 1 WHERE name = ? AND version = ?",
			[]any{holder, until, name, version}, func() { held = true })
		if errors.Is(err, ErrConflict) {
			return nil
		}
		return err
	})
	if errors.Is(err, errLeaseTaken) {
		return false, nil
	}
	return held, err
}

var errLeaseTaken = errors.New("store: lease taken")

// RenewLease extends a lease holder still holds (it has not expired): unlike AcquireLease it never
// takes one back, so a holder that was paused past the lease learns that it lost it.
func (s *Store) RenewLease(ctx context.Context, name, holder string, ttl time.Duration) (bool, error) {
	held := false
	err := s.tx(ctx, nil, func(t *Tx) error {
		now := t.Now()
		res, err := t.exec(ctx, "UPDATE leases SET expires_at = ?, version = version + 1 WHERE name = ? AND holder = ? AND expires_at > ?",
			t.s.d.timeArg(now.Add(ttl)), name, holder, t.s.d.timeArg(now))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		held = n == 1
		return err
	})
	return held, err
}

// leaseSkew is the clock skew between replicas a released lease allows for.
const leaseSkew = 5 * time.Second

// ReleaseLease gives up a lease if holder holds it: it expires (a little in the past, so a replica
// whose clock is behind may take it at once), and the row keeps by whom and about when it was last
// held (spec 0007's key view shows it).
func (s *Store) ReleaseLease(ctx context.Context, name, holder string) error {
	return s.tx(ctx, nil, func(t *Tx) error {
		_, err := t.exec(ctx, "UPDATE leases SET expires_at = ?, version = version + 1 WHERE name = ? AND holder = ?",
			t.s.d.timeArg(t.Now().Add(-leaseSkew)), name, holder)
		return err
	})
}

// DeleteLease removes a lease its holder is done with: leases named per item (a pull-through cell,
// spec 0009) do not accumulate.
func (s *Store) DeleteLease(ctx context.Context, name, holder string) error {
	return s.tx(ctx, nil, func(t *Tx) error {
		_, err := t.exec(ctx, "DELETE FROM leases WHERE name = ? AND holder = ?", name, holder)
		return err
	})
}

// LeaseState reads a lease: its last holder and until when it is (or was) held; found is false for
// a lease never taken.
func (s *Store) LeaseState(ctx context.Context, name string) (holder string, until time.Time, found bool, err error) {
	err = s.db.QueryRowContext(ctx, s.d.rebind("SELECT holder, expires_at FROM leases WHERE name = ?"), name).
		Scan(&holder, scanTime{&until})
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, false, nil
	}
	return holder, until, err == nil, err
}

// --- blocks (spec 0008) ---

// Block bans a body hash in a tenant.
type Block struct {
	TenantID, BodyHash, Reason string
	CreatedAt                  time.Time
	CreatedBy                  string
}

const blockCols = "tenant_id, body_hash, reason, created_at, created_by"

func scanBlock(r interface{ Scan(...any) error }) (Block, error) {
	var b Block
	err := r.Scan(&b.TenantID, &b.BodyHash, &b.Reason, scanTime{&b.CreatedAt}, &b.CreatedBy)
	return b, err
}

// MaxBlocks is the most blocks a tenant may hold (every index snapshot carries them).
var MaxBlocks = 10000

// InsertBlock bans a body hash in a tenant (ErrExists if it is banned already).
func (t *Tx) InsertBlock(ctx context.Context, b *Block) error {
	if len(b.Reason) > 400 || len(b.CreatedBy) > 400 {
		return fmt.Errorf("%w: a value is too long", ErrInvalid)
	}
	if ok, err := t.Blocked(ctx, b.TenantID, b.BodyHash); err != nil || ok {
		if err == nil {
			err = fmt.Errorf("%w: block", ErrExists)
		}
		return err
	}
	var n int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM blocks WHERE tenant_id = ?", b.TenantID).Scan(&n); err != nil {
		return err
	}
	if n >= MaxBlocks {
		return fmt.Errorf("%w: a tenant holds at most %d blocks", ErrInvalid, MaxBlocks)
	}
	b.CreatedAt = t.Now()
	_, err := t.exec(ctx, "INSERT INTO blocks ("+blockCols+") VALUES (?, ?, ?, ?, ?)", b.TenantID, b.BodyHash, b.Reason,
		t.s.d.timeArg(b.CreatedAt), b.CreatedBy)
	return t.s.mapErr(err, "block")
}

// DeleteBlock lifts a ban.
func (t *Tx) DeleteBlock(ctx context.Context, tenantID, hash string) error {
	res, err := t.exec(ctx, "DELETE FROM blocks WHERE tenant_id = ? AND body_hash = ?", tenantID, hash)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: block %s", ErrNotFound, hash)
	}
	return nil
}

// Blocked reports whether a body hash is banned in a tenant.
func (t *Tx) Blocked(ctx context.Context, tenantID, hash string) (bool, error) {
	var n int
	err := t.queryRow(ctx, "SELECT COUNT(*) FROM blocks WHERE tenant_id = ? AND body_hash = ?", tenantID, hash).Scan(&n)
	return n > 0, err
}

// Blocked is the read-only form, outside a transaction.
func (s *Store) Blocked(ctx context.Context, tenantID, hash string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT COUNT(*) FROM blocks WHERE tenant_id = ? AND body_hash = ?"), tenantID, hash).Scan(&n)
	return n > 0, err
}

// GetBlock reads one block.
func (s *Store) GetBlock(ctx context.Context, tenantID, hash string) (Block, error) {
	b, err := scanBlock(s.db.QueryRowContext(ctx, s.d.rebind("SELECT "+blockCols+" FROM blocks WHERE tenant_id = ? AND body_hash = ?"),
		tenantID, hash))
	return b, notFound(err, "block "+hash)
}

// ListBlocks lists a tenant's blocks by body hash.
func (s *Store) ListBlocks(ctx context.Context, tenantID string) ([]Block, error) {
	rows, err := s.db.QueryContext(ctx, s.d.rebind("SELECT "+blockCols+" FROM blocks WHERE tenant_id = ? ORDER BY body_hash"), tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Block
	for rows.Next() {
		b, err := scanBlock(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// BlockedBuild is a build with a body a tenant blocked (spec 0041: what a block is; spec 0053 phase
// 5b-5: of any source), any state.
type BlockedBuild struct {
	BodyHash, PackageType, Source, Name, Version, Platform, Slot string
}

// BlockedBuilds lists the builds of a tenant's blocked bodies, of every source (spec 0053 phase 5b-5)
// (of one body, hash; every one, ""), by body hash: one query joining the blocks to the builds.
func (s *Store) BlockedBuilds(ctx context.Context, tenantID, hash string) (map[string][]BlockedBuild, error) {
	q := `SELECT bl.body_hash, b.package_type, b.source, b.name, b.package_version, b.platform, b.slot FROM blocks bl
JOIN builds b ON b.body_hash = bl.body_hash AND b.purged_at IS NULL WHERE bl.tenant_id = ?`
	args := []any{tenantID}
	if hash != "" {
		q, args = q+" AND bl.body_hash = ?", append(args, hash)
	}
	out := map[string][]BlockedBuild{}
	err := s.eachRow(ctx, q, args, func(sc func(...any) error) error {
		var b BlockedBuild
		if err := sc(&b.BodyHash, &b.PackageType, &b.Source, &b.Name, &b.Version, &b.Platform, &b.Slot); err != nil {
			return err
		}
		out[b.BodyHash] = append(out[b.BodyHash], b)
		return nil
	})
	return out, err
}

// BlockedHashes lists a tenant's banned body hashes (the index marks yanked rows with them).
func (s *Store) BlockedHashes(ctx context.Context, tenantID string) (map[string]bool, error) {
	bs, err := s.ListBlocks(ctx, tenantID)
	out := map[string]bool{}
	for _, b := range bs {
		out[b.BodyHash] = true
	}
	return out, err
}

// LiveReleasesWithBody lists a channel's releases that are not yanked and hold a body.
func (t *Tx) LiveReleasesWithBody(ctx context.Context, channelID, hash string) ([]Release, error) {
	rows, err := t.query(ctx, "SELECT "+releaseCols+" FROM releases r JOIN builds b ON b.id = r.build_id"+
		" WHERE r.channel_id = ? AND b.body_hash = ? AND r.state <> 'yanked'", channelID, hash)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Release
	for rows.Next() {
		r, err := scanRelease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// nullBytes is NULL for empty bytes, as a typed nil: SQL Server refuses an untyped NULL for varbinary.
func nullBytes(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}
