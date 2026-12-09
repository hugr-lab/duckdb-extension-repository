package authz_test

import (
	"context"
	"errors"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// chType is a test channel's package type, as reads fill a channel-scoped grant's (spec 0034):
// DuckDB's, but the other type's "drivers".
func chType(channel string) string {
	switch channel {
	case "":
		return ""
	case "drivers":
		return otherType
	}
	return pkgtype.DuckDBExtension
}

func TestCovers(t *testing.T) {
	me := auth.Principals{{IssuerID: "i1", Kind: store.PrincipalSubject, Value: "me"}: true, {IssuerID: "i1", Kind: store.PrincipalIssuer}: true}
	g := func(kind, value, channel, ext string, verbs ...string) store.Grant {
		ch := ""
		if channel != "" {
			ch = "id-" + channel
		}
		return store.Grant{IssuerID: "i1", Kind: kind, Value: value, ChannelID: ch, ChannelName: channel, ChannelType: chType(channel), Package: ext,
			Verbs: verbs}
	}
	tenant := authz.Resource{Tenant: "acme"}
	prod := authz.Resource{Tenant: "acme", Channel: "prod", PackageType: pkgtype.DuckDBExtension}
	tresor := authz.Resource{Tenant: "acme", Channel: "prod", PackageType: pkgtype.DuckDBExtension, Package: "tresor"}
	httpfs := authz.Resource{Tenant: "acme", Channel: "prod", PackageType: pkgtype.DuckDBExtension, Package: "httpfs"}
	for _, tc := range []struct {
		name  string
		grant store.Grant
		verb  string
		r     authz.Resource
		want  bool
	}{
		// spec 0052: no name narrows a grant: a wide promote reaches DuckDB's names; spec 0053 phase
		// 5b-1: no grant gives publish (a stored one from before is covered by nothing)
		{"tenant publish on httpfs", g("subject", "me", "", "", "publish"), "publish", httpfs, false},
		{"channel publish on httpfs", g("subject", "me", "prod", "", "publish"), "publish", httpfs, false},
		{"tenant promote on httpfs", g("subject", "me", "", "", "promote"), "promote", httpfs, true},
		{"channel promote on httpfs", g("subject", "me", "prod", "", "promote"), "promote", httpfs, true},
		{"another channel's publish on httpfs", g("subject", "me", "staging", "", "publish"), "publish", httpfs, false},
		{"admin does not imply publish on httpfs", g("subject", "me", "", "", "admin"), "publish", httpfs, false},
		{"tenant admin on the tenant", g("subject", "me", "", "", "admin"), "admin", tenant, true},
		{"tenant admin on an extension", g("subject", "me", "", "", "admin"), "admin", tresor, true},
		{"channel admin on the tenant", g("subject", "me", "prod", "", "admin"), "admin", tenant, false},
		{"channel admin on its channel", g("subject", "me", "prod", "", "admin"), "admin", prod, true},
		{"channel admin on another channel", g("subject", "me", "staging", "", "admin"), "admin", prod, false},
		{"extension admin on its channel", g("subject", "me", "", "tresor", "admin"), "admin", prod, false},
		{"extension admin on its extension", g("subject", "me", "", "tresor", "admin"), "admin", tresor, true},
		{"extension admin in another channel", g("subject", "me", "staging", "tresor", "admin"), "admin", tresor, false},
		{"install is not admin", g("subject", "me", "", "", "install"), "admin", tenant, false},
		{"admin implies install", g("subject", "me", "", "", "admin"), "install", tresor, true},
		{"issuer-wide admin is ignored", g("issuer", "", "", "", "admin"), "admin", tenant, false},
		{"issuer-wide admin does not imply install", g("issuer", "", "", "", "admin"), "install", tresor, false},
		{"issuer-wide install", g("issuer", "", "", "", "install"), "install", tresor, true},
		{"another principal", g("subject", "you", "", "", "admin"), "admin", tenant, false},
		// spec 0029: license, the tenant's licences; only a tenant-wide admin implies it
		{"tenant admin implies license", g("subject", "me", "", "", "admin"), "license", tenant, true},
		{"channel admin does not imply license", g("subject", "me", "prod", "", "admin"), "license", tenant, false},
		{"extension admin does not imply license", g("subject", "me", "", "tresor", "admin"), "license", tenant, false},
		{"issuer-wide admin does not imply license", g("issuer", "", "", "", "admin"), "license", tenant, false},
		{"install is not license", g("subject", "me", "", "", "install"), "license", tenant, false},
	} {
		if got := authz.Covers(auth.HeldBy(me, store.TenantAuth{Grants: []store.Grant{tc.grant}}), tc.verb, tc.r); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	// a server actor is allowed everything, a principal actor nothing outside its tenant, others nothing
	var gz authz.Grants
	ctx := context.Background()
	if err := gz.Allow(ctx, authz.Actor{Kind: authz.ActorServer}, authz.VerbAdmin, authz.Server); err != nil {
		t.Error(err)
	}
	if err := gz.Allow(ctx, authz.Actor{Kind: authz.ActorPrincipal, Tenant: "acme"}, authz.VerbAdmin, authz.Server); !errors.Is(err, authz.ErrDenied) {
		t.Errorf("a principal on the server: %v", err)
	}
	if err := gz.Allow(ctx, authz.Actor{Kind: authz.ActorPrincipal, Tenant: "acme"}, authz.VerbAdmin, authz.Resource{Tenant: "other"}); !errors.Is(err, authz.ErrDenied) {
		t.Errorf("a principal in another tenant: %v", err)
	}
	if err := gz.Allow(ctx, authz.Actor{Kind: authz.ActorSystem}, authz.VerbAdmin, tenant); !errors.Is(err, authz.ErrDenied) {
		t.Errorf("a system actor: %v", err)
	}
}

// A grant on an extension group (spec 0017) covers its members as grants on each would, never the
// tenant or a channel; promote reaches every member, DuckDB's names too (spec 0052); never publish
// (spec 0053 phase 5b-1) nor audit; and reads the group with admin.
func TestCoversGroups(t *testing.T) {
	me := auth.Principals{{IssuerID: "i1", Kind: store.PrincipalSubject, Value: "me"}: true, {IssuerID: "i1", Kind: store.PrincipalIssuer}: true}
	members := map[pkgtype.Key]bool{pkgtype.Of("tresor"): true, pkgtype.Of("httpfs"): true}
	g := func(kind, channel string, verbs ...string) store.Grant {
		ch := ""
		if channel != "" {
			ch = "id-" + channel
		}
		value := "me"
		if kind == store.PrincipalIssuer {
			value = ""
		}
		return store.Grant{IssuerID: "i1", Kind: kind, Value: value, ChannelID: ch, ChannelName: channel, ChannelType: chType(channel), PackageGroupID: "g1",
			PackageGroupName: "platform", Members: members, Verbs: verbs}
	}
	tenant := authz.Resource{Tenant: "acme"}
	prod := authz.Resource{Tenant: "acme", Channel: "prod", PackageType: pkgtype.DuckDBExtension}
	tresor := authz.Resource{Tenant: "acme", Channel: "prod", PackageType: pkgtype.DuckDBExtension, Package: "tresor"}
	tresorStaging := authz.Resource{Tenant: "acme", Channel: "staging", PackageType: pkgtype.DuckDBExtension, Package: "tresor"}
	acl := authz.Resource{Tenant: "acme", Channel: "prod", PackageType: pkgtype.DuckDBExtension, Package: "acl"}
	httpfs := authz.Resource{Tenant: "acme", Channel: "prod", PackageType: pkgtype.DuckDBExtension, Package: "httpfs"}
	group := authz.Resource{Tenant: "acme", PackageGroup: "platform"}
	for _, tc := range []struct {
		name  string
		grant store.Grant
		verb  string
		r     authz.Resource
		want  bool
	}{
		{"admin on a member", g("subject", "", "admin"), "admin", tresor, true},
		{"admin implies install on a member", g("subject", "", "admin"), "install", tresor, true},
		{"not on another name", g("subject", "", "admin"), "admin", acl, false},
		{"never the tenant", g("subject", "", "admin"), "admin", tenant, false},
		{"never a channel", g("subject", "", "admin"), "admin", prod, false},
		{"in its channel", g("subject", "prod", "install"), "install", tresor, true},
		{"not in another channel", g("subject", "prod", "install"), "install", tresorStaging, false},
		{"publish on a member: no grant's (spec 0053 phase 5b-1)", g("subject", "", "publish"), "publish", tresor, false},
		{"promote reaches a member DuckDB has too", g("subject", "", "promote"), "promote", httpfs, true},
		{"admin on a member DuckDB has too", g("subject", "", "admin"), "admin", httpfs, true},
		{"admin does not imply publish", g("subject", "", "admin"), "publish", tresor, false},
		{"audit never", g("subject", "", "audit"), "audit", tenant, false},
		{"reads the group with admin", g("subject", "prod", "admin"), "admin", group, true},
		{"install does not read the group", g("subject", "", "install"), "admin", group, false},
		{"issuer-wide install on a member", g("issuer", "", "install"), "install", tresor, true},
		{"issuer-wide admin is ignored", g("issuer", "", "admin"), "admin", tresor, false},
		{"issuer-wide admin does not read the group", g("issuer", "", "admin"), "admin", group, false},
	} {
		h := auth.HeldBy(me, store.TenantAuth{GroupGrants: []store.Grant{tc.grant}})
		if got := authz.Covers(h, tc.verb, tc.r); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	// a tenant-wide admin reads any group; a channel's or an extension's does not
	for _, tc := range []struct {
		grant store.Grant
		want  bool
	}{
		{store.Grant{IssuerID: "i1", Kind: "subject", Value: "me", Verbs: []string{"admin"}}, true},
		{store.Grant{IssuerID: "i1", Kind: "subject", Value: "me", ChannelID: "id-prod", ChannelName: "prod", ChannelType: pkgtype.DuckDBExtension,
			Verbs: []string{"admin"}}, false},
		{store.Grant{IssuerID: "i1", Kind: "subject", Value: "me", Package: "tresor", Verbs: []string{"admin"}}, false},
	} {
		if got := authz.Covers(auth.HeldBy(me, store.TenantAuth{Grants: []store.Grant{tc.grant}}), "admin", group); got != tc.want {
			t.Errorf("%+v on the group: %v", tc.grant, got)
		}
	}
	// an empty group is readable by its administrator, and covers no name
	empty := g("subject", "", "admin")
	empty.Members = map[pkgtype.Key]bool{}
	if h := auth.HeldBy(me, store.TenantAuth{GroupGrants: []store.Grant{empty}}); !authz.Covers(h, "admin", group) || authz.Covers(h, "admin", tresor) {
		t.Error("an empty group")
	}
	// a removed member is no longer covered
	h := auth.HeldBy(me, store.TenantAuth{GroupGrants: []store.Grant{g("subject", "", "admin")}})
	delete(members, pkgtype.Of("tresor"))
	if authz.Covers(h, "admin", tresor) {
		t.Error("a removed member is covered")
	}
}

// Spec 0020 phase 4a: the CLI's OS actors and the configuration's bootstrap are server
// administrators; no other system actor is, nor a principal spelled like the bootstrap.
func TestServerAdmin(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		a    authz.Actor
		want bool
	}{
		{authz.Actor{Kind: authz.ActorOS, ID: "0:root"}, true},
		{authz.Bootstrap, true},
		{authz.Actor{Kind: authz.ActorSystem, ID: "upstream:acme/core"}, false},
		{authz.Actor{Kind: authz.ActorPrincipal, ID: "bootstrap"}, false},
		{authz.Actor{Kind: authz.ActorServer, ID: "bootstrap"}, false},
	} {
		if err := (authz.ServerAdmin{}).Allow(ctx, c.a, authz.VerbAdmin, authz.Server); (err == nil) != c.want {
			t.Errorf("%s: %v", c.a, err)
		}
	}
}

// Spec 0053 phase 5a-3: a publisher actor is one of a tenant's keys, publisher:<tenant>, holding no
// grant: it publishes any name of any type into its own tenant's catalogue, and does nothing else (no
// promote, no admin, no install, no audit; nothing on a channel, nothing in another tenant, nothing
// server-wide); it holds nothing.
func TestPublisherKeyActor(t *testing.T) {
	ctx := context.Background()
	g := authz.Grants{} // a key's decision reads no store
	key := authz.Actor{Kind: authz.ActorPublisher, ID: "acme", Tenant: "acme"}
	if key.String() != "publisher:acme" {
		t.Fatalf("the actor: %s", key)
	}
	for _, r := range []authz.Resource{{Tenant: "acme"}, {Tenant: "acme", Package: "tresor"},
		{Tenant: "acme", Package: "pg", PackageType: otherType}} {
		if err := g.Allow(ctx, key, authz.VerbPublish, r); err != nil {
			t.Errorf("publish on %+v: %v", r, err)
		}
	}
	for _, v := range []authz.Verb{authz.VerbPromote, authz.VerbAdmin, authz.VerbAudit, authz.Verb(store.VerbInstall)} {
		if err := g.Allow(ctx, key, v, authz.Resource{Tenant: "acme", Package: "tresor"}); !errors.Is(err, authz.ErrDenied) {
			t.Errorf("%s: %v", v, err)
		}
	}
	for _, r := range []authz.Resource{{Tenant: "acme", Channel: "prod", Package: "tresor"}, {Tenant: "acme", Channel: "prod"},
		{Tenant: "other", Package: "tresor"}, authz.Server} {
		if err := g.Allow(ctx, key, authz.VerbPublish, r); !errors.Is(err, authz.ErrDenied) {
			t.Errorf("publish on %+v: %v", r, err)
		}
	}
	if h, err := g.Held(ctx, key, "acme"); err != nil || len(h.Grants)+len(h.GroupGrants) != 0 {
		t.Errorf("a key holds: %+v %v", h, err)
	}
}
