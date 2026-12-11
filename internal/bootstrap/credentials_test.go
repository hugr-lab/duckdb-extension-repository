package bootstrap_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bootstrap"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

// withCredentials gives the env the server's credential rows (a client key configured) and the file's
// entries files, and the upstream service, when the env has one, a resolver reading both.
func (en *env) withCredentials(t *testing.T, files ...config.Credential) {
	t.Helper()
	reg, err := credential.New(files, credential.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	rows := &credential.Rows{Store: en.st, Log: slog.New(slog.DiscardHandler)}
	en.d.Credentials = &credential.Service{Store: en.st, Authz: authz.ServerAdmin{}, Configured: reg, ClientKey: func() bool { return true },
		Rows: rows, Log: slog.New(slog.DiscardHandler)}
	if en.d.Upstreams != nil {
		en.d.Upstreams.Credentials = &credential.Resolver{Configured: reg, Rows: rows}
	}
}

// vendorRow is a credential row covering the source's prefix.
func vendorRow() config.BootstrapCredential {
	return config.BootstrapCredential{Name: "vendor", Prefix: "https://up.example/vendor/", TokenURL: "https://login.example/oauth2/token",
		ClientID: "kista-mirror", Scope: "repo.read"}
}

// itemIndex is where the plan lists an item, -1 when it does not.
func itemIndex(p bootstrap.Plan, kind, name string) int {
	return slices.IndexFunc(p.Items, func(i bootstrap.Item) bool { return i.Kind == kind && i.Name == name })
}

// Spec 0053 phase 5c-6 (P39): the section's credential rows are the server's, made through credential
// add before the upstreams, each with its server event as system:bootstrap; the section's upstream
// naming its row is planned (checked without it, since it does not exist yet) and made after it,
// naming it. Re-armed, a row with the section's members is the same; one changed since (over the API)
// is refused, nothing written.
func TestBootstrapCredentials(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, fp := newSource(t)
			b := en.withUpstreams(t, src, fp)
			en.withCredentials(t)
			b.Credentials = []config.BootstrapCredential{vendorRow()}
			b.Upstreams[1].Credential = "vendor"
			res, err := bootstrap.Run(ctx, en.d, b, serveOpts)
			if err != nil || !res.Applied || planned(res.Plan, "credential", "vendor") != bootstrap.Create ||
				planned(res.Plan, "upstream", "vendor") != bootstrap.Create {
				t.Fatalf("apply: %+v %v", res.Plan.Items, err)
			}
			if itemIndex(res.Plan, "credential", "vendor") > itemIndex(res.Plan, "upstream", "vendor") {
				t.Fatalf("the row is planned after the upstream naming it: %v", res.Plan.Items)
			}
			row, err := en.st.GetCredential(ctx, "vendor")
			if err != nil || row.Prefix != "https://up.example/vendor/" || row.TokenURL != "https://login.example/oauth2/token" ||
				row.ClientID != "kista-mirror" || row.Scope != "repo.read" || row.AllowPublic || row.CreatedBy != "system:bootstrap" {
				t.Fatalf("the row: %+v %v", row, err)
			}
			for _, u := range en.upstreams(t) {
				if want := map[string]string{"vendor": "vendor"}[u.Name]; u.Credential != want {
					t.Fatalf("upstream %s names %q", u.Name, u.Credential)
				}
			}
			// the row's event is the server's, before the upstream's that names it
			adds, ups := en.events(t, "credential.add"), en.events(t, "upstream.add")
			if len(adds) != 1 || adds[0].TenantID != audit.ServerTenant || adds[0].Subject != "credential:vendor" || adds[0].Actor != "system:bootstrap" {
				t.Fatalf("credential.add: %+v", adds)
			}
			for _, u := range ups {
				if u.Subject == "upstream:vendor" && u.ID < adds[0].ID {
					t.Fatalf("the upstream was made before its row: %s < %s", u.ID, adds[0].ID)
				}
			}
			var data struct{ Created map[string][]string }
			_ = json.Unmarshal([]byte(en.events(t, "bootstrap.apply")[0].Data), &data)
			if !slices.Equal(data.Created["credential"], []string{"vendor"}) {
				t.Fatalf("bootstrap.apply's created: %v", data.Created)
			}

			// re-armed: the row is the same (in a tenant the bootstrap made, now one that exists: -adopt)
			cli := bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Adopt: true, Retry: 1}
			must(t, func() error { return bootstrap.Rearm(ctx, en.d, authz.OSActor()) })
			if res, err := bootstrap.Run(ctx, en.d, b, cli); err != nil || !res.Applied || planned(res.Plan, "credential", "vendor") != bootstrap.Same ||
				res.Plan.Changes() {
				t.Fatalf("the same: %+v %v", res.Plan.Items, err)
			}
			// changed since, over the API: refused, nothing written (the bootstrap never changes a row)
			sp := vendorRow().Spec()
			sp.Scope = "repo.write"
			must(t, func() error { _, err := en.d.Credentials.Put(ctx, authz.OSActor(), sp, 0); return err })
			must(t, func() error { return bootstrap.Rearm(ctx, en.d, authz.OSActor()) })
			res, err = bootstrap.Run(ctx, en.d, b, cli)
			if it, ok := refusal(res.Plan, "credential", "vendor"); !errors.Is(err, bootstrap.ErrRefused) || !ok ||
				it.Detail != "its scope differs: a credential row of the name exists on the server" {
				t.Fatalf("a row changed since: %v %+v", err, res.Plan.Items)
			}
			if row, err := en.st.GetCredential(ctx, "vendor"); err != nil || row.Scope != "repo.write" {
				t.Fatalf("the row: %+v %v", row, err)
			}
		})
	}
}

