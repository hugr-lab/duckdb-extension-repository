package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Spec 0033 phase A2: a channel's hold (spec 0053: the one delay; a source's hold is removed in its
// phase 4d).

// MaxHold is the longest hold a channel may have.
var MaxHold = 90 * 24 * time.Hour

// ValidHold says whether d is a hold: whole seconds, 0 (none) up to MaxHold.
func ValidHold(d time.Duration) error {
	if d < 0 || d > MaxHold || d%time.Second != 0 {
		return fmt.Errorf("%w: a hold is a duration of whole seconds from 0 (none) to %s", ErrInvalid, MaxHold)
	}
	return nil
}

func seconds(d time.Duration) int64 { return int64(d / time.Second) }

// ErrSourceGone is an arrival from a source that is gone: a removed upstream or publisher, or the
// publisher key that signed a publication, removed while it was in flight (spec 0033 phase A2: fail
// closed, a revoked key's upload reaches nothing).
var ErrSourceGone = errors.New("store: the source is gone (its upstream, publisher or key was removed)")

// SourceLive checks that a source an arrival names still exists (fail closed: a removed upstream or
// publisher brings nothing; ErrSourceGone), reading its row with a shared lock held until commit,
// which its removal waits for. The tenant's own source always does.
func (t *Tx) SourceLive(ctx context.Context, source string) error {
	var id string
	var err error
	switch {
	case strings.HasPrefix(source, SourcePublisherPrefix):
		err = t.queryRow(ctx, t.lockedRowQuery("SELECT id FROM publishers", "id = ?", false),
			strings.TrimPrefix(source, SourcePublisherPrefix)).Scan(&id)
	case strings.HasPrefix(source, SourceUpstreamPrefix):
		err = t.queryRow(ctx, t.lockedRowQuery("SELECT id FROM upstreams", "id = ?", false),
			strings.TrimPrefix(source, SourceUpstreamPrefix)).Scan(&id)
	default:
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrSourceGone, source)
	}
	return err
}

// PublicationLive checks that a publication's publisher and the key that signed it (keyID, "" for
// none) still exist, reading their rows with a shared lock held until commit, which removing the key
// or the publisher waits for (spec 0033 phase A2): the publication's build transaction (which also
// holds the tenant's auth lock, PublisherAuthLock) and its release's insert both check, so an upload
// in flight when its key is revoked, or its publisher removed, is refused (ErrSourceGone) instead of
// landing, or being released, after the removal.
func (t *Tx) PublicationLive(ctx context.Context, source, keyID string) error {
	id, ok := strings.CutPrefix(source, SourcePublisherPrefix)
	if !ok {
		return nil
	}
	var got string
	err := t.queryRow(ctx, t.lockedRowQuery("SELECT id FROM publishers", "id = ?", false), id).Scan(&got)
	if err == nil && keyID != "" {
		err = t.queryRow(ctx, t.lockedRowQuery("SELECT id FROM publisher_keys", "id = ? AND publisher_id = ?", false), keyID, id).Scan(&got)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrSourceGone, source)
	}
	return err
}

// PublisherAuthLock is the lock that orders a tenant's publishers, keys and grants (their changes,
// spec 0017), which a publication's build transaction takes too (PublicationLive).
func PublisherAuthLock(tenantID string) string { return "kista/tenant-auth/" + tenantID }

// SetChannelHold sets a channel's hold and returns the one it had. The placement pass looks at the
// channel's rules again (a shorter hold ends sooner), and its snapshot is renewed (a channel with a
// hold asks no lazy or pull-through upstream). The caller holds the channel's lock.
func (t *Tx) SetChannelHold(ctx context.Context, channelID string, d time.Duration) (time.Duration, error) {
	if err := ValidHold(d); err != nil {
		return 0, err
	}
	var before int64
	if err := t.queryRow(ctx, "SELECT hold_seconds FROM channels WHERE id = ?", channelID).Scan(&before); err != nil {
		return 0, notFound(err, "channel")
	}
	if before == seconds(d) {
		return d, nil
	}
	if _, err := t.exec(ctx, "UPDATE channels SET hold_seconds = ? WHERE id = ?", seconds(d), channelID); err != nil {
		return 0, err
	}
	if err := t.RecheckRules(ctx, channelID); err != nil {
		return 0, err
	}
	return time.Duration(before) * time.Second, t.BumpReleaseVersion(ctx, channelID)
}

