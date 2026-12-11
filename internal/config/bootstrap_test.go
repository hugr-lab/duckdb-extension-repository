package config

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/hugr-lab/duckdb-extension-repository/internal/credential/credspec"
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

// Spec 0024: the section's upstreams, checked at load with upstream add's own checks; spec 0053
// phase 5c-5: the server's, named by no channel, a passthrough channel naming its own.
func TestBootstrapUpstreamsConfig(t *testing.T) {
	const fp = "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	creds := `upstreams:
  credentials:
    - { name: hosted, prefixes: ["https://repo.example/acme/"], kind: token_file, token_file: /t }
    - { name: public-ok, prefixes: ["https://repo.example/"], allow_public: true, kind: token_file, token_file: /t }
`
	// secPT is a section whose passthrough channel core follows upstream (none: "")
	secPT := func(upstream, ups string) string {
		core := "{ name: core, kind: passthrough, versions: [v1.4.1] }"
		if upstream != "" {
			core = "{ name: core, kind: passthrough, versions: [v1.4.1], upstream: " + upstream + " }"
		}
		return base + creds + `bootstrap:
  tenant: { name: main }
  channels:
    - { name: prod, kind: signed, versions: [v1.4.1], key: "file:a.pem" }
    - ` + core + `
  upstreams:
` + ups
	}
	sec := func(ups string) string { return secPT("", ups) }
	ok := secPT("passthrough", `    - { name: core, kind: duckdb-core, platforms: [linux_amd64, linux_amd64], extensions: [{ name: httpfs }] }
    - { name: community, kind: duckdb-community, fetch: lazy, platforms: [linux_amd64], extensions: [{ name: h3, eager: true }] }
    - { name: hosted, kind: repository, prefix: "HTTPS://Repo.Example:443/acme/prod/", keys: [`+fp+`], credential: hosted,
        platforms: [linux_amd64], extensions: [{ name: tresor, versions: [1.0.0, 1.0.0] }] }
    - { name: passthrough, kind: duckdb-core, visibility: public, platforms: [linux_amd64], extensions: [{ name: json }] }
    - { name: pull, kind: repository, prefix: "https://repo.example/vendor", keys: [`+fp+`], mode: pull-through,
        platforms: [linux_amd64], extensions: [{ name: "*" }] }
`)
	cfg, err := Load(write(t, ok), nil)
	if err != nil {
		t.Fatal(err)
	}
	d := cfg.Bootstrap.Defaulted().Upstreams
	if d[2].Prefix != "https://repo.example/acme/prod" || d[2].Visibility != "private" || d[2].Mode != "mirror" ||
		len(d[0].Platforms) != 1 || len(d[2].Extensions[0].Versions) != 1 || d[3].Visibility != "public" || d[0].Visibility != "private" ||
		d[0].Fetch != "" || d[1].Fetch != "lazy" || !d[1].StoreEntries()[0].Eager || d[4].Fetch != "" {
		t.Fatalf("defaulted: %+v", d)
	}
	// a section of upstreams alone is the server's (spec 0051, spec 0053 phase 5c-5), on either flavour
	for _, flavour := range []string{"", "serve: { multi_tenant: true }\n"} {
		cfg, err := Load(write(t, base+flavour+"bootstrap:\n  upstreams:\n    - { name: core, kind: duckdb-core, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), nil)
		if err != nil || cfg.Bootstrap.Tenant.Name != "" || !cfg.Bootstrap.Set() {
			t.Fatalf("upstreams alone (%q): %+v %v", flavour, cfg.Bootstrap, err)
		}
	}
	core := "    - { name: core, kind: duckdb-core, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"
	repo := func(extra string) string {
		return "    - { name: r, kind: repository, prefix: 'https://repo.example/acme/x', keys: [" + fp + "], platforms: [linux_amd64], extensions: [{ name: tresor }]" + extra + " }\n"
	}
	// spec 0053 phase 4d: two upstreams followed in one channel may list one name (each is its own
	// source; the channel's first follow takes it)
	if _, err := Load(write(t, sec(core+"    - { name: c2, kind: duckdb-core, platforms: [linux_arm64], extensions: [{ name: httpfs }] }\n")), nil); err != nil {
		t.Fatalf("a name on two upstreams: %v", err)
	}
	for name, c := range map[string]struct{ file, want string }{
		// spec 0053 phase 5c-5: an upstream names no channel; the channel names what it takes
		"a channel":             {sec("    - { name: c, kind: duckdb-core, channel: prod, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), "field channel not found"},
		"a name twice":          {sec(core + core), `upstream "core" is listed twice`},
		"bundle mode":           {sec(repo(", mode: bundle")), "bundle mode is an operator's"},
		"a core with a prefix":  {sec("    - { name: c, kind: duckdb-core, prefix: 'https://x.example', platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), "takes no prefix or keys"},
		"a repository, no keys": {sec("    - { name: r, kind: repository, prefix: 'https://repo.example/x', platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "pins at least one key"},
		"an http prefix":        {sec("    - { name: r, kind: repository, prefix: 'http://repo.example/x', keys: [" + fp + "], platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "prefix"},
		"a port egress denies":  {sec("    - { name: r, kind: repository, prefix: 'https://repo.example:8443/x', keys: [" + fp + "], platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "egress does not reach"},
		"a bad fingerprint":     {sec("    - { name: r, kind: repository, prefix: 'https://repo.example/x', keys: [md5:x], platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "fingerprint"},
		"no platforms":          {sec("    - { name: c, kind: duckdb-core, extensions: [{ name: httpfs }] }\n"), "platforms: at least one"},
		"a bad platform":        {sec("    - { name: c, kind: duckdb-core, platforms: [wasm_eh], extensions: [{ name: httpfs }] }\n"), "platform"},
		"a mirror of nothing":   {sec("    - { name: c, kind: duckdb-core, platforms: [linux_amd64] }\n"), "names at least one"},
		// spec 0052: an entry has no override, and a version no list of names
		"the removed allow_reserved": {sec("    - { name: c, kind: duckdb-community, platforms: [linux_amd64], extensions: [{ name: httpfs, allow_reserved: true }] }\n"), "field allow_reserved not found"},
		"the removed core_extensions": {strings.Replace(sec(core), "bootstrap:\n", "bootstrap:\n  versions: [ { version: v1.4.1, kind: release, core_extensions: [json] } ]\n", 1),
			"field core_extensions not found"},
		"the removed core_extensions_commit": {strings.Replace(sec(core), "bootstrap:\n", "bootstrap:\n  versions: [ { version: v1.4.1, kind: release, core_extensions_commit: abcdef0 } ]\n", 1),
			"field core_extensions_commit not found"},
		"an alias":                     {sec("    - { name: c, kind: duckdb-core, platforms: [linux_amd64], extensions: [{ name: postgres }] }\n"), "alias"},
		"a star in a community mirror": {sec("    - { name: s, kind: duckdb-community, platforms: [linux_amd64], extensions: [{ name: '*' }] }\n"), "a repository mirror's of a kista channel"},
		// spec 0053: a passthrough channel's one follow is a public eager duckdb-core mirror (phase 5c-5:
		// the channel names it; an upstream's visibility defaults to private whatever takes it)
		"a passthrough repository": {secPT("r", "    - { name: r, kind: repository, prefix: 'https://repo.example/x', keys: ["+fp+"], visibility: public, platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"),
			"channels[1].upstream: a passthrough channel follows a duckdb-core upstream; r is repository"},
		"a private passthrough": {secPT("c", "    - { name: c, kind: duckdb-core, visibility: private, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"),
			`a passthrough channel's upstream is public: add "visibility: public" to upstream c`},
		"a passthrough's upstream by default": {secPT("core", core), `add "visibility: public" to upstream core`},
		"a credential on core":                {sec("    - { name: c, kind: duckdb-core, credential: hosted, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), "only a repository upstream"},
		"another prefix":                      {sec("    - { name: r, kind: repository, prefix: 'https://repo.example/other/x', keys: [" + fp + "], credential: hosted, platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "its prefixes"},
		"public without allow":                {sec(repo(", credential: hosted, visibility: public")), "allow_public"},
		"a bad fetch":                         {sec(repo(", fetch: sometimes")), "fetch must be eager or lazy"},
		"a lazy pull-through":                 {sec(repo(", mode: pull-through, fetch: lazy")), "only a mirror takes one"},
		"a lazy passthrough":                  {secPT("c", "    - { name: c, kind: duckdb-core, fetch: lazy, visibility: public, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), "no lazy mirror"},
		"an eager pull-through":               {sec("    - { name: r, kind: repository, prefix: 'https://repo.example/acme/x', keys: [" + fp + "], mode: pull-through, platforms: [linux_amd64], extensions: [{ name: tresor, eager: true }] }\n"), "only a mirror's entry is eager"},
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
		if _, err := Load(write(t, sec("    - { name: c, "+kind+", platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n")), nil); err != nil {
			t.Fatalf("httpfs on %s: %v", kind, err)
		}
	}
	// spec 0053 phase 4b: an upstream's own list takes the section's development build for a
	// repository upstream only
	devs := func(ups string) string {
		return strings.Replace(sec(ups), "bootstrap:\n", "bootstrap:\n  versions: [ { version: v1.4.1, kind: release }, { version: eb0d9df1a2, kind: dev } ]\n", 1)
	}
	if _, err := Load(write(t, devs("    - { name: c, kind: duckdb-core, platforms: [linux_amd64], extensions: [{ name: httpfs }], duckdb_versions: [eb0d9df1a2] }\n")), nil); err == nil ||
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
	if _, err := Load(write(t, sec("    - { name: r, kind: repository, prefix: 'https://repo.example/x', keys: ["+fp+"], credential: public-ok, visibility: public, platforms: [linux_amd64], extensions: [{ name: tresor }] }\n")), nil); err != nil {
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
		return "    - { name: " + name + ", kind: repository, prefix: 'https://repo.example/" + name + "', keys: [" + fp + "], mode: pull-through, platforms: [linux_amd64], extensions: [{ name: '*' }] }\n"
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
	many := "    - { name: big, kind: repository, prefix: 'https://repo.example/x', keys: [" + fp + "], platforms: [" +
		strings.Join(plats, ", ") + "], extensions: [" + strings.Join(names, ", ") + "] }\n"
	// spec 0052: "*" on a pull-through upstream of DuckDB's core repository takes any name, as on any other
	if _, err := Load(write(t, sec("v1.4.1", "    - { name: c, kind: duckdb-core, mode: pull-through, platforms: [linux_amd64], extensions: [{ name: '*' }] }\n")), nil); err != nil {
		t.Fatalf("a star on core: %v", err)
	}
	// spec 0053 phase 4d: two of them in one channel too
	if _, err := Load(write(t, sec("v1.4.1", pull("a")+pull("b"))), nil); err != nil {
		t.Fatalf("two stars in a channel: %v", err)
	}
	for name, c := range map[string]struct{ file, want string }{
		"a bad visibility": {sec("v1.4.1", "    - { name: c, kind: duckdb-core, visibility: open, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), "visibility"},
		"a bad kind":       {sec("v1.4.1", "    - { name: c, kind: duckdb, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"), ".kind must be"},
		"a name twice in one upstream": {sec("v1.4.1", "    - { name: c, kind: duckdb-core, platforms: [linux_amd64], extensions: [{ name: httpfs }, { name: httpfs }] }\n"),
			`"httpfs" is listed twice`},
		"pull-through on passthrough": {strings.Replace(sec("v1.4.1", "    - { name: c, kind: duckdb-core, mode: pull-through, visibility: public, platforms: [linux_amd64], extensions: [{ name: httpfs }] }\n"),
			"kind: passthrough,", "kind: passthrough, upstream: c,", 1), "mirrors only"},
		"too many keys":        {sec("v1.4.1", "    - { name: r, kind: repository, prefix: 'https://repo.example/x', keys: ["+keys+"], platforms: [linux_amd64], extensions: [{ name: tresor }] }\n"), "keys: at most"},
		"a star with versions": {sec("v1.4.1", "    - { name: r, kind: repository, prefix: 'https://repo.example/x', keys: ["+fp+"], mode: pull-through, platforms: [linux_amd64], extensions: [{ name: '*', versions: [1.0.0] }] }\n"), "pull-through upstream's entry"},
		"too many cells":       {sec(strings.Join(vs, ", "), many), "cells"},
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

// Spec 0053 phase 5c-5: what a channel takes, checked at load as the commands that set it check their
// arguments: a passthrough channel's upstream; a signed channel's hold, follows and rules, a follow
// auto and a rule manual by default, as the API has them.
func TestBootstrapTakesConfig(t *testing.T) {
	sec := func(channels string) string {
		return base + `bootstrap:
  tenant: { name: main }
  channels:
` + channels + `  upstreams:
    - { name: core, kind: duckdb-core, visibility: public, platforms: [linux_amd64], extensions: [{ name: httpfs }] }
`
	}
	ok := sec(`    - name: prod
      kind: signed
      key: "file:a.pem"
      hold: 24h
      follows: [ { source: "tenant:main" }, { source: "upstream:core", mode: manual }, { source: "tenant:other" } ]
      rules: [ { name: httpfs, source: "upstream:core", mode: auto }, { name: json, source: "tenant:other" } ]
    - { name: stage, kind: signed, key: "file:b.pem", hold: 48h }
    - { name: nohold, kind: signed, key: "file:c.pem", hold: 0 }
    - { name: autoload, kind: passthrough, upstream: core }
    - { name: elsewhere, kind: passthrough, upstream: made-by-an-administrator }
`)
	cfg, err := Load(write(t, ok), nil)
	if err != nil {
		t.Fatal(err)
	}
	d := cfg.Bootstrap.Defaulted().Channels
	if f := d[0].Follows; f[0].Mode != "auto" || f[1].Mode != "manual" || f[2].Mode != "auto" {
		t.Fatalf("the follows' modes: %+v", f)
	}
	if r := d[0].Rules; r[0].Mode != "auto" || r[1].Mode != "manual" {
		t.Fatalf("the rules' modes: %+v", r)
	}
	if cfg.Bootstrap.Channels[0].Follows[0].Mode != "" {
		t.Fatal("Defaulted wrote into the configuration's section")
	}
	for i, want := range []time.Duration{24 * time.Hour, 48 * time.Hour, 0, 0} {
		if h, err := d[i].HoldDuration(); err != nil || h != want {
			t.Fatalf("%s's hold: %s %v, want %s", d[i].Name, h, err, want)
		}
	}
	// a hold is a Go duration, as the API takes it, written as Go prints it (the coordinator's review)
	if d[0].Hold != "24h0m0s" || d[2].Hold != "0s" || d[3].Hold != "" || cfg.Bootstrap.Channels[0].Hold != "24h" {
		t.Fatalf("the holds defaulted: %q %q %q, the section's %q", d[0].Hold, d[2].Hold, d[3].Hold, cfg.Bootstrap.Channels[0].Hold)
	}
	// writing a default out, or a duration otherwise, is no change of the section
	written := strings.Replace(strings.Replace(ok, `{ source: "tenant:main" }`, `{ source: "tenant:main", mode: auto }`, 1),
		`{ name: json, source: "tenant:other" }`, `{ name: json, source: "tenant:other", mode: manual }`, 1)
	written = strings.Replace(strings.Replace(written, "hold: 24h", "hold: 1440m", 1), "hold: 0 }", "hold: 0s }", 1)
	cfg2, err := Load(write(t, written), nil)
	if err != nil {
		t.Fatal(err)
	}
	j1, _ := json.Marshal(cfg.Bootstrap.Defaulted())
	j2, _ := json.Marshal(cfg2.Bootstrap.Defaulted())
	if string(j1) != string(j2) {
		t.Fatalf("a default written out changed the section:\n%s\n%s", j1, j2)
	}
	signed := func(extra string) string {
		return sec("    - { name: prod, kind: signed, key: 'file:a.pem'" + extra + " }\n")
	}
	passthrough := func(extra string) string {
		return sec("    - { name: autoload, kind: passthrough" + extra + " }\n")
	}
	for name, c := range map[string]struct{ file, want string }{
		"a passthrough channel's follows": {passthrough(", upstream: core, follows: [ { source: 'tenant:main' } ]"), "takes no follows or rules"},
		"a passthrough channel's rules":   {passthrough(", rules: [ { name: httpfs, source: 'upstream:core' } ]"), "takes no follows or rules"},
		"a passthrough channel's hold":    {passthrough(", upstream: core, hold: 24h"), "without a hold"},
		"a signed channel's upstream":     {signed(", upstream: core"), "upstream is a passthrough channel's"},
		"an upstream's bad name":          {passthrough(", upstream: Core"), "channels[0].upstream"},
		"a removed upstream":              {signed(", follows: [ { source: 'upstream-id:0193c8a4-3c1e-7d2a-9f00-123456789abc' } ]"), "names a removed upstream"},
		"no form":                         {signed(", follows: [ { source: core } ]"), `"core" is no source`},
		"a source's bad name":             {signed(", rules: [ { name: httpfs, source: 'tenant:Main' } ]"), `"tenant:Main" is no source`},
		"a follow's mode":                 {signed(", follows: [ { source: 'tenant:main', mode: follow } ]"), "follows[0].mode must be auto or manual"},
		"a rule's mode":                   {signed(", rules: [ { name: httpfs, source: 'upstream:core', mode: always } ]"), "rules[0].mode must be auto or manual"},
		"a source followed twice": {signed(", follows: [ { source: 'tenant:main' }, { source: 'tenant:main', mode: manual } ]"),
			"tenant:main is followed twice"},
		"a name ruled twice": {signed(", rules: [ { name: httpfs, source: 'upstream:core' }, { name: httpfs, source: 'tenant:main' } ]"),
			"httpfs has two rules in the channel"},
		"a rule's bad name": {signed(", rules: [ { name: Http, source: 'upstream:core' } ]"), "rules[0].name"},
		"an alias":          {signed(", rules: [ { name: postgres, source: 'upstream:core' } ]"), "an alias"},
		"no hold":           {signed(", hold: soon"), `"soon" is no duration`},
		"days":              {signed(", hold: 2d"), `"2d" is no duration`}, // the CLI's dialect, not the configuration's
		"a hold too long":   {signed(", hold: 2400h"), "a hold is a duration of whole seconds from 0 (none) to 2160h0m0s (limits.ceilings.max_hold)"},
		"a hold of a part":  {signed(", hold: 1500ms"), "a hold is a duration of whole seconds"},
		"a negative hold":   {signed(", hold: -1h"), "a hold is a duration of whole seconds"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, c.file), nil); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, err)
			}
		})
	}
	// the hold's range is the configuration's limits.ceilings.max_hold, lowered or raised (the
	// coordinator's review)
	ceiling := func(max, hold string) string {
		return strings.Replace(signed(", hold: "+hold), "bootstrap:\n", "limits: { ceilings: { max_hold: "+max+" } }\nbootstrap:\n", 1)
	}
	if _, err := Load(write(t, ceiling("1h", "24h")), nil); err == nil || !strings.Contains(err.Error(), "to 1h0m0s (limits.ceilings.max_hold)") {
		t.Fatalf("a hold past a lowered ceiling: %v", err)
	}
	if _, err := Load(write(t, ceiling("2400h", "2280h")), nil); err != nil {
		t.Fatalf("a hold under a raised ceiling: %v", err)
	}
	// a section that names none of them keeps its digest: the members are left out of the JSON
	b := Bootstrap{Tenant: BootstrapTenant{Name: "acme"}, Channels: []BootstrapChannel{{Name: "prod", Kind: "signed", Key: "file:a.pem"}}}
	j1, _ = json.Marshal(b.Defaulted())
	b.Channels[0].Follows, b.Channels[0].Rules = []BootstrapFollow{}, []BootstrapRule{}
	j2, _ = json.Marshal(b.Defaulted())
	if string(j1) != string(j2) || string(j1) != `{"tenant":{"name":"acme"},"channels":[{"name":"prod","kind":"signed","key":"file:a.pem"}]}` {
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

// sshKey is a new Ed25519 public key's OpenSSH line, as ssh-keygen writes it in the .pub file.
func sshKey(t *testing.T, comment string) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pk))) + " " + comment
}

// Spec 0053 phase 5c-6 (P39): the server's credential rows, checked at load as credential add checks a
// row, signed by upstreams.client_key, in one name space with the file's entries; a section's upstream
// naming one is checked as it would be naming a file entry.
func TestBootstrapCredentialsConfig(t *testing.T) {
	const fp = "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const key = "upstreams: { client_key: 'file:client.pem', credentials: [ { name: filed, prefixes: ['https://repo.example/filed/'], kind: token_file, token_file: /t } ] }\n"
	row := func(extra string) string {
		return "    - { name: vendor, prefix: 'https://repo.example/vendor/', token_url: 'https://login.example/oauth2/token', client_id: kista-mirror" +
			extra + " }\n"
	}
	sec := func(rows, ups string) string {
		s := base + key + "bootstrap:\n  credentials:\n" + rows
		if ups != "" {
			s += "  upstreams:\n" + ups
		}
		return s
	}
	repo := func(extra string) string {
		return "    - { name: vendor, kind: repository, prefix: 'https://repo.example/vendor/prod', keys: [" + fp +
			"], credential: vendor, platforms: [linux_amd64], extensions: [{ name: acl }]" + extra + " }\n"
	}
	cfg, err := Load(write(t, sec(row(", scope: 'repo.read', audience: api://repo, allow_public: true")+
		"    - { name: other, prefix: 'https://other.example/', token_url: 'https://login.example/oauth2/token', client_id: c2 }\n",
		repo(", visibility: public"))), nil)
	if err != nil {
		t.Fatal(err)
	}
	// a section of credentials (and upstreams) alone is the server's
	if b := cfg.Bootstrap; !b.Set() || b.Tenant.Name != "" || len(b.Credentials) != 2 ||
		b.Credentials[0].Spec() != (credspec.Spec{Name: "vendor", Prefix: "https://repo.example/vendor/", TokenURL: "https://login.example/oauth2/token",
			ClientID: "kista-mirror", Scope: "repo.read", Audience: "api://repo", AllowPublic: true}) {
		t.Fatalf("loaded: %+v", b)
	}
	if _, err := Load(write(t, strings.Replace(sec(row(""), ""), "bootstrap:\n", "serve: { multi_tenant: true }\nbootstrap:\n", 1)), nil); err != nil {
		t.Fatalf("credentials alone on a multi-tenant server: %v", err)
	}
	// http to loopback in the dev profile with egress.allow_loopback_http, as the API takes it (a prefix
	// stays https)
	if _, err := Load(write(t, strings.Replace(sec(strings.Replace(row(""), "https://login.example", "http://127.0.0.1:8080", 1), ""), "bootstrap:\n",
		"profile: dev\negress: { allow_loopback_http: true }\nbootstrap:\n", 1)), nil); err != nil {
		t.Fatalf("http to loopback in the dev profile: %v", err)
	}
	hosts := "egress: { hosts_enforce: true, hosts: [login.example] }\n"
	for name, c := range map[string]struct{ file, want string }{
		"no client key": {strings.Replace(sec(row(""), ""), "client_key: 'file:client.pem', ", "", 1),
			"bootstrap.credentials: a credential row's assertion is signed by the server's client key: set upstreams.client_key"},
		"a file entry's name": {sec(strings.Replace(row(""), "name: vendor", "name: filed", 1), ""),
			"bootstrap.credentials[0].name: filed is upstreams.credentials' entry: one name names one credential"},
		"client-key":       {sec(strings.Replace(row(""), "name: vendor", "name: client-key", 1), ""), "client-key is the route of the server's client key"},
		"a bad name":       {sec(strings.Replace(row(""), "name: vendor", "name: Vendor", 1), ""), "a credential's name must match"},
		"twice":            {sec(row("")+row(""), ""), `credential "vendor" is listed twice`},
		"an http endpoint": {sec(strings.Replace(row(""), "https://login", "http://login", 1), ""), "token_url must be https"},
		"http to loopback outside the dev profile": {sec(strings.Replace(row(""), "https://login.example", "http://127.0.0.1:8080", 1), ""),
			"token_url must be https"},
		"a query":        {sec(strings.Replace(row(""), "/oauth2/token", "/oauth2/token?x=1", 1), ""), "token_url takes no user info, query or fragment"},
		"an http prefix": {sec(strings.Replace(row(""), "https://repo", "http://repo", 1), ""), "prefix must be an https URL"},
		"no client id":   {sec(strings.Replace(row(""), ", client_id: kista-mirror", "", 1), ""), "client_id is 1 to 255 bytes"},
		"a bad scope":    {sec(row(", scope: 'a  b'"), ""), "scope is scope tokens"},
		"a kind":         {sec(row(", kind: client_credentials"), ""), "field kind not found"},
		"an endpoint off the host list": {strings.Replace(sec(row(""), ""), "bootstrap:\n", strings.Replace(hosts, "login.example", "repo.example", 1)+"bootstrap:\n", 1),
			"bootstrap.credentials[0].token_url: login.example is not on egress.hosts"},
		"a prefix off the host list": {strings.Replace(sec(row(""), ""), "bootstrap:\n", hosts+"bootstrap:\n", 1),
			"bootstrap.credentials[0].prefix: repo.example is not on egress.hosts"},
		"a ceiling": {strings.Replace(sec(row("")+strings.Replace(row(""), "name: vendor", "name: second", 1), ""), "bootstrap:\n",
			"limits: { ceilings: { credentials: 1 } }\nbootstrap:\n", 1), "bootstrap.credentials: at most 1 (limits.ceilings.credentials)"},
		// the section's upstream naming its row: checked as one naming a file entry
		"another prefix": {sec(row(""), strings.Replace(repo(""), "repo.example/vendor/prod", "repo.example/elsewhere", 1)),
			`bootstrap.upstreams[0].credential "vendor" is not sent to https://repo.example/elsewhere (its prefixes)`},
		"public without allow_public": {sec(row(""), repo(", visibility: public")),
			`bootstrap.upstreams[0].credential "vendor" does not allow public releases (allow_public)`},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, c.file), nil); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, err)
			}
		})
	}
	// a section without credentials keeps its digest: the member is left out of the JSON
	b := Bootstrap{Tenant: BootstrapTenant{Name: "acme"}, Credentials: []BootstrapCredential{}, PublisherKeys: []BootstrapPublisherKey{}}
	if j, _ := json.Marshal(b.Defaulted()); string(j) != `{"tenant":{"name":"acme"}}` {
		t.Fatalf("the section's JSON changed: %s", j)
	}
}