// Spec 0053 phase 5c-6 (P39, the trap): a section is applied once, so its credential changed later
// changes no row: serve only logs that the section changed, naming credentials, and the row stays as
// made until the API (or the console) changes it.
func TestBootstrapCredentialChangedLater(t *testing.T) {
	en := sqliteEnv(t)
	en.withCredentials(t)
	b := config.Bootstrap{Credentials: []config.BootstrapCredential{vendorRow()}}
	if res, err := bootstrap.Run(ctx, en.d, b, serveOpts); err != nil || !res.Applied {
		t.Fatalf("apply: %+v %v", res, err)
	}
	var logs bytes.Buffer
	en.d.Log = slog.New(slog.NewTextHandler(&logs, nil))
	b.Credentials[0].ClientID = "another-client"
	res, err := bootstrap.Run(ctx, en.d, b, serveOpts)
	if err != nil || !res.Already || !res.Changed || res.Applied {
		t.Fatalf("serve: %+v %v", res, err)
	}
	// a server's section names no tenant (the coordinator's review)
	if !strings.Contains(logs.String(), "the section changed after it was applied: it is not applied again; change what it made through the API "+
		"(or kista admin bootstrap -accept)") || !strings.Contains(logs.String(), "changed=credentials") || strings.Contains(logs.String(), "tenant=") {
		t.Fatalf("the warning: %s", logs.String())
	}
	if row, err := en.st.GetCredential(ctx, "vendor"); err != nil || row.ClientID != "kista-mirror" {
		t.Fatalf("the row changed: %+v %v", row, err)
	}
	// a tenant's section changed: the warning names the tenant (the coordinator's post-PR review)
	en2 := sqliteEnv(t)
	t2 := section()
	if res, err := bootstrap.Run(ctx, en2.d, t2, serveOpts); err != nil || !res.Applied {
		t.Fatalf("apply: %+v %v", res, err)
	}
	var logs2 bytes.Buffer
	en2.d.Log = slog.New(slog.NewTextHandler(&logs2, nil))
	t2.Grants = append(t2.Grants, config.BootstrapGrant{Principal: "role:entra|kista-audit", Verbs: []string{"audit"}})
	if res, err := bootstrap.Run(ctx, en2.d, t2, serveOpts); err != nil || !res.Changed {
		t.Fatalf("a tenant's section changed: %+v %v", res, err)
	}
	if !strings.Contains(logs2.String(), "tenant=acme changed=grants") {
		t.Fatalf("the tenant's warning: %s", logs2.String())
	}
	// the CLI names it, and changes nothing either
	if _, err := bootstrap.Run(ctx, en.d, b, bootstrap.Options{Actor: authz.OSActor(), Holder: "cli", Retry: 1}); !errors.Is(err, bootstrap.ErrChanged) ||
		!strings.Contains(err.Error(), "changed: credentials") {
		t.Fatalf("the CLI: %v", err)
	}
}