// BuildAvailability reads a build's arrival and when it was revoked (zero: not), for the check a
// release insert makes under the channel lock; ErrBuildGone when the collector removed it since the
// intake found it (spec 0016: the intake starts again).
func (t *Tx) BuildAvailability(ctx context.Context, id string) (created, revoked time.Time, err error) {
	err = t.queryRow(ctx, "SELECT created_at, revoked_at FROM builds WHERE id = ?", id).Scan(scanTime{&created}, scanTime{&revoked})
	if errors.Is(err, sql.ErrNoRows) {
		return created, revoked, fmt.Errorf("%w: %s", ErrBuildGone, id)
	}
	return created, revoked, err
}

// KeptEntry is an entry a purge kept (PurgeHeld): released, or released once, so it is marked revoked
// instead; Channels is how many of the tenant's channels hold a release of it.
type KeptEntry struct {
	Build
	Channels int
}

// PurgeHeld deletes, with their licence-key records, a tenant's entries of a publisher that no
// release holds (spec 0053: a source's hold, removed in its phase 4d, is not what keeps a stolen
// key's builds out of channels): those published with one of its keys when keyID is set (revoking a
// stolen key), every one otherwise (removing the publisher). An entry released (by a rule, a follow
// or by hand), or released once, stays, marked revoked: nothing places it again; its body is to be
// blocked to stop serving it. It returns the entries it deleted and
// those it kept. The caller holds the tenant's upstream lock (TenantUpstreamLock), which every
// release into the tenant's signed channels takes: no placement releases an entry between the check
// and the deletion.
func (t *Tx) PurgeHeld(ctx context.Context, tenantID, source, keyID string) ([]Build, []KeptEntry, error) {
	now := t.Now()
	// a withdrawn entry is left as it is (spec 0033 phase B: its record stays, and it reaches no channel)
	q, args := "SELECT "+buildCols+" FROM builds WHERE tenant_id = ? AND source = ? AND withdrawn_at IS NULL", []any{tenantID, source}
	if keyID != "" {
		q, args = q+" AND publisher_key_id = ?", append(args, keyID)
	}
	rows, err := t.query(ctx, q+" ORDER BY created_at, id", args...)
	if err != nil {
		return nil, nil, err
	}
	var held []Build
	for rows.Next() {
		b, err := scanBuild(rows)
		if err != nil {
			rows.Close()
			return nil, nil, err
		}
		held = append(held, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var purged []Build
	var kept []KeptEntry
	for _, b := range held {
		err := t.entryPlaced(ctx, b)
		if errors.Is(err, ErrConflict) {
			k := KeptEntry{Build: b}
			if err := t.queryRow(ctx, "SELECT COUNT(DISTINCT channel_id) FROM releases WHERE build_id = ?", b.ID).Scan(&k.Channels); err != nil {
				return nil, nil, err
			}
			if !b.Revoked() {
				if _, err := t.exec(ctx, "UPDATE builds SET revoked_at = ? WHERE id = ?", t.s.d.timeArg(now), b.ID); err != nil {
					return nil, nil, err
				}
				k.RevokedAt = now
			}
			kept = append(kept, k)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		d, err := t.DeleteEntry(ctx, tenantID, b.ID)
		if err != nil {
			return nil, nil, err
		}
		purged = append(purged, d)
	}
	return purged, kept, nil
}
