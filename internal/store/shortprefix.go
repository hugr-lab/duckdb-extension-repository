package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrShortPrefix is a refusal for the short-prefix mark on another tenant's row (spec 0051): a host's
// short prefixes stay with the first tenant a single-tenant server served, so no other tenant is
// marked, and no tenant is made with the name of one of the holder's channels. It is wrapped, naming
// that tenant.
var ErrShortPrefix = errors.New("store: the host's short prefixes are another tenant's")

// ShortPrefixLock orders the marks and the tenants made beside them: two servers of two tenants
// starting at once never both mark, and a tenant is not made with the name of a channel of the
// tenant being marked.
const ShortPrefixLock = "kista/short-prefix"

// MarkShortPrefix marks a single-tenant server's tenant's row at its start (spec 0051), once, under
// ShortPrefixLock: Tx.MarkShortPrefix's rules. It reports whether it wrote the mark.
func (s *Store) MarkShortPrefix(ctx context.Context, name string) (bool, error) {
	var marked bool
	err := s.InTx(ctx, ShortPrefixLock, func(tx *Tx) error {
		var err error
		marked, err = tx.MarkShortPrefix(ctx, name)
		return err
	})
	return marked, err
}

// MarkShortPrefix marks the tenant's row with the short-prefix mark (spec 0051), once, and reports
// whether it wrote it: a row of another name marked already is ErrShortPrefix, naming it, with
// nothing written; the tenant's row marked already, or no live row of its name, is no change. The
// mark is never cleared. The caller holds ShortPrefixLock.
func (t *Tx) MarkShortPrefix(ctx context.Context, name string) (bool, error) {
	var other string
	err := t.queryRow(ctx, "SELECT name FROM tenants WHERE short_prefix_at IS NOT NULL AND name <> ? ORDER BY name", name).Scan(&other)
	switch {
	case err == nil:
		return false, fmt.Errorf("%w: tenant %s holds them", ErrShortPrefix, other)
	case !errors.Is(err, sql.ErrNoRows):
		return false, err
	}
	res, err := t.exec(ctx, "UPDATE tenants SET short_prefix_at = ? WHERE name = ? AND short_prefix_at IS NULL AND deleting_at IS NULL",
		t.s.d.timeArg(t.Now()), name)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ShortPrefixChannel is the tenant holding the short-prefix mark when one of its channels has the
// name, "" otherwise (spec 0051): <public_url>/<name> is that tenant's channel for good, so no
// tenant is made with the name, on any server.
func (t *Tx) ShortPrefixChannel(ctx context.Context, name string) (string, error) {
	return shortPrefixChannel(ctx, t.queryRow, name)
}

// ShortPrefixChannel is Tx.ShortPrefixChannel outside a transaction: for a plan.
func (s *Store) ShortPrefixChannel(ctx context.Context, name string) (string, error) {
	return shortPrefixChannel(ctx, s.queryRow, name)
}

func shortPrefixChannel(ctx context.Context, queryRow func(context.Context, string, ...any) *sql.Row, name string) (string, error) {
	var holder string
	err := queryRow(ctx, "SELECT tn.name FROM channels c JOIN tenants tn ON tn.id = c.tenant_id WHERE tn.short_prefix_at IS NOT NULL AND c.name = ? "+
		"ORDER BY tn.name", name).Scan(&holder)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return holder, err
}

// TenantNamed reports whether a tenant row has the name, a deleted tenant's tombstone included (spec
// 0051: on a single-tenant server a first segment that is a tenant's name is the long form, so no
// channel is made with one).
func (t *Tx) TenantNamed(ctx context.Context, name string) (bool, error) {
	var n int
	err := t.queryRow(ctx, "SELECT COUNT(*) FROM tenants WHERE name = ?", name).Scan(&n)
	return n > 0, err
}
