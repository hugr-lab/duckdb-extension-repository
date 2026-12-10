package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Spec 0036: a catalogue entry's metadata, a row of its own keyed as the entry (package type, source,
// name; spec 0053 phase 5a-4: the server's, no tenant's; phase 5b-5: every tenant reads every
// source's, and writes its own sources' until 5b-6). A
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

// EntryMeta reads the metadata of an entry inside the transaction, its row locked for the write that
// follows (PutEntryMeta checks the source is the writer's); ok is false when the entry has none.
func (t *Tx) EntryMeta(ctx context.Context, packageType, source, name string) (m EntryMeta, ok bool, err error) {
	m, err = scanEntryMeta(t.queryRow(ctx, t.lockedRowQuery("SELECT "+entryMetaCols+" FROM entry_meta",
		"package_type = ? AND source = ? AND name = ?", true), packageType, source, name).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return EntryMeta{}, false, nil
	}
	return m, err == nil, err
}

// EntryMeta reads the metadata of an entry, any source's (spec 0053 phase 5b-5); ok is false when the
// entry has none.
func (s *Store) EntryMeta(ctx context.Context, packageType, source, name string) (m EntryMeta, ok bool, err error) {
	m, err = scanEntryMeta(s.db.QueryRowContext(ctx, s.d.rebind("SELECT "+entryMetaCols+" FROM entry_meta "+
		"WHERE package_type = ? AND source = ? AND name = ?"), packageType, source, name).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return EntryMeta{}, false, nil
	}
	return m, err == nil, err
}

// EntryMetas are the metadata of the entries of a package type (spec 0053 phase 5b-5: every
// source's), of the sources and names given only (none, or more than MaxNamesIn: every one; its key
// seeks by source), by (source, name).
func (s *Store) EntryMetas(ctx context.Context, packageType string, sources, names []string) (map[[2]string]EntryMeta, error) {
	out := map[[2]string]EntryMeta{}
	of, args := namesIn("source", sources, []any{packageType})
	ofNames, args := namesIn("name", names, args)
	err := s.eachRow(ctx, "SELECT "+entryMetaCols+" FROM entry_meta WHERE package_type = ?"+of+ofNames, args,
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
// and marks the name for the indexes of the channels, of any tenant, that take the source (spec 0050;
// TouchInfoName); another tenant's source's entry
// is ErrInvalid (spec 0053 phase 5a-4: the metadata is the server's, keyed by source; phase 5b-5: a
// write stays on the tenant's sources until 5b-6, a read takes any). The caller holds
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
		// a write stays on the tenant's sources until 5b-6 (spec 0053 phase 5b-5): another's is refused
		if owner, _, err := t.SourceTenantOf(ctx, m.Source); err != nil {
			return err
		} else if owner != tenantID {
			return fmt.Errorf("%w: source %s is not the tenant's", ErrInvalid, m.Source)
		}
		if _, err := t.exec(ctx, "INSERT INTO entry_meta ("+entryMetaCols+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			m.PackageType, m.Source, m.Name, null(m.Summary), null(m.IconSHA256), w, h, n, m.SetBy, d.timeArg(m.SetAt),
			d.nullTimeArg(m.SignedAt), null(m.SignedBody), null(m.Docs), null(m.Homepage), null(m.Repository), null(m.License)); err != nil {
			return err
		}
	}
	// spec 0050: the name's part carries the metadata in every channel that selects the source (spec
	// 0053 phase 5b-5: of any tenant)
	return t.TouchInfoName(ctx, m.PackageType, m.Source, m.Name)
}

// EntryExists reports whether a source (any source, spec 0053 phase 5b-5) has a build of a name and
// type in the catalogue (held, available or withdrawn; phase 5b-1: a purged build's tombstone is
// none): what makes it an entry (spec 0036).
func (s *Store) EntryExists(ctx context.Context, packageType, source, name string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT COUNT(*) FROM builds WHERE package_type = ? AND source = ? AND name = ? AND purged_at IS NULL"),
		packageType, source, name).Scan(&n)
	return n > 0, err
}
