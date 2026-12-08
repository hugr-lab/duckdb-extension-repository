package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
)

// Spec 0038: a tenant's limits on what its administrators make it grow by: its channels (spec 0053
// phase 5a-2: the limits bytes, upstreams and publishers went; upstreams and publisher keys keep
// their ceilings).

// The limits' names, as the API, the configuration and the refusals name them.
const (
	LimitChannels = "channels"
)

// LimitNames are the limits, in the order answers list them.
var LimitNames = []string{LimitChannels}

// A limit's value: LimitDefault (none stored: the server's default applies; a stored NULL),
// LimitUnlimited (the ceiling), or 0 or more, the limit (0: no growth of that kind at all).
const (
	LimitDefault   int64 = -2
	LimitUnlimited int64 = -1
)

// MaxChannels is the most channels a tenant holds (spec 0038: a ceiling the configuration sets).
var MaxChannels = 1000

// LimitCeiling is a limit's ceiling in force.
func LimitCeiling(name string) int64 { return CurrentCeilings().Of(name) }

// Of is a limit's ceiling in c; LimitUnlimited for a name that is no limit's.
func (c Ceilings) Of(name string) int64 {
	if name == LimitChannels {
		return int64(c.Channels)
	}
	return LimitUnlimited
}

// Limits are the limits' values.
type Limits struct {
	Channels int64
}

// DefaultLimits are no values stored.
func DefaultLimits() Limits { return Limits{Channels: LimitDefault} }

// UnlimitedLimits are no limits at all (the configuration's defaults when it sets none).
func UnlimitedLimits() Limits { return Limits{Channels: LimitUnlimited} }

func (l *Limits) field(name string) *int64 {
	if name == LimitChannels {
		return &l.Channels
	}
	return nil
}

// Get is a limit's value by name; LimitDefault for a name that is no limit's.
func (l Limits) Get(name string) int64 {
	if f := l.field(name); f != nil {
		return *f
	}
	return LimitDefault
}

// Set sets a limit's value by name; a name that is no limit's changes nothing.
func (l *Limits) Set(name string, v int64) {
	if f := l.field(name); f != nil {
		*f = v
	}
}

// ValidLimit checks a value a tenant may store for a limit: LimitDefault, LimitUnlimited, or 0 up to
// the ceiling.
func ValidLimit(name string, v int64) error { return validLimit(name, v, CurrentCeilings()) }

func validLimit(name string, v int64, ceil Ceilings) error {
	if !slices.Contains(LimitNames, name) {
		return fmt.Errorf("%w: unknown limit %q", ErrInvalid, name)
	}
	if v == LimitDefault || v == LimitUnlimited {
		return nil
	}
	if c := ceil.Of(name); v < 0 || c >= 0 && v > c {
		return fmt.Errorf("%w: %s must be from 0 to %d, unlimited or default", ErrInvalid, name, c)
	}
	return nil
}

// ParseLimit reads a limit's value as the API, the configuration and the CLI write it: "unlimited",
// "default" or a number. 0 means none. It checks the shape only: the ceiling is the setter's check (a
// value sent again unchanged stays, even above a lowered ceiling; spec 0038's amendment).
func ParseLimit(name, s string) (int64, error) {
	if !slices.Contains(LimitNames, name) {
		return 0, fmt.Errorf("%w: unknown limit %q", ErrInvalid, name)
	}
	switch s = strings.TrimSpace(s); s {
	case "unlimited":
		return LimitUnlimited, nil
	case "default":
		return LimitDefault, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%w: %s must be a number, unlimited or default", ErrInvalid, name)
	}
	return n, nil
}

// ParseLimitUnder is ParseLimit with the value checked under ceil's ceilings (the configuration's
// own, as it is validated).
func ParseLimitUnder(name, s string, ceil Ceilings) (int64, error) {
	v, err := ParseLimit(name, s)
	if err != nil {
		return 0, err
	}
	return v, validLimit(name, v, ceil)
}

// Effective is the value in force of each limit: a tenant's own value, else the server's default
// (LimitDefaults); an unlimited count is its ceiling. A count above its ceiling (stored before the
// configuration lowered it) is capped at the ceiling, so growth past it is refused as the tenant
// limit at its ceiling.
func (s *Store) Effective(stored Limits) Limits {
	out := stored
	for _, n := range LimitNames {
		v := stored.Get(n)
		if v == LimitDefault {
			v = s.LimitDefaults.Get(n)
		}
		c := LimitCeiling(n)
		if v == LimitDefault || v == LimitUnlimited || c >= 0 && v > c {
			v = c
		}
		out.Set(n, v)
	}
	return out
}

