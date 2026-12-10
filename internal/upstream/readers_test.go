package upstream_test

import (
	"errors"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// Spec 0053 phase 5b-6: the upstream service is the server's (spec 0040's Read and ReadAll, a tenant's
// auditors reading its upstreams, go): a tenant's administrators and auditors read and write nothing
// of it, a server administrator reads and writes.
func TestUpstreamReaders(t *testing.T) {
	osAdmin := authz.Actor{Kind: authz.ActorOS, ID: "1:t"}
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			st := e.Open(t)
			ten := &tenants.Service{Store: st, Authz: authz.ServerAdmin{}}
			tn, err := ten.CreateTenant(ctx, osAdmin, "acme", "")
			if err != nil {
				t.Fatal(err)
			}
			is := store.Issuer{TenantID: tn.ID, Name: "corp", URL: "https://idp.example", JWKSURI: "https://idp.example/jwks",
				Algorithms: []string{"RS256"}, CreatedBy: osAdmin.String()}
			if err := st.InTx(ctx, "", func(tx *store.Tx) error {
				if err := tx.InsertIssuer(ctx, &is); err != nil {
					return err
				}
				for sub, verb := range map[string]string{"aud": store.VerbAudit, "tom": store.VerbAdmin} {
					g := store.Grant{TenantID: tn.ID, IssuerID: is.ID, Kind: store.PrincipalSubject, Value: sub, PackageType: pkgtype.Any,
						Verbs: []string{verb}, CreatedBy: osAdmin.String()}
					if err := tx.InsertGrant(ctx, &g); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			principal := func(sub string) authz.Actor {
				return authz.Actor{Kind: authz.ActorPrincipal, ID: "acme/" + is.ID + "|" + sub, Tenant: "acme",
					Principals: auth.Principals{{IssuerID: is.ID, Kind: store.PrincipalSubject, Value: sub}: true}}
			}
			svc := &upstream.Service{Store: st, Authz: authz.Grants{Store: st, Auths: &auth.TenantAuths{Store: st}}}
			for who, c := range map[string]struct {
				a    authz.Actor
				want error
			}{
				"auditor":      {principal("aud"), authz.ErrDenied},
				"tenant admin": {principal("tom"), authz.ErrDenied},
				"nobody":       {principal("nobody"), authz.ErrDenied},
				"server":       {authz.Actor{Kind: authz.ActorServer, ID: "ops|root"}, nil},
			} {
				if _, err := svc.List(ctx, c.a); !errors.Is(err, c.want) {
					t.Errorf("%s lists: %v", who, err)
				}
				want := c.want
				if want == nil {
					want = store.ErrNotFound // allowed: the upstream is missing
				}
				got := map[string]error{}
				_, got["get"] = svc.Get(ctx, c.a, "core")
				_, got["cells"] = svc.Cells(ctx, c.a, "core", "", [3]string{}, 10)
				// spec 0053 phase 5c-2: the channels that take it, by its name and its id
				_, got["channels"] = svc.Channels(ctx, c.a, "core", "", 10)
				_, got["channels by id"] = svc.Channels(ctx, c.a, "upstream-id:"+store.NewID(), "", 10)
				got["remove"] = svc.Remove(ctx, c.a, "core", 0)
				// PutEntry checks admin before it reads the upstream or asks its remote anything
				_, got["put entry"] = svc.PutEntry(ctx, c.a, "core", store.UpstreamEntry{Name: "*"})
				for what, err := range got {
					if !errors.Is(err, want) {
						t.Errorf("%s's %s: %v", who, what, err)
					}
				}
				if c.want != nil {
					if _, err := svc.Add(ctx, c.a, upstream.Spec{Name: "core", Kind: "duckdb-core"}); !errors.Is(err, c.want) {
						t.Errorf("%s adds an upstream: %v", who, err)
					}
				}
			}
		})
	}
}