// Spec 0053 phase 5c-6 (P39): what credential add refuses is refused at plan time, nothing written: a
// file entry's name (one name space), no client key, a name an upstream names already (a row adopts
// no upstream), a member the service refuses, and more rows than limits.ceilings.credentials.
func TestBootstrapCredentialsRefused(t *testing.T) {
	refused := func(t *testing.T, en *env, b config.Bootstrap, name, want string) {
		t.Helper()
		res, err := bootstrap.Run(ctx, en.d, b, serveOpts)
		if it, ok := refusal(res.Plan, "credential", name); !errors.Is(err, bootstrap.ErrRefused) || !ok || !strings.Contains(it.Detail, want) {
			t.Fatalf("want %q: %v %+v", want, err, res.Plan.Items)
		}
		if _, err := en.st.GetTenant(ctx, "acme"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("written before the refusal: %v", err)
		}
		if _, err := en.st.GetBootstrap(ctx); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("recorded: %v", err)
		}
	}
	with := func(rows ...config.BootstrapCredential) config.Bootstrap {
		b := section()
		b.Credentials = rows
		return b
	}
	filed := config.Credential{Name: "filed", Prefixes: []string{"https://files.example/"}, Kind: "token_file", TokenFile: "/t"}
	t.Run("a file entry's name", func(t *testing.T) {
		en := sqliteEnv(t)
		en.withCredentials(t, filed)
		row := vendorRow()
		row.Name = "filed"
		refused(t, en, with(row), "filed", "filed is upstreams.credentials' entry")
	})
	t.Run("no client key", func(t *testing.T) {
		en := sqliteEnv(t)
		en.withCredentials(t)
		en.d.Credentials.ClientKey = nil
		refused(t, en, with(vendorRow()), "vendor", "no client key: upstreams.client_key")
	})
	t.Run("a member", func(t *testing.T) {
		en := sqliteEnv(t)
		en.withCredentials(t)
		row := vendorRow()
		row.TokenURL = "http://login.example/oauth2/token" // the configuration refuses it too
		refused(t, en, with(row), "vendor", "token_url must be https")
	})
	t.Run("an upstream names it already", func(t *testing.T) {
		en := sqliteEnv(t)
		src, fp := newSource(t)
		en.withUpstreams(t, src, fp)
		// an upstream naming a file entry the file no longer has
		orphan := config.Credential{Name: "orphan", Prefixes: []string{"https://up.example/"}, Kind: "token_file", TokenFile: "/t"}
		en.withCredentials(t, orphan)
		must(t, func() error {
			_, err := en.d.Upstreams.Add(ctx, authz.OSActor(), upstream.Spec{Name: "legacy", Kind: store.UpstreamRepo, Prefix: sourcePrefix,
				Keys: []string{fp}, Platforms: []string{"linux_amd64"}, Entries: []store.UpstreamEntry{{Name: "acl"}}, Credential: "orphan"})
			return err
		})
		en.withCredentials(t)
		row := vendorRow()
		row.Name = "orphan"
		refused(t, en, with(row), "orphan", "the upstreams legacy name it already: clear their credential first")
	})
	t.Run("a host off egress.hosts", func(t *testing.T) {
		en := sqliteEnv(t)
		en.withCredentials(t)
		en.d.Credentials.Hosts = hostList(t, "up.example") // the prefix's host listed, the endpoint's not
		refused(t, en, with(vendorRow()), "vendor", "login.example is not on this server's egress host list")
	})
	t.Run("the ceiling", func(t *testing.T) {
		en := sqliteEnv(t)
		en.withCredentials(t)
		old := store.MaxCredentials
		store.MaxCredentials = 1
		defer func() { store.MaxCredentials = old }()
		other := vendorRow()
		other.Name = "other"
		must(t, func() error { _, err := en.d.Credentials.Add(ctx, authz.OSActor(), other.Spec()); return err })
		refused(t, en, with(vendorRow()), "*", "the server would hold 2 credential rows (at most 1)")
		// at the ceiling exactly: made (the coordinator's review)
		store.MaxCredentials = 2
		if res, err := bootstrap.Run(ctx, en.d, with(vendorRow()), serveOpts); err != nil || !res.Applied ||
			planned(res.Plan, "credential", "vendor") != bootstrap.Create {
			t.Fatalf("at the ceiling: %+v %v", res.Plan.Items, err)
		}
	})
}

