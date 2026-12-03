package keys

import (
	"bytes"
	"context"
	"crypto/x509"
	"fmt"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Client keys (spec 0049): a tenant's keys for signing the private_key_jwt assertion its
// credentials send to a token endpoint. They live in the same key sources as channel and
// attestation keys, opened for their own purpose (a key source with metadata requires the marker
// client-assertion), with registry rows of their own: one key holds one role. A server
// administrator registers one, as for every key; a tenant's administrator retires it. A key is live
// or retired: there is no trusted and active, a credential names the key it signs with.

func (s *Service) openClient(ctx context.Context, ref string) (signer.Signer, error) {
	if po, ok := s.Signers.(PurposeOpener); ok {
		return po.OpenPurpose(ctx, ref, keysource.PurposeClientAssertion)
	}
	return s.Signers.Open(ctx, ref)
}

func clientSubject(k store.ClientKey) string { return "client-key:" + k.ID }

// AddClient registers a tenant's client key (server-wide, like a channel key's signer reference):
// opened for its purpose, checked and probed as an attestation key is, its public key stored. The
// tenant's live client keys are a set under the signing-keys ceiling.
func (s *Service) AddClient(ctx context.Context, a authz.Actor, tenant, ref string) (store.ClientKey, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return store.ClientKey{}, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return store.ClientKey{}, err
	}
	sg, err := s.openClient(ctx, ref)
	if err != nil {
		return store.ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	pub := sg.Public()
	if err := extfile.CheckKey(pub); err != nil {
		return store.ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	if err := Probe(ctx, sg); err != nil {
		return store.ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return store.ClientKey{}, fmt.Errorf("%w: %w", ErrSigner, err)
	}
	k := store.ClientKey{TenantID: t.ID, Fingerprint: extfile.Fingerprint(pub), SignerRef: ref, PublicKey: der}
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.TenantUpstreamLock(t.ID)}, func(tx *store.Tx) error {
		existing, err := tx.ClientKeys(ctx, t.ID)
		if err != nil {
			return err
		}
		live := 1
		for _, e := range existing {
			if !e.Retired() {
				live++
			}
		}
		if live > store.MaxSigningKeys {
			return fmt.Errorf("%w: a tenant holds at most %d live client keys", ErrState, store.MaxSigningKeys)
		}
		if err := tx.InsertClientKey(ctx, &k, a.String()); err != nil {
			return err
		}
		scheme, _, _ := strings.Cut(k.SignerRef, ":") // the source's scheme, never the reference
		data := map[string]any{"key": k.ID, "fingerprint": k.Fingerprint, "scheme": scheme}
		if p := Protection(s.Signers, k.SignerRef); p != "" {
			data["protection"] = p
		}
		return tx.Event(ctx, t.ID, a.String(), "client_key.add", clientSubject(k), data)
	})
	return k, err
}

// RetireClient retires a tenant's live client key, named by id or fingerprint (a non-zero expected
// version must be the key's: store.ErrConflict otherwise). A retired key signs nothing and stays
// listed; its fingerprint is never registered again.
func (s *Service) RetireClient(ctx context.Context, a authz.Actor, tenant, keyRef string, expected int64) (store.ClientKey, error) {
	t, err := s.tenantAdmin(ctx, a, tenant)
	if err != nil {
		return store.ClientKey{}, err
	}
	var out store.ClientKey
	err = s.Store.InTenantTx(ctx, t.ID, []string{store.TenantUpstreamLock(t.ID)}, func(tx *store.Tx) error {
		ks, err := tx.ClientKeys(ctx, t.ID)
		if err != nil {
			return err
		}
		var target *store.ClientKey
		for i := range ks {
			if ks[i].ID == keyRef || ks[i].Fingerprint == keyRef {
				target = &ks[i]
			}
		}
		if target == nil {
			return fmt.Errorf("%w: client key %s of this tenant", store.ErrNotFound, keyRef)
		}
		if expected != 0 && target.Version != expected {
			return store.ErrConflict
		}
		if target.Retired() {
			return fmt.Errorf("%w: the key is retired already", ErrState)
		}
		if err := tx.RetireClientKey(ctx, target, a.String()); err != nil {
			return err
		}
		out = *target
		return tx.Event(ctx, t.ID, a.String(), "client_key.retire", clientSubject(*target),
			map[string]any{"key": target.ID, "fingerprint": target.Fingerprint})
	})
	return out, err
}

// ListClient lists a tenant's client keys, oldest first, the retired ones too (its administrators
// and auditors).
func (s *Service) ListClient(ctx context.Context, a authz.Actor, tenant string) ([]store.ClientKey, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAudit, authz.Resource{Tenant: tenant}); err != nil {
		return nil, err
	}
	t, err := s.Store.GetTenant(ctx, tenant)
	if err != nil {
		return nil, err
	}
	return s.Store.ClientKeys(ctx, t.ID)
}

// OpenClientSigner opens a live client key's signer and checks it is the registered key: at every
// open the source's public key must be the stored one. A retired key signs nothing (ErrState).
func (s *Service) OpenClientSigner(ctx context.Context, k store.ClientKey) (signer.Signer, error) {
	if k.Retired() {
		return nil, fmt.Errorf("%w: the client key is retired", ErrState)
	}
	if k.Fingerprint == "" || len(k.PublicKey) == 0 {
		return nil, ErrMismatch
	}
	sg, err := s.openClient(ctx, k.SignerRef)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKIXPublicKey(sg.Public())
	if err != nil || !bytes.Equal(der, k.PublicKey) || extfile.Fingerprint(sg.Public()) != k.Fingerprint {
		return nil, ErrMismatch
	}
	return sg, nil
}
