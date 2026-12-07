package keys

import (
	"context"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// PurposeOpener opens a signer for a role (keysource.Registry); an Opener without it (the file
// resolver, in tests) opens every key alike.
type PurposeOpener interface {
	OpenPurpose(ctx context.Context, ref, purpose string) (signer.Signer, error)
}

// tenantAdmin checks a tenant administrator and reads the tenant.
func (s *Service) tenantAdmin(ctx context.Context, a authz.Actor, tenant string) (store.Tenant, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant}); err != nil {
		return store.Tenant{}, err
	}
	return s.Store.GetTenant(ctx, tenant)
}
