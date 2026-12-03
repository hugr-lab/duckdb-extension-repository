package keys

import (
	"context"

	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
)

// OpenClientSigner is openClientSigner: no caller outside the package holds a client key's signer.
func (s *Service) OpenClientSigner(ctx context.Context, tenantID, keyID string) (signer.Signer, error) {
	return s.openClientSigner(ctx, tenantID, keyID)
}