// Spec 0053 phase 5c-6 (the coordinator's review): a row the server has with other members is refused,
// naming the first that differs, for each of the six.
func TestBootstrapCredentialDiff(t *testing.T) {
	en := sqliteEnv(t)
	en.withCredentials(t)
	must(t, func() error { _, err := en.d.Credentials.Add(ctx, authz.OSActor(), vendorRow().Spec()); return err })
	for member, change := range map[string]func(*config.BootstrapCredential){
		"prefix":       func(c *config.BootstrapCredential) { c.Prefix = "https://up.example/other/" },
		"token_url":    func(c *config.BootstrapCredential) { c.TokenURL = "https://login.example/other/token" },
		"client_id":    func(c *config.BootstrapCredential) { c.ClientID = "another" },
		"scope":        func(c *config.BootstrapCredential) { c.Scope = "" },
		"audience":     func(c *config.BootstrapCredential) { c.Audience = "api://repo" },
		"allow_public": func(c *config.BootstrapCredential) { c.AllowPublic = true },
	} {
		row := vendorRow()
		change(&row)
		p, err := bootstrap.Check(ctx, en.d, config.Bootstrap{Credentials: []config.BootstrapCredential{row}}, bootstrap.Options{Actor: authz.OSActor()})
		if it, ok := refusal(p, "credential", "vendor"); err != nil || !ok ||
			it.Detail != "its "+member+" differs: a credential row of the name exists on the server" {
			t.Errorf("%s: %+v %v", member, p.Items, err)
		}
	}
	if p, err := bootstrap.Check(ctx, en.d, config.Bootstrap{Credentials: []config.BootstrapCredential{vendorRow()}}, bootstrap.Options{Actor: authz.OSActor()}); err != nil ||
		planned(p, "credential", "vendor") != bootstrap.Same {
		t.Fatalf("the same: %+v %v", p.Items, err)
	}
}

