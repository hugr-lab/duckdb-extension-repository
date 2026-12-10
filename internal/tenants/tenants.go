// Package tenants manages tenants, channels and DuckDB versions (spec 0003).
package tenants

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Service manages tenants, channels and DuckDB versions.
type Service struct {
	Store *store.Store
	Authz authz.Authorizer
	// DefaultTenant is a single-tenant server's tenant (spec 0051: serve.default_tenant, or main), ""
	// on a multi-tenant server: it is the one tenant made and is not deleted, and no channel is made
	// with a tenant's name. The refusal lives in each process's configuration.
	DefaultTenant string
}

// singleTenant is the refusal of a tenant other than a single-tenant server's (spec 0051).
func (s *Service) singleTenant() *Refusal {
	return &Refusal{fmt.Sprintf("this server is single-tenant: its one tenant is %s (serve.default_tenant); a server of several tenants "+
		"says serve.multi_tenant: true", s.DefaultTenant)}
}

// tenantNamed refuses, on a single-tenant server, a channel named as a tenant row, a deleted
// tenant's too (spec 0051): its short address would be that tenant's long one.
func (s *Service) tenantNamed(ctx context.Context, tx *store.Tx, channel string) error {
	if s.DefaultTenant == "" {
		return nil
	}
	if held, err := tx.TenantNamed(ctx, channel); err != nil || !held {
		return err
	}
	return &Refusal{fmt.Sprintf("channel %s: the name is a tenant's: on a single-tenant server https://<host>/%s/… is that tenant's address", channel, channel)}
}

// CreateTenant creates a tenant (server-wide action).
func (s *Service) CreateTenant(ctx context.Context, a authz.Actor, name, displayName string) (store.Tenant, error) {
	return s.CreateTenantWithLimits(ctx, a, name, displayName, nil)
}

// CreateTenantWithLimits is CreateTenant setting the tenant's own values of the limits named in
// limits in the creating transaction (spec 0038: recorded as tenant.limits beside tenant.create).
func (s *Service) CreateTenantWithLimits(ctx context.Context, a authz.Actor, name, displayName string,
	limits map[string]int64) (store.Tenant, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return store.Tenant{}, err
	}
	if s.DefaultTenant != "" && name != s.DefaultTenant { // spec 0051: one tenant
		return store.Tenant{}, s.singleTenant()
	}
	t := store.Tenant{Name: name, DisplayName: displayName}
	// spec 0051: under the short-prefix lock, a tenant is made apart from a mark; a single-tenant
	// server's tenant is marked where it is made
	err := s.Store.InTx(ctx, store.ShortPrefixLock, func(tx *store.Tx) error {
		if err := tx.CreateTenant(ctx, &t); err != nil {
			return err
		}
		if s.DefaultTenant != "" {
			if _, err := tx.MarkShortPrefix(ctx, t.Name); err != nil {
				return err
			}
		}
		fields := map[string]any{"name": t.Name, "display_name": t.DisplayName}
		if err := tx.Event(ctx, "", a.String(), "tenant.create", "tenant:"+t.Name, fields); err != nil {
			return err
		}
		return s.setLimits(ctx, tx, a, &t, limits, "") // beside tenant.create, in the server's events
	})
	if errors.Is(err, store.ErrShortPrefix) {
		return t, &Refusal{strings.TrimPrefix(err.Error(), "store: ")}
	}
	if errors.Is(err, store.ErrExists) {
		// spec 0019: a tombstone keeps its name for good
		if old, gerr := s.Store.GetTenantAny(ctx, name); gerr == nil && !old.DeletingAt.IsZero() {
			return t, &Refusal{"the name belonged to a deleted tenant and is never reused"}
		}
	}
	return t, err
}

// ListTenants lists tenants in the given phases, every one but deleted when none is given
// (server-wide action).
func (s *Service) ListTenants(ctx context.Context, a authz.Actor, phases ...string) ([]store.Tenant, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return nil, err
	}
	for _, p := range phases {
		if !ValidPhase(p) {
			return nil, fmt.Errorf("%w: tenant state %q (active, suspended, deleting or deleted)", store.ErrInvalid, p)
		}
	}
	ts, err := s.Store.ListTenants(ctx)
	return Phases(ts, phases...), err
}

