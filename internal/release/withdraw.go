package release

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033 phase B part 1: withdrawals.

// Withdrawal is what a withdrawal did (spec 0033 phase B): the entries it withdrew, and whether the
// version was withdrawn already.
type Withdrawal struct {
	Tenant, Source, Name, Version, Reason string
	PackageType                           string
	Builds                                []store.Build
	Already                               bool
}

// Withdraw withdraws a version of a name from the tenant's own source (named tenant:<its name>; spec
// 0053 phase 5a-3, a publisher's before), with a reason (spec 0033 phase B): a server administrator's
// (spec 0053: a source's take-back is server-wide). In one transaction the version is withdrawn for good from the source,
// whether it holds entries of it or not (none arrives again), its entries become withdrawn and every
// channel of the tenant holding a release of them gets its release version bumped; such a release
// is served nowhere from then on and never made active again. The tenant's administrators are told
// (catalogue.withdrawn). Withdrawing a version withdrawn already changes nothing.
func (s *Service) Withdraw(ctx context.Context, a authz.Actor, tenant, packageType, source, name, version, reason string) (Withdrawal, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return Withdrawal{}, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return Withdrawal{}, err
	}
	if packageType == "" {
		packageType = pkgtype.Default
	}
	if !pkgtype.Known(packageType) {
		return Withdrawal{}, fmt.Errorf("%w: package type %q", store.ErrInvalid, packageType)
	}
	if err := ValidExtVersion(version); err != nil { // the builds' grammar (spec 0008)
		return Withdrawal{}, err
	}
	if err := ValidName(name); err != nil {
		return Withdrawal{}, err
	}
	if !strings.HasPrefix(source, store.SourceTenantPrefix) {
		return Withdrawal{}, fmt.Errorf("%w: a withdrawal names the tenant's own source: tenant:<the tenant's name>", store.ErrInvalid)
	}
	src, err := s.Store.ResolveSource(ctx, t.ID, source)
	if errors.Is(err, store.ErrNoSource) {
		return Withdrawal{}, fmt.Errorf("%w: %q is not the tenant's own source", store.ErrNotFound, source)
	}
	if err != nil {
		return Withdrawal{}, err
	}
	out := Withdrawal{Tenant: t.Name, Source: source, Name: name, Version: version, Reason: reason, PackageType: packageType}
	// the tenant's upstream lock: every release into its signed channels takes it, so no placement
	// commits between the withdrawal's update and its read of the channels (the entry's row lock, which
	// a placement reads with, makes it so too); then its auth lock, which every build transaction of
	// the tenant's own source takes (buildLocks), so no build of the version lands unseen (the order of
	// the purging removals)
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.TenantUpstreamLock(t.ID), store.PublisherAuthLock(t.ID)}, func(tx *store.Tx) error {
		w, already, err := tx.Withdraw(ctx, t.ID, packageType, src, name, version, reason, a.String())
		if err != nil {
			return err
		}
		out.Builds, out.Already = w.Builds, already
		if already {
			return nil
		}
		ids := make([]string, len(w.Builds))
		for i, b := range w.Builds {
			ids[i] = b.ID
		}
		return tx.Event(ctx, t.ID, a.String(), "catalogue.withdrawn", "ext:"+name, typedEvent(map[string]any{"source": source,
			"name": name, "version": version, "reason": reason, "builds": ids, "channels": len(w.Channels)}, packageType))
	})
	return out, err
}
