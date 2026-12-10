package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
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

// ParseHold reads a hold as an administrator writes one (kista admin channel hold, the bootstrap's
// channels): a duration (36h, 90m) or whole days (2d); 0 for none. ValidHold checks its range.
func ParseHold(s string) (time.Duration, error) {
	bad := fmt.Errorf("%w: a hold is a duration such as 24h or 2d, 0 for none", ErrInvalid)
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days < 0 || days > 3650 { // beyond any hold; and no overflow
			return 0, bad
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	if s == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, bad
	}
	return d, nil
}

func seconds(d time.Duration) int64 { return int64(d / time.Second) }

// ErrSourceGone is an arrival from a source that is gone: a removed upstream, a tenant whose deletion
// started (spec 0053 phase 5a-4), or the publisher key that signed a publication, removed while it
// was in flight (spec 0033 phase A2: fail closed, a removed key's upload reaches nothing).
var ErrSourceGone = errors.New("store: the source is gone (its upstream or key was removed, or its tenant is being deleted)")

// SourceLive checks that a source an arrival names is live (the deletion fence, spec 0053 phase 5a-4),
// reading its row with a shared lock held until commit, which its removal waits for, and answers the
// tenant it is (SourceTenant: a tenant's own source's; "" for an upstream's, the server's, spec 0053
// phase 5b-6). A source of a tenant whose deletion started answers as that closed tenant does
// (ErrDeleting, spec 0019); a removed upstream, or a source with no row, ErrSourceGone.
func (t *Tx) SourceLive(ctx context.Context, source string) (string, error) {
	kind, id, ok := splitKeySource(source)
	if !ok || id == "" {
		return "", fmt.Errorf("%w: source %q", ErrInvalid, source)
	}
	var removed sql.NullString
	err := t.queryRow(ctx, t.lockedRowQuery("SELECT CASE WHEN removed_at IS NULL THEN '' ELSE 'removed' END FROM sources",
		"kind = ? AND id = ?", false), kind, id).Scan(&removed)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", fmt.Errorf("%w: %s", ErrSourceGone, source)
	case err != nil:
		return "", err
	case removed.String == "":
		return SourceTenant(source), nil
	case kind != KeySourceTenant:
		return "", fmt.Errorf("%w: %s", ErrSourceGone, source)
	}
	// a tenant's own source removed: its deletion (committed, as the removal is) closed it
	var deleting int
	if err := t.queryRow(ctx, "SELECT COUNT(*) FROM tenants WHERE id = ? AND deleting_at IS NOT NULL", id).Scan(&deleting); err != nil {
		return "", err
	}
	if deleting > 0 {
		return "", ErrDeleting
	}
	return "", fmt.Errorf("%w: %s", ErrSourceGone, source)
}

// PublicationLive checks that the publisher key that signed a write (keyID, "" for none: not a
// key's) still exists, reading its row with a shared lock held until commit, which removing the key
// waits for (spec 0033 phase A2; spec 0053 phase 5a-3: on the key's id): a publication's build
// transaction, a metadata write's and an attachment's check it, each holding the tenant's auth lock
// (PublisherAuthLock) that removing a key takes, so a write in flight when its key is removed is
// refused (ErrSourceGone) instead of landing after the removal.
func (t *Tx) PublicationLive(ctx context.Context, keyID string) error {
	if keyID == "" {
		return nil
	}
	var got string
	err := t.queryRow(ctx, t.lockedRowQuery("SELECT id FROM publisher_keys", "id = ?", false), keyID).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: the publisher key %s", ErrSourceGone, keyID)
	}
	return err
}

// PublisherAuthLock is the lock that orders a tenant's publisher keys and grants (their changes,
// spec 0017), which every build transaction of the tenant's own source, a withdrawal, and a key's
// metadata write and attachment take too (PublicationLive).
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

// BuildCreatedAt reads a build's arrival, for the delay check a release insert makes under the
// channel lock; ErrBuildGone when the collector removed it since the intake found it (spec 0016: the
// intake starts again).
func (t *Tx) BuildCreatedAt(ctx context.Context, id string) (time.Time, error) {
	var created time.Time
	err := t.queryRow(ctx, "SELECT created_at FROM builds WHERE id = ?", id).Scan(scanTime{&created})
	if errors.Is(err, sql.ErrNoRows) {
		return created, fmt.Errorf("%w: %s", ErrBuildGone, id)
	}
	return created, err
}