// GetTenant reads a tenant (its administrators may read it).
func (s *Service) GetTenant(ctx context.Context, a authz.Actor, name string) (store.Tenant, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: name}); err != nil {
		return store.Tenant{}, err
	}
	return s.Store.GetTenant(ctx, name)
}

// SetTenantState suspends or resumes a tenant (server-wide action). A non-zero expected version must
// be the tenant's (store.ErrConflict otherwise).
func (s *Service) SetTenantState(ctx context.Context, a authz.Actor, name, state string, expected int64) (store.Tenant, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return store.Tenant{}, err
	}
	if state != store.TenantActive && state != store.TenantSuspended {
		return store.Tenant{}, fmt.Errorf("%w: tenant state %q", store.ErrInvalid, state)
	}
	var t store.Tenant
	err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		if t, err = tx.GetTenantForUpdate(ctx, name); err != nil {
			return err // a deleting tenant is refused: never resumed (spec 0019)
		}
		if expected != 0 && t.Version != expected {
			return store.ErrConflict
		}
		if t.State == state {
			return nil // suspending a suspended tenant keeps when it was suspended
		}
		if err := tx.SetTenantState(ctx, &t, state); err != nil {
			return err
		}
		kind := audit.Kind("tenant.resume")
		if state == store.TenantSuspended {
			kind = "tenant.suspend"
		}
		return tx.Event(ctx, t.ID, a.String(), kind, "tenant:"+t.Name, nil)
	})
	return t, err
}

// AddVersion registers a DuckDB version (server-wide action). kind is release or dev; capis are
// the maximum C API version it accepts for each major (spec 0006: v1.5.6 and v2.0.0 on the pin).
// The mirrors whose matrix is the server's DuckDB versions are due at once (spec 0053 phase 4b).
func (s *Service) AddVersion(ctx context.Context, a authz.Actor, name, kind string, capis []string) (store.DuckDBVersion, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return store.DuckDBVersion{}, err
	}
	if kind != "release" && kind != "dev" {
		return store.DuckDBVersion{}, fmt.Errorf("%w: version kind %q (release or dev)", store.ErrInvalid, kind)
	}
	parsed, err := parseCAPIs(capis)
	if err != nil {
		return store.DuckDBVersion{}, err
	}
	v := store.DuckDBVersion{Name: name, Kind: kind, CAPIs: parsed}
	err = s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		if err := tx.AddDuckDBVersion(ctx, &v); err != nil {
			return err
		}
		for _, c := range parsed {
			if err := tx.AddCAPI(ctx, v.ID, c); err != nil {
				return err
			}
		}
		// spec 0053 phase 4b: the version joins the matrix of every upstream without a list of its own;
		// refused when one would pass the matrix cap (phase 5b-6, P23: per upstream; a server
		// administrator narrows its list first); those mirrors fetch it now
		over, err := tx.MatrixOver(ctx, kind == "dev")
		if err != nil {
			return err
		}
		if len(over) > 0 {
			return fmt.Errorf("%w: the version would take past the matrix cap (limits.ceilings.upstream_cells %d): %s; "+
				"give those upstreams their own DuckDB versions first", store.ErrInvalid, store.MaxUpstreamCells, strings.Join(over, ", "))
		}
		if err := tx.MakeMatrixDue(ctx, kind == "dev"); err != nil {
			return err
		}
		return tx.Event(ctx, "", a.String(), "version.add", "version:"+v.Name, map[string]any{"version": v.Name, "kind": kind, "c_apis": capis})
	})
	return v, err
}

// typedFields adds an event's package_type when it is not the default (spec 0034).
func typedFields(f map[string]any, packageType string) map[string]any {
	if packageType != pkgtype.Default {
		f["package_type"] = packageType
	}
	return f
}

func parseCAPIs(capis []string) ([]store.CAPI, error) {
	var out []store.CAPI
	seen := map[int]bool{}
	for _, s := range capis {
		c, err := store.ParseCAPI(s)
		if err != nil {
			return nil, err
		}
		if seen[c.Major] {
			return nil, fmt.Errorf("%w: C API major %d given twice", store.ErrInvalid, c.Major)
		}
		seen[c.Major] = true
		out = append(out, c)
	}
	return out, nil
}