// Spec 0053 phase 5c-6 (the coordinator's review): the plan checks an upstream naming a row the server
// has with that row (only a row the section makes is left out of its check): one at another prefix,
// or a public upstream naming a row without allow_public, is refused with nothing written.
func TestBootstrapServerRowChecked(t *testing.T) {
	for name, c := range map[string]struct {
		row        config.BootstrapCredential
		visibility string
		want       string
	}{
		"another prefix": {config.BootstrapCredential{Name: "vendor", Prefix: "https://up.example/elsewhere/", TokenURL: "https://login.example/token",
			ClientID: "c"}, store.Private, "credential vendor is not one this upstream may use"},
		"no allow_public": {config.BootstrapCredential{Name: "vendor", Prefix: "https://up.example/", TokenURL: "https://login.example/token",
			ClientID: "c"}, store.Public, "credential vendor does not allow public releases"},
	} {
		t.Run(name, func(t *testing.T) {
			en := sqliteEnv(t)
			src, fp := newSource(t)
			b := en.withUpstreams(t, src, fp)
			en.withCredentials(t)
			must(t, func() error { _, err := en.d.Credentials.Add(ctx, authz.OSActor(), c.row.Spec()); return err })
			b.Upstreams[1].Credential, b.Upstreams[1].Visibility = "vendor", c.visibility
			res, err := bootstrap.Run(ctx, en.d, b, serveOpts)
			if it, ok := refusal(res.Plan, "upstream", "vendor"); !errors.Is(err, bootstrap.ErrRefused) || !ok || !strings.Contains(it.Detail, c.want) {
				t.Fatalf("want %q: %v %+v", c.want, err, res.Plan.Items)
			}
			if _, err := en.st.GetTenant(ctx, "acme"); !errors.Is(err, store.ErrNotFound) || len(en.upstreams(t)) != 0 {
				t.Fatalf("written before the refusal: %v", err)
			}
		})
	}
}

// Spec 0053 phase 5c-6 (the coordinator's review): the plan lists its items in the order the apply
// writes them: the rows, then the upstreams, then the channels.
func TestBootstrapPlanOrder(t *testing.T) {
	en := sqliteEnv(t)
	src, fp := newSource(t)
	b := en.withUpstreams(t, src, fp)
	en.withCredentials(t)
	b.Credentials = []config.BootstrapCredential{vendorRow()}
	b.Upstreams[1].Credential = "vendor"
	p, err := bootstrap.Check(ctx, en.d, b, bootstrap.Options{Actor: authz.OSActor()})
	if err != nil {
		t.Fatal(err)
	}
	if r, u, ch := itemIndex(p, "credential", "vendor"), itemIndex(p, "upstream", "vendor"), itemIndex(p, "channel", "prod"); r < 0 || r > u || u > ch {
		t.Fatalf("the order: row %d, upstream %d, channel %d: %v", r, u, ch, p.Items)
	}
}