// ErrTenantLimit is growth refused by a tenant limit (spec 0038); the error is a *LimitError.
var ErrTenantLimit = errors.New("store: a tenant limit")

// LimitError is a refusal by a tenant limit: which limit, and whether it is at its ceiling (no
// administrator can raise it further).
type LimitError struct {
	Limit     string
	AtCeiling bool
}

func (e *LimitError) Error() string {
	if e.AtCeiling {
		return fmt.Sprintf("the tenant holds the most %s kista allows", e.Limit)
	}
	return fmt.Sprintf("the tenant's %s limit is reached; a server administrator can raise it", e.Limit)
}

// Is makes a LimitError an ErrTenantLimit.
func (e *LimitError) Is(target error) bool { return target == ErrTenantLimit }

var limitRefusals = map[string]*atomic.Int64{LimitChannels: {}}

// LimitRefused is the refusal by a limit whose value in force is limit, counted
// (LimitRefusals).
func LimitRefused(name string, limit int64) error {
	limitRefusals[name].Add(1)
	return &LimitError{Limit: name, AtCeiling: limit == LimitCeiling(name)}
}

// LimitRefusals are this process's refusals by each limit since it started (the metric
// kista.tenant.limit.refusals).
func LimitRefusals() map[string]int64 {
	out := map[string]int64{}
	for n, c := range limitRefusals {
		out[n] = c.Load()
	}
	return out
}

func limitArg(v int64) any {
	if v == LimitDefault {
		return nil
	}
	return v
}

func scanLimit(n sql.NullInt64) int64 {
	if !n.Valid {
		return LimitDefault
	}
	return n.Int64
}

// SetTenantLimits stores a tenant's own values of the limits named in set, the others unchanged
// (spec 0038). The tenant's version is not bumped: limits change no snapshot. The caller holds the
// tenant's row with an update lock (GetTenantForUpdate), which orders the change with every insert
// the limits check.
func (t *Tx) SetTenantLimits(ctx context.Context, tn *Tenant, set map[string]int64) error {
	q, args := "", []any{}
	for _, n := range LimitNames {
		v, ok := set[n]
		if !ok {
			continue
		}
		if err := ValidLimit(n, v); err != nil {
			return err
		}
		if q != "" {
			q += ", "
		}
		q += "limit_" + n + " = ?"
		args = append(args, limitArg(v))
	}
	if q == "" {
		return nil
	}
	if err := t.cas(ctx, "UPDATE tenants SET "+q+" WHERE id = ? AND deleting_at IS NULL", append(args, tn.ID), func() {}); err != nil {
		return err
	}
	for n, v := range set {
		tn.Limits.Set(n, v)
	}
	return nil
}

// tenantLimit is the value in force of a tenant's limit, its row read with a shared lock (an update
// lock the transaction holds already serves): a change of the limits waits for the transaction, or
// the transaction for the change.
func (t *Tx) tenantLimit(ctx context.Context, tenantID, name string) (int64, error) {
	tn, err := t.getTenant(ctx, "id = ?", tenantID, false)
	if err != nil {
		return 0, err
	}
	return t.s.Effective(tn.Limits).Get(name), nil
}

// underLimit refuses the next of a tenant's things counted by a limit when it holds n already (spec
// 0038): the limit first, so a checked caller meets the limit's 429 even at the ceiling; a call
// marked WithoutLimits meets only the ceiling, which the caller checks.
func (t *Tx) underLimit(ctx context.Context, tenantID, name string, n int) error {
	if LimitsLifted(ctx) {
		return nil
	}
	lim, err := t.tenantLimit(ctx, tenantID, name)
	if err != nil {
		return err
	}
	if lim >= 0 && int64(n) >= lim {
		return LimitRefused(name, lim)
	}
	return nil
}

// TenantUsage is what each of a tenant's limits counts: its channels.
func (s *Store) TenantUsage(ctx context.Context, tenantID string) (Limits, error) {
	var u Limits
	err := s.db.QueryRowContext(ctx, s.d.rebind("SELECT COUNT(*) FROM channels WHERE tenant_id = ?"), tenantID).Scan(&u.Channels)
	return u, err
}

type liftedKey struct{}

// WithoutLimits marks what ctx's calls add as the bootstrap's (spec 0038): its channels are counted,
// but never refused by the tenant's channels limit (only the ceiling bounds them).
func WithoutLimits(ctx context.Context) context.Context {
	return context.WithValue(ctx, liftedKey{}, true)
}

// LimitsLifted reports whether ctx is marked WithoutLimits.
func LimitsLifted(ctx context.Context) bool { v, _ := ctx.Value(liftedKey{}).(bool); return v }
