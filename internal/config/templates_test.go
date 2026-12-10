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
// is evaluated from its expression, once per DuckDB version its dropdown offers, its text boxes at
// their defaults (but a tenant name typed in one case, not main) and the rest at fixed answers; Bicep's bootstrapSection is applied over it (the
// channel's kind and its channelSigner key added), with the template's serve settings and the form's
// server issuers, audiences, administrators and console clients.
func TestTemplateBootstraps(t *testing.T) {
	ui := readTemplate(t, "../../deploy/azure-marketplace/createUiDefinition.json")
	type element struct {
		Name         string `json:"name"`
		Type         string `json:"type"`
		DefaultValue any    `json:"defaultValue"`
		Constraints  struct {
			AllowedValues []struct {
				Value any `json:"value"`
			} `json:"allowedValues"`
		} `json:"constraints"`
	}
	var form struct {
		Parameters struct {
			Steps []struct {
				Name     string    `json:"name"`
				Elements []element `json:"elements"`
			} `json:"steps"`
			Outputs map[string]any `json:"outputs"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(ui, &form); err != nil {
		t.Fatal(err)
	}
	checkBicep(t)
	// the form's elements: each text box's literal default, and the DuckDB versions offered
	defaults := map[string]map[string]any{}
	var duckdb []string
	for _, st := range form.Parameters.Steps {
		defaults[st.Name] = map[string]any{}
		for _, el := range st.Elements {
			if d, ok := el.DefaultValue.(string); ok && el.Type == "Microsoft.Common.TextBox" && !strings.HasPrefix(d, "[") {
				defaults[st.Name][el.Name] = d
			}
			if st.Name == "tenant" && el.Name == "duckdb" {
				for _, v := range el.Constraints.AllowedValues {
					duckdb = append(duckdb, v.Value.(string))
				}
			}
		}
	}
	if len(duckdb) == 0 || defaults["tenant"]["name"] == nil || defaults["tenant"]["channel"] == nil {
		t.Fatalf("the form's elements: %v %v", duckdb, defaults)
	}
	const admins = "11111111-1111-4111-8111-111111111111"
	for _, version := range duckdb {
		for name, c := range map[string]struct {
			directory, console, tenant string // tenant: a name typed over the default ("": the default)
			wantConsole                bool
		}{
			"the server's directory": {directory: admins},
			"another directory, a console, a typed tenant": {directory: "44444444-4444-4444-8444-444444444444",
				console: "66666666-6666-4666-8666-666666666666", tenant: "acme", wantConsole: true},
		} {
			t.Run(version+", "+name, func(t *testing.T) {
				// the text boxes' defaults, then the answers a person types (those without a literal default)
				steps := map[string]map[string]any{}
				for st, d := range defaults {
					steps[st] = map[string]any{}
					for k, v := range d {
						steps[st][k] = v
					}
				}
				for k, v := range map[string]any{"tenantId": admins, "apiAppId": "22222222-2222-4222-8222-222222222222",
					"consoleAppId": "33333333-3333-4333-8333-333333333333"} {
					steps["admins"][k] = v
				}
				for k, v := range map[string]any{"duckdb": version, "tenantId": c.directory, "apiAppId": "55555555-5555-4555-8555-555555555555",
					"consoleAppId": c.console} {
					steps["tenant"][k] = v
				}
				if c.tenant != "" {
					steps["tenant"]["name"] = c.tenant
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
				// main.bicep's channelSigner, bootstrapChannel and bootstrapSection (checkBicep holds them
				// to this)
				channelSigner := "azure:kista-channel/0123456789abcdef0123456789abcdef"
				channel := union(boot["channel"].(map[string]any), map[string]any{"kind": "signed", "key": channelSigner})
				section := map[string]any{"tenant": boot["tenant"], "channels": []any{channel}}
				for _, k := range []string{"versions", "issuer", "grants"} {
					if v, ok := boot[k]; ok {
						section[k] = v
					}
				}
				tenant := boot["tenant"].(map[string]any)["name"]
				cfg := map[string]any{
					"store": map[string]any{"kind": "sqlite", "sqlite": map[string]any{"path": "/var/lib/kista/kista.db"}},
					"serve": map[string]any{"public_url": "https://kista.example", "shutdown_timeout": "120s", "default_tenant": tenant},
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
				if b.Tenant.Name != steps["tenant"]["name"] || len(b.Channels) != 1 || b.Channels[0].Name != defaults["tenant"]["channel"] ||
					b.Channels[0].Kind != "signed" || b.Channels[0].Key != channelSigner || len(b.Versions) != 1 ||
					b.Versions[0].Version+"|"+strings.Join(b.Versions[0].CAPIs, ",") != version || len(b.Grants) != 1 || b.Issuer == nil ||
					(b.Issuer.Console != nil) != c.wantConsole || loaded.DefaultTenant() != b.Tenant.Name {
					t.Fatalf("the section loaded: %+v", b)
				}
			})
		}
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
	// spec 0053 phase 5c-6: its credential rows need the server's client key, its publisher key a key
	fill := strings.NewReplacer("sha256:<fingerprint>", "sha256:"+strings.Repeat("0a", 32), "<tid>", "tid", "<id>", "console-app",
		"ssh-ed25519 AAAA… acl-ci", sshKey(t, "acl-ci"))
	loaded, err := Load(write(t, base+"upstreams: { client_key: 'file:client.pem' }\n"+fill.Replace(block)), nil)
	if err != nil {
		t.Fatalf("configuration.md's bootstrap example does not load: %v\n%s", err, block)
	}
	if b := loaded.Bootstrap; len(b.Channels) == 0 || len(b.Upstreams) == 0 || len(b.Credentials) == 0 || len(b.PublisherKeys) == 0 {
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
// and key (channelSigner: azure:<key>/<version>) added, the section's tenant, channels, versions,
// issuer and grants, and the server's default tenant the section's. A change there fails here, to be
// carried into the test.
func checkBicep(t *testing.T) {
	t.Helper()
	src := string(readTemplate(t, "../../deploy/azure-container-apps/main.bicep"))
	space := regexp.MustCompile(`\s+`)
	norm := func(s string) string { return space.ReplaceAllString(strings.TrimSpace(s), " ") }
	have := norm(src)
	for _, want := range []string{
		`var channelSigner = 'azure:${channelKey.name}/${last(split(channelKey.properties.keyUriWithVersion, '/'))}'`,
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

// union is ARM's union of two objects as the template uses it: their members, the latter's winning.
// ARM's merges members that are objects in both too; the template's never share one, so this
// shallow one is the same there.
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
		name := e.ident()
		if v, ok = m[name]; !ok {
			return nil, fmt.Errorf("no member %s (the test's answers name none)", name)
		}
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
	case "concat": // of strings, as the form's outputs use it
		var b strings.Builder
		for i, a := range args {
			if _, ok := a.(string); !ok {
				return nil, fmt.Errorf("concat's argument %d is no string: %v", i, a)
			}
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

// The template test's evaluator refuses what it would otherwise read wrong: a concat of no string, a
// member the answers do not have (the coordinator's review of 5c-5).
func TestEvalARMRefuses(t *testing.T) {
	steps := map[string]map[string]any{"tenant": {"name": "main"}}
	for expr, want := range map[string]string{
		"concat('a', parse('1'))":           "concat's argument 1 is no string",
		"concat('a', steps('tenant').nope)": "no member nope",
		"steps('nope')":                     "no step nope",
	} {
		e := &armExpr{s: expr, steps: steps}
		if _, err := e.value(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", expr, err, want)
		}
	}
	e := &armExpr{s: "concat('a', steps('tenant').name)", steps: steps}
	if v, err := e.value(); err != nil || v != "amain" {
		t.Fatalf("concat: %v %v", v, err)
	}
}