// Spec 0053 phase 5c-6 (spec 0051's rule): a section without a tenant is the server's (versions,
// credential rows and upstreams alone): applied and recorded without a tenant, its events at the
// server with the subject server, accepted and re-armed there; it has no tenant to adopt, so -adopt
// changes nothing, and after -rearm its next apply makes what is absent without it. On a
// single-tenant server a section naming a channel or publisher keys without a tenant is the server's
// tenant's.
func TestBootstrapServerOnly(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			en := newEnv(t, e)
			src, fp := newSource(t)
			b := en.withUpstreams(t, src, fp)
			en.withCredentials(t)
			b.Upstreams[1].Credential = "vendor"
			srv := config.Bootstrap{Versions: b.Versions, Credentials: []config.BootstrapCredential{vendorRow()}, Upstreams: b.Upstreams}
			// -adopt changes nothing for it
			plain, err := bootstrap.Check(ctx, en.d, srv, bootstrap.Options{Actor: authz.OSActor()})
			if err != nil {
				t.Fatal(err)
			}
			adopt, err := bootstrap.Check(ctx, en.d, srv, bootstrap.Options{Actor: authz.OSActor(), Adopt: true})
			if err != nil || !reflect.DeepEqual(plain, adopt) || len(plain.Refusals()) != 0 {
				t.Fatalf("-adopt changed the plan: %+v / %+v %v", plain.Items, adopt.Items, err)
			}
			res, err := bootstrap.Run(ctx, en.d, srv, serveOpts)
			if err != nil || !res.Applied || planned(res.Plan, "credential", "vendor") != bootstrap.Create {
				t.Fatalf("apply: %+v %v", res.Plan.Items, err)
			}
			if rec, err := en.st.GetBootstrap(ctx); err != nil || rec.Tenant != "" {
				t.Fatalf("the record: %+v %v", rec, err)
			}
			if ts, err := en.st.ListTenants(ctx); err != nil || len(ts) != 0 {
				t.Fatalf("a tenant made: %+v %v", ts, err)
			}
			for _, kind := range []string{"bootstrap.apply", "credential.add"} {
				evs := en.events(t, kind)
				if len(evs) != 1 || evs[0].TenantID != audit.ServerTenant || evs[0].Actor != "system:bootstrap" {
					t.Fatalf("%s: %+v", kind, evs)
				}
			}
			if ap := en.events(t, "bootstrap.apply"); ap[0].Subject != "server" {
				t.Fatalf("bootstrap.apply's subject: %q", ap[0].Subject)
			}
			// a second row: accepted at the server, then made by the re-armed apply without -adopt
			second := vendorRow()
			second.Name, second.Prefix = "second", "https://up.example/second/"
			srv.Credentials = append(srv.Credentials, second)
			must(t, func() error { return bootstrap.Accept(ctx, en.d, srv, authz.OSActor()) })
			must(t, func() error { return bootstrap.Rearm(ctx, en.d, authz.OSActor()) })
			for _, kind := range []string{"bootstrap.accept", "bootstrap.rearm"} {
				if evs := en.events(t, kind); len(evs) != 1 || evs[0].TenantID != audit.ServerTenant || evs[0].Subject != "server" {
					t.Fatalf("%s: %+v", kind, evs)
				}
			}
			res, err = bootstrap.Run(ctx, en.d, srv, serveOpts)
			if err != nil || !res.Applied || planned(res.Plan, "credential", "second") != bootstrap.Create ||
				planned(res.Plan, "credential", "vendor") != bootstrap.Same || planned(res.Plan, "upstream", "vendor") != bootstrap.Same {
				t.Fatalf("re-armed: %+v %v", res.Plan.Items, err)
			}
			if _, err := en.st.GetCredential(ctx, "second"); err != nil {
				t.Fatalf("the second row: %v", err)
			}
		})
	}
	t.Run("single-tenant", func(t *testing.T) {
		en := sqliteEnv(t)
		en.d.Tenants.DefaultTenant = "main"
		key := sshKeyLine(t, "acl-ci")
		path := filepath.Join(t.TempDir(), "kista.yaml")
		body := "store: { kind: sqlite, sqlite: { path: /var/lib/kista/kista.db } }\n" +
			"bootstrap: { channels: [ { name: prod, kind: signed, key: 'file:a.pem' } ], publisher_keys: [ { public_key: '" + key + "' } ] }\n"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := bootstrap.Run(ctx, en.d, cfg.Bootstrap, serveOpts)
		if err != nil || !res.Applied {
			t.Fatalf("apply: %+v %v", res, err)
		}
		tn, err := en.st.GetTenant(ctx, "main")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := en.st.GetChannel(ctx, "main", "prod"); err != nil {
			t.Fatalf("main's prod: %v", err)
		}
		if ks, err := en.st.PublisherKeys(ctx, tn.ID); err != nil || len(ks) != 1 || ks[0].Title != "acl-ci" {
			t.Fatalf("main's keys: %+v %v", ks, err)
		}
		if rec, err := en.st.GetBootstrap(ctx); err != nil || rec.Tenant != "main" {
			t.Fatalf("the record: %+v %v", rec, err)
		}
		if ap := en.events(t, "bootstrap.apply"); len(ap) != 1 || ap[0].Subject != "tenant:main" || ap[0].TenantID != tn.ID {
			t.Fatalf("bootstrap.apply: %+v", ap)
		}
	})
}