// Spec 0053 phase 5c-6 (P41): the tenant's publisher keys, checked at load as tenant publisher-key add
// checks a key; a lifetime a Go duration from the apply (not the CLI's -expires 365d; the
// coordinator's review: lifetime, not expires), within limits.ceilings.publisher_key_lifetime,
// written as Go prints it.
func TestBootstrapPublisherKeysConfig(t *testing.T) {
	k1, k2 := sshKey(t, "acl-ci"), sshKey(t, "tresor-ci")
	sec := func(keys ...string) string {
		return base + "bootstrap:\n  publisher_keys:\n" + strings.Join(keys, "")
	}
	entry := func(line, extra string) string { return "    - { public_key: '" + line + "'" + extra + " }\n" }
	cfg, err := Load(write(t, sec(entry(k1, ", lifetime: 8760h"), entry(k2, ""))), nil)
	if err != nil {
		t.Fatal(err)
	}
	// a single-tenant server's tenant's (spec 0051): publisher keys are a tenant's parts
	if b := cfg.Bootstrap; b.Tenant.Name != "main" || len(b.PublisherKeys) != 2 {
		t.Fatalf("loaded: %+v", b)
	}
	d := cfg.Bootstrap.Defaulted().PublisherKeys
	if d[0].Lifetime != "8760h0m0s" || d[1].Lifetime != "" || cfg.Bootstrap.PublisherKeys[0].Lifetime != "8760h" {
		t.Fatalf("defaulted: %+v, the section's %+v", d, cfg.Bootstrap.PublisherKeys)
	}
	if l, err := d[0].LifetimeDuration(); err != nil || l != 8760*time.Hour {
		t.Fatalf("the lifetime: %s %v", l, err)
	}
	// the lifetime written otherwise is no change of the section
	cfg2, err := Load(write(t, sec(entry(k1, ", lifetime: 525600m"), entry(k2, ""))), nil)
	if err != nil {
		t.Fatal(err)
	}
	j1, _ := json.Marshal(cfg.Bootstrap.Defaulted())
	j2, _ := json.Marshal(cfg2.Bootstrap.Defaulted())
	if string(j1) != string(j2) {
		t.Fatalf("a lifetime written otherwise changed the section:\n%s\n%s", j1, j2)
	}
	rsaLine := "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAAgQDFrCnuYTp0VzLkTmxpCfeaSUdlE8NjKKsHgTgm4eTpR+4aybY5rIrs/3dFvDNg5rYK8ap4rpiUsI9N" +
		"6CCX7JutAzn5TxZWPa79A5L3WqohZvDJkGZ4qCBSYtD2WmZSxyhqrcgw0fFZyFEUWFi6QJSgoPGiVdgXbAZKrVqczoqFXw== rsa"
	for name, c := range map[string]struct{ file, want string }{
		"malformed":      {sec(entry("ssh-ed25519 AAAA ci", "")), "bootstrap.publisher_keys[0].public_key: one OpenSSH public key line"},
		"an RSA key":     {sec(entry(rsaLine, "")), "a publisher key is ssh-ed25519 or ecdsa-sha2-nistp256"},
		"twice":          {sec(entry(k1, ""), entry(strings.Replace(k1, "acl-ci", "again", 1), "")), "publisher key \"SHA256:"},
		"days":           {sec(entry(k1, ", lifetime: 365d")), `bootstrap.publisher_keys[0].lifetime: "365d" is no duration`},
		"a time":         {sec(entry(k1, ", lifetime: '2027-12-01T00:00:00Z'")), "is no duration"},
		"in the past":    {sec(entry(k1, ", lifetime: -1h")), `"-1h" is no duration`},
		"zero":           {sec(entry(k1, ", lifetime: 0")), `"0" is no duration`},
		"under a minute": {sec(entry(k1, ", lifetime: 30s")), `bootstrap.publisher_keys[0].lifetime: "30s" is no duration of a minute or more`},
		"expires":        {sec(entry(k1, ", expires: 8760h")), "field expires not found"}, // the CLI's word, not the file's
		"past the ceiling": {sec(entry(k1, ", lifetime: 9000h")),
			"bootstrap.publisher_keys[0].lifetime: a key expires within 8784h0m0s (limits.ceilings.publisher_key_lifetime), or never"},
		"a lowered ceiling": {strings.Replace(sec(entry(k1, ", lifetime: 8760h")), "bootstrap:\n", "limits: { ceilings: { publisher_key_lifetime: 720h } }\nbootstrap:\n", 1),
			"a key expires within 720h0m0s"},
		"too many": {strings.Replace(sec(entry(k1, ""), entry(k2, "")), "bootstrap:\n", "limits: { ceilings: { publisher_keys: 1 } }\nbootstrap:\n", 1),
			"bootstrap.publisher_keys: at most 1 (limits.ceilings.publisher_keys)"},
		// a multi-tenant server's section naming them needs the tenant
		"no tenant, multi-tenant": {strings.Replace(sec(entry(k1, "")), "bootstrap:\n", "serve: { multi_tenant: true }\nbootstrap:\n", 1),
			"bootstrap.tenant.name is required: the section names a tenant's parts (channels, an issuer, grants, publisher keys"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, c.file), nil); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, err)
			}
		})
	}
	// a minute is the shortest lifetime (the coordinator's post-PR review)
	if _, err := Load(write(t, sec(entry(k1, ", lifetime: 1m"))), nil); err != nil {
		t.Fatalf("a minute: %v", err)
	}
	// a raised ceiling takes a longer key
	if _, err := Load(write(t, strings.Replace(sec(entry(k1, ", lifetime: 17520h")), "bootstrap:\n",
		"limits: { ceilings: { publisher_key_lifetime: 17520h } }\nbootstrap:\n", 1)), nil); err != nil {
		t.Fatalf("under a raised ceiling: %v", err)
	}
}
