package audit_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob/fs"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/icon"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license/vectors"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/symbols/symtest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

var (
	ctx   = context.Background()
	admin = authz.Actor{Kind: authz.ActorOS, ID: "1:test"}
)

const idpURL = "https://idp.example"

type fakeIDP struct{ key *rsa.PrivateKey }

func (f *fakeIDP) Get(_ context.Context, url string) ([]byte, http.Header, error) {
	switch url {
	case idpURL + "/.well-known/openid-configuration":
		return []byte(`{"issuer":"` + idpURL + `","jwks_uri":"` + idpURL + `/jwks"}`), http.Header{}, nil
	case idpURL + "/jwks":
		b, _ := json.Marshal(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "k1",
			"n": b64u(f.key.N.Bytes()), "e": b64u(big.NewInt(int64(f.key.E)).Bytes())}}})
		return b, http.Header{}, nil
	}
	return nil, nil, errors.New("not found")
}

func b64u(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// writes is the registry of the services' exported methods (spec 0010): each writing method with
// the kinds of the events it emits, every other one marked as reading. A new method fails the test
// until it is listed.
var writes = map[string]map[string][]audit.Kind{
	"tenants.Service": {
		"CreateTenant": {"tenant.create"}, "CreateTenantWithLimits": {"tenant.create", "tenant.limits"},
		"SetTenantLimits": {"tenant.limits"}, "TenantLimits": nil, "SetTenantState": {"tenant.suspend", "tenant.resume"}, "Delete": {"tenant.delete"}, "Show": nil,
		"AddVersion": {"version.add"}, "AddVersionCAPI": {"version.c_apis"}, "CreateChannel": {"channel.create"},
		"CreatePassthrough":  {"channel.create", "follow.set"}, // spec 0053 phase 4b: a passthrough channel following an upstream
		"SetChannelVersions": {"channel.versions"},
		"ListTenants":        nil, "GetTenant": nil, "ListVersions": nil, "ListChannels": nil, "ChannelVersions": nil,
		"ChannelOrder": nil, "SetChannelOrder": {"channel.order"}, // spec 0043
	},
	"tenants.AuthAdmin": {
		"AddIssuer": {"issuer.add"}, "RemoveIssuer": {"issuer.remove"}, "AddAudience": {"audience.add"},
		"RemoveAudience": {"audience.remove"}, "AddGrant": {"grant.add"}, "RemoveGrant": {"grant.remove"},
		"AddPublisherKey": {"publisher.key.add"}, "RemovePublisherKey": {"publisher.key.remove", "catalogue.withdrawn"}, // spec 0053 phase 5a-3, 5b-1
		"SetConsoleClient": {"issuer.console.set"}, "RemoveConsoleClient": {"issuer.console.remove"}, "ConsoleIssuers": nil, "IssuerConsoleClients": nil,
		"ReadIssuers": nil, "ReadAudiences": nil, "ReadGrants": nil, "ReadPublisherKeys": nil,
		"ListIssuers": nil, "ListAudiences": nil, "ListGrants": nil, "ListPublisherKeys": nil,
		"CreatePackageGroup": {"extension_group.add"}, "SetPackageGroupDescription": {"extension_group.change"},
		"ChangePackageGroupMembers": {"extension_group.members"},
		"RemovePackageGroup":        {"extension_group.members", "extension_group.remove"},
		"ListPackageGroups":         nil, "GetPackageGroup": nil, "PackageGroupMembers": nil,
		"IssuerJWKS": nil, // spec 0044: the hosts checked, discovery read
	},
	"keys.Service": {
		"Add": {"key.add"}, "Activate": {"key.activate"}, "Retire": {"key.retire"},
		"List": nil, "Events": nil, "PublicWellKnown": nil, "WellKnownOf": nil, "WellKnown": nil, "OpenSigner": nil,
		// spec 0053 phase 5b-4: the server's client key, opened at start; a token request is not an event
		"OpenClientKey": nil, "SignAssertion": nil, "ClientKeyConfigured": nil,
	},
	// spec 0049, spec 0053 phase 5b-4: the server's credential rows; a check is not an event, nor is
	// CheckAdd, Add's checks writing nothing (phase 5c-6: the bootstrap's plan)
	"credential.Service": {
		"Add": {"credential.add"}, "Put": {"credential.change"}, "Remove": {"credential.remove"},
		"List": nil, "Get": nil, "Check": nil, "CheckAdd": nil,
	},
	"release.Service": {
		"SetSource": {"source.set"}, "ClearSource": {"source.clear"}, "Sources": nil, "Source": nil, "Apply": {"release.yank",
			"release.deprecate", "release.activate", "release.current", "release.public", "release.private", "release.restore"},
		"Block": {"block.add"}, "Unblock": {"block.remove"}, "Ingest": {"catalogue.arrival"}, "Resign": {"key.resign"},
		"Purge": {"release.purge"}, "List": nil, "ListBlocks": nil, "GetBlock": nil, "BlockBuilds": nil,
		// spec 0041: the decisions on the decision queue
		"SetDecision": {"decision.set"}, "ClearDecision": {"decision.clear"}, "Decisions": nil, "ChannelDecisions": nil,
		"Place":     {"release.place", "source.set"},
		"PlaceRule": {"release.place"}, "Catalogue": nil, "CatalogueSources": nil,
		"CatalogueVersions": nil, "CatalogueEntryPage": nil, "NewBodyRoom": nil, "AddToCatalogue": {"catalogue.arrival"}, "PurgeEntry": {"catalogue.purge"}, "TrimLanded": nil,
		"PurgeBuild": {"catalogue.purge", "release.purge"}, // spec 0053 phase 5b-1: a taken-back build's dead releases dropped first
		"SetFollow":  {"follow.set"}, "RemoveFollow": {"follow.clear"}, "Follows": nil, "Follow": nil,
		"PlaceFollow":    {"source.set", "release.place", "follow.skip"},
		"PlaceArrivals":  {"source.set", "release.place"}, // spec 0053 phase 4b: a source's arrivals placed by the channels' rules
		"SetKick":        nil,                             // spec 0053 phase 5b-6: the placement pass's kick, set at start
		"PlaceBuild":     {"source.set", "release.place"}, // spec 0053 phase 4c: a publication's, placed at once
		"SetChannelHold": {"catalogue.hold"}, "ChannelHold": nil,
		// spec 0053 phase 5b-1: a take-back and its lift, told in the source's tenant and at the server
		"TakeBack": {"catalogue.withdrawn"}, "LiftTakeBack": {"catalogue.lift"}, "TakeBacks": nil,
		"SetEntryMeta": {"catalogue.meta"}, "EntryMeta": nil, "EntryIcon": nil, "MayWriteEntryMeta": nil, // spec 0036
		// spec 0042: retention
		"TenantRetention": nil, "SetTenantRetention": {"retention.set"}, "ChannelRetention": nil, "SetChannelRetention": {"retention.set"},
		"RetentionPlan": nil, "Pins": nil, "Pin": {"retention.pin"}, "Unpin": {"retention.unpin"},
		"RetireLine": {"retention.line", "release.retire"}, "RetainChannel": {"release.retire", "release.purge", "retention.run"},
	},
	// spec 0053 phase 5b-6: the server's; a change that makes a passthrough channel's upstream unfit or
	// fit again tells its tenant (P25: follow.unfit, follow.fit)
	"upstream.Service": {
		"Add": {"upstream.add"}, "Remove": {"upstream.remove", "follow.clear"}, "Set": {"upstream.change", "follow.unfit", "follow.fit"},
		"PutEntry":    {"upstream.change"},
		"RemoveEntry": {"upstream.change"}, "AddPlatform": {"upstream.change"}, "RemovePlatform": {"upstream.change"},
		"AddKey": {"upstream.change"}, "RemoveKey": {"upstream.change"},
		"SetCredential":     {"upstream.change"},
		"SetFetchMode":      {"upstream.change", "follow.unfit", "follow.fit"},
		"SetDuckDBVersions": {"upstream.change"}, // spec 0053 phase 4b: its own matrix
		"RunUpstream":       {"upstream.run", "catalogue.arrival", "release.place", "source.set", "upstream.rejected"},
		"Import":            {"bundle.import", "upstream.run", "catalogue.arrival", "release.place", "source.set", "upstream.rejected"},
		"ResetBundle":       {"bundle.reset"}, "Imports": nil,
		"CreateUpload": {"bundle.upload"}, "CompleteUpload": {"bundle.upload_complete"}, "AbortUpload": {"bundle.upload_abort"},
		"PutUploadChunk": nil, "GetUpload": nil, "ListUploads": nil, "UploadExpiresAt": nil, "WakeUploads": nil, "GetImport": nil, "Export": {"bundle.export"},
		"Sync": nil, "List": nil, "Get": nil, "Cells": nil, "WithAuthz": nil, "Plan": nil,
		"Channels":    nil,                     // spec 0053 phase 5c-2: the channels that take an upstream, read only
		"CheckAddAll": nil, "CheckSource": nil, // read only (spec 0024): the bootstrap's check
	},
	"attachment.Service": {
		"Attach": {"attachment.add"}, "SetVisibility": {"attachment.change"}, "Remove": {"attachment.remove"},
		// spec 0053 phase 5b-2: a tenant's visibility of an entry's documents, a server administrator's
		"SetTenantDocuments": {"documents.set"}, "ClearTenantDocuments": {"documents.clear"},
		"List": nil, "Get": nil, "Heads": nil, "Labels": nil, "Content": nil, "ReadContent": nil, "TenantDocuments": nil, "TenantDocumentsOf": nil,
	},
	"licenses.Service": {
		"Import": {"license.import"}, "Remove": {"license.remove"}, "SetVisibility": {"license.change"},
		"RunUpstream": {"license.sync", "license.remove"}, "ExpireOnce": {"license.remove"},
		// spec 0053 phase 5b-3: the server rows, a server administrator's
		"ServerRemove": {"license.remove"}, "ServerSetVisibility": {"license.change"}, "ServerList": nil,
		"Sync": nil, "List": nil, "Get": nil, "Token": nil, "LastSync": nil, "LicenseKeys": nil, "Serve": nil, "WithAuthz": nil,
		"Exportable": nil, "ApplyBundle": nil, // a bundle's licences are recorded by the import's bundle.import
	},
}

// publisherKeyLine is a public key (spec 0023's vectors).
const publisherKeyLine = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIIvmAKxjbOkVN7MhsYLLHONcPMZXvhAR+JPGbBHEmWgz ci ed25519"

// TestRegistry fails when a service gains an exported method the registry does not list.
func TestRegistry(t *testing.T) {
	for name, v := range map[string]any{"tenants.Service": &tenants.Service{}, "tenants.AuthAdmin": &tenants.AuthAdmin{},
		"keys.Service": &keys.Service{}, "release.Service": &release.Service{}, "upstream.Service": &upstream.Service{},
		"attachment.Service": &attachment.Service{}, "licenses.Service": &licenses.Service{},
		"credential.Service": &credential.Service{}} {
		typ := reflect.TypeOf(v)
		for i := range typ.NumMethod() {
			m := typ.Method(i).Name
			if _, ok := writes[name][m]; !ok {
				t.Errorf("%s.%s is not in the events registry: list it with its event kinds, or nil if it only reads", name, m)
			}
		}
	}
	for _, ms := range writes {
		for _, kinds := range ms {
			for _, k := range kinds {
				if !audit.Known(k) {
					t.Errorf("%s is not in the catalogue", k)
				}
			}
		}
	}
}

type env struct {
	hit map[string]bool // registry methods run
	ops []namedOp       // every operation run, to run again on a deleting tenant
	st  *store.Store
	ten *tenants.Service
	adm *tenants.AuthAdmin
	ks  *keys.Service
	rel *release.Service
	up  *upstream.Service
	dir string
	t   *testing.T
}

// expect runs an operation and checks it wrote exactly one event per wanted kind, in any order.
func (en *env) expect(name string, op func() error, want ...audit.Kind) {
	en.t.Helper()
	en.hit[name] = true
	en.ops = append(en.ops, namedOp{name, op})
	before := en.count()
	if err := op(); err != nil {
		en.t.Fatalf("%s: %v", name, err)
	}
	evs := en.newest(en.count() - before)
	if len(evs) != len(want) {
		en.t.Fatalf("%s wrote %d events, want %v: %+v", name, len(evs), want, evs)
	}
	got := map[string]int{}
	for _, e := range evs {
		got[e.Kind]++
		if e.Actor == "" || e.Subject == "" || e.Outcome != audit.OK || e.Request == "" {
			en.t.Errorf("%s: an incomplete event %+v", name, e)
		}
	}
	for _, k := range want {
		if got[string(k)] == 0 {
			en.t.Errorf("%s: no %s event: %+v", name, k, evs)
		}
		got[string(k)]--
	}
}

func (en *env) all() []store.Event {
	var out []store.Event
	for _, tenant := range []string{audit.ServerTenant, en.tenantID()} {
		evs, err := en.st.ListEvents(ctx, tenant, store.EventFilter{Limit: 100000})
		if err != nil {
			en.t.Fatal(err)
		}
		out = append(out, evs...)
	}
	return out
}

func (en *env) tenantID() string {
	t, err := en.st.GetTenantAny(ctx, "acme")
	if err != nil {
		return "none"
	}
	return t.ID
}

func (en *env) count() int { return len(en.all()) }

func (en *env) newest(n int) []store.Event {
	evs := en.all()
	slicesSortByAt(evs)
	if n <= 0 {
		return nil
	}
	return evs[len(evs)-n:]
}

func slicesSortByAt(evs []store.Event) {
	for i := 1; i < len(evs); i++ {
		for j := i; j > 0 && (evs[j].At.Before(evs[j-1].At) || evs[j].At.Equal(evs[j-1].At) && evs[j].ID < evs[j-1].ID); j-- {
			evs[j], evs[j-1] = evs[j-1], evs[j]
		}
	}
}

func ext(t *testing.T, key *rsa.PrivateKey, name, ver string) []byte {
	t.Helper()
	block, err := extfile.EncodeMetadata(extfile.Metadata{Platform: "linux_amd64", DuckDBVersion: "v2.0.0", ExtensionVersion: ver, ABI: extfile.ABICPP})
	if err != nil {
		t.Fatal(err)
	}
	b := append(symtest.ELF(name+"_duckdb_cpp_init"), []byte(ver)...)
	b = append(b, extfile.MetadataPrefix...)
	b = append(b, block[:]...)
	sig := make([]byte, extfile.SignatureSize)
	if key != nil {
		h, _, _ := extfile.HashBody(bytes.NewReader(b), 1<<30)
		sig, _ = rsa.SignPKCS1v15(nil, key, crypto.SHA256, h[:])
	}
	return append(b, sig...)
}

// TestCoverage runs every writing operation once and checks its events.
func TestCoverage(t *testing.T) {
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "kista.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 10, 9, 10, 0, 0, 0, time.UTC)
	// Distinct, ordered times; atomic, since the placement pass reads the clock from its workers.
	var n atomic.Int64
	st.Now = func() time.Time { return base.Add(time.Duration(n.Add(1)) * time.Millisecond) }
	dir := t.TempDir()
	ks := &keys.Service{Store: st, Signers: keysource.NewRegistry(signer.Resolver{FileDir: dir, AllowFile: true}), Authz: authz.ServerAdmin{}}
	fsStore, _ := fs.Open(filepath.Join(t.TempDir(), "blobs"))
	bs, err := blob.NewService(ctx, st, []blob.Domain{{Name: "default", Kind: "fs", Store: fsStore}},
		blob.Options{SpoolDir: filepath.Join(t.TempDir(), "spool"), MaxBody: 1 << 20, MaxIngests: 4, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bs.Close() })
	idpKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	rel := &release.Service{Store: st, Blob: bs, Signers: ks, Authz: authz.ServerAdmin{},
		Meta: release.MetaLimits{SummaryMax: 160, LicenseMax: 100, URLMax: 400, Icon: icon.Limits{MaxBytes: 256 << 10, MinSide: 64, MaxSide: 512}}}
	en := &env{st: st, ks: ks, dir: dir, t: t, rel: rel, hit: map[string]bool{},
		ten: &tenants.Service{Store: st, Authz: authz.ServerAdmin{}},
		adm: &tenants.AuthAdmin{Store: st, Authz: authz.ServerAdmin{}, Fetch: &fakeIDP{idpKey}, PublicURL: "https://kista.example"},
		up: &upstream.Service{Store: st, Releases: rel, Blob: bs, Authz: authz.ServerAdmin{}, MaxBody: 1 << 20, MaxIngests: 4, Fetch: repoFetch{},
			Log: slog.New(slog.DiscardHandler)},
	}
	rctx := audit.WithRequest(ctx, audit.Request{Client: "198.51.100.9", ID: "r1"})
	do := func(f func() error) func() error { return f }

	en.expect("tenants.Service.CreateTenant", do(func() error { _, err := en.ten.CreateTenant(rctx, admin, "acme", "Acme"); return err }), "tenant.create")
	// spec 0038: a tenant created with its limits
	en.expect("tenants.Service.CreateTenantWithLimits", do(func() error {
		_, err := en.ten.CreateTenantWithLimits(rctx, admin, "limited", "", map[string]int64{store.LimitChannels: 10})
		return err
	}), "tenant.create", "tenant.limits")
	en.expect("tenants.Service.AddVersion", do(func() error {
		_, err := en.ten.AddVersion(rctx, admin, "v2.0.0", "release", []string{"v1.5.6"})
		return err
	}), "version.add")
	en.expect("tenants.Service.AddVersionCAPI", do(func() error { _, err := en.ten.AddVersionCAPI(rctx, admin, "v2.0.0", "v2.0.0"); return err }), "version.c_apis")
	for _, ch := range []string{"prod", "staging"} {
		en.expect("tenants.Service.CreateChannel", do(func() error {
			_, err := en.ten.CreateChannel(rctx, admin, "acme", ch, store.ChannelSigned, "")
			return err
		}),
			"channel.create")
		en.expect("tenants.Service.SetChannelVersions", do(func() error {
			_, err := en.ten.SetChannelVersions(rctx, admin, "acme", ch, []string{"v2.0.0"}, nil)
			return err
		}), "channel.versions")
	}
	// spec 0043: the channels' order
	en.expect("tenants.Service.SetChannelOrder", do(func() error {
		_, err := en.ten.SetChannelOrder(rctx, admin, "acme", "", []store.OrderEdge{{Channel: "staging", Next: "prod"}}, "")
		return err
	}), "channel.order")
	en.expect("tenants.Service.SetTenantState", do(func() error {
		_, err := en.ten.SetTenantState(rctx, admin, "acme", store.TenantSuspended, 0)
		return err
	}),
		"tenant.suspend")
	en.expect("tenants.Service.SetTenantState", do(func() error { _, err := en.ten.SetTenantState(rctx, admin, "acme", store.TenantActive, 0); return err }),
		"tenant.resume")
	// spec 0038: the tenant's limits changed
	en.expect("tenants.Service.SetTenantLimits", do(func() error {
		_, _, err := en.ten.SetTenantLimits(rctx, admin, "acme", map[string]int64{store.LimitChannels: 50}, "")
		return err
	}), "tenant.limits")
	// keys
	var keyIDs []string
	for _, f := range []string{"a.pem", "b.pem", "s.pem"} {
		if err := signer.GenerateKeyFile(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	en.expect("keys.Service.Add", do(func() error {
		k, err := en.ks.Add(rctx, admin, "acme", "prod", "file:a.pem", true)
		keyIDs = append(keyIDs, k.ID)
		return err
	}), "key.add")
	en.expect("keys.Service.Add", do(func() error { _, err := en.ks.Add(rctx, admin, "acme", "staging", "file:s.pem", true); return err }), "key.add")
	en.expect("keys.Service.Add", do(func() error {
		k, err := en.ks.Add(rctx, admin, "acme", "prod", "file:b.pem", false)
		keyIDs = append(keyIDs, k.ID)
		return err
	}), "key.add")
	// identity
	en.expect("tenants.AuthAdmin.AddIssuer", do(func() error {
		_, err := en.adm.AddIssuer(rctx, admin, "acme", store.Issuer{Name: "gone", URL: idpURL})
		return err
	}), "issuer.add")
	en.expect("tenants.AuthAdmin.RemoveIssuer", do(func() error { return en.adm.RemoveIssuer(rctx, admin, "acme", "gone", "") }), "issuer.remove")
	en.expect("tenants.AuthAdmin.AddIssuer", do(func() error {
		_, err := en.adm.AddIssuer(rctx, admin, "acme", store.Issuer{Name: "corp", URL: idpURL, RequiredClaims: map[string]string{"tid": "t1"}})
		return err
	}), "issuer.add")
	en.expect("tenants.AuthAdmin.AddAudience", do(func() error { return en.adm.AddAudience(rctx, admin, "acme", "api://acme") }), "audience.add")
	en.expect("tenants.AuthAdmin.SetConsoleClient", do(func() error {
		_, err := en.adm.SetConsoleClient(rctx, admin, "acme", "corp", "", store.ConsoleClient{ClientID: "kista-console",
			Scopes: []string{"openid"}, Audience: "api://acme"})
		return err
	}), "issuer.console.set")
	en.expect("tenants.AuthAdmin.RemoveConsoleClient", do(func() error { return en.adm.RemoveConsoleClient(rctx, admin, "acme", "corp", "") }),
		"issuer.console.remove")
	en.expect("tenants.AuthAdmin.RemoveAudience", do(func() error { return en.adm.RemoveAudience(rctx, admin, "acme", "api://acme") }), "audience.remove")
	var grant string
	en.expect("tenants.AuthAdmin.AddGrant", do(func() error {
		g, err := en.adm.AddGrant(rctx, admin, "acme", "subject:corp|alice", []string{"audit"}, tenants.GrantOn{})
		grant = g.ID
		return err
	}), "grant.add")
	en.expect("tenants.AuthAdmin.RemoveGrant", do(func() error { return en.adm.RemoveGrant(rctx, admin, "acme", grant) }), "grant.remove")
	// extension groups (spec 0017)
	en.expect("tenants.AuthAdmin.CreatePackageGroup", do(func() error {
		_, err := en.adm.CreatePackageGroup(rctx, admin, "acme", "platform", "hugr")
		return err
	}), "extension_group.add")
	en.expect("tenants.AuthAdmin.SetPackageGroupDescription", do(func() error {
		_, err := en.adm.SetPackageGroupDescription(rctx, admin, "acme", "platform", "the hugr platform", 0)
		return err
	}), "extension_group.change")
	en.expect("tenants.AuthAdmin.ChangePackageGroupMembers", do(func() error {
		_, _, err := en.adm.ChangePackageGroupMembers(rctx, admin, "acme", "platform", "", []string{"tresor", "acl"}, nil)
		return err
	}), "extension_group.members")
	en.expect("tenants.AuthAdmin.AddGrant", do(func() error {
		g, err := en.adm.AddGrant(rctx, admin, "acme", "subject:corp|alice", []string{"install"}, tenants.GrantOn{PackageGroup: "platform"})
		grant = g.ID
		return err
	}), "grant.add")
	en.expect("tenants.AuthAdmin.RemoveGrant", do(func() error { return en.adm.RemoveGrant(rctx, admin, "acme", grant) }), "grant.remove")
	en.expect("tenants.AuthAdmin.RemovePackageGroup", do(func() error { return en.adm.RemovePackageGroup(rctx, admin, "acme", "platform", 0) }),
		"extension_group.members", "extension_group.remove")
	var pubKey string // spec 0053 phase 5a-3: the tenant's publisher keys
	en.expect("tenants.AuthAdmin.AddPublisherKey", do(func() error {
		k, err := en.adm.AddPublisherKey(rctx, admin, "acme", publisherKeyLine, time.Now().Add(24*time.Hour))
		pubKey = k.ID
		return err
	}), "publisher.key.add")
	en.expect("tenants.AuthAdmin.RemovePublisherKey", do(func() error {
		_, err := en.adm.RemovePublisherKey(rctx, admin, "acme", pubKey, st.Now().Add(-time.Hour))
		return err
	}), "publisher.key.remove")
	// releases
	// spec 0053 phase 4d: an upload lands in the catalogue, a placement by hand releases it (the first
	// of a name writes its rule)
	en.expect("release.Service.AddToCatalogue", do(func() error {
		_, _, err := en.rel.AddToCatalogue(rctx, admin, "acme", bytes.NewReader(ext(t, nil, "tresor", "1.0")), release.AddOptions{Name: "tresor"})
		return err
	}), "catalogue.arrival", "catalogue.arrival")
	var relID string
	en.expect("release.Service.Place", do(func() error {
		rs, _, err := en.rel.Place(rctx, admin, "acme", "staging", "tresor", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"})
		if err == nil {
			relID = rs[0].ID
		}
		return err
	}), "source.set", "release.place")
	en.expect("release.Service.AddToCatalogue", do(func() error {
		_, _, err := en.rel.AddToCatalogue(rctx, admin, "acme", bytes.NewReader(ext(t, nil, "acl", "1.0")),
			release.AddOptions{Name: "acl", Publish: &release.Publication{Version: "1.0", Platform: "linux_amd64", Provenance: `{"run":"7"}`}})
		return err
	}), "catalogue.arrival", "catalogue.arrival")
	en.expect("release.Service.Place", do(func() error {
		_, _, err := en.rel.Place(rctx, admin, "acme", "prod", "tresor", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"})
		return err
	}), "source.set", "release.place")
	// spec 0033: a version placed by hand from the catalogue, then a newer one by the pass
	en.expect("release.Service.Place", do(func() error {
		_, _, err := en.rel.Place(rctx, admin, "acme", "prod", "acl", release.PlaceOptions{Source: "tenant:acme", Version: "1.0"})
		return err
	}), "source.set", "release.place")
	// spec 0041: an administrator's decision on the queue, and its Undo
	var decision release.DecisionView
	en.expect("release.Service.SetDecision", do(func() error {
		var err error
		decision, _, err = en.rel.SetDecision(rctx, admin, "acme", release.DecisionInput{Kind: "skip", Channel: "prod", Source: "tenant:acme",
			Name: "acl", Version: "1.0"})
		return err
	}), "decision.set")
	en.expect("release.Service.ClearDecision", do(func() error {
		return en.rel.ClearDecision(rctx, admin, "acme", decision.ID, decision.Version)
	}), "decision.clear")
	en.expect("release.Service.AddToCatalogue", do(func() error {
		_, _, err := en.rel.AddToCatalogue(rctx, admin, "acme", bytes.NewReader(ext(t, nil, "acl", "2.0")), release.AddOptions{Name: "acl"})
		return err
	}), "catalogue.arrival", "catalogue.arrival")
	en.expect("release.Service.PlaceRule", do(func() error {
		prod, err := st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			return err
		}
		n, failure, err := en.rel.PlaceRule(rctx, store.DueRule{TenantID: prod.TenantID, ChannelID: prod.ID, Name: "acl", Source: store.TenantSource(prod.TenantID), Mode: "auto"}, nil)
		if err == nil && (n != 1 || failure != "") {
			err = fmt.Errorf("placed %d: %s", n, failure)
		}
		return err
	}), "release.place")
	var entry string
	en.expect("release.Service.AddToCatalogue", do(func() error {
		b, _, err := en.rel.AddToCatalogue(rctx, admin, "acme", bytes.NewReader(ext(t, nil, "acl", "3.0")), release.AddOptions{Name: "acl"})
		entry = b.ID
		return err
	}), "catalogue.arrival", "catalogue.arrival")
	en.expect("release.Service.SetEntryMeta", do(func() error { // spec 0036
		summary := "Access control lists"
		_, err := en.rel.SetEntryMeta(rctx, admin, "acme", "", "tenant:acme", "acl", release.MetaWrite{Summary: &summary})
		return err
	}), "catalogue.meta", "catalogue.meta") // spec 0053 phase 5b-1: the tenant's own source's, told at the server too
	en.expect("release.Service.PurgeEntry", do(func() error { _, err := en.rel.PurgeEntry(rctx, admin, "acme", entry); return err }),
		"catalogue.purge", "catalogue.purge")
	// spec 0053 phase 5b-1: the server's purge of any source's build: told at the server and in the
	// source's tenant
	en.expect("release.Service.AddToCatalogue", do(func() error {
		b, _, err := en.rel.AddToCatalogue(rctx, admin, "acme", bytes.NewReader(ext(t, nil, "acl", "4.0")), release.AddOptions{Name: "acl"})
		entry = b.ID
		return err
	}), "catalogue.arrival", "catalogue.arrival")
	en.expect("release.Service.PurgeBuild", do(func() error { _, _, err := en.rel.PurgeBuild(rctx, admin, entry, true); return err }),
		"catalogue.purge", "catalogue.purge")
	// spec 0033: a channel follows a source (spec 0053 phase 5a-3: the tenant's own); the pass takes
	// its name; the follow is removed
	en.expect("release.Service.SetFollow", do(func() error {
		_, err := en.rel.SetFollow(rctx, admin, "acme", "prod", "tenant:acme", "")
		return err
	}),
		"follow.set")
	en.expect("release.Service.PlaceFollow", do(func() error {
		prod, err := st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			return err
		}
		dist, err := st.ResolveSource(ctx, "tenant:acme")
		if err != nil {
			return err
		}
		b := store.Build{Source: dist, Name: "followed", PackageVersion: "1.0", Platform: "linux_amd64", ABI: "cpp",
			DuckDBVersion: "v2.0.0", Origin: store.OriginPublication, Checked: true, CreatedBy: "test"}
		h, _, _ := extfile.HashBody(bytes.NewReader(ext(t, nil, "followed", "1.0")), 1<<30)
		b.BodyHash = h.String()
		if err := st.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, prod.TenantID, &b) }); err != nil {
			return err
		}
		_, _, err = en.rel.PlaceFollow(rctx, store.DueFollow{TenantID: prod.TenantID, ChannelID: prod.ID, Source: dist}, nil)
		return err
	}), "source.set", "release.place")
	en.expect("release.Service.RemoveFollow", do(func() error { return en.rel.RemoveFollow(rctx, admin, "acme", "prod", "tenant:acme") }),
		"follow.clear")
	// spec 0041: the follow's rule acts as manual now: a newer version waits, and the placement pass
	// tells of it (the pass is no service method: not run again on a deleting tenant)
	{
		prod, err := st.GetChannel(ctx, "acme", "prod")
		if err != nil {
			t.Fatal(err)
		}
		dist, err := st.ResolveSource(ctx, "tenant:acme")
		if err != nil {
			t.Fatal(err)
		}
		b := store.Build{Source: dist, Name: "followed", PackageVersion: "1.1", Platform: "linux_amd64", ABI: "cpp",
			DuckDBVersion: "v2.0.0", Origin: store.OriginPublication, Checked: true, CreatedBy: "test"}
		h, _, _ := extfile.HashBody(bytes.NewReader(ext(t, nil, "followed", "1.1")), 1<<30)
		b.BodyHash = h.String()
		if err := st.InTx(ctx, "", func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, prod.TenantID, &b) }); err != nil {
			t.Fatal(err)
		}
		before := en.count()
		(&release.Placer{Service: en.rel, Holder: "coverage", Log: slog.New(slog.DiscardHandler)}).Once(rctx, true)
		evs := en.newest(en.count() - before)
		if len(evs) != 1 || evs[0].Kind != "source.waiting" || evs[0].Subject != "channel:prod/ext:followed" || evs[0].Actor != "system:placement" {
			t.Fatalf("the pass's tell: %+v", evs)
		}
	}
	// spec 0053 phase 5b-1: a version of the tenant's own source taken back by the server (a version
	// nothing adds later), lifted (the server's alone), taken back again, and again with a new reason:
	// told in the tenant and at the server
	en.expect("release.Service.TakeBack", do(func() error {
		_, err := en.rel.TakeBack(rctx, admin, "", "tenant:acme", "", "geo", "0.1", "CVE-2026-0001")
		return err
	}), "catalogue.withdrawn", "catalogue.withdrawn")
	en.expect("release.Service.LiftTakeBack", do(func() error {
		_, err := en.rel.LiftTakeBack(rctx, admin, "tenant:acme", "", "geo", "0.1")
		return err
	}), "catalogue.lift", "catalogue.lift")
	en.expect("release.Service.TakeBack", do(func() error {
		_, err := en.rel.TakeBack(rctx, admin, "", "tenant:acme", "", "geo", "0.1", "CVE-2026-0001")
		return err
	}), "catalogue.withdrawn", "catalogue.withdrawn")
	en.expect("release.Service.TakeBack", do(func() error {
		_, err := en.rel.TakeBack(rctx, admin, "", "tenant:acme", "", "geo", "0.1", "CVE-2026-0002")
		return err
	}), "catalogue.withdrawn", "catalogue.withdrawn")
	en.expect("release.Service.SetChannelHold", do(func() error { _, err := en.rel.SetChannelHold(rctx, admin, "acme", "prod", time.Hour); return err }),
		"catalogue.hold")
	en.expect("release.Service.SetChannelHold", do(func() error { _, err := en.rel.SetChannelHold(rctx, admin, "acme", "prod", 0); return err }),
		"catalogue.hold")
	en.expect("release.Service.SetSource", do(func() error {
		_, err := en.rel.SetSource(rctx, admin, "acme", "prod", "parquet", "tenant:acme", "")
		return err
	}), "source.set")
	en.expect("release.Service.ClearSource", do(func() error { return en.rel.ClearSource(rctx, admin, "acme", "prod", "parquet") }), "source.clear")
	for _, c := range []release.Change{release.SetPrivate, release.SetPublic, release.MakeCurrent, release.Deprecate, release.Activate,
		release.Restore, release.Yank} {
		kind := map[release.Change]audit.Kind{release.SetPrivate: "release.private", release.SetPublic: "release.public",
			release.MakeCurrent: "release.current", release.Deprecate: "release.deprecate", release.Activate: "release.activate",
			release.Restore: "release.restore", release.Yank: "release.yank"}[c]
		if c == release.Restore { // spec 0042: retired as the retention pass does (its events are the pass's)
			ch, err := st.GetChannel(ctx, "acme", "staging")
			if err != nil {
				t.Fatal(err)
			}
			if err := st.InTx(ctx, "", func(tx *store.Tx) error {
				r, err := tx.GetRelease(ctx, ch.ID, relID)
				if err != nil {
					return err
				}
				return tx.RetireRelease(ctx, &r, "system:release-retention")
			}); err != nil {
				t.Fatal(err)
			}
		}
		en.expect("release.Service.Apply", do(func() error {
			_, err := en.rel.Apply(rctx, admin, "acme", "staging", "tresor", relID, c, 0)
			return err
		}), kind)
	}
	en.expect("release.Service.Purge", do(func() error {
		_, err := en.rel.Purge(rctx, admin, "acme", "staging", "tresor", relID, 0) // yanked just above
		return err
	}), "release.purge")
	body := ext(t, nil, "blocked", "1.0")
	h, _, _ := extfile.HashBody(bytes.NewReader(body[:len(body)-extfile.SignatureSize]), 1<<30)
	en.expect("release.Service.Block", do(func() error { _, _, err := en.rel.Block(rctx, admin, "acme", h.String(), "CVE"); return err }), "block.add")
	en.expect("release.Service.Unblock", do(func() error { return en.rel.Unblock(rctx, admin, "acme", h.String()) }), "block.remove")
	// spec 0042: retention: the tenant's default and a channel's own, a pin and its removal, the pass
	// (retiring, then purging past a grace of 0), the line act, and the reads
	for i, v := range []string{"1.0", "2.0", "3.0"} {
		kinds := []audit.Kind{"release.place"}
		if i == 0 {
			kinds = append(kinds, "source.set")
		}
		en.expect("release.Service.AddToCatalogue", do(func() error {
			_, _, err := en.rel.AddToCatalogue(rctx, admin, "acme", bytes.NewReader(ext(t, nil, "geo", v)), release.AddOptions{Name: "geo"})
			return err
		}), "catalogue.arrival", "catalogue.arrival")
		en.expect("release.Service.Place", do(func() error {
			_, _, err := en.rel.Place(rctx, admin, "acme", "prod", "geo", release.PlaceOptions{Source: "tenant:acme", Version: v})
			return err
		}), kinds...)
	}
	one, zero := 1, time.Duration(0)
	en.expect("release.Service.SetTenantRetention", do(func() error {
		_, err := en.rel.SetTenantRetention(rctx, admin, "acme", store.RetentionRule{Keep: &one}, "")
		return err
	}), "retention.set")
	en.expect("release.Service.SetChannelRetention", do(func() error {
		_, err := en.rel.SetChannelRetention(rctx, admin, "acme", "prod", store.RetentionRule{Grace: &zero}, "")
		return err
	}), "retention.set")
	var pin store.RetentionPin
	en.expect("release.Service.Pin", do(func() error {
		var err error
		pin, _, err = en.rel.Pin(rctx, admin, "acme", "prod", store.RetentionPin{Name: "geo", PackageVersion: "1.0", Reason: "LTS"})
		return err
	}), "retention.pin")
	en.expect("release.Service.Unpin", do(func() error { return en.rel.Unpin(rctx, admin, "acme", "prod", pin.ID) }), "retention.unpin")
	en.expect("release.Service.TenantRetention", do(func() error { _, err := en.rel.TenantRetention(rctx, admin, "acme"); return err }))
	en.expect("release.Service.ChannelRetention", do(func() error { _, err := en.rel.ChannelRetention(rctx, admin, "acme", "prod"); return err }))
	en.expect("release.Service.RetentionPlan", do(func() error { _, err := en.rel.RetentionPlan(rctx, admin, "acme", "prod", "", 0); return err }))
	en.expect("release.Service.Pins", do(func() error { _, err := en.rel.Pins(rctx, admin, "acme", "prod", "", "", 10); return err }))
	geoCh, _ := st.GetChannel(ctx, "acme", "prod")
	en.expect("release.Service.RetainChannel", do(func() error { _, err := en.rel.RetainChannel(rctx, geoCh.ID, nil); return err }),
		"release.retire", "release.retire", "release.retire", "retention.run") // acl 1.0, geo 1.0 and 2.0
	en.expect("release.Service.RetainChannel", do(func() error { _, err := en.rel.RetainChannel(rctx, geoCh.ID, nil); return err }),
		"release.purge", "release.purge", "release.purge", "retention.run") // past a grace of 0
	en.expect("release.Service.SetChannelRetention", do(func() error {
		_, err := en.rel.SetChannelRetention(rctx, admin, "acme", "prod", store.RetentionRule{Keep: new(int)}, "") // none: the pass does nothing
		return err
	}), "retention.set")
	en.expect("release.Service.RetireLine", do(func() error {
		_, err := en.rel.RetireLine(rctx, admin, "acme", "prod", "v2.0.0", "geo")
		return err
	}), "release.retire", "retention.line")
	// key rotation: activate, re-sign (the serving key moves), retire the old one
	en.ks.MinTrusted, en.ks.MinDemoted = 0, 0
	en.expect("keys.Service.Activate", do(func() error { _, err := en.ks.Activate(rctx, admin, "acme", "prod", keyIDs[1], 0, false); return err }), "key.activate")
	prod, _ := st.GetChannel(ctx, "acme", "prod")
	en.expect("release.Service.Resign", do(func() error { _, _, err := en.rel.Resign(rctx, prod.ID, nil); return err }), "key.resign")
	en.expect("keys.Service.Retire", do(func() error { _, err := en.ks.Retire(rctx, admin, "acme", "prod", keyIDs[0], 0, false); return err }), "key.retire")
	// spec 0052: a release under a name DuckDB has records nothing more than any other
	en.expect("release.Service.AddToCatalogue", do(func() error {
		_, _, err := en.rel.AddToCatalogue(rctx, admin, "acme", bytes.NewReader(ext(t, nil, "json", "9.0")), release.AddOptions{Name: "json"})
		return err
	}), "catalogue.arrival", "catalogue.arrival")
	en.expect("release.Service.Place", do(func() error {
		_, _, err := en.rel.Place(rctx, admin, "acme", "prod", "json", release.PlaceOptions{Source: "tenant:acme", Version: "9.0"})
		return err
	}), "source.set", "release.place")
	// upstreams (spec 0053 phase 5b-6: the server's, a channel of any tenant following one)
	follow := func(channel, up string) {
		en.expect("release.Service.SetFollow", do(func() error {
			_, err := en.rel.SetFollow(rctx, admin, "acme", channel, "upstream:"+up, "")
			return err
		}), "follow.set")
	}
	en.expect("upstream.Service.Add", do(func() error {
		_, err := en.up.Add(rctx, admin, upstream.Spec{Name: "core", Kind: store.UpstreamCore,
			Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "parquet"}}})
		return err
	}), "upstream.add")
	follow("staging", "core")
	for _, c := range []struct {
		name string
		op   func() error
	}{
		{"PutEntry", func() error {
			_, err := en.up.PutEntry(rctx, admin, "core", store.UpstreamEntry{Name: "inet"})
			return err
		}},
		{"RemoveEntry", func() error { return en.up.RemoveEntry(rctx, admin, "core", "inet") }},
		{"AddPlatform", func() error { return en.up.AddPlatform(rctx, admin, "core", "osx_arm64") }},
		{"RemovePlatform", func() error { return en.up.RemovePlatform(rctx, admin, "core", "osx_arm64") }},
		{"Set", func() error { _, err := en.up.Set(rctx, admin, "core", store.Public, "", 0); return err }},
		{"SetFetchMode", func() error {
			_, err := en.up.SetFetchMode(rctx, admin, "core", store.FetchLazy, 0)
			return err
		}},
		{"SetDuckDBVersions", func() error {
			vs, err := en.ten.ListVersions(rctx)
			if err == nil && len(vs) > 0 {
				_, err = en.up.SetDuckDBVersions(rctx, admin, "core", []string{vs[0].Name}, 0)
			}
			return err
		}},
	} {
		en.expect("upstream.Service."+c.name, c.op, "upstream.change")
	}
	en.expect("upstream.Service.Add", do(func() error {
		_, err := en.up.Add(rctx, admin, upstream.Spec{Name: "repo", Kind: store.UpstreamRepo, Prefix: "https://repo.example",
			Keys: []string{repoFingerprint}, Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "zzz"}}})
		return err
	}), "upstream.add")
	follow("prod", "repo")
	other := "sha256:" + strings.Repeat("ab", 32)
	en.expect("upstream.Service.AddKey", do(func() error { return en.up.AddKey(rctx, admin, "repo", other) }), "upstream.change")
	en.expect("upstream.Service.RemoveKey", do(func() error { return en.up.RemoveKey(rctx, admin, "repo", other) }), "upstream.change")
	creds, err := credential.New([]config.Credential{{Name: "repo-token", Prefixes: []string{"https://repo.example"},
		Kind: "token_file", TokenFile: "/nonexistent"}}, credential.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	en.up.Credentials = credential.Configured(creds)
	en.expect("upstream.Service.SetCredential", do(func() error {
		_, err := en.up.SetCredential(rctx, admin, "repo", "repo-token", 0)
		return err
	}), "upstream.change")
	en.expect("upstream.Service.Remove", do(func() error { return en.up.Remove(rctx, admin, "core", 0) }), "upstream.remove",
		"follow.clear") // the channel it was made in followed it
	// licences (spec 0012): an import, its visibility, its removal
	licKey, err := vectors.LoadKey("../license/testdata", vectors.TrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storetest.LicenseKey(ctx, st, en.tenantID(), "tresor", store.KeySourceTenant, "", &licKey.PublicKey); err != nil {
		t.Fatal(err)
	}
	lic := &licenses.Service{Store: st, Authz: authz.ServerAdmin{}, Enabled: true, Log: slog.New(slog.DiscardHandler)}
	licTok := vectors.Sign(licKey, vectors.Header(licKey), fmt.Sprintf(
		`{"v":1,"iss":"https://issuer.example","jti":"l1","sub":"acme","ext":"tresor","plan":"pro","iat":%d,"exp":%d}`,
		base.Unix()-60, base.Unix()+30*86400))
	// spec 0035: each write names the licence's entry
	en.expect("licenses.Service.Import", do(func() error {
		_, err := lic.Import(rctx, admin, "acme", "", "tenant:acme", licTok, licenses.Create)
		return err
	}), "license.import")
	en.expect("licenses.Service.SetVisibility", do(func() error {
		_, err := lic.SetVisibility(rctx, admin, "acme", "", "tresor", "tenant:acme", store.Public, 0)
		return err
	}), "license.change")
	en.expect("licenses.Service.Remove", do(func() error { return lic.Remove(rctx, admin, "acme", "", "tresor", "tenant:acme", 0) }),
		"license.remove")
	en.expect("upstream.Service.Add", do(func() error {
		_, err := en.up.Add(rctx, admin, upstream.Spec{Name: "offline", Kind: store.UpstreamCore, Mode: store.ModeBundle, Visibility: store.Public,
			Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "inet"}}})
		return err
	}), "upstream.add")
	follow("staging", "offline")
	en.expect("upstream.Service.ResetBundle", do(func() error { _, err := en.up.ResetBundle(rctx, admin, "offline"); return err }),
		"bundle.reset")
	// spec 0053 phase 5b-3: a server row in the offline upstream's entry (as a bundle's import writes
	// one), made public and removed by a server administrator, told at the server
	offline, err := en.up.Get(rctx, admin, "offline")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InTx(ctx, "", func(tx *store.Tx) error {
		l := store.License{PackageType: pkgtype.Default, Name: "inet", Entry: store.UpstreamSource(offline.ID), LicenseID: "l2",
			Issuer: "https://issuer.example", HolderID: "acme", Plan: "pro", Token: licTok, Key: "k", IssuedAt: 1, ExpiresAt: 2,
			GraceUntil: base.Unix() + 86400, Visibility: store.Private, Actor: "system:licenses"}
		return tx.PutLicense(ctx, &l, 0)
	}); err != nil {
		t.Fatal(err)
	}
	en.expect("licenses.Service.ServerSetVisibility", do(func() error {
		_, err := lic.ServerSetVisibility(rctx, admin, "", "inet", "upstream:"+offline.Name, store.Public, 0)
		return err
	}), "license.change", "license.change") // at the server and in the tenant whose sources hold the entry
	en.expect("licenses.Service.ServerRemove", do(func() error {
		return lic.ServerRemove(rctx, admin, "", "inet", "upstream:"+offline.Name, 0)
	}), "license.remove", "license.remove")
	en.expect("tenants.Service.CreatePassthrough", do(func() error {
		_, err := en.ten.CreatePassthrough(rctx, admin, "acme", "autoload", "offline")
		return err
	}), "channel.create", "follow.set")
	// attachments (spec 0011): on acl's body, then on it blocked
	att := &attachment.Service{Store: st, Blob: bs, Authz: authz.ServerAdmin{}}
	aclBody := ext(t, nil, "acl", "1.0")
	ah, _, _ := extfile.HashBody(bytes.NewReader(aclBody[:len(aclBody)-extfile.SignatureSize]), 1<<30)
	acme := attachment.Scope{Tenant: "acme"}
	notes := func() (store.Attachment, error) {
		return att.Attach(rctx, admin, acme, pkgtype.Of("acl"), attachment.AttachInput{BodyHash: ah.String(), Kind: store.KindNotes,
			MediaType: attachment.Markdown, Title: "Notes", Content: []byte("# checked")})
	}
	// spec 0053 phase 5b-2: the OS writes as the server, told at the server and in the source's tenant
	var doc store.Attachment
	en.expect("attachment.Service.Attach", do(func() (err error) { doc, err = notes(); return err }), "attachment.add", "attachment.add")
	en.expect("attachment.Service.SetVisibility", do(func() error {
		_, err := att.SetVisibility(rctx, admin, acme, pkgtype.Of("acl"), doc.ID, store.VisibleReaders, doc.Version)
		return err
	}), "attachment.change", "attachment.change")
	en.expect("attachment.Service.SetTenantDocuments", do(func() error {
		_, _, err := att.SetTenantDocuments(rctx, admin, "acme", "tenant:acme", pkgtype.Of("geo"))
		return err
	}), "documents.set", "documents.set") // in the tenant and at the server (the source's tenant is the tenant)
	en.expect("attachment.Service.ClearTenantDocuments", do(func() error {
		return att.ClearTenantDocuments(rctx, admin, "acme", "tenant:acme", pkgtype.Of("geo"))
	}), "documents.clear", "documents.clear")
	// the server's credential rows (spec 0053 phase 5b-4): each write a server event, with the members
	// its event holds
	rowsSvc := &credential.Service{Store: st, Authz: authz.ServerAdmin{}, ClientKey: func() bool { return true }}
	credSpec := credential.Spec{Name: "enterest", TokenURL: "https://idp.example/oauth2/token", ClientID: "client-1", Scope: "install",
		Prefix: "https://source.example/acme"}
	en.expect("credential.Service.Add", do(func() error {
		_, err := rowsSvc.Add(rctx, admin, credSpec)
		return err
	}), "credential.add")
	if ev := en.newest(1)[0]; ev.Subject != "credential:enterest" || ev.TenantID != audit.ServerTenant ||
		!strings.Contains(ev.Data, `"token_url":"https://idp.example/oauth2/token"`) || !strings.Contains(ev.Data, `"allow_public":false`) {
		t.Errorf("a credential's event: %s %s %s", ev.TenantID, ev.Subject, ev.Data)
	}
	credSpec.ClientID, credSpec.Audience, credSpec.AllowPublic = "client-2", "aud", true
	en.expect("credential.Service.Put", do(func() error {
		_, err := rowsSvc.Put(rctx, admin, credSpec, 0)
		return err
	}), "credential.change")
	if ev := en.newest(1)[0]; !strings.Contains(ev.Data, `"changed":["client_id","audience","allow_public"]`) {
		t.Errorf("a change names the members that moved: %s", ev.Data)
	}
	en.expect("credential.Service.Remove", do(func() error { return rowsSvc.Remove(rctx, admin, "enterest", 0) }), "credential.remove")
	en.expect("attachment.Service.Remove", do(func() error { return att.Remove(rctx, admin, acme, pkgtype.Of("acl"), doc.ID) }),
		"attachment.remove", "attachment.remove")
	en.expect("release.Service.Block", do(func() error { _, _, err := en.rel.Block(rctx, admin, "acme", ah.String(), "CVE"); return err }), "block.add")
	// spec 0019, the race: a deletion that starts after an operation's checks, before its first
	// transaction; the operation is refused as a deleting tenant, or writes nothing
	serverWide := map[string]bool{"tenants.Service.CreateTenant": true, "tenants.Service.CreateTenantWithLimits": true, "tenants.Service.AddVersion": true, "tenants.Service.AddVersionCAPI": true,
		// spec 0053 phase 5b-1: any source's build, a deleting tenant's included; the server's take-backs
		// and lifts (the ops above take its route) reach a deleting tenant's source, told at the server
		"release.Service.PurgeBuild": true, "release.Service.TakeBack": true, "release.Service.LiftTakeBack": true,
		// spec 0053 phase 5b-3: the server rows, which are no tenant's
		"licenses.Service.ServerSetVisibility": true, "licenses.Service.ServerRemove": true,
		// spec 0053 phase 5b-4: the server's credential rows
		"credential.Service.Add": true, "credential.Service.Put": true, "credential.Service.Remove": true,
		// spec 0053 phase 5b-6: the upstreams are the server's
		"upstream.Service.Add": true, "upstream.Service.PutEntry": true, "upstream.Service.RemoveEntry": true,
		"upstream.Service.AddPlatform": true, "upstream.Service.RemovePlatform": true, "upstream.Service.Set": true,
		"upstream.Service.SetFetchMode": true, "upstream.Service.SetDuckDBVersions": true, "upstream.Service.AddKey": true,
		"upstream.Service.RemoveKey": true, "upstream.Service.SetCredential": true, "upstream.Service.Remove": true,
		"upstream.Service.ResetBundle": true}
	tid := en.tenantID()
	chans, err := st.ListChannels(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	var chanIDs []string
	for _, c := range chans {
		chanIDs = append(chanIDs, c.ID)
	}
	rows := func() map[string]int64 {
		r, err := store.TenantRows(ctx, st, tid, chanIDs)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	refused := 0
	for _, o := range en.ops {
		if serverWide[o.name] || o.name == "tenants.Service.Delete" {
			continue
		}
		before, evs := rows(), en.count()
		store.SetTxHook(func() {
			store.SetTxHook(nil)
			// as StartDeletion does: the tenant closed, its own source removed (spec 0053 phase 5a-4: the
			// deletion fence; phase 5b-6: the upstreams are no tenant's)
			if err := store.ExecRaw(ctx, st, "UPDATE tenants SET deleting_at = ? WHERE id = ?", store.TimeArg(st, base), tid); err != nil {
				t.Error(err)
			}
			if err := store.ExecRaw(ctx, st, "UPDATE sources SET removed_at = ? WHERE kind = 'tenant' AND id = ? AND removed_at IS NULL", store.TimeArg(st, base), tid); err != nil {
				t.Error(err)
			}
		})
		err := o.op()
		store.SetTxHook(nil)
		if err := store.ExecRaw(ctx, st, "UPDATE tenants SET deleting_at = NULL WHERE id = ?", tid); err != nil {
			t.Fatal(err)
		}
		if err := store.ExecRaw(ctx, st, "UPDATE sources SET removed_at = NULL WHERE kind = 'tenant' AND id = ? AND removed_at = ?", tid, store.TimeArg(st, base)); err != nil {
			t.Fatal(err)
		}
		after := rows()
		if errors.Is(err, store.ErrDeleting) {
			refused++
		}
		for table, n := range after {
			if n != before[table] {
				t.Errorf("%s, its tenant closed before its transaction: %s changed from %d to %d rows (%v)", o.name, table, before[table], n, err)
			}
		}
		if n := en.count(); n != evs {
			t.Errorf("%s, its tenant closed before its transaction: %d events (%v)", o.name, n-evs, err)
		}
	}
	if refused == 0 {
		t.Error("no operation met the deletion in its transaction")
	}

	// spec 0019: once the tenant's deletion started, every write to it is refused as a deleting
	// tenant and changes nothing; the server-wide ones are not the tenant's
	en.expect("tenants.Service.SetTenantState", do(func() error {
		_, err := en.ten.SetTenantState(rctx, admin, "acme", store.TenantSuspended, 0)
		return err
	}), "tenant.suspend")
	en.expect("tenants.Service.Delete", do(func() error { _, _, err := en.ten.Delete(rctx, admin, "acme", 0, 0); return err }), "tenant.delete")
	before := en.count()
	for _, o := range en.ops {
		if serverWide[o.name] {
			continue
		}
		err := o.op()
		var refusal *tenants.Refusal
		switch {
		case o.name == "tenants.Service.Delete":
			if !errors.As(err, &refusal) {
				t.Errorf("deleting a deleting tenant again: %v", err)
			}
		case !errors.Is(err, store.ErrDeleting):
			t.Errorf("%s on a deleting tenant: %v", o.name, err)
		}
	}
	if after := en.count(); after != before {
		t.Errorf("writes refused on a deleting tenant still wrote %d events", after-before)
	}
	// every registered writer ran (Ingest, PlaceArrivals, RunUpstream, Import and Export: in internal/upstream's
	// tests, which check their events)
	elsewhere := map[string]bool{"release.Service.Ingest": true, "upstream.Service.RunUpstream": true,
		"release.Service.PlaceArrivals": true, // spec 0053 phase 4b: a run's, a fetch's or an import's placements
		"release.Service.PlaceBuild":    true, // spec 0053 phase 4c: a publication's placements, in internal/api's tests
		"upstream.Service.Import":       true, "upstream.Service.Export": true,
		"upstream.Service.CreateUpload": true, "upstream.Service.CompleteUpload": true, "upstream.Service.AbortUpload": true,
		// the relay and the expiry pass: in internal/upstream's licence tests
		"licenses.Service.RunUpstream": true, "licenses.Service.ExpireOnce": true}
	for svc, ms := range writes {
		for m, kinds := range ms {
			if kinds != nil && !en.hit[svc+"."+m] && !elsewhere[svc+"."+m] {
				t.Errorf("%s.%s is registered as writing but never run here", svc, m)
			}
		}
	}
	// the request's facts reach the events; no secret field does
	for _, e := range en.all() {
		if e.Request != "r1" && e.Actor != "system:resign" {
			t.Errorf("%s: request %q", e.Kind, e.Request)
		}
		if e.Kind == "key.add" && bytes.Contains([]byte(e.Data), []byte("a.pem")) {
			t.Errorf("a signer reference in an event: %s", e.Data)
		}
		if e.Kind == "key.add" && !bytes.Contains([]byte(e.Data), []byte(`"protection":"file"`)) {
			t.Errorf("key.add without the key's protection (spec 0026): %s", e.Data)
		}
		if e.Actor != "system:resign" && e.Client != "198.51.100.0/24" {
			t.Errorf("%s: client %q", e.Kind, e.Client)
		}
	}
}

type namedOp struct {
	name string
	op   func() error
}

// repoFetch serves a repository upstream's .well-known file with one key.
type repoFetch struct{}

var repoKey, _ = rsa.GenerateKey(rand.Reader, 2048)

var repoFingerprint = extfile.Fingerprint(&repoKey.PublicKey)

func (repoFetch) Get(_ context.Context, url string) ([]byte, http.Header, error) {
	der, _ := x509.MarshalPKIXPublicKey(&repoKey.PublicKey)
	b, _ := json.Marshal(map[string]any{"signature_keys": []string{base64.StdEncoding.EncodeToString(der)}})
	return b, http.Header{}, nil
}

func (repoFetch) Download(context.Context, string, egress.DownloadOptions, io.Writer) (egress.Download, error) {
	return egress.Download{}, egress.ErrNotFound
}

func (repoFetch) PortAllowed(uint16) bool { return true }

func (repoFetch) PostJSON(context.Context, string, http.Header, []byte, int64) ([]byte, error) {
	return nil, egress.ErrNotFound
}
