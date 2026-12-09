package config

import (
	"strings"
	"testing"
	"time"
)

func TestUpstreamsConfig(t *testing.T) {
	cfg, err := Load(write(t, base), nil)
	if err != nil {
		t.Fatal(err)
	}
	if u := cfg.UpstreamLimits(); u.Concurrency != 4 || u.FetchTimeout != 10*time.Minute || u.MinRate != 64<<10 || u.Interval != 6*time.Hour {
		t.Fatalf("defaults: %+v", u)
	}
	cfg, err = Load(write(t, base+"upstreams: { concurrency: 8, fetch_timeout: 30m, min_rate: 1MiB }\n"), nil)
	if err != nil || cfg.UpstreamLimits().Concurrency != 8 || cfg.UpstreamLimits().MinRate != 1<<20 {
		t.Fatalf("set: %+v %v", cfg.Upstreams, err)
	}
	for name, c := range map[string]struct{ file, want string }{
		"concurrency": {base + "upstreams: { concurrency: 64 }\n", "upstreams.concurrency"},
		"timeout":     {base + "upstreams: { fetch_timeout: 5s }\n", "upstreams.fetch_timeout"},
		"rate":        {base + "upstreams: { min_rate: 10 }\n", "upstreams.min_rate"},
		"interval":    {base + "upstreams: { interval: 1m }\n", "upstreams.interval"},
		"negative":    {base + "upstreams: { negative_ttl: 5s }\n", "upstreams.negative_ttl"},
	} {
		if _, err := Load(write(t, c.file), nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Load(write(t, base), []string{"KISTA_UPSTREAMS__CONCURRENCY=2"}); err == nil {
		t.Error("upstreams from the environment")
	}
}

// Spec 0049 and spec 0053 phase 5b-4: the credential rows' settings: the server's client key and the
// bounds on a token endpoint's answer, file-only, with their defaults and bounds; the tenant
// credentials' settings are gone (a file naming one is refused as any unknown key), and so is the
// bootstrap's client key.
func TestCredentialSettings(t *testing.T) {
	cfg, err := Load(write(t, base), nil)
	if err != nil {
		t.Fatal(err)
	}
	if u := cfg.UpstreamLimits(); u.ClientKey != "" || u.TokenMaxSize != 16<<10 || u.TokenMaxLife != time.Hour {
		t.Fatalf("defaults: %+v", u)
	}
	cfg, err = Load(write(t, base+"upstreams: { client_key: 'file:client.pem', token_max_size: 4KiB, token_max_life: 10m }\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if u := cfg.UpstreamLimits(); u.ClientKey != "file:client.pem" || u.TokenMaxSize != 4<<10 || u.TokenMaxLife != 10*time.Minute {
		t.Fatalf("set: %+v", u)
	}
	for name, c := range map[string]struct{ file, want string }{
		"a size below a token":         {base + "upstreams: { token_max_size: 10 }\n", "upstreams.token_max_size"},
		"a size over egress's cap":     {base + "upstreams: { token_max_size: 2MiB }\n", "upstreams.token_max_size"},
		"a life below a minute":        {base + "upstreams: { token_max_life: 5s }\n", "upstreams.token_max_life"},
		"a life over a day":            {base + "upstreams: { token_max_life: 48h }\n", "upstreams.token_max_life"},
		"a client key, no reference":   {base + "upstreams: { client_key: client.pem }\n", "upstreams.client_key must be a signer reference"},
		"the tenant credentials' gone": {base + "upstreams: { tenant_credentials_public: true }\n", "tenant_credentials_public"},
		"a tenant token size":          {base + "upstreams: { tenant_token_max_size: 4KiB }\n", "tenant_token_max_size"},
		"a tenant token life":          {base + "upstreams: { tenant_token_max_life: 10m }\n", "tenant_token_max_life"},
		"the bootstrap's client key":   {base + "bootstrap: { tenant: { name: acme }, client_key: 'file:c.pem' }\n", "client_key"},
		"the client key as a bootstrap channel's key": {base + "upstreams: { client_key: 'file:k.pem' }\n" +
			"bootstrap: { tenant: { name: acme }, channels: [ { name: a, kind: signed, key: 'file:k.pem' } ] }\n", "listed twice"},
		"a file entry named client-key": {base + `upstreams:
  credentials:
    - { name: client-key, tenants: [acme], prefixes: ["https://src.example/"], kind: token_file, token_file: /run/t }
`, "client-key is the route of the server's client key"},
	} {
		if _, err := Load(write(t, c.file), nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// file-only: the environment sets none of them
	for _, env := range []string{"KISTA_UPSTREAMS__CLIENT_KEY=file:c.pem", "KISTA_UPSTREAMS__TOKEN_MAX_SIZE=1MiB",
		"KISTA_UPSTREAMS__TOKEN_MAX_LIFE=24h"} {
		if _, err := Load(write(t, base), []string{env}); err == nil {
			t.Errorf("%s was taken from the environment", env)
		}
	}
	// the ceiling, declared as the others
	cfg, err = Load(write(t, base+"limits: { ceilings: { credentials: 5 } }\n"), nil)
	if err != nil || cfg.Limits.Ceilings.Settings().Credentials != 5 || cfg.Limits.Ceilings.Set()["credentials"] != "5" {
		t.Fatalf("limits.ceilings.credentials: %+v %v", cfg.Limits.Ceilings.Set(), err)
	}
	if cfg, _ := Load(write(t, base), nil); cfg.Limits.Ceilings.Settings().Credentials != 100 {
		t.Fatalf("the default ceiling: %d", cfg.Limits.Ceilings.Settings().Credentials)
	}
	if _, err := Load(write(t, base+"limits: { ceilings: { credentials: 0 } }\n"), nil); err == nil || !strings.Contains(err.Error(), "limits.ceilings.credentials") {
		t.Fatalf("a ceiling of 0: %v", err)
	}
}

// Spec 0009 phase 3: credentials are configuration, validated.
func TestUpstreamCredentials(t *testing.T) {
	ok := `upstreams:
  credentials:
    - { name: enterest-acme, tenants: [acme], prefixes: ["https://enterest.example/acme/"], kind: client_credentials,
        token_url: "https://idp.example/token", client_id: cid, scope: "api://x/.default", client_auth: key_file, key_file: /k.json,
        allow: [{ cidr: 10.0.0.0/8, ports: [443] }] }
    - { name: cluster-b, tenants: ["*"], prefixes: ["https://kista-b.internal/acme/"], kind: token_file, token_file: /t }
`
	cfg, err := Load(write(t, base+ok), nil)
	if err != nil || len(cfg.Upstreams.Credentials) != 2 {
		t.Fatalf("credentials: %+v %v", cfg.Upstreams.Credentials, err)
	}
	cred := func(fields string) string {
		return base + "upstreams: { credentials: [{ name: c, tenants: [acme], " + fields + " }] }\n"
	}
	tf := `prefixes: ["https://u.example/"], kind: token_file, token_file: /t`
	cc := `prefixes: ["https://u.example/"], kind: client_credentials, token_url: "https://idp.example/t", client_id: cid`
	for name, c := range map[string]struct{ file, want string }{
		"name":          {base + "upstreams: { credentials: [{ name: C, tenants: [acme], " + tf + " }] }\n", "credentials[0].name"},
		"no tenants":    {base + "upstreams: { credentials: [{ name: c, " + tf + " }] }\n", "tenants"},
		"bad tenant":    {base + "upstreams: { credentials: [{ name: c, tenants: ['A!'], " + tf + " }] }\n", "tenants"},
		"no prefixes":   {cred("kind: token_file, token_file: /t"), "prefixes"},
		"http prefix":   {cred(`prefixes: ["http://u.example/"], kind: token_file, token_file: /t`), "prefixes[0]"},
		"user prefix":   {cred(`prefixes: ["https://u:p@u.example/"], kind: token_file, token_file: /t`), "prefixes[0]"},
		"kind":          {cred(`prefixes: ["https://u.example/"], kind: basic`), "kind"},
		"relative file": {cred(`prefixes: ["https://u.example/"], kind: token_file, token_file: t`), "token_file"},
		"token url":     {cred(`prefixes: ["https://u.example/"], kind: client_credentials, token_url: "http://idp.example/t", client_id: cid, client_auth: file, assertion_file: /a`), "token_url"},
		"client id":     {cred(`prefixes: ["https://u.example/"], kind: client_credentials, token_url: "https://idp.example/t", client_auth: file, assertion_file: /a`), "client_id"},
		"client auth":   {cred(cc + ", client_auth: password"), "client_auth"},
		"azure":         {cred(cc + ", client_auth: azure"), "azure.identity"},
		"two secrets":   {cred(cc + ", client_auth: secret, client_secret_file: /s, client_secret_env: S"), "client_secret"},
		"no secret":     {cred(cc + ", client_auth: secret"), "client_secret"},
		"allow":         {cred(cc + ", client_auth: file, assertion_file: /a, allow: [{ cidr: x }]"), "allow[0]"},
		"twice": {base + "upstreams: { credentials: [{ name: c, tenants: [acme], " + tf + " }, { name: c, tenants: [acme], " + tf + " }] }\n",
			"credentials[1].name"},
	} {
		if _, err := Load(write(t, c.file), nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Spec 0014: bundle keys are pinned per tenant.
func TestBundleKeys(t *testing.T) {
	fp := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	cfg, err := Load(write(t, base+"upstreams: { bundle_keys: [{ fingerprint: "+fp("a")+", tenants: [acme] }, { fingerprint: "+
		fp("b")+", tenants: ['*'] }] }\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.BundleKeysFor("acme"); len(got) != 2 {
		t.Errorf("acme: %v", got)
	}
	if got := cfg.BundleKeysFor("other"); len(got) != 1 || got[0] != fp("b") {
		t.Errorf("other: %v", got)
	}
	for name, file := range map[string]string{
		"a bad fingerprint": "upstreams: { bundle_keys: [{ fingerprint: sha256:XYZ, tenants: [acme] }] }\n",
		"no tenants":        "upstreams: { bundle_keys: [{ fingerprint: " + fp("a") + " }] }\n",
		"a bad tenant":      "upstreams: { bundle_keys: [{ fingerprint: " + fp("a") + ", tenants: ['A!'] }] }\n",
		"twice":             "upstreams: { bundle_keys: [{ fingerprint: " + fp("a") + ", tenants: [a] }, { fingerprint: " + fp("a") + ", tenants: [b] }] }\n",
		"a flat list":       "upstreams: { bundle_keys: [" + fp("a") + "] }\n",
	} {
		if _, err := Load(write(t, base+file), nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestBundleSources(t *testing.T) {
	if _, err := Load(write(t, base+"upstreams: { bundle_sources: [{ prefixes: ['https://kista.example.org/acme/'], tenants: [acme], "+
		"allow_public: true }] }\n"), nil); err != nil {
		t.Fatal(err)
	}
	for name, file := range map[string]string{
		"no prefixes":   "upstreams: { bundle_sources: [{ tenants: [acme] }] }\n",
		"no tenants":    "upstreams: { bundle_sources: [{ prefixes: ['https://a.example/'] }] }\n",
		"http":          "upstreams: { bundle_sources: [{ prefixes: ['http://a.example/'], tenants: [acme] }] }\n",
		"user info":     "upstreams: { bundle_sources: [{ prefixes: ['https://u@a.example/'], tenants: [acme] }] }\n",
		"a bad tenant":  "upstreams: { bundle_sources: [{ prefixes: ['https://a.example/'], tenants: ['A!'] }] }\n",
		"a dot segment": "upstreams: { bundle_sources: [{ prefixes: ['https://a.example/x/../y'], tenants: [acme] }] }\n",
	} {
		if _, err := Load(write(t, base+file), nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Spec 0053 phase 5a: what a replica fetches at once and keeps waiting is settings, file-only, with
// the defaults the constants had and their bounds.
func TestFetchSettings(t *testing.T) {
	cfg, err := Load(write(t, base), nil)
	if err != nil {
		t.Fatal(err)
	}
	if u := cfg.UpstreamLimits(); u.MaxPerHost != 2 || u.PullQueue != 256 || u.PullTenantShare != 32 || u.PullCallerShare != 8 ||
		u.PullMaxPerTenant != 4 || u.PullTenantPerMinute != 60 || u.PullMaxPerHost != 1 || u.NegativeMax != 10000 {
		t.Fatalf("defaults: %+v", u)
	}
	cfg, err = Load(write(t, base+"upstreams: { max_per_host: 3, pull_queue: 1024, pull_tenant_share: 100, pull_caller_share: 20, "+
		"pull_max_per_tenant: 8, pull_tenant_per_minute: 600, pull_max_per_host: 2, negative_max: 50000 }\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if u := cfg.UpstreamLimits(); u.MaxPerHost != 3 || u.PullQueue != 1024 || u.PullTenantShare != 100 || u.PullCallerShare != 20 ||
		u.PullMaxPerTenant != 8 || u.PullTenantPerMinute != 600 || u.PullMaxPerHost != 2 || u.NegativeMax != 50000 {
		t.Fatalf("set: %+v", u)
	}
	for name, c := range map[string]struct{ file, want string }{
		"a negative host cap":     {"upstreams: { max_per_host: -1 }\n", "upstreams.max_per_host must be 0 (2) or within 1..32"},
		"a negative queue":        {"upstreams: { pull_queue: -1 }\n", "upstreams.pull_queue must be 0 (256) or within 1..65536"},
		"a queue too long":        {"upstreams: { pull_queue: 65537 }\n", "upstreams.pull_queue"},
		"a negative tenant share": {"upstreams: { pull_tenant_share: -5 }\n", "upstreams.pull_tenant_share"},
		"a caller share too long": {"upstreams: { pull_caller_share: 65537 }\n", "upstreams.pull_caller_share"},
		"more than every worker":  {"upstreams: { pull_max_per_tenant: 33 }\n", "upstreams.pull_max_per_tenant must be 0 (4) or within 1..32"},
		"a rate too high":         {"upstreams: { pull_tenant_per_minute: 100001 }\n", "upstreams.pull_tenant_per_minute must be 0 (60) or within 1..100000"},
		"a lazy host cap":         {"upstreams: { pull_max_per_host: 33 }\n", "upstreams.pull_max_per_host must be 0 (1) or within 1..32"},
		"a cache too large":       {"upstreams: { negative_max: 20000000 }\n", "upstreams.negative_max"},
		"the old name":            {"upstreams: { pull_queued_share: 5 }\n", "pull_queued_share"},
	} {
		if _, err := Load(write(t, base+c.file), nil); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Load(write(t, base), []string{"KISTA_UPSTREAMS__PULL_QUEUE=2"}); err == nil {
		t.Error("a share from the environment")
	}
}
