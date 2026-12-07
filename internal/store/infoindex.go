package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strings"
)

// Spec 0050: what moves a channel's index without touching a release. A release, a yank, a block or
// a selection moves the channel's snapshot (channels.version, release_version), as before. An
// entry's metadata, a document and an attestation key move a counter of their own,
// channels.info_version, and mark the names they touched in channel_info_names with the new count:
// a replica that holds the index at a count reads the names marked since, and computes those again.
//
// A document is a tenant's, not a channel's, and an entry's metadata is its source's: both show in
// every signed channel of the tenant of the package's type, so a change marks the name in each. The
// counters' rows are updated first, which orders two changes of one channel.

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

// touchInfoOf marks the packages a query names (package_type, name), type by type.
func (t *Tx) touchInfoOf(ctx context.Context, tenantID, q string, args ...any) error {
	byType := map[string][]string{}
	if err := t.each(ctx, q, args, func(r *sql.Rows) error {
		var typ, name string
		if err := r.Scan(&typ, &name); err != nil {
			return err
		}
		byType[typ] = append(byType[typ], name)
		return nil
	}); err != nil {
		return err
	}
	// type by type in one order, so two transactions lock the channels' rows in the same one
	for _, typ := range slices.Sorted(maps.Keys(byType)) {
		if err := t.touchInfo(ctx, tenantID, typ, byType[typ]); err != nil {
			return err
		}
	}
	return nil
}

// TouchInfoBody marks the packages the tenant holds a build of with the body: a document about it
// was shared or un-shared, re-stated, withdrawn, removed or collected.
func (t *Tx) TouchInfoBody(ctx context.Context, tenantID, bodyHash string) error {
	return t.touchInfoOf(ctx, tenantID, "SELECT DISTINCT package_type, name FROM builds WHERE tenant_id = ? AND body_hash = ? ORDER BY package_type, name",
		tenantID, bodyHash)
}

// TouchInfoStatements marks every package of the tenant whose builds a statement is about: an
// attestation key changed.
func (t *Tx) TouchInfoStatements(ctx context.Context, tenantID string) error {
	return t.touchInfoOf(ctx, tenantID, `SELECT DISTINCT b.package_type, b.name FROM builds b WHERE b.tenant_id = ? AND EXISTS (SELECT 1 FROM statements s
WHERE s.tenant_id = b.tenant_id AND s.body_hash = b.body_hash) ORDER BY b.package_type, b.name`, tenantID)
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

// InfoDocuments is what a tenant says about the bodies of a package's builds, for the index's infos
// (spec 0050): the tenant's own and its publishers' documents that are shared (feedable) and not
// removed, oldest first, and the last statement issued about each document of those bodies, a
// removed one's too (its withdrawal is listed for as long as its statement is held).
type InfoDocuments struct {
	Shared []Attachment
	Latest []IssuedStatement
}

// infoNamesChunk bounds the names one statement lists (SQL Server takes 2,100 parameters).
const infoNamesChunk = 500

// InfoDocuments reads the documents and statements of every package of a type a tenant holds, by
// name.
func (s *Store) InfoDocuments(ctx context.Context, tenantID, packageType string) (map[string]*InfoDocuments, error) {
	out := map[string]*InfoDocuments{}
	return out, s.infoDocuments(ctx, tenantID, packageType, nil, out)
}

// InfoDocumentsOf is InfoDocuments for the names given: none reads nothing.
func (s *Store) InfoDocumentsOf(ctx context.Context, tenantID, packageType string, names []string) (map[string]*InfoDocuments, error) {
	out := map[string]*InfoDocuments{}
	for start := 0; start < len(names); start += infoNamesChunk {
		if err := s.infoDocuments(ctx, tenantID, packageType, names[start:min(start+infoNamesChunk, len(names))], out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// infoDocuments reads into out: of the names given, or of every name when names is nil.
func (s *Store) infoDocuments(ctx context.Context, tenantID, packageType string, names []string, out map[string]*InfoDocuments) error {
	of := func(name string) *InfoDocuments {
		d := out[name]
		if d == nil {
			d = &InfoDocuments{}
			out[name] = d
		}
		return d
	}
	// the bodies of each name's builds, once each: a body under two names is each name's
	bodies, args := "(SELECT DISTINCT name, body_hash FROM builds WHERE tenant_id = ? AND package_type = ?", []any{tenantID, packageType}
	if names != nil {
		bodies += " AND name IN (" + marks(len(names)) + ")"
		for _, n := range names {
			args = append(args, n)
		}
	}
	bodies += ") b"
	err := s.eachRow(ctx, `SELECT b.name, `+prefixed("a.", attachmentCols)+` FROM attachments a JOIN `+bodies+` ON b.body_hash = a.body_hash
WHERE a.tenant_id = ? AND a.issuer = '' AND a.feedable = ? AND a.removed_at IS NULL ORDER BY a.created_at, a.id`,
		append(append([]any{}, args...), tenantID, true), func(sc func(...any) error) error {
			var name string
			a, err := scanAttachment(func(dest ...any) error { return sc(append([]any{&name}, dest...)...) })
			if err != nil {
				return err
			}
			d := of(name)
			d.Shared = append(d.Shared, a)
			return nil
		})
	if err != nil {
		return err
	}
	return s.eachRow(ctx, `SELECT b.name, `+prefixed("s.", statementCols)+` FROM statements s JOIN `+bodies+` ON b.body_hash = s.body_hash
WHERE s.tenant_id = ? AND NOT EXISTS (SELECT 1 FROM statements n WHERE n.tenant_id = s.tenant_id AND n.issuer_id = s.issuer_id AND n.seq > s.seq)
ORDER BY s.seq`, append(append([]any{}, args...), tenantID), func(sc func(...any) error) error {
		var name string
		st, err := scanStatement(func(dest ...any) error { return sc(append([]any{&name}, dest...)...) })
		if err != nil {
			return err
		}
		d := of(name)
		d.Latest = append(d.Latest, st)
		return nil
	})
}
