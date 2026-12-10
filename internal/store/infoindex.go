package store

import (
	"context"
)

// Spec 0050: what moves a channel's index without touching a release. A release, a yank, a block or
// a selection moves the channel's snapshot (channels.version, release_version), as before. An
// entry's metadata (its icon too) moves a counter of its own, channels.info_version, and marks the
// name it touched in channel_info_names with the new count: a replica that holds the index at a
// count reads the names marked since, and computes those again.
//
// An entry's metadata is its source's, not a channel's: it shows in every signed channel of the
// package's type, of any tenant (spec 0053 phase 5b-5), whose rule, follow or release names the
// entry's (source, name), so a change marks the name in each. The counters' rows are updated first,
// which orders two changes of one channel.

// TouchInfoName marks a package (type, name) of a source in the signed channels of that type, of any
// tenant, whose rule of the name, follow of the source or release of the name from it names the
// source: its entry's metadata changed (spec 0053 phase 5b-5, the coordinator's review: another
// tenant's channel that takes the source shows it too). The channels are read first, then their rows
// are updated, in id order, and stay locked until the transaction ends, which orders two changes of
// one channel; the mark is written for exactly those channels.
func (t *Tx) TouchInfoName(ctx context.Context, packageType, source, name string) error {
	rows, err := t.query(ctx, `SELECT c.id FROM channels c WHERE c.package_type = ? AND c.kind = ? AND (
	EXISTS (SELECT 1 FROM channel_sources cs WHERE cs.channel_id = c.id AND cs.name = ? AND cs.source = ?)
	OR EXISTS (SELECT 1 FROM channel_follows f WHERE f.channel_id = c.id AND f.source = ?)
	OR EXISTS (SELECT 1 FROM releases r WHERE r.channel_id = c.id AND r.name = ? AND r.source = ?)) ORDER BY c.id`,
		packageType, ChannelSigned, name, source, source, name, source)
	if err != nil {
		return err
	}
	ids, err := scanStrings(rows)
	if err != nil || len(ids) == 0 {
		return err // no channel takes it: nothing shows the change
	}
	for chunk := range chunked(ids, MaxNamesIn) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		in := "(" + marks(len(chunk)) + ")"
		if _, err := t.exec(ctx, "UPDATE channels SET info_version = info_version + 1 WHERE id IN "+in, args...); err != nil {
			return err
		}
		if _, err := t.exec(ctx, `UPDATE channel_info_names SET version = (SELECT c.info_version FROM channels c WHERE c.id = channel_info_names.channel_id)
WHERE name = ? AND channel_id IN `+in, append([]any{name}, args...)...); err != nil {
			return err
		}
		if _, err := t.exec(ctx, `INSERT INTO channel_info_names (channel_id, name, version) SELECT c.id, ?, c.info_version FROM channels c
WHERE c.id IN `+in+` AND NOT EXISTS (SELECT 1 FROM channel_info_names n WHERE n.channel_id = c.id AND n.name = ?)`,
			append(append([]any{name}, args...), name)...); err != nil {
			return t.s.mapErr(err, "channel info name")
		}
	}
	return nil
}

// InfoNamesSince lists the names of a channel marked after a count, in order.
func (s *Store) InfoNamesSince(ctx context.Context, channelID string, after int64) ([]string, error) {
	var out []string
	err := s.eachRow(ctx, "SELECT name FROM channel_info_names WHERE channel_id = ? AND version > ? ORDER BY name", []any{channelID, after},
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
