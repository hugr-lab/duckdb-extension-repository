package licenses

import (
	"context"
	"errors"
	"fmt"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// The server rows (spec 0053 phase 5b-3): licences an upstream's relay or a bundle's import brings,
// with no tenant, served by every tenant whose channel serves their entry, a tenant's own row of the
// entry winning there. Only the relay and a bundle write them; a server administrator lists them,
// removes one and makes one public or private (GET, DELETE /api/v1/licenses/{name}, POST
// …/{name}/public|private). Their changes take the server's licence lock and are told at the server.

// serverEntry authorizes a server administrator and reads the entry the caller names (its stored
// form, upstream:<id>, as the server's routes name an upstream until 5b-5; tenant:<name> names a
// tenant's source, which no server row has), invalid when it names none.
func (s *Service) serverEntry(ctx context.Context, a authz.Actor, packageType, label string, required bool) (string, string, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Server); err != nil {
		return "", "", err
	}
	packageType, err := parseType(packageType)
	if err != nil {
		return "", "", err
	}
	if label == "" && !required {
		return packageType, "", nil
	}
	if label == "" {
		return "", "", fmt.Errorf("%w: ?source= names the licence's entry: upstream:<id>", store.ErrInvalid)
	}
	src, _, err := s.Store.ServerSource(ctx, label)
	if errors.Is(err, store.ErrNoSource) {
		return "", "", fmt.Errorf("%w: ?source= %q is no source", store.ErrInvalid, label)
	}
	return packageType, src, err
}

// serverView is a server row as the server's routes show it: its entry as stored (upstream:<id>).
func (s *Service) serverView(ctx context.Context, l store.License) View {
	v := s.view(ctx, labels{}, l)
	v.Entry = l.Entry
	return v
}

// ServerList lists the server rows of a package type ("": the default), of one entry (?source=,
// upstream:<id>; "": every entry), by name and entry: a server administrator's.
func (s *Service) ServerList(ctx context.Context, a authz.Actor, packageType, source string) ([]View, error) {
	packageType, src, err := s.serverEntry(ctx, a, packageType, source, false)
	if err != nil {
		return nil, err
	}
	ls, err := s.Store.ListLicenses(ctx, "", packageType)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(ls))
	for _, l := range ls {
		if src == "" || l.Entry == src {
			out = append(out, s.serverView(ctx, l))
		}
	}
	return out, nil
}

// serverRowOf reads, under the server's licence lock, the server row of a package in an entry.
func (s *Service) serverRowOf(ctx context.Context, a authz.Actor, packageType, name, source string,
	fn func(tx *store.Tx, typ string, l *store.License) error) error {
	packageType, src, err := s.serverEntry(ctx, a, packageType, source, true)
	if err != nil {
		return err
	}
	return s.Store.InTxLocks(ctx, []string{store.LicenseLock("")}, func(tx *store.Tx) error {
		l, err := tx.GetLicense(ctx, "", packageType, name, src)
		if err != nil {
			return err
		}
		return fn(tx, packageType, &l)
	})
}

// ServerRemove removes a server row of a package (type, "": the default; name) in the entry the
// caller names (?source=, required) (expected: its version; 0 any): a server administrator's, told at
// the server (license.remove, reason admin). The relay of its upstream stores it again at its next
// run while the upstream still lists it.
func (s *Service) ServerRemove(ctx context.Context, a authz.Actor, packageType, name, source string, expected int64) error {
	return s.serverRowOf(ctx, a, packageType, name, source, func(tx *store.Tx, typ string, l *store.License) error {
		if err := tx.DeleteLicense(ctx, *l, expected); err != nil {
			return err
		}
		return tx.Event(ctx, "", a.String(), "license.remove", "license:"+name,
			typed(map[string]any{"name": name, "license": l.LicenseID, "reason": "admin", "source": l.Entry}, typ))
	})
}

// ServerSetVisibility makes a server row private or public in every tenant that serves it, in the
// entry the caller names (?source=, required) (expected: its version; 0 any): a server
// administrator's, told at the server (license.change).
func (s *Service) ServerSetVisibility(ctx context.Context, a authz.Actor, packageType, name, source, visibility string, expected int64) (View, error) {
	var out store.License
	err := s.serverRowOf(ctx, a, packageType, name, source, func(tx *store.Tx, typ string, l *store.License) error {
		out = *l
		if expected == 0 {
			expected = l.Version
		}
		if l.Visibility == visibility && expected == l.Version {
			return nil
		}
		if err := tx.SetLicenseVisibility(ctx, &out, visibility, a.String(), expected); err != nil {
			return err
		}
		return tx.Event(ctx, "", a.String(), "license.change", "license:"+name,
			typed(map[string]any{"name": name, "license": l.LicenseID, "visibility": visibility, "source": l.Entry}, typ))
	})
	if err != nil {
		return View{}, err
	}
	return s.serverView(ctx, out), nil
}
