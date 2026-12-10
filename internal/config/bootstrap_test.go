package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Spec 0020 phase 4a: the bootstrap section, checked at load.
func TestBootstrapConfig(t *testing.T) {
	const ok = `
bootstrap:
  versions: [ { version: v1.4.1, kind: release, c_apis: [v1.2.0] } ]
  tenant: { name: main, display_name: Acme, audiences: [api://kista-acme] }
  channels: [ { name: prod, kind: signed, versions: [v1.4.1], key: "azure:kista-channel/abc" } ]
  issuer:
    name: entra
    url: https://login.example/tid/v2.0
    required_claims: { tid: tid }
    roles_claim: roles
    console: { client_id: c1, audience: api://kista-acme }
  grants: [ { principal: "role:entra|kista-admin", verbs: [admin] } ]
`
	cfg, err := Load(write(t, base+ok), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Bootstrap.Set() || cfg.Bootstrap.Issuer.Console.ScopeList()[0] != "openid" || cfg.Source == "" {
		t.Fatalf("loaded: %+v", cfg.Bootstrap)
	}
	const server = "auth: { server_issuers: [ { name: ops, url: 'https://login.example/tid/v2.0', required_claims: { tid: t1 } } ], server_audiences: [api://kista] }\n"
	for name, c := range map[string]struct{ file, want string }{
		"no tenant, multi-tenant":          {base + "serve: { multi_tenant: true }\nbootstrap: { channels: [ { name: prod, kind: signed, key: 'file:a.pem' } ] }\n", "bootstrap.tenant.name is required"},
		"a reserved tenant name":           {base + "bootstrap: { tenant: { name: api } }\n", "reserved"},
		"a domain (spec 0053: one)":        {base + "bootstrap: { tenant: { name: main, domain: default } }\n", "field domain not found"},
		"a signed channel without a key":   {base + "bootstrap: { tenant: { name: main }, channels: [ { name: prod, kind: signed } ] }\n", "signer reference"},
		"a passthrough channel with a key": {base + "bootstrap: { tenant: { name: main }, channels: [ { name: core, kind: passthrough, key: 'file:a.pem' } ] }\n", "holds no key"},
		"a bad DuckDB version":             {base + "bootstrap: { tenant: { name: main }, channels: [ { name: prod, kind: signed, key: 'file:a.pem', versions: [latest] } ] }\n", "DuckDB version"},
		"a principal of another issuer": {base + `bootstrap: { tenant: { name: main }, issuer: { name: entra, url: 'https://login.example/x' },
  grants: [ { principal: "role:other|x", verbs: [admin] } ] }
`, "principal of bootstrap.issuer"},
		"an unknown verb": {base + `bootstrap: { tenant: { name: main }, issuer: { name: entra, url: 'https://login.example/x' },
  grants: [ { principal: "role:entra|x", verbs: [own] } ] }
`, "verbs"},
		// spec 0053 phase 5b-1: publish is no grant's verb
		"publish": {base + `bootstrap: { tenant: { name: main }, issuer: { name: entra, url: 'https://login.example/x' },
  grants: [ { principal: "client:entra|ci", verbs: [publish] } ] }
`, "publish is no grant verb"},
		"admin to a client": {base + `bootstrap: { tenant: { name: main }, issuer: { name: entra, url: 'https://login.example/x' },
  grants: [ { principal: "client:entra|app", verbs: [admin] } ] }
`, "never an administrator"},
		"a console audience not the tenant's": {base + `bootstrap: { tenant: { name: main }, issuer: { name: entra, url: 'https://login.example/x', console: { client_id: c, audience: api://other } } }
`, "one of bootstrap.tenant.audiences"},
		"an issuer-wide principal": {base + `bootstrap: { tenant: { name: main }, issuer: { name: entra, url: 'https://login.example/x' },
  grants: [ { principal: "issuer:entra", verbs: [install] } ] }
`, "issuer-wide"},
		"an extension group grant": {base + `bootstrap: { tenant: { name: main }, issuer: { name: entra, url: 'https://login.example/x' },
  grants: [ { principal: "role:entra|x", verbs: [admin], extension_group: core } ] }
`, "makes no extension groups"},
		"a grant twice": {base + `bootstrap: { tenant: { name: main }, issuer: { name: entra, url: 'https://login.example/x' },
  grants: [ { principal: "role:entra|x", verbs: [admin, install] }, { principal: "role:entra|x", verbs: [install, admin] } ] }
`, "listed twice"},
		"audit of one type": {base + `bootstrap: { tenant: { name: main }, issuer: { name: entra, url: 'https://login.example/x' },
  grants: [ { principal: "role:entra|x", verbs: [audit], package_type: duckdb_extension } ] }
`, "audit is granted on the tenant of every package type"},
		"a channel's grant twice, by its type": {base + `bootstrap: { tenant: { name: main }, issuer: { name: entra, url: 'https://login.example/x' },
  channels: [ { name: prod, kind: signed, key: 'file:a.pem' } ],
  grants: [ { principal: "role:entra|x", verbs: [install], channel: prod }, { principal: "role:entra|x", verbs: [install], channel: prod, package_type: duckdb_extension } ] }
`, "listed twice"},
		"a key on two channels":        {base + "bootstrap: { tenant: { name: main }, channels: [ { name: a, kind: signed, key: 'file:k.pem' }, { name: b, kind: signed, key: 'file:k.pem' } ] }\n", "listed twice"},
		"an audience under public_url": {base + "serve: { public_url: 'https://kista.example' }\nbootstrap: { tenant: { name: main, audiences: ['https://kista.example/main'] } }\n", "under serve.public_url"},
		"an http issuer":               {base + "bootstrap: { tenant: { name: main }, issuer: { name: entra, url: 'http://login.example/x' } }\n", "bootstrap.issuer"},
		"a console at a server issuer": {base + server + `bootstrap: { tenant: { name: main }, issuer: { name: entra, url: 'https://login.example/tid/v2.0', console: { client_id: c } } }
`, "server issuer ops's URL"},
		// spec 0053 phase 5b-4: the client key is the server's setting, upstreams.client_key
		"a client key": {base + "bootstrap: { tenant: { name: main }, client_key: 'file:c.pem' }\n", "field client_key not found"},
	} {
		if _, err := Load(write(t, c.file), nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// the section is file-only: no variable sets it
	if _, err := Load(write(t, base), []string{"KISTA_BOOTSTRAP__TENANT__NAME=acme"}); err == nil {
		t.Error("KISTA_BOOTSTRAP__TENANT__NAME was taken")
	}
}

// Spec 0024: the section's upstreams, checked at load with upstream add's own checks.
func TestBootstrapUpstreamsConfig(t *testing.T) {
	const fp = "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	creds := `upstreams:
  credentials:
    - { name: hosted, prefixes: ["https://repo.example/acme/"], kind: token_file, token_file: /t }
    - { name: public-ok, prefixes: ["https://repo.example/"], allow_public: true, kind: token_file, token_file: /t }
`
	sec := func(ups string) string {
		return base + creds + `bootstrap:
  tenant: { name: main }
  channels:
    - { name: prod, kind: signed, versions: [v1.4.1], key: "file:a.pem" }
    - { name: core, kind: passthrough, versions: [v1.4.1] }
  upstreams:
` + ups
	}
	ok := sec(`    - { name: core, kind: duckdb-core, channel: prod, platforms: [linux_amd64, linux_amd64], extensions: [{ name: httpfs }] }
    - { name: community, kind: duckdb-community, channel: prod, fetch: lazy, platforms: [linux_amd64], extensions: [{ name: h3, eager: true }] }
    - { name: hosted, kind: repository, prefix: "HTTPS://Repo.Example:443/acme/prod/", keys: [` + fp + `], credential: hosted,
        channel: prod, platforms: [linux_amd64], extensions: [{ name: tresor, versions: [1.0.0, 1.0.0] }] }
    - { name: passthrough, kind: duckdb-core, channel: core, platforms: [linux_amd64], extensions: [{ name: json }] }
    - { name: pull, kind: repository, prefix: "https://repo.example/vendor", keys: [` + fp + `], channel: prod, mode: pull-through,
        platforms: [linux_amd64], extensions: [{ name: "*" }] }
`)
	cfg, err := Load(write(t, ok), nil)
	if err != nil {
		t.Fatal(err)
	}
	d := cfg.Bootstrap.Defaulted().Upstreams
	if d[2].Prefix != "https://repo.example/acme/prod" || d[2].Visibility != "private" || d[2].Mode != "mirror" ||
		len(d[0].Platforms) != 1 || len(d[2].Extensions[0].Versions) != 1 || d[3].Visibility != "public" ||
		d[0].Fetch != "" || d[1].Fetch != "lazy" || !d[1].StoreEntries()[0].Eager || d[4].Fetch != "" {
		t.Fatalf("defaulted: %+v", d)
	}
	core := "    - { name: core, kind: duckdb-core, channel: prod, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"
	repo := func(extra string) string {
		return "    - { name: r, kind: repository, prefix: 'https://repo.example/acme/x', keys: [" + fp + "], channel: prod, platforms: [linux_amd64], extensions: [{ name: tresor }]" + extra + " }\n"
	}
	// spec 0053 phase 4d: two upstreams followed in one channel may list one name (each is its own
	// source; the channel's first follow takes it)
	if _, err := Load(write(t, sec(core+"    - { name: c2, kind: duckdb-core, channel: prod, platforms: [linux_arm64], extensions: [{ name: httpfs }] }\n")), nil); err != nil {
		t.Fatalf("a name on two upstreams: %v", err)
	}
	for name, c := range map[string]struct{ file, want string }{
		"no channel":            {base + "bootstrap: { upstreams: [ { name: c, kind: duckdb-core } ] }\n", `channel "" is none of bootstrap.channels`},
		"a name twice":          {sec(core + core), `upstream "core" is listed twice`},
		"an unknown channel":    {sec("    - { name: c, kind: duckdb-core, channel: nope, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), "none of bootstrap.channels"},
		"bundle mode":           {sec(repo(", mode: bundle")), "bundle mode is an operator's"},
		"a core with a prefix":  {sec("    - { name: c, kind: duckdb-core, prefix: 'https://x.example', channel: prod, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), "takes no prefix or keys"},
		"a repository, no keys": {sec("    - { name: r, kind: repository, prefix: 'https://repo.example/x', channel: prod, platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "pins at least one key"},
		"an http prefix":        {sec("    - { name: r, kind: repository, prefix: 'http://repo.example/x', keys: [" + fp + "], channel: prod, platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "prefix"},
		"a port egress denies":  {sec("    - { name: r, kind: repository, prefix: 'https://repo.example:8443/x', keys: [" + fp + "], channel: prod, platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "egress does not reach"},
		"a bad fingerprint":     {sec("    - { name: r, kind: repository, prefix: 'https://repo.example/x', keys: [md5:x], channel: prod, platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "fingerprint"},
		"no platforms":          {sec("    - { name: c, kind: duckdb-core, channel: prod, extensions: [{ name: httpfs }] }\n"), "platforms: at least one"},
		"a bad platform":        {sec("    - { name: c, kind: duckdb-core, channel: prod, platforms: [wasm_eh], extensions: [{ name: httpfs }] }\n"), "platform"},
		"a mirror of nothing":   {sec("    - { name: c, kind: duckdb-core, channel: prod, platforms: [linux_amd64] }\n"), "names at least one"},
		// spec 0052: an entry has no override, and a version no list of names
		"the removed allow_reserved": {sec("    - { name: c, kind: duckdb-community, channel: prod, platforms: [linux_amd64], extensions: [{ name: httpfs, allow_reserved: true }] }\n"), "field allow_reserved not found"},
		"the removed core_extensions": {strings.Replace(sec(core), "bootstrap:\n", "bootstrap:\n  versions: [ { version: v1.4.1, kind: release, core_extensions: [json] } ]\n", 1),
			"field core_extensions not found"},
		"the removed core_extensions_commit": {strings.Replace(sec(core), "bootstrap:\n", "bootstrap:\n  versions: [ { version: v1.4.1, kind: release, core_extensions_commit: abcdef0 } ]\n", 1),
			"field core_extensions_commit not found"},
		"an alias":                     {sec("    - { name: c, kind: duckdb-core, channel: prod, platforms: [linux_amd64], extensions: [{ name: postgres }] }\n"), "alias"},
		"a star in a community mirror": {sec("    - { name: s, kind: duckdb-community, channel: prod, platforms: [linux_amd64], extensions: [{ name: '*' }] }\n"), "a repository mirror's of a kista channel"},
		"a passthrough repository":     {sec("    - { name: r, kind: repository, prefix: 'https://repo.example/x', keys: [" + fp + "], channel: core, platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "duckdb-core upstreams only"},
		"a private passthrough":        {sec("    - { name: c, kind: duckdb-core, channel: core, visibility: private, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), "releases are public"},
		// spec 0053: a passthrough channel is exactly one follow, of a duckdb-core upstream
		"two passthrough upstreams": {sec("    - { name: c1, kind: duckdb-core, channel: core, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n" +
			"    - { name: c2, kind: duckdb-core, channel: core, platforms: [linux_arm64], extensions: [{ name: json }] }\n"), "exactly one upstream"},
		"a credential on core":  {sec("    - { name: c, kind: duckdb-core, credential: hosted, channel: prod, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), "only a repository upstream"},
		"another prefix":        {sec("    - { name: r, kind: repository, prefix: 'https://repo.example/other/x', keys: [" + fp + "], credential: hosted, channel: prod, platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "its prefixes"},
		"public without allow":  {sec(repo(", credential: hosted, visibility: public")), "allow_public"},
		"a bad fetch":           {sec(repo(", fetch: sometimes")), "fetch must be eager or lazy"},
		"a lazy pull-through":   {sec(repo(", mode: pull-through, fetch: lazy")), "only a mirror takes one"},
		"a lazy passthrough":    {sec("    - { name: c, kind: duckdb-core, channel: core, fetch: lazy, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), "no lazy mirror"},
		"an eager pull-through": {sec("    - { name: r, kind: repository, prefix: 'https://repo.example/acme/x', keys: [" + fp + "], channel: prod, mode: pull-through, platforms: [linux_amd64], extensions: [{ name: tresor, eager: true }] }\n"), "only a mirror's entry is eager"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(write(t, c.file), nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, err)
			}
		})
	}
	// spec 0052: a name DuckDB has is an entry like any other, on any upstream
	for _, kind := range []string{"kind: duckdb-community", "kind: repository, prefix: 'https://repo.example/acme/x', keys: [" + fp + "]"} {
		if _, err := Load(write(t, sec("    - { name: c, "+kind+", channel: prod, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n")), nil); err != nil {
			t.Fatalf("httpfs on %s: %v", kind, err)
		}
	}
	// spec 0053 phase 4b: an upstream's own list takes the section's development build for a
	// repository upstream only
	devs := func(ups string) string {
		return strings.Replace(sec(ups), "bootstrap:\n", "bootstrap:\n  versions: [ { version: v1.4.1, kind: release }, { version: eb0d9df1a2, kind: dev } ]\n", 1)
	}
	if _, err := Load(write(t, devs("    - { name: c, kind: duckdb-core, channel: prod, platforms: [linux_amd64], extensions: [{ name: httpfs }], duckdb_versions: [eb0d9df1a2] }\n")), nil); err == nil ||
		!strings.Contains(err.Error(), "a development build") {
		t.Fatalf("a development build on a core upstream: %v", err)
	}
	if _, err := Load(write(t, devs(repo(", duckdb_versions: [v1.4.1, eb0d9df1a2]"))), nil); err != nil {
		t.Fatalf("a development build on a repository upstream: %v", err)
	}
	// spec 0053 phase 5b-6 (P27): a name no file entry has is a credential row's, checked when the plan
	// reads the upstream; a file entry names no tenants
	for _, cred := range []string{"nope", "'tenant:hosted'"} {
		if _, err := Load(write(t, sec(repo(", credential: "+cred))), nil); err != nil {
			t.Fatalf("a credential no file entry has (%s): %v", cred, err)
		}
	}
	if _, err := Load(write(t, strings.Replace(sec(repo(", credential: hosted")), "{ name: hosted, ", "{ name: hosted, tenants: [acme], ", 1)), nil); err == nil ||
		!strings.Contains(err.Error(), "tenants") {
		t.Fatalf("a file entry naming tenants: %v", err)
	}
	// public with a credential that allows it
	if _, err := Load(write(t, sec("    - { name: r, kind: repository, prefix: 'https://repo.example/x', keys: ["+fp+"], credential: public-ok, visibility: public, channel: prod, platforms: [linux_amd64], extensions: [{ name: tresor }] }\n")), nil); err != nil {
		t.Fatalf("an allowed public credential: %v", err)
	}
}

// The rest of the upstreams' refusals at load: kinds, modes, duplicates, "*", and the limits.
func TestBootstrapUpstreamsLimits(t *testing.T) {
	const fp = "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	sec := func(versions, ups string) string {
		return base + `bootstrap:
  tenant: { name: main }
  channels:
    - { name: prod, kind: signed, versions: [` + versions + `], key: "file:a.pem" }
    - { name: core, kind: passthrough, versions: [v1.4.1] }
  upstreams:
` + ups
	}
	pull := func(name string) string {
		return "    - { name: " + name + ", kind: repository, prefix: 'https://repo.example/" + name + "', keys: [" + fp + "], channel: prod, mode: pull-through, platforms: [linux_amd64], extensions: [{ name: '*' }] }\n"
	}
	var ks []string
	for i := range 11 {
		ks = append(ks, fmt.Sprintf(`"sha256:%064x"`, i))
	}
	keys := strings.Join(ks, ", ")
	plats := []string{"linux_amd64", "linux_arm64", "osx_arm64", "osx_amd64", "windows_amd64", "windows_arm64",
		"linux_amd64_musl", "linux_arm64_musl", "freebsd_amd64", "linux_amd64_gcc4"}
	var vs, names []string
	for i := range 20 {
		vs = append(vs, fmt.Sprintf("v1.%d.0", i))
	}
	for i := range 101 {
		names = append(names, fmt.Sprintf("{ name: ext%d }", i))
	}
	many := "    - { name: big, kind: repository, prefix: 'https://repo.example/x', keys: [" + fp + "], channel: prod, platforms: [" +
		strings.Join(plats, ", ") + "], extensions: [" + strings.Join(names, ", ") + "] }\n"
	// spec 0052: "*" on a pull-through upstream of DuckDB's core repository takes any name, as on any other
	if _, err := Load(write(t, sec("v1.4.1", "    - { name: c, kind: duckdb-core, mode: pull-through, channel: prod, platforms: [linux_amd64], extensions: [{ name: '*' }] }\n")), nil); err != nil {
		t.Fatalf("a star on core: %v", err)
	}
	// spec 0053 phase 4d: two of them in one channel too
	if _, err := Load(write(t, sec("v1.4.1", pull("a")+pull("b"))), nil); err != nil {
		t.Fatalf("two stars in a channel: %v", err)
	}
	for name, c := range map[string]struct{ file, want string }{
		"a bad visibility": {sec("v1.4.1", "    - { name: c, kind: duckdb-core, visibility: open, channel: prod, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), "visibility"},
		"a bad kind":       {sec("v1.4.1", "    - { name: c, kind: duckdb, channel: prod, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), ".kind must be"},
		"a name twice in one upstream": {sec("v1.4.1", "    - { name: c, kind: duckdb-core, channel: prod, platforms: [linux_amd64], extensions: [{ name: httpfs }, { name: httpfs }] }\n"),
			`"httpfs" is listed twice`},
		"pull-through on passthrough": {sec("v1.4.1", "    - { name: c, kind: duckdb-core, mode: pull-through, channel: core, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), "mirrors only"},
		"too many keys":               {sec("v1.4.1", "    - { name: r, kind: repository, prefix: 'https://repo.example/x', keys: ["+keys+"], channel: prod, platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "keys: at most"},
		"a star with versions":        {sec("v1.4.1", "    - { name: r, kind: repository, prefix: 'https://repo.example/x', keys: ["+fp+"], channel: prod, mode: pull-through, platforms: [linux_amd64], extensions: [{ name: '*', versions: [1.0.0] }] }\n"), "pull-through upstream's entry"},
		"too many cells":              {sec(strings.Join(vs, ", "), many), "cells"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(write(t, c.file), nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, err)
			}
		})
	}
	// a section without upstreams keeps the digest it had: the field is left out of the JSON
	b := Bootstrap{Tenant: BootstrapTenant{Name: "acme"}}
	j1, _ := json.Marshal(b.Defaulted())
	b.Upstreams = []BootstrapUpstream{}
	j2, _ := json.Marshal(b.Defaulted())
	if string(j1) != string(j2) || strings.Contains(string(j1), "upstreams") {
		t.Fatalf("the section's JSON changed: %s / %s", j1, j2)
	}
}

// Spec 0051: the bootstrap's tenant on each flavour. On a single-tenant server a section that names
// a tenant's parts is the server's tenant's, its name written or left out (one section, read the
// same); a section without them is the server's. On a multi-tenant server a section without a
// tenant is the server's, and one naming a tenant's parts needs the tenant's name.
func TestBootstrapTenantRule(t *testing.T) {
	const parts = "channels: [ { name: prod, kind: signed, key: 'file:a.pem' } ], issuer: { name: entra, url: 'https://login.example/x' }, " +
		"grants: [ { principal: 'role:entra|x', verbs: [admin] } ]"
	load := func(t *testing.T, file string) (Config, error) {
		t.Helper()
		return Load(write(t, base+file), nil)
	}
	for name, c := range map[string]struct{ file, tenant string }{
		"single, no name":             {"bootstrap: { " + parts + " }\n", "main"},
		"single, its name":            {"bootstrap: { tenant: { name: main }, " + parts + " }\n", "main"},
		"single, a display name":      {"bootstrap: { tenant: { display_name: Main } }\n", "main"},
		"single, the tenant's limits": {"bootstrap: { tenant: { limits: { channels: 5 } } }\n", "main"},
		"single, versions alone":      {"bootstrap: { versions: [ { version: v2.0.1, kind: release } ] }\n", ""},
		"single acme, no name":        {"serve: { default_tenant: acme }\nbootstrap: { " + parts + " }\n", "acme"},
		"single acme, its name":       {"serve: { default_tenant: acme }\nbootstrap: { tenant: { name: acme } }\n", "acme"},
		"multi, a tenant":             {"serve: { multi_tenant: true }\nbootstrap: { tenant: { name: acme }, " + parts + " }\n", "acme"},
		"multi, versions alone":       {"serve: { multi_tenant: true }\nbootstrap: { versions: [ { version: v2.0.1, kind: release } ] }\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := load(t, c.file)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Bootstrap.Tenant.Name != c.tenant || !cfg.Bootstrap.Set() {
				t.Fatalf("the section's tenant: %q (set %v), want %q", cfg.Bootstrap.Tenant.Name, cfg.Bootstrap.Set(), c.tenant)
			}
		})
	}
	// one section, its name written or left out
	a, errA := load(t, "bootstrap: { "+parts+" }\n")
	b, errB := load(t, "bootstrap: { tenant: { name: main }, "+parts+" }\n")
	if errA != nil || errB != nil {
		t.Fatal(errA, errB)
	}
	ja, _ := json.Marshal(a.Bootstrap)
	jb, _ := json.Marshal(b.Bootstrap)
	if string(ja) != string(jb) {
		t.Fatalf("the name left out: %s; written: %s", ja, jb)
	}
	for name, c := range map[string]struct{ file, want string }{
		"single, another tenant":     {"bootstrap: { tenant: { name: acme } }\n", "acme is not this single-tenant server's tenant main"},
		"single acme, main":          {"serve: { default_tenant: acme }\nbootstrap: { tenant: { name: main } }\n", "main is not this single-tenant server's tenant acme"},
		"multi, parts without name":  {"serve: { multi_tenant: true }\nbootstrap: { " + parts + " }\n", "bootstrap.tenant.name is required"},
		"multi, a display name only": {"serve: { multi_tenant: true }\nbootstrap: { tenant: { display_name: Acme } }\n", "bootstrap.tenant.name is required"},
	} {
		if _, err := load(t, c.file); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}