// AddVersionCAPI records the maximum C API of one more major for a DuckDB version (server-wide
// action). Existing majors are facts about the engine and never change.
func (s *Service) AddVersionCAPI(ctx context.Context, a authz.Actor, name, capi string) (store.DuckDBVersion, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return store.DuckDBVersion{}, err
	}
	c, err := store.ParseCAPI(capi)
	if err != nil {
		return store.DuckDBVersion{}, err
	}
	var v store.DuckDBVersion
	err = s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		if v, err = tx.GetDuckDBVersion(ctx, name); err != nil {
			return err
		}
		// a version added before migration 0003 has only the legacy single value: keep it as a row,
		// or adding a second major would make its readers drop it
		rows, err := tx.VersionCAPIs(ctx, v.ID)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			if legacy, err := store.ParseCAPI(strings.TrimSpace(v.CAPIVersion)); err == nil && legacy.Major != c.Major {
				if err := tx.AddCAPI(ctx, v.ID, legacy); err != nil {
					return err
				}
			}
		}
		if err := tx.AddCAPI(ctx, v.ID, c); err != nil {
			return err
		}
		if v.CAPIs, err = tx.VersionCAPIs(ctx, v.ID); err != nil {
			return err
		}
		if err := tx.Event(ctx, "", a.String(), "version.c_apis", "version:"+v.Name, map[string]any{"version": v.Name, "c_api": capi}); err != nil {
			return err
		}
		return tx.BumpChannelsServing(ctx, v.ID)
	})
	return v, err
}

// ListVersions lists DuckDB versions (public: /api/v1/duckdb-versions).
func (s *Service) ListVersions(ctx context.Context) ([]store.DuckDBVersion, error) {
	return s.Store.ListDuckDBVersions(ctx)
}

// CreateChannel creates a channel; its kind never changes afterwards.
func (s *Service) CreateChannel(ctx context.Context, a authz.Actor, tenant, name, kind, packageType string) (store.Channel, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return store.Channel{}, err
	}
	if kind != store.ChannelSigned && kind != store.ChannelPassthrough {
		return store.Channel{}, fmt.Errorf("%w: channel kind %q (signed or passthrough)", store.ErrInvalid, kind)
	}
	// spec 0034: a channel serves one package type, set here and never changed (default
	// duckdb_extension; a passthrough channel's is that)
	packageType, err := pkgtype.Parse(packageType)
	if err != nil {
		return store.Channel{}, fmt.Errorf("%w: %v", store.ErrInvalid, err)
	}
	c := store.Channel{Name: name, Kind: kind, PackageType: packageType}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return c, err
	}
	// spec 0038: an update lock on the tenant's row orders its channel creates against its channels
	// limit (and a change of its limits); spec 0051: the short-prefix lock, first, orders a channel
	// against a tenant of its name being made (Tx.CreateTenant's rule on the holder's channels)
	err = s.Store.InTenantTxForUpdate(ctx, t.ID, []string{store.ShortPrefixLock}, func(tx *store.Tx) error {
		if err := s.tenantNamed(ctx, tx, name); err != nil {
			return err
		}
		c.TenantID = t.ID
		if err := tx.CreateChannel(ctx, &c); err != nil {
			return err
		}
		f := map[string]any{"name": c.Name, "kind": c.Kind}
		if c.PackageType != pkgtype.Default {
			f["package_type"] = c.PackageType
		}
		return tx.Event(ctx, t.ID, a.String(), "channel.create", "channel:"+c.Name, f)
	})
	return c, err
}

