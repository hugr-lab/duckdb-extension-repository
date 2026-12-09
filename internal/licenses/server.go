package licenses

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// The server rows (spec 0053 phase 5b-3): licences an upstream's relay or a bundle's import brings,
// with no tenant, served by every tenant whose channel serves their entry, a tenant's own row of the
// entry winning there while it counts. Only the relay and a bundle write them; a server administrator
// lists them, removes one and makes one public or private (GET, DELETE /api/v1/licenses/{name}, POST
// …/{name}/public|private). Their changes take the entry's server licence lock, and are told at the
// server and in the tenant whose sources hold the entry (tellServerRow). A removed source's rows stay,
// bound to its id: served nowhere (its keys count for nothing), ended by the expiry pass, removable by
// a server administrator.

// tellServerRow writes a server row's event (spec 0053 phase 5b-3, the coordinator's review: a tenant
// gets one event per effect in its channels): at the server, its entry as the server's routes name it
// (upstream:<id>), and in the tenant whose sources hold the entry while it is writable (until 5b-6 the
// upstream's tenant), its entry as that tenant's licence routes name it (upstream:<name>, or a removed
// upstream's upstream-id:<id>).
func tellServerRow(ctx context.Context, tx *store.Tx, actor string, kind audit.Kind, l store.License, f map[string]any) error {
	at := typed(maps.Clone(f), l.PackageType)
	at["source"] = l.Entry
	if err := tx.Event(ctx, "", actor, kind, "license:"+l.Name, at); err != nil {
		return err
	}
	tid, writable, err := tx.SourceTenantOf(ctx, l.Entry)
	if err != nil || !writable {
		return err
	}
	in := typed(maps.Clone(f), l.PackageType)
	in["source"] = idLabel(l.Entry)
	if u, err := tx.GetUpstreamByID(ctx, l.Upstream()); err == nil {
		in["source"] = store.SourceUpstreamPrefix + u.Name
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return tx.Event(ctx, tid, actor, kind, "license:"+l.Name, in)
}

// serverEntry authorizes a server administrator and reads the entry the caller names: its stored
// form, upstream:<id>, as the server's routes name an upstream until 5b-5, a removed one's too (its
// rows stay); tenant:<name> names a tenant's source, which no server row has. Invalid when it names
// none.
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

// serverViews are server rows as the server's routes show them: the entry as stored (upstream:<id>),
// the upstream's name and its tenant's, read at once.
func (s *Service) serverViews(ctx context.Context, ls []store.License) ([]View, error) {
	ids := make([]string, 0, len(ls))
	for _, l := range ls {
		ids = append(ids, l.Upstream())
	}
	names, err := s.Store.UpstreamNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(ls))
	for _, l := range ls {
		un := names[l.Upstream()]
		v := s.view(l, l.Entry, un.Name)
		v.UpstreamTenant = un.Tenant
		out = append(out, v)
	}
	return out, nil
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
	if src != "" {
		ls = slices.DeleteFunc(ls, func(l store.License) bool { return l.Entry != src })
	}
	return s.serverViews(ctx, ls)
}

// serverRowOf reads, under its entry's server licence lock, the server row of a package in an entry.
func (s *Service) serverRowOf(ctx context.Context, a authz.Actor, packageType, name, source string, fn func(tx *store.Tx, l *store.License) error) error {
	packageType, src, err := s.serverEntry(ctx, a, packageType, source, true)
	if err != nil {
		return err
	}
	return s.Store.InTxLocks(ctx, []string{store.ServerLicenseLock(src)}, func(tx *store.Tx) error {
		l, err := tx.GetLicense(ctx, "", packageType, name, src)
		if err != nil {
			return err
		}
		return fn(tx, &l)
	})
}

// ServerRemove removes a server row of a package (type, "": the default; name) in the entry the
// caller names (?source=, required) (expected: its version; 0 any): a server administrator's, told at
// the server and in the tenant whose sources hold the entry (license.remove, reason admin). The relay
// of its upstream stores it again at its next run while the upstream still lists it.
func (s *Service) ServerRemove(ctx context.Context, a authz.Actor, packageType, name, source string, expected int64) error {
	return s.serverRowOf(ctx, a, packageType, name, source, func(tx *store.Tx, l *store.License) error {
		if err := tx.DeleteLicense(ctx, *l, expected); err != nil {
			return err
		}
		return tellServerRow(ctx, tx, a.String(), "license.remove", *l, map[string]any{"name": name, "license": l.LicenseID, "reason": "admin"})
	})
}

// ServerSetVisibility makes a server row private or public in every tenant that serves it, in the
// entry the caller names (?source=, required) (expected: its version; 0 any): a server
// administrator's, told as license.change at the server and in the tenant whose sources hold the
// entry.
func (s *Service) ServerSetVisibility(ctx context.Context, a authz.Actor, packageType, name, source, visibility string, expected int64) (View, error) {
	var out store.License
	err := s.serverRowOf(ctx, a, packageType, name, source, func(tx *store.Tx, l *store.License) error {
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
		return tellServerRow(ctx, tx, a.String(), "license.change", out, map[string]any{"name": name, "license": l.LicenseID,
			"visibility": visibility})
	})
	if err != nil {
		return View{}, err
	}
	vs, err := s.serverViews(ctx, []store.License{out})
	if err != nil {
		return View{}, err
	}
	return vs[0], nil
}
