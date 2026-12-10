package config

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Spec 0053 phase 5c-5 (the coordinator's review): the bootstrap sections the deployment templates
// write and the one configuration.md shows load through kista's loader, so a change of the section's
// shape that breaks them fails here, not at a customer's first start. The Marketplace form's section
// is evaluated from its expression for fixed answers; Bicep's bootstrapSection is applied over it
// (the channel's kind and key added), with the template's serve settings and the form's server
// issuers, audiences, administrators and console clients.
func TestTemplateBootstraps(t *testing.T) {
	ui := readTemplate(t, "../../deploy/azure-marketplace/createUiDefinition.json")
	var form struct {
		Parameters struct {
			Outputs map[string]any `json:"outputs"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(ui, &form); err != nil {
		t.Fatal(err)
	}
	checkBicep(t)
	const admins = "11111111-1111-4111-8111-111111111111"
	for name, c := range map[string]struct {
		tenant, directory, console string
		wantConsole                bool
	}{
		"the server's directory": {tenant: "main", directory: admins},
		"another directory, a console": {tenant: "acme", directory: "44444444-4444-4444-8444-444444444444",
			console: "66666666-6666-4666-8666-666666666666", wantConsole: true},
	} {
		t.Run(name, func(t *testing.T) {
			steps := map[string]map[string]any{
				"admins": {"tenantId": admins, "apiAppId": "22222222-2222-4222-8222-222222222222", "adminRole": "kista-admin",
					"consoleAppId": "33333333-3333-4333-8333-333333333333"},
				"tenant": {"name": c.tenant, "channel": "prod", "duckdb": "v2.0.0|v1.5.6", "tenantId": c.directory,
					"apiAppId": "55555555-5555-4555-8555-555555555555", "adminRole": "kista-tenant-admin", "consoleAppId": c.console},
			}
			out := func(name string) any {
				t.Helper()
				raw, ok := form.Parameters.Outputs[name].(string)
				if !ok {
					t.Fatalf("the form has no output %s", name)
				}
				return evalARM(t, raw, steps)
			}
			boot := out("bootstrap").(map[string]any)
			// main.bicep's bootstrapChannel and bootstrapSection (checkBicep holds them to this)
			channel := union(boot["channel"].(map[string]any), map[string]any{"kind": "signed", "key": "azure:kista-channel-acme/0123456789abcdef0123456789abcdef"})
			section := map[string]any{"tenant": boot["tenant"], "channels": []any{channel}}
			for _, k := range []string{"versions", "issuer", "grants"} {
				if v, ok := boot[k]; ok {
					section[k] = v
				}
			}
			cfg := map[string]any{
				"store": map[string]any{"kind": "sqlite", "sqlite": map[string]any{"path": "/var/lib/kista/kista.db"}},
				"serve": map[string]any{"public_url": "https://kista.example", "shutdown_timeout": "120s",
					"default_tenant": boot["tenant"].(map[string]any)["name"]},
				"auth": map[string]any{"server_issuers": out("serverIssuers"), "server_admins": out("serverAdmins"),
					"server_audiences": out("serverAudiences")},
				"ui":        map[string]any{"server_clients": out("serverConsoleClients")},
				"bootstrap": section,
			}
			body, err := json.Marshal(cfg) // JSON is YAML, as the template writes KISTA_CONFIG
			if err != nil {
				t.Fatal(err)
			}
			loaded, err := Load(write(t, string(body)), nil)
			if err != nil {
				t.Fatalf("the template's bootstrap does not load: %v\n%s", err, body)
			}
			b := loaded.Bootstrap
			if b.Tenant.Name != c.tenant || len(b.Channels) != 1 || b.Channels[0].Kind != "signed" || len(b.Versions) != 1 ||
				len(b.Grants) != 1 || b.Issuer == nil || (b.Issuer.Console != nil) != c.wantConsole || loaded.DefaultTenant() != c.tenant {
				t.Fatalf("the section loaded: %+v", b)
			}
		})
	}
	// configuration.md's example section, its placeholders filled in
	page := string(readTemplate(t, "../../website/docs/configuration.md"))
	_, rest, ok := strings.Cut(page, "\n## bootstrap\n")
	if !ok {
		t.Fatal("configuration.md has no ## bootstrap")
	}
	_, rest, ok = strings.Cut(rest, "```yaml\n")
	block, _, ok2 := strings.Cut(rest, "```\n")
	if !ok || !ok2 || !strings.HasPrefix(block, "bootstrap:\n") {
		t.Fatalf("configuration.md's bootstrap example: %q", block)
	}
	fill := strings.NewReplacer("sha256:<fingerprint>", "sha256:"+strings.Repeat("0a", 32), "<tid>", "tid", "<id>", "console-app")
	loaded, err := Load(write(t, base+fill.Replace(block)), nil)
	if err != nil {
		t.Fatalf("configuration.md's bootstrap example does not load: %v\n%s", err, block)
	}
	if b := loaded.Bootstrap; len(b.Channels) == 0 || len(b.Upstreams) == 0 {
		t.Fatalf("configuration.md's example: %+v", b)
	}
}

func readTemplate(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// checkBicep holds main.bicep's bootstrap to what TestTemplateBootstraps applies: the channel's kind
// and key added, the section's tenant, channels, versions, issuer and grants, and the server's
// default tenant the section's. A change there fails here, to be carried into the test.
func checkBicep(t *testing.T) {
	t.Helper()
	src := string(readTemplate(t, "../../deploy/azure-container-apps/main.bicep"))
	space := regexp.MustCompile(`\s+`)
	norm := func(s string) string { return space.ReplaceAllString(strings.TrimSpace(s), " ") }
	have := norm(src)
	for _, want := range []string{
		`var bootstrapChannel = contains(bootstrap, 'channel') ? [union(bootstrap.channel, { kind: 'signed', key: channelSigner })]`,
		`var bootstrapSection = empty(bootstrap) ? {} : union( { tenant: bootstrap.tenant, channels: bootstrapChannel },
			contains(bootstrap, 'versions') ? { versions: bootstrap.versions } : {},
			contains(bootstrap, 'issuer') ? { issuer: bootstrap.issuer } : {},
			contains(bootstrap, 'grants') ? { grants: bootstrap.grants } : {} )`,
		`empty(bootstrap) ? {} : { default_tenant: bootstrap.tenant.name }`,
		`bootstrap: bootstrapSection`,
	} {
		if !strings.Contains(have, norm(want)) {
			t.Fatalf("main.bicep no longer has %q: carry its change into TestTemplateBootstraps", norm(want))
		}
	}
}

// union is ARM's union of two objects, the latter's members winning.
func union(a, b map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// evalARM evaluates a template expression ("[…]") of the functions the form's outputs use: parse,
// concat, first, skip, split, if, or, equals, empty and steps('<step>').<element>.
func evalARM(t *testing.T, raw string, steps map[string]map[string]any) any {
	t.Helper()
	if !strings.HasPrefix(raw, "[") || !strings.HasSuffix(raw, "]") {
		t.Fatalf("not an expression: %q", raw)
	}
	e := &armExpr{s: raw[1 : len(raw)-1], steps: steps}
	v, err := e.value()
	if err == nil && e.i != len(e.s) {
		err = fmt.Errorf("trailing %q", e.s[e.i:])
	}
	if err != nil {
		t.Fatalf("the expression %q: %v", raw, err)
	}
	return v
}

type armExpr struct {
	s     string
	i     int
	steps map[string]map[string]any
}

func (e *armExpr) space() {
	for e.i < len(e.s) && e.s[e.i] == ' ' {
		e.i++
	}
}

func (e *armExpr) value() (any, error) {
	e.space()
	if e.i >= len(e.s) {
		return nil, fmt.Errorf("an expression ends early")
	}
	var v any
	switch c := e.s[e.i]; {
	case c == '\'':
		var b strings.Builder
		for e.i++; ; e.i++ {
			if e.i >= len(e.s) {
				return nil, fmt.Errorf("an unterminated string")
			}
			if e.s[e.i] == '\'' {
				if e.i+1 < len(e.s) && e.s[e.i+1] == '\'' { // '' is a quote
					b.WriteByte('\'')
					e.i++
					continue
				}
				e.i++
				break
			}
			b.WriteByte(e.s[e.i])
		}
		v = b.String()
	case c >= '0' && c <= '9':
		j := e.i
		for e.i < len(e.s) && e.s[e.i] >= '0' && e.s[e.i] <= '9' {
			e.i++
		}
		n, _ := strconv.Atoi(e.s[j:e.i])
		v = n
	default:
		name := e.ident()
		e.space()
		if name == "" || e.i >= len(e.s) || e.s[e.i] != '(' {
			return nil, fmt.Errorf("a call expected at %d", e.i)
		}
		e.i++
		var args []any
		for {
			e.space()
			if e.i < len(e.s) && e.s[e.i] == ')' {
				e.i++
				break
			}
			a, err := e.value()
			if err != nil {
				return nil, err
			}
			args = append(args, a)
			e.space()
			if e.i < len(e.s) && e.s[e.i] == ',' {
				e.i++
			}
		}
		var err error
		if v, err = e.call(name, args); err != nil {
			return nil, err
		}
	}
	for e.i < len(e.s) && e.s[e.i] == '.' { // a member: steps('tenant').name
		e.i++
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("a member of %v", v)
		}
		v = m[e.ident()]
	}
	return v, nil
}

func (e *armExpr) ident() string {
	j := e.i
	for e.i < len(e.s) && (e.s[e.i] >= 'a' && e.s[e.i] <= 'z' || e.s[e.i] >= 'A' && e.s[e.i] <= 'Z' || e.s[e.i] >= '0' && e.s[e.i] <= '9') {
		e.i++
	}
	return e.s[j:e.i]
}

func (e *armExpr) call(name string, args []any) (any, error) {
	str := func(i int) string { s, _ := args[i].(string); return s }
	switch name {
	case "steps":
		st, ok := e.steps[str(0)]
		if !ok {
			return nil, fmt.Errorf("no step %s", str(0))
		}
		return st, nil
	case "parse":
		var v any
		return v, json.Unmarshal([]byte(str(0)), &v)
	case "concat":
		var b strings.Builder
		for i := range args {
			b.WriteString(str(i))
		}
		return b.String(), nil
	case "split":
		var out []any
		for _, p := range strings.Split(str(0), str(1)) {
			out = append(out, p)
		}
		return out, nil
	case "first":
		if a, ok := args[0].([]any); ok && len(a) > 0 {
			return a[0], nil
		}
		return nil, fmt.Errorf("first of %v", args[0])
	case "skip":
		a, ok := args[0].([]any)
		n, _ := args[1].(int)
		if !ok || n > len(a) {
			return nil, fmt.Errorf("skip of %v", args[0])
		}
		return a[n:], nil
	case "if":
		if c, _ := args[0].(bool); c {
			return args[1], nil
		}
		return args[2], nil
	case "or":
		for _, a := range args {
			if b, _ := a.(bool); b {
				return true, nil
			}
		}
		return false, nil
	case "equals":
		return reflect.DeepEqual(args[0], args[1]), nil
	case "empty":
		switch v := args[0].(type) {
		case nil:
			return true, nil
		case string:
			return v == "", nil
		case []any:
			return len(v) == 0, nil
		case map[string]any:
			return len(v) == 0, nil
		}
		return false, nil
	}
	return nil, fmt.Errorf("the function %s is not one the test evaluates", name)
}
