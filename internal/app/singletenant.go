package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/layout"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// A single-tenant server (spec 0051): one tenant, T (serve.default_tenant, or main), whose channels
// are also at <public_url>/<channel>. kista serve refuses a store that is not such a server's; kista
// admin always runs, as the tool that fixes one.

// SingleTenantRefusal is why kista serve does not start single-tenant on the store's tenants (spec
// 0051), naming the rows and the settings; "" when it may. T is the server's tenant. Another default
// tenant is offered only where it would start: the one live tenant, a name a tenant may have, and
// only when no other row holds the host's short prefixes.
func SingleTenantRefusal(ts []store.Tenant, def string) string {
	var live []string // another tenant, active or suspended
	holder := ""      // the row with the short-prefix mark, the tenant's own included
	tPhase := ""      // T's phase, "" when there is no row
	for _, t := range ts {
		if !t.ShortPrefixAt.IsZero() && holder == "" {
			holder = t.Name
		}
		if t.Name == def {
			tPhase = t.Phase()
			continue
		}
		if ph := t.Phase(); ph == store.TenantActive || ph == store.TenantSuspended {
			live = append(live, t.Name)
		}
	}
	tLive := tPhase == store.TenantActive || tPhase == store.TenantSuspended
	other := ""
	if len(live) == 1 && !tLive && (holder == "" || holder == live[0]) && store.ValidNewName(live[0]) == nil {
		other = live[0]
	}
	var why []string
	if len(live) > 0 {
		s := fmt.Sprintf("tenant %s is active or suspended, and this server is single-tenant (its tenant is %s: serve.default_tenant, "+
			"or main when it names none): set serve.multi_tenant: true for a server of several tenants", strings.Join(live, ", "), def)
		if other != "" {
			s += fmt.Sprintf(", or serve.default_tenant: %s, its one tenant", other)
		}
		why = append(why, s)
	}
	if tPhase == store.TenantDeleting || tPhase == store.TenantDeleted {
		s := fmt.Sprintf("tenant %s, this single-tenant server's tenant, is %s, and a deleted tenant's name is never made again: "+
			"set serve.multi_tenant: true", def, tPhase)
		if other != "" {
			s += fmt.Sprintf(", or serve.default_tenant: %s", other)
		}
		why = append(why, s)
	}
	if holder != "" && holder != def {
		s := fmt.Sprintf("tenant %s holds this host's short prefixes (a single-tenant server served it here first, and a short "+
			"address names its channels for good): set serve.multi_tenant: true", holder)
		if holder == other {
			s += fmt.Sprintf(", or serve.default_tenant: %s", holder)
		}
		why = append(why, s)
	}
	return strings.Join(why, "; ")
}

// FreshTenant makes a single-tenant server's tenant on a fresh store (spec 0051): when the store
// holds no tenant row at all and the bootstrap section is not the tenant's, kista admin migrate and
// the start of kista serve make it, with tenant create's defaults, as the bootstrap's actor (the
// event tenant.create), marked (tenants.Service marks a single-tenant server's tenant where it makes
// it). It reports whether it made it; another replica's make is no error. A multi-tenant server
// makes none.
func FreshTenant(ctx context.Context, cfg config.Config, st *store.Store) (bool, error) {
	def := cfg.DefaultTenant()
	if def == "" || cfg.Bootstrap.Tenant.Name == def {
		return false, nil
	}
	ts, err := st.ListTenants(ctx)
	if err != nil || len(ts) > 0 {
		return false, err
	}
	svc := &tenants.Service{Store: st, Authz: authz.ServerAdmin{}, DefaultTenant: def}
	_, err = svc.CreateTenant(ctx, authz.Bootstrap, def, "")
	if errors.Is(err, store.ErrExists) {
		return false, nil
	}
	return err == nil, err
}

