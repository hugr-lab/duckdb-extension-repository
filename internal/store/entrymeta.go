package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Spec 0036: a catalogue entry's metadata, a row of its own keyed as the entry (package type, source,
// name; spec 0053 phase 5a-4: the server's, no tenant's, read by a tenant for its sources). A
// publication never touches it, and it is kept when every build of the entry goes, and when its
// source's tenant is deleted.

// EntryMeta is an entry's metadata.
type EntryMeta struct {
	PackageType, Source, Name string
	Summary                   string // "" for none
	// Docs, Homepage and Repository are absolute https URLs, License plain text (spec 0050); "" for
	// none
	Docs, Homepage, Repository, License string
	// IconSHA256 is the icon's hash, the object icons/<sha256> of the storage domain; "" for none
	IconSHA256            string
	IconWidth, IconHeight int
	IconBytes             int64
	SetBy                 string
	SetAt                 time.Time
	// SignedAt and SignedBody are the mark a signed write must not be older than: the last accepted
	// signed write's signed-at and body hash, or after a token's write that changed something the
	// later of the server's clock and the mark, with SignedBody "" (zero for a row never signed)
	SignedAt   time.Time
	SignedBody string
}

const entryMetaCols = "package_type, source, name, summary, icon_sha256, icon_width, icon_height, icon_bytes, set_by, set_at, " +
	"signed_at, signed_body, docs, homepage, repository, license"

func scanEntryMeta(sc func(...any) error) (EntryMeta, error) {
	var m EntryMeta
	var summary, icon, signedBody, docs, homepage, repository, license sql.NullString
	var w, h, n sql.NullInt64
	err := sc(&m.PackageType, &m.Source, &m.Name, &summary, &icon, &w, &h, &n, &m.SetBy, scanTime{&m.SetAt},
		scanTime{&m.SignedAt}, &signedBody, &docs, &homepage, &repository, &license)
	m.Summary, m.IconSHA256, m.SignedBody = summary.String, icon.String, signedBody.String
	m.Docs, m.Homepage, m.Repository, m.License = docs.String, homepage.String, repository.String, license.String
	m.IconWidth, m.IconHeight, m.IconBytes = int(w.Int64), int(h.Int64), n.Int64
	return m, err
}

// EntryMeta reads the metadata of an entry of one of a tenant's sources inside the transaction, its
// row locked for the write that follows; ok is false when the entry has none.
func (t *Tx) EntryMeta(ctx context.Context, tenantID, packageType, source, name string) (m EntryMeta, ok bool, err error) {
	m, err = scanEntryMeta(t.queryRow(ctx, t.lockedRowQuery("SELECT "+entryMetaCols+" FROM entry_meta",
		"source IN "+t.s.d.ofTenant()+" AND package_type = ? AND source = ? AND name = ?", true), tenantID, packageType, source, name).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return EntryMeta{}, false, nil
	}
	return m, err == nil, err
}

// EntryMeta reads the metadata of an entry of one of a tenant's sources; ok is false when the entry
// has none.
func (s *Store) EntryMeta(ctx context.Context, tenantID, packageType, source, name string) (m EntryMeta, ok bool, err error) {
	m, err = scanEntryMeta(s.db.QueryRowContext(ctx, s.d.rebind("SELECT "+entryMetaCols+" FROM entry_meta "+
		"WHERE source IN "+s.d.ofTenant()+" AND package_type = ? AND source = ? AND name = ?"), tenantID, packageType, source, name).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return EntryMeta{}, false, nil
	}
	return m, err == nil, err
}

// EntryMetas are the metadata of a tenant's sources' entries of a package type, by (source, name).
func (s *Store) EntryMetas(ctx context.Context, tenantID, packageType string) (map[[2]string]EntryMeta, error) {
	out := map[[2]string]EntryMeta{}
	err := s.eachRow(ctx, "SELECT "+entryMetaCols+" FROM entry_meta WHERE source IN "+s.d.ofTenant()+" AND package_type = ?", []any{tenantID, packageType},
		func(sc func(...any) error) error {
			m, err := scanEntryMeta(sc)
			if err != nil {
				return err
			}
			out[[2]string{m.Source, m.Name}] = m
			return nil
		})
	return out, err
}

// PutEntryMeta writes the metadata of an entry of one of a tenant's sources, replacing what it had,
// and marks the name for the tenant's channels' indexes (spec 0050); another tenant's source's entry
// is ErrInvalid (spec 0053 phase 5a-4: the metadata is the server's, keyed by source). The caller holds
// the tenant's auth lock (PublisherAuthLock), which orders an entry's writes, and the icon's lock with
// its claim committed (CommitIcon) when the icon is new.
func (t *Tx) PutEntryMeta(ctx context.Context, tenantID string, m EntryMeta) error {
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	var w, h, n any
	if m.IconSHA256 != "" {
		w, h, n = m.IconWidth, m.IconHeight, m.IconBytes
	}
	d := t.s.d
	res, err := t.exec(ctx, "UPDATE entry_meta SET summary = ?, icon_sha256 = ?, icon_width = ?, icon_height = ?, icon_bytes = ?, set_by = ?, "+
		"set_at = ?, signed_at = ?, signed_body = ?, docs = ?, homepage = ?, repository = ?, license = ? "+
		"WHERE source IN "+d.ofTenant()+" AND package_type = ? AND source = ? AND name = ?",
		null(m.Summary), null(m.IconSHA256), w, h, n, m.SetBy, d.timeArg(m.SetAt), d.nullTimeArg(m.SignedAt), null(m.SignedBody),
		null(m.Docs), null(m.Homepage), null(m.Repository), null(m.License), tenantID, m.PackageType, m.Source, m.Name)
	if err != nil {
		return err
	}
	if k, err := res.RowsAffected(); err != nil {
		return err
	} else if k == 0 {
		if ok, err := t.OfTenant(ctx, tenantID, m.Source); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%w: source %s is not the tenant's", ErrInvalid, m.Source)
		}
		if _, err := t.exec(ctx, "INSERT INTO entry_meta ("+entryMetaCols+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			m.PackageType, m.Source, m.Name, null(m.Summary), null(m.IconSHA256), w, h, n, m.SetBy, d.timeArg(m.SetAt),
			d.nullTimeArg(m.SignedAt), null(m.SignedBody), null(m.Docs), null(m.Homepage), null(m.Repository), null(m.License)); err != nil {
			return err
		}
	}
	// spec 0050: the name's part carries the metadata in every channel that selects the source
	return t.TouchInfoName(ctx, tenantID, m.PackageType, m.Name)
}

// EntryExists reports whether one of a tenant's sources has a build of a name and type in the
// catalogue (held, available or withdrawn; spec 0053 phase 5b-1: a purged build's tombstone is
// none): what makes it an entry (spec 0036).
func (s *Store) EntryExists(ctx context.Context, tenantID, packageType, source, name string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT COUNT(*) FROM builds WHERE source IN "+s.d.ofTenant()+" AND package_type = ? AND source = ? AND name = ? AND purged_at IS NULL"),
		tenantID, packageType, source, name).Scan(&n)
	return n > 0, err
}
