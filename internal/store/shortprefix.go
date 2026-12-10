package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrShortPrefix is a short-prefix mark on another tenant's row (spec 0051): a host's short prefixes
// stay with the first tenant a single-tenant server served, so a server of another tenant does not
// start single-tenant on the store. It is wrapped, naming that tenant.
var ErrShortPrefix = errors.New("store: another tenant holds the host's short prefixes")

// shortPrefixLock orders the marks: two servers of two tenants starting at once never both mark.
const shortPrefixLock = "kista/short-prefix"

// MarkShortPrefix marks a single-tenant server's tenant's row at its start (spec 0051), once: a
// row of another name marked already is ErrShortPrefix, naming it, with nothing written; the
// tenant's row marked already, or no live row of its name, is no change. The mark is never cleared.
func (s *Store) MarkShortPrefix(ctx context.Context, name string) error {
	return s.InTx(ctx, shortPrefixLock, func(tx *Tx) error {
		var other string
		err := tx.queryRow(ctx, "SELECT name FROM tenants WHERE short_prefix_at IS NOT NULL AND name <> ? ORDER BY name", name).Scan(&other)
		switch {
		case err == nil:
			return fmt.Errorf("%w: tenant %s", ErrShortPrefix, other)
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		_, err = tx.exec(ctx, "UPDATE tenants SET short_prefix_at = ? WHERE name = ? AND short_prefix_at IS NULL AND deleting_at IS NULL",
			s.d.timeArg(tx.Now()), name)
		return err
	})
}

// TenantNamed reports whether a tenant row has the name, a deleted tenant's tombstone included (spec
// 0051: on a single-tenant server a first segment that is a tenant's name is the long form, so no
// channel is made with one).
func (t *Tx) TenantNamed(ctx context.Context, name string) (bool, error) {
	var n int
	err := t.queryRow(ctx, "SELECT COUNT(*) FROM tenants WHERE name = ?", name).Scan(&n)
	return n > 0, err
}