// startSingleTenant is kista serve's start on a single-tenant server before its bootstrap: the
// refusals, and the tenant made on a fresh store. A make that fails refuses the start (the
// orchestrator starts it again); a store that is not fresh and has no row of the tenant (deleted
// tenants' rows alone) refuses it too, unless the bootstrap section is the tenant's and makes it.
func startSingleTenant(ctx context.Context, cfg config.Config, st *store.Store, log *slog.Logger) error {
	def := cfg.DefaultTenant()
	ts, err := st.ListTenants(ctx)
	if err != nil {
		return err
	}
	if why := SingleTenantRefusal(ts, def); why != "" {
		return fmt.Errorf("serve: %s", why)
	}
	made, err := FreshTenant(ctx, cfg, st)
	if err != nil {
		return fmt.Errorf("serve: making the single-tenant server's tenant %s on a fresh store: %w", def, err)
	}
	if made {
		log.Info("serve: a fresh store: made the single-tenant server's tenant", "tenant", def)
		return nil
	}
	if len(ts) > 0 && !slices.ContainsFunc(ts, func(t store.Tenant) bool { return t.Name == def }) && cfg.Bootstrap.Tenant.Name != def {
		names := make([]string, len(ts))
		for i, t := range ts {
			names[i] = t.Name
		}
		return fmt.Errorf("serve: the store holds deleting or deleted tenants (%s) and no tenant %s, this single-tenant server's tenant: it is made "+
			"on a fresh store only; make it with kista admin tenant create %s", strings.Join(names, ", "), def, def)
	}
	return nil
}

// singleTenantLayout is a single-tenant server's layout after its bootstrap (spec 0051): its
// tenant's row marked (refused when another row was marked meanwhile), the tenants' names read for
// the short form, and each of the tenant's channels named as a tenant logged (reachable by its long
// address alone). A tenant still missing is logged with the command that makes it.
func singleTenantLayout(ctx context.Context, cfg config.Config, st *store.Store, log *slog.Logger) (layout.Server, error) {
	def := cfg.DefaultTenant()
	lay := layout.New(cfg.Serve.PublicURL)
	if def == "" {
		return lay, nil
	}
	marked, err := st.MarkShortPrefix(ctx, def)
	switch {
	case errors.Is(err, store.ErrShortPrefix):
		return lay, fmt.Errorf("serve: %w: set serve.multi_tenant: true", err)
	case err != nil:
		return lay, err
	case marked:
		log.Info("serve: marked the single-tenant server's tenant as the holder of this host's short prefixes, for good", "tenant", def)
	}
	ts, err := st.ListTenants(ctx)
	if err != nil {
		return lay, err
	}
	names := make([]string, 0, len(ts))
	found := false
	for _, t := range ts {
		names = append(names, t.Name)
		found = found || t.Name == def
	}
	if !found {
		log.Warn("serve: the single-tenant server's tenant does not exist: its channels answer 404 until kista admin tenant create "+def,
			"tenant", def)
		return lay.SingleTenant(def, names), nil
	}
	chs, err := st.ListChannels(ctx, def)
	if err != nil {
		return lay, err
	}
	for _, c := range chs {
		for _, n := range names {
			if c.Name == n {
				log.Warn("serve: a channel is named as a tenant: its short address is that tenant's long one, so it is reachable by its long "+
					"address alone", "tenant", def, "channel", c.Name)
			}
		}
	}
	return lay.SingleTenant(def, names), nil
}

// Layout is the server's layout as the configuration and the store give it, for kista admin (spec
// 0051): a single-tenant server's with the tenants' names the store holds. kista serve reads its own
// at its start (singleTenantLayout).
func Layout(ctx context.Context, cfg config.Config, st *store.Store) (layout.Server, error) {
	lay, def := layout.New(cfg.Serve.PublicURL), cfg.DefaultTenant()
	if def == "" {
		return lay, nil
	}
	ts, err := st.ListTenants(ctx)
	if err != nil {
		return lay, err
	}
	names := make([]string, len(ts))
	for i, t := range ts {
		names[i] = t.Name
	}
	return lay.SingleTenant(def, names), nil
}
