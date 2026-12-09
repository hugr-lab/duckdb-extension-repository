package release

import (
	"context"
	"errors"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// ErrLicenseKeys is a build of the tenant's own source whose body has a malformed key block (spec
// 0021): refused, so a source of licence keys never brings a build whose keys kista cannot read.
var ErrLicenseKeys = errors.New("release: the file's licence key block is malformed (license_keys)")

func licenseKeys(f *extfile.File) []store.LicenseKey {
	out := make([]store.LicenseKey, 0, len(f.LicenseKeys.Keys))
	for _, k := range f.LicenseKeys.Keys {
		out = append(out, store.LicenseKey{Kid: k.Kid, PEM: k.PEM})
	}
	return out
}

// tenantKeys makes a build of the tenant's own source record its licence keys, for the tenant (spec
// 0021; spec 0053 phase 5a-3: the tenant is one trusted source, its keys' publications and its
// administrators' uploads alike): a malformed key block is refused.
func tenantKeys(f *extfile.File, tenantID string, it *item) error {
	if f.LicenseKeys.Err != nil {
		return ErrLicenseKeys
	}
	if len(f.LicenseKeys.Keys) > 0 {
		it.keys, it.keyKind, it.keySources = licenseKeys(f), store.KeySourceTenant, []string{tenantID}
	}
	return nil
}

// recordKeys records an item's licence keys on its build for each of its sources.
func recordKeys(ctx context.Context, tx *store.Tx, b store.Build, it item) error {
	for _, src := range it.keySources {
		if _, err := tx.RecordLicenseKeys(ctx, b.TenantID, b.ID, it.keyKind, src, it.keys); err != nil {
			return err
		}
	}
	return nil
}