// CreatePassthrough creates a passthrough channel that follows an upstream (spec 0053 phase 4b: an
// upstream fills the catalogue; phase 4d: it has no home channel; phase 5b-6: any of the server's).
// Its one follow is checked here, at its creation, under the upstream's lock its changes take: a
// duckdb-core upstream, an eager mirror or a bundle-mode one, public; the new channel has no delay.
// Its DuckDB versions are added after, as any channel's. A tenant administrator's.
func (s *Service) CreatePassthrough(ctx context.Context, a authz.Actor, tenant, name, upstream string) (store.Channel, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return store.Channel{}, err
	}
	c := store.Channel{Name: name, Kind: store.ChannelPassthrough, PackageType: pkgtype.DuckDBExtension}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return c, err
	}
	var id string
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		u, err := tx.GetUpstream(ctx, upstream)
		id = u.ID
		return err
	}); errors.Is(err, store.ErrNotFound) {
		return c, fmt.Errorf("%w: upstream %s is none of the server's", store.ErrInvalid, upstream)
	} else if err != nil {
		return c, err
	}
	// spec 0051: the short-prefix lock first, as CreateChannel takes it
	err = s.Store.InTenantTxForUpdate(ctx, t.ID, []string{store.ShortPrefixLock, store.Shared(store.UpstreamLock(id))}, func(tx *store.Tx) error {
		u, err := tx.GetUpstreamByID(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: upstream %s is none of the server's", store.ErrInvalid, upstream)
		}
		if err != nil {
			return err
		}
		if err := store.PassthroughUpstream(u); err != nil {
			return err
		}
		if err := s.tenantNamed(ctx, tx, name); err != nil {
			return err
		}
		c.TenantID = t.ID
		if err := tx.CreateChannel(ctx, &c); err != nil {
			return err
		}
		if err := tx.Event(ctx, t.ID, a.String(), "channel.create", "channel:"+c.Name, map[string]any{"name": c.Name, "kind": c.Kind}); err != nil {
			return err
		}
		src := store.UpstreamSource(u.ID)
		if _, _, err := tx.SetFollow(ctx, c.ID, src, store.RuleAuto, a.String()); err != nil {
			return err
		}
		return tx.Event(ctx, t.ID, a.String(), "follow.set", "channel:"+c.Name,
			map[string]any{"source": store.SourceUpstreamPrefix + u.Name, "mode": store.RuleAuto})
	})
	return c, err
}

// ListChannels lists a tenant's channels.
func (s *Service) ListChannels(ctx context.Context, a authz.Actor, tenant string) ([]store.Channel, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return nil, err
	}
	if _, err := s.Store.GetTenant(ctx, tenant); err != nil {
		return nil, err
	}
	chs, err := s.Store.ListChannels(ctx, tenant)
	return store.KnownChannels(chs), err // spec 0034: a type this binary does not know is read as nothing
}

// ChannelVersions lists the DuckDB versions a channel serves.
func (s *Service) ChannelVersions(ctx context.Context, a authz.Actor, tenant, channel string) ([]string, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant, Channel: channel}); err != nil {
		return nil, err
	}
	ch, err := s.Store.GetChannel(ctx, tenant, channel)
	if err != nil {
		return nil, err
	}
	return s.Store.ChannelVersions(ctx, ch.ID)
}

// SetChannelVersions adds and removes the DuckDB versions a channel serves, under the channel lock,
// and bumps the channel's version.
func (s *Service) SetChannelVersions(ctx context.Context, a authz.Actor, tenant, channel string, add, remove []string) ([]string, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant, Channel: channel}); err != nil {
		return nil, err
	}
	ch, err := s.Store.GetChannel(ctx, tenant, channel)
	if err != nil {
		return nil, err
	}
	err = s.Store.InTx(ctx, "kista/channel/"+ch.ID, func(tx *store.Tx) error {
		c, err := tx.GetChannel(ctx, tenant, channel)
		if err != nil {
			return err
		}
		for _, name := range add {
			v, err := tx.GetDuckDBVersion(ctx, name)
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("%w: DuckDB version %q is not registered", store.ErrInvalid, name)
			}
			if err != nil {
				return err
			}
			if err := tx.AddChannelVersion(ctx, c.ID, v.ID); err != nil {
				return err
			}
		}
		for _, name := range remove {
			v, err := tx.GetDuckDBVersion(ctx, name)
			if err != nil {
				return err
			}
			if err := tx.RemoveChannelVersion(ctx, c.ID, v.ID); err != nil {
				return err
			}
		}
		if err := tx.Event(ctx, c.TenantID, a.String(), "channel.versions", "channel:"+c.Name,
			map[string]any{"added": add, "removed": remove}); err != nil {
			return err
		}
		return tx.BumpChannel(ctx, &c)
	})
	if err != nil {
		return nil, err
	}
	return s.Store.ChannelVersions(ctx, ch.ID)
}
