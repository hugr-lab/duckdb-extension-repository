package store

import (
	"context"
	"strings"
)

// Spec 0050: what moves a channel's index without touching a release. A release, a yank, a block or
// a selection moves the channel's snapshot (channels.version, release_version), as before. An
// entry's metadata (its icon too) moves a counter of its own, channels.info_version, and marks the
// name it touched in channel_info_names with the new count: a replica that holds the index at a
// count reads the names marked since, and computes those again.
//
// An entry's metadata is its source's, not a channel's: it shows in every signed channel of the
// tenant of the package's type, so a change marks the name in each. The counters' rows are updated
// first, which orders two changes of one channel.

// infoNamesChunk bounds the names one statement lists (SQL Server takes 2,100 parameters).
const infoNamesChunk = 500

// touchInfo marks names of a package type in the tenant's signed channels of that type. The
// channels' rows are updated first and stay locked until the transaction ends, which orders two
// changes of one channel; the marks are written for the channels that update counted (a count above
// zero), so a channel created meanwhile, which it did not count, gets no mark at zero.
func (t *Tx) touchInfo(ctx context.Context, tenantID, packageType string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	const ofType = "tenant_id = ? AND package_type = ? AND kind = ? AND info_version > 0"
	res, err := t.exec(ctx, "UPDATE channels SET info_version = info_version + 1 WHERE tenant_id = ? AND package_type = ? AND kind = ?",
		tenantID, packageType, ChannelSigned)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err // no channel serves the type: nothing shows the change
	}
	for start := 0; start < len(names); start += infoNamesChunk {
		chunk := names[start:min(start+infoNamesChunk, len(names))]
		args := make([]any, 0, 2*len(chunk)+6)
		for _, n := range chunk {
			args = append(args, n)
		}
		if _, err := t.exec(ctx, `UPDATE channel_info_names SET version = (SELECT c.info_version FROM channels c WHERE c.id = channel_info_names.channel_id)
WHERE name IN (`+marks(len(chunk))+`) AND channel_id IN (SELECT id FROM channels WHERE `+ofType+`)`,
			append(args, tenantID, packageType, ChannelSigned)...); err != nil {
			return err
		}
		// the names as rows: a select per name, which every dialect takes
		rows := strings.TrimSuffix(strings.Repeat("SELECT CAST(? AS varchar(64)) AS name UNION ALL ", len(chunk)), " UNION ALL ")
		if _, err := t.exec(ctx, `INSERT INTO channel_info_names (channel_id, name, version) SELECT c.id, x.name, c.info_version
FROM channels c CROSS JOIN (`+rows+`) x WHERE c.tenant_id = ? AND c.package_type = ? AND c.kind = ? AND c.info_version > 0
AND NOT EXISTS (SELECT 1 FROM channel_info_names n WHERE n.channel_id = c.id AND n.name = x.name)`,
			append(args[:len(chunk):len(chunk)], tenantID, packageType, ChannelSigned)...); err != nil {
			return t.s.mapErr(err, "channel info name")
		}
	}
	return nil
}

// TouchInfoName marks a package (type, name) in the tenant's channels: its entry's metadata changed.
func (t *Tx) TouchInfoName(ctx context.Context, tenantID, packageType, name string) error {
	return t.touchInfo(ctx, tenantID, packageType, []string{name})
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
