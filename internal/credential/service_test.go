package credential_test

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0049: who writes and who reads a tenant's credentials; what is read back; If-Match; the
// events' members; a removal refused while an upstream names the credential.
func TestCredentialService(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		sp := spec("enterest")
		sp.Scope, sp.Audience = "install", "aud"
		// a tenant's administrator writes; an auditor and a stranger do not
		for name, a := range map[string]authz.Actor{"an auditor": auditor, "a stranger": stranger} {
			if _, err := en.svc.Add(ctx, a, "acme", sp); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("%s added a credential: %v", name, err)
			}
		}
		if _, err := en.svc.Add(ctx, tenantAdmin, "other", sp); !errors.Is(err, authz.ErrDenied) {
			t.Fatalf("another tenant's administrator: %v", err)
		}
		if _, err := en.svc.Add(ctx, osAdmin, "nobody", sp); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("an unknown tenant: %v", err)
		}
		v, err := en.svc.Add(ctx, tenantAdmin, "acme", sp)
		if err != nil {
			t.Fatal(err)
		}
		// read back: every member, the key's fingerprint and public key, used_by
		if v.Name != "enterest" || v.TokenURL != tokenURL || v.ClientID != "client-1" || v.Scope != "install" || v.Audience != "aud" ||
			v.Prefix != prefix || v.KeyID != en.key.ID || v.Fingerprint != en.key.Fingerprint || string(v.PublicKey) != string(en.key.PublicKey) ||
			v.Version != 1 || v.CreatedBy != tenantAdmin.String() || len(v.UsedBy) != 0 {
			t.Fatalf("added: %+v", v)
		}
		ev, err := en.st.LastEvent(ctx, en.acme.ID, "credential.add")
		if err != nil || ev.Subject != "credential:enterest" || ev.Actor != tenantAdmin.String() ||
			ev.Data != `{"audience":"aud","client_id":"client-1","fingerprint":"`+en.key.Fingerprint+`","key":"`+en.key.ID+
				`","name":"enterest","prefix":"`+prefix+`","scope":"install","token_url":"`+tokenURL+`"}` {
			t.Fatalf("credential.add: %+v %v", ev, err)
		}
		if _, err := en.svc.Add(ctx, tenantAdmin, "acme", sp); !errors.Is(err, store.ErrExists) {
			t.Fatalf("the same name twice: %v", err)
		}
		en.upstream(t, "mirror-b", "tenant:enterest")
		en.upstream(t, "mirror-a", "tenant:enterest")
		en.upstream(t, "server", "enterest") // a configured credential of the same name is another

		for name, a := range map[string]authz.Actor{"its administrator": tenantAdmin, "its auditor": auditor, "a server administrator": osAdmin} {
			got, err := en.svc.Get(ctx, a, "acme", "enterest")
			if err != nil || got.TenantCredential != v.TenantCredential || got.Fingerprint != en.key.Fingerprint ||
				string(got.PublicKey) != string(en.key.PublicKey) || strings.Join(got.UsedBy, ",") != "mirror-a,mirror-b" {
				t.Fatalf("%s reads: %+v %v", name, got, err)
			}
			vs, err := en.svc.List(ctx, a, "acme")
			if err != nil || len(vs) != 1 || vs[0].Name != "enterest" || strings.Join(vs[0].UsedBy, ",") != "mirror-a,mirror-b" {
				t.Fatalf("%s lists: %+v %v", name, vs, err)
			}
		}
		if _, err := en.svc.Get(ctx, stranger, "acme", "enterest"); !errors.Is(err, authz.ErrDenied) {
			t.Fatalf("a stranger read: %v", err)
		}
		if _, err := en.svc.List(ctx, auditor, "other"); !errors.Is(err, authz.ErrDenied) {
			t.Fatalf("an auditor of another tenant: %v", err)
		}
		if _, err := en.svc.Get(ctx, tenantAdmin, "acme", "nosuch"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("no such credential: %v", err)
		}
		if vs, err := en.svc.List(ctx, osAdmin, "other"); err != nil || len(vs) != 0 {
			t.Fatalf("another tenant holds none: %+v %v", vs, err)
		}

		// a change: every member stated, If-Match, the members that moved
		k2 := en.addKey(t, "acme", "second.pem")
		ch := sp
		ch.TokenURL, ch.Scope, ch.Audience, ch.KeyID = "https://idp.example/v2/token", "", "aud", k2.ID
		for name, a := range map[string]authz.Actor{"an auditor": auditor, "a stranger": stranger} {
			if _, err := en.svc.Put(ctx, a, "acme", ch, 0); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("%s changed a credential: %v", name, err)
			}
		}
		if _, err := en.svc.Put(ctx, tenantAdmin, "acme", ch, v.Version+1); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a stale If-Match: %v", err)
		}
		w, err := en.svc.Put(ctx, tenantAdmin, "acme", ch, v.Version)
		if err != nil {
			t.Fatal(err)
		}
		if w.Version != 2 || w.TokenURL != "https://idp.example/v2/token" || w.Scope != "" || w.Audience != "aud" || w.KeyID != k2.ID ||
			w.Fingerprint != k2.Fingerprint || string(w.PublicKey) != string(k2.PublicKey) || w.ChangedBy != tenantAdmin.String() ||
			strings.Join(w.UsedBy, ",") != "mirror-a,mirror-b" {
			t.Fatalf("changed: %+v", w)
		}
		ev, err = en.st.LastEvent(ctx, en.acme.ID, "credential.change")
		if err != nil || ev.Subject != "credential:enterest" ||
			ev.Data != `{"audience":"aud","changed":["token_url","scope","key"],"client_id":"client-1","fingerprint":"`+k2.Fingerprint+
				`","key":"`+k2.ID+`","name":"enterest","prefix":"`+prefix+`","scope":"","token_url":"https://idp.example/v2/token"}` {
			t.Fatalf("credential.change: %+v %v", ev, err)
		}
		// the prefix does not change: another prefix is another credential
		moved := ch
		moved.Prefix = "https://source.example/beta"
		if _, err := en.svc.Put(ctx, tenantAdmin, "acme", moved, 0); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "prefix does not change") {
			t.Fatalf("a prefix in a PUT: %v", err)
		}
		missing := ch
		missing.Name = "nosuch"
		if _, err := en.svc.Put(ctx, tenantAdmin, "acme", missing, 0); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a PUT of no credential: %v", err)
		}
		missing.Name = "No Such"
		if _, err := en.svc.Put(ctx, tenantAdmin, "acme", missing, 0); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a PUT at a path that names none: %v", err)
		}
		// a PUT that states what is there writes nothing: no version, no event
		n, _ := store.CountRaw(ctx, en.st, "events", "kind = 'credential.change'")
		if same, err := en.svc.Put(ctx, tenantAdmin, "acme", ch, w.Version); err != nil || same.Version != w.Version {
			t.Fatalf("an unchanged PUT: %+v %v", same, err)
		}
		if m, _ := store.CountRaw(ctx, en.st, "events", "kind = 'credential.change'"); m != n {
			t.Fatalf("an unchanged PUT wrote %d events", m-n)
		}

		// the key's list of the credentials that name it follows
		named, err := en.st.CredentialsNaming(ctx, en.acme.ID)
		if err != nil || len(named[en.key.ID]) != 0 || strings.Join(named[k2.ID], ",") != "enterest" {
			t.Fatalf("credentials by key: %v %v", named, err)
		}

		// removal: refused while an upstream names it, naming them
		for name, a := range map[string]authz.Actor{"an auditor": auditor, "a stranger": stranger} {
			if err := en.svc.Remove(ctx, a, "acme", "enterest", 0); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("%s removed a credential: %v", name, err)
			}
		}
		err = en.svc.Remove(ctx, tenantAdmin, "acme", "enterest", 0)
		if !errors.Is(err, credential.ErrInUse) || !strings.Contains(err.Error(), "the upstreams mirror-a, mirror-b name") {
			t.Fatalf("a removal while in use: %v", err)
		}
		if _, err := en.svc.Get(ctx, tenantAdmin, "acme", "enterest"); err != nil {
			t.Fatalf("the refused removal removed it: %v", err)
		}
		if err := store.ExecRaw(ctx, en.st, "UPDATE upstreams SET credential = NULL WHERE credential = 'tenant:enterest'"); err != nil {
			t.Fatal(err)
		}
		if err := en.svc.Remove(ctx, tenantAdmin, "acme", "enterest", w.Version+5); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a stale If-Match: %v", err)
		}
		if err := en.svc.Remove(ctx, tenantAdmin, "acme", "enterest", w.Version); err != nil {
			t.Fatal(err)
		}
		ev, err = en.st.LastEvent(ctx, en.acme.ID, "credential.remove")
		if err != nil || ev.Subject != "credential:enterest" || ev.Data != `{"name":"enterest"}` {
			t.Fatalf("credential.remove: %+v %v", ev, err)
		}
		if err := en.svc.Remove(ctx, tenantAdmin, "acme", "enterest", 0); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("removed twice: %v", err)
		}
		// the configured credential's upstream was never the tenant credential's
		if _, err := en.st.CredentialUses(ctx, en.acme.ID); err != nil {
			t.Fatal(err)
		}
	})
}

// Spec 0049: the grammar of each member, each length the column's width, and no control character
// in any of them.
func TestCredentialGrammar(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		n := 0
		try := func(mut func(*credential.Spec)) error {
			n++
			sp := spec(fmt.Sprintf("c%d", n))
			mut(&sp)
			_, err := en.svc.Add(ctx, tenantAdmin, "acme", sp)
			if err == nil {
				if err := en.svc.Remove(ctx, tenantAdmin, "acme", sp.Name, 0); err != nil {
					t.Fatal(err)
				}
			}
			return err
		}
		long := func(base string, n int) string { return base + strings.Repeat("a", n-len(base)) }
		type row struct {
			name string
			mut  func(*credential.Spec)
			ok   bool
		}
		rows := []row{
			{"a name of 32", func(s *credential.Spec) { s.Name = "a" + strings.Repeat("b", 31) }, true},
			{"a name of 33", func(s *credential.Spec) { s.Name = "a" + strings.Repeat("b", 32) }, false},
			{"an empty name", func(s *credential.Spec) { s.Name = "" }, false},
			{"a name in another case", func(s *credential.Spec) { s.Name = "Enterest" }, false},
			{"a name that starts with a digit", func(s *credential.Spec) { s.Name = "1a" }, false},
			{"a name with a colon", func(s *credential.Spec) { s.Name = "tenant:a" }, false},
			{"a name with a newline", func(s *credential.Spec) { s.Name = "a\n" }, false},

			{"token_url: a path", func(s *credential.Spec) { s.TokenURL = "https://idp.example/realms/a/protocol/openid-connect/token" }, true},
			{"token_url: a port", func(s *credential.Spec) { s.TokenURL = "https://idp.example:8443/token" }, true},
			{"token_url: 1,024 bytes", func(s *credential.Spec) { s.TokenURL = long("https://idp.example/", 1024) }, true},
			{"token_url: 1,025 bytes", func(s *credential.Spec) { s.TokenURL = long("https://idp.example/", 1025) }, false},
			{"token_url: empty", func(s *credential.Spec) { s.TokenURL = "" }, false},
			{"token_url: a query", func(s *credential.Spec) { s.TokenURL = "https://idp.example/token?x=1" }, false},
			{"token_url: an empty query", func(s *credential.Spec) { s.TokenURL = "https://idp.example/token?" }, false},
			{"token_url: a fragment", func(s *credential.Spec) { s.TokenURL = "https://idp.example/token#x" }, false},
			{"token_url: an empty fragment", func(s *credential.Spec) { s.TokenURL = "https://idp.example/token#" }, false},
			{"token_url: ..", func(s *credential.Spec) { s.TokenURL = "https://idp.example/a/../token" }, false},
			{"token_url: an escaped ..", func(s *credential.Spec) { s.TokenURL = "https://idp.example/a/%2e%2e/token" }, false},
			{"token_url: user info", func(s *credential.Spec) { s.TokenURL = "https://user:pw@idp.example/token" }, false},
			{"token_url: no host", func(s *credential.Spec) { s.TokenURL = "https:///token" }, false},
			{"token_url: only a port", func(s *credential.Spec) { s.TokenURL = "https://:443/token" }, false},
			{"token_url: relative", func(s *credential.Spec) { s.TokenURL = "/token" }, false},
			{"token_url: http", func(s *credential.Spec) { s.TokenURL = "http://idp.example/token" }, false},
			{"token_url: http to loopback outside dev", func(s *credential.Spec) { s.TokenURL = "http://127.0.0.1:8080/token" }, false},
			{"token_url: another scheme", func(s *credential.Spec) { s.TokenURL = "file:///etc/passwd" }, false},
			{"token_url: a space", func(s *credential.Spec) { s.TokenURL = "https://idp.example/to ken" }, false},
			{"token_url: a control character", func(s *credential.Spec) { s.TokenURL = "https://idp.example/token\r\nX: y" }, false},
			{"token_url: a tab", func(s *credential.Spec) { s.TokenURL = "https://idp.example/\ttoken" }, false},
			{"token_url: not ASCII", func(s *credential.Spec) { s.TokenURL = "https://idp.example/tok\u00e9n" }, false},

			// a percent in the authority: Go's parser decodes it, into a control character or bytes that are not UTF-8
			{"token_url: a C1 control character in the host", func(s *credential.Spec) { s.TokenURL = "https://%C2%85evil.example/t" }, false},
			{"token_url: bytes that are not UTF-8 in the host", func(s *credential.Spec) { s.TokenURL = "https://%FF%FEidp.example/t" }, false},
			{"token_url: an encoded letter in the host", func(s *credential.Spec) { s.TokenURL = "https://idp%2Eexample/t" }, false},
			{"token_url: a percent in the port", func(s *credential.Spec) { s.TokenURL = "https://idp.example:%34%34%33/t" }, false},
			{"token_url: a backslash before an at sign", func(s *credential.Spec) { s.TokenURL = "https://idp.example\\@evil.example/t" }, false},
			{"token_url: a percent in the path only", func(s *credential.Spec) { s.TokenURL = "https://idp.example/a%20b/token" }, true},
			{"prefix: a C1 control character in the host", func(s *credential.Spec) { s.Prefix = "https://%C2%85evil.example/acme" }, false},
			{"prefix: bytes that are not UTF-8 in the host", func(s *credential.Spec) { s.Prefix = "https://%FF.example" }, false},
			{"prefix: an encoded letter in the host", func(s *credential.Spec) { s.Prefix = "https://source%2Eexample/acme" }, false},
			{"prefix: a percent in the path only", func(s *credential.Spec) { s.Prefix = "https://source.example/a%20b" }, true},

			{"prefix: a host alone", func(s *credential.Spec) { s.Prefix = "https://source.example" }, true},
			{"prefix: 1,024 bytes", func(s *credential.Spec) { s.Prefix = long("https://source.example/", 1024) }, true},
			{"prefix: 1,025 bytes", func(s *credential.Spec) { s.Prefix = long("https://source.example/", 1025) }, false},
			{"prefix: empty", func(s *credential.Spec) { s.Prefix = "" }, false},
			{"prefix: http", func(s *credential.Spec) { s.Prefix = "http://source.example/acme" }, false},
			{"prefix: a query", func(s *credential.Spec) { s.Prefix = "https://source.example/acme?x" }, false},
			{"prefix: a fragment", func(s *credential.Spec) { s.Prefix = "https://source.example/acme#x" }, false},
			{"prefix: ..", func(s *credential.Spec) { s.Prefix = "https://source.example/acme/../beta" }, false},
			{"prefix: user info", func(s *credential.Spec) { s.Prefix = "https://u@source.example/acme" }, false},
			{"prefix: a control character", func(s *credential.Spec) { s.Prefix = "https://source.example/acme\x00" }, false},
			{"prefix: a space", func(s *credential.Spec) { s.Prefix = "https://source.example/ac me" }, false},

			{"client_id: every printable character", func(s *credential.Spec) { s.ClientID = "!~a@b.example:{x}/y" }, true},
			{"client_id: 255 bytes", func(s *credential.Spec) { s.ClientID = strings.Repeat("c", 255) }, true},
			{"client_id: 256 bytes", func(s *credential.Spec) { s.ClientID = strings.Repeat("c", 256) }, false},
			{"client_id: empty", func(s *credential.Spec) { s.ClientID = "" }, false},
			{"client_id: a space", func(s *credential.Spec) { s.ClientID = "a b" }, false},
			{"client_id: a control character", func(s *credential.Spec) { s.ClientID = "a\x07b" }, false},
			{"client_id: DEL", func(s *credential.Spec) { s.ClientID = "a\x7fb" }, false},
			{"client_id: not ASCII", func(s *credential.Spec) { s.ClientID = "caf\u00e9" }, false},

			{"audience: none", func(s *credential.Spec) { s.Audience = "" }, true},
			{"audience: a URL", func(s *credential.Spec) { s.Audience = "https://source.example/api?x=1#y" }, true},
			{"audience: 255 bytes", func(s *credential.Spec) { s.Audience = strings.Repeat("a", 255) }, true},
			{"audience: 256 bytes", func(s *credential.Spec) { s.Audience = strings.Repeat("a", 256) }, false},
			{"audience: a space", func(s *credential.Spec) { s.Audience = "a b" }, false},
			{"audience: a control character", func(s *credential.Spec) { s.Audience = "a\nb" }, false},

			{"scope: none", func(s *credential.Spec) { s.Scope = "" }, true},
			{"scope: one token", func(s *credential.Spec) { s.Scope = "install" }, true},
			{"scope: tokens", func(s *credential.Spec) { s.Scope = "install read:x https://source.example/.default" }, true},
			{"scope: 1,024 bytes", func(s *credential.Spec) { s.Scope = strings.Repeat("s", 1024) }, true},
			{"scope: 1,025 bytes", func(s *credential.Spec) { s.Scope = strings.Repeat("s", 1025) }, false},
			{"scope: two spaces", func(s *credential.Spec) { s.Scope = "install  read" }, false},
			{"scope: a leading space", func(s *credential.Spec) { s.Scope = " install" }, false},
			{"scope: a trailing space", func(s *credential.Spec) { s.Scope = "install " }, false},
			{"scope: a quote", func(s *credential.Spec) { s.Scope = `a"b` }, false},
			{"scope: a backslash", func(s *credential.Spec) { s.Scope = `a\b` }, false},
			{"scope: a tab", func(s *credential.Spec) { s.Scope = "a\tb" }, false},
			{"scope: a control character", func(s *credential.Spec) { s.Scope = "a\x01" }, false},
			{"scope: not ASCII", func(s *credential.Spec) { s.Scope = "caf\u00e9" }, false},
		}
		for _, r := range rows {
			err := try(r.mut)
			if r.ok && err != nil || !r.ok && !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v, want ok %v", r.name, err, r.ok)
			}
			if err != nil && strings.ContainsAny(err.Error(), "\r\n\x00\x07") {
				t.Errorf("%s: the refusal carries a control character: %q", r.name, err)
			}
		}
		// the same grammar at a change
		en.add(t, spec("kept"))
		for _, r := range rows {
			if strings.HasPrefix(r.name, "a name") || strings.HasPrefix(r.name, "an empty name") || strings.HasPrefix(r.name, "prefix") {
				continue // a PUT's name is its path, and its prefix the row's
			}
			sp := spec("kept")
			r.mut(&sp)
			_, err := en.svc.Put(ctx, tenantAdmin, "acme", sp, 0)
			if r.ok && err != nil || !r.ok && !errors.Is(err, store.ErrInvalid) {
				t.Errorf("a change, %s: %v, want ok %v", r.name, err, r.ok)
			}
		}
		// http to loopback, in the dev profile only (egress.allow_loopback_http): a loopback address or
		// localhost, nothing else
		en.svc.AllowHTTP = true
		for raw, ok := range map[string]bool{"http://127.0.0.1:8080/token": true, "http://localhost:8080/token": true, "http://[::1]:8080/token": true,
			"http://idp.example/token": false, "http://10.0.0.1/token": false, "http://127.0.0.1.example/token": false} {
			err := try(func(s *credential.Spec) { s.TokenURL = raw })
			if ok != (err == nil) {
				t.Errorf("dev, %s: %v, want ok %v", raw, err, ok)
			}
		}
		if n, err := store.CountRaw(ctx, en.st, "tenant_credentials", "name <> 'kept'"); err != nil || n != 0 {
			t.Fatalf("rows left: %d %v", n, err)
		}
	})
}

// Spec 0049: the key a credential signs with: one of this tenant's live client keys; left out, the
// tenant's only live key; with two it must be named; never another tenant's. And the ceiling.
func TestCredentialKeyAndCeiling(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		// defaulted: the tenant's only live key
		if v := en.add(t, spec("one")); v.KeyID != en.key.ID {
			t.Fatalf("defaulted to %s", v.KeyID)
		}
		// another tenant's key, a key that does not exist: one answer, which names no key
		for name, id := range map[string]string{"another tenant's key": en.otherKey.ID, "no key": "00000000-0000-0000-0000-000000000000", "a fingerprint": en.key.Fingerprint} {
			sp := spec("x")
			sp.KeyID = id
			_, err := en.svc.Add(ctx, tenantAdmin, "acme", sp)
			if !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "key_id is not a live client key of this tenant") {
				t.Errorf("%s: %v", name, err)
			}
			sp.Name = "one"
			if _, err := en.svc.Put(ctx, tenantAdmin, "acme", sp, 0); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s in a change: %v", name, err)
			}
		}
		// with two live keys it must be named
		k2 := en.addKey(t, "acme", "second.pem")
		if _, err := en.svc.Add(ctx, tenantAdmin, "acme", spec("two")); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "2 live client keys: key_id names one") {
			t.Fatalf("two live keys, none named: %v", err)
		}
		if _, err := en.svc.Put(ctx, tenantAdmin, "acme", spec("one"), 0); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("two live keys, none named in a change: %v", err)
		}
		sp := spec("two")
		sp.KeyID = k2.ID
		if v := en.add(t, sp); v.KeyID != k2.ID || v.Fingerprint != k2.Fingerprint {
			t.Fatalf("named: %+v", v)
		}
		// a retired key is no key to name; with one live key left, it is the default again
		if _, err := en.ks.RetireClient(ctx, tenantAdmin, "acme", en.key.ID, 0); !errors.Is(err, keys.ErrState) {
			t.Fatalf("retiring a key a credential names: %v", err)
		}
		one := spec("one")
		one.KeyID = k2.ID
		if _, err := en.svc.Put(ctx, tenantAdmin, "acme", one, 0); err != nil { // the rotation: each credential moved to the new key
			t.Fatal(err)
		}
		if _, err := en.ks.RetireClient(ctx, tenantAdmin, "acme", en.key.ID, 0); err != nil {
			t.Fatalf("retiring the old key once nothing names it: %v", err)
		}
		sp = spec("three")
		sp.KeyID = en.key.ID
		if _, err := en.svc.Add(ctx, tenantAdmin, "acme", sp); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a retired key named: %v", err)
		}
		if v := en.add(t, spec("three")); v.KeyID != k2.ID {
			t.Fatalf("the only live key: %+v", v)
		}
		// a tenant without a live key adds nothing, and reads why
		if err := store.ExecRaw(ctx, en.st, "UPDATE client_keys SET retired_at = created_at WHERE tenant_id = ?", en.other.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := en.svc.Add(ctx, osAdmin, "other", spec("x")); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "no live client key") {
			t.Fatalf("a tenant without a key: %v", err)
		}

		// the ceiling: limits.ceilings.credentials
		was := store.CurrentCeilings()
		c := was
		c.Credentials = 3
		store.SetCeilings(c)
		t.Cleanup(func() { store.SetCeilings(was) })
		if _, err := en.svc.Add(ctx, tenantAdmin, "acme", spec("four")); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "at most 3 credentials") {
			t.Fatalf("over the ceiling: %v", err)
		}
		if err := en.svc.Remove(ctx, tenantAdmin, "acme", "three", 0); err != nil {
			t.Fatal(err)
		}
		if _, err := en.svc.Add(ctx, tenantAdmin, "acme", spec("four")); err != nil {
			t.Fatalf("below the ceiling again: %v", err)
		}
	})
}

// Spec 0049: the lock. A key's retire and a PUT that names it run under the tenant's upstream lock,
// each reading what guards it in its own transaction: whichever order they take, a credential is
// never left naming a retired key.
func TestRetireRacesPut(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		en.add(t, spec("enterest"))
		for i := range 12 {
			k := en.addKey(t, "acme", fmt.Sprintf("race%d.pem", i))
			var wg sync.WaitGroup
			var putErr, retireErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				sp := spec("enterest")
				sp.KeyID = k.ID
				_, putErr = en.svc.Put(ctx, tenantAdmin, "acme", sp, 0)
			}()
			go func() {
				defer wg.Done()
				_, retireErr = en.ks.RetireClient(ctx, tenantAdmin, "acme", k.ID, 0)
			}()
			wg.Wait()
			// exactly one of the two holds: the credential names the key and the key is live, or the key
			// is retired and the credential names another
			if (putErr == nil) == (retireErr == nil) {
				t.Fatalf("round %d: the PUT %v, the retire %v", i, putErr, retireErr)
			}
			if putErr != nil && !errors.Is(putErr, store.ErrInvalid) || retireErr != nil && !errors.Is(retireErr, keys.ErrState) {
				t.Fatalf("round %d: the PUT %v, the retire %v", i, putErr, retireErr)
			}
			if n, err := store.CountRaw(ctx, en.st, "tenant_credentials c JOIN client_keys k ON k.id = c.key_id", "k.retired_at IS NOT NULL"); err != nil || n != 0 {
				t.Fatalf("round %d: %d credentials name a retired key (%v)", i, n, err)
			}
			if putErr == nil { // free the key for the next round's retire of this one
				back := spec("enterest")
				back.KeyID = en.key.ID
				if _, err := en.svc.Put(ctx, tenantAdmin, "acme", back, 0); err != nil {
					t.Fatal(err)
				}
				if _, err := en.ks.RetireClient(ctx, tenantAdmin, "acme", k.ID, 0); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}

// Spec 0049: where a request may go. The token endpoint and the prefix are checked against
// egress.hosts at the write, with nothing resolved; at a use the tenants' egress client decides
// again: its host list, no redirect, never the deployment's own host.
func TestCredentialEgress(t *testing.T) {
	tenants(t, func(t *testing.T, en *tenv) {
		// at the write: both hosts, before anything is stored
		list := hostList{"idp.example": true, "source.example": true}
		en.svc.Hosts = list
		en.add(t, spec("listed"))
		for name, mut := range map[string]func(*credential.Spec){
			"token_url": func(s *credential.Spec) { s.TokenURL = "https://rogue.example/token" },
			"prefix":    func(s *credential.Spec) { s.Prefix = "https://rogue.example/acme" },
		} {
			sp := spec("rogue")
			mut(&sp)
			_, err := en.svc.Add(ctx, tenantAdmin, "acme", sp)
			var he *egress.HostError
			if !errors.As(err, &he) || he.Host != "rogue.example" {
				t.Fatalf("%s off egress.hosts at an add: %v", name, err)
			}
		}
		moved := spec("listed")
		moved.TokenURL = "https://rogue.example/token"
		var he *egress.HostError
		if _, err := en.svc.Put(ctx, tenantAdmin, "acme", moved, 0); !errors.As(err, &he) || he.Host != "rogue.example" {
			t.Fatalf("token_url off egress.hosts at a change: %v", err)
		}
		if !strings.Contains(en.logs.String(), "host=rogue.example") || !strings.Contains(en.logs.String(), "tenant=acme") {
			t.Fatalf("the refusal is logged with its tenant:\n%s", en.logs)
		}
		if n, _ := store.CountRaw(ctx, en.st, "tenant_credentials", "name = 'rogue'"); n != 0 {
			t.Fatal("a refused credential was stored")
		}
		en.svc.Hosts = nil

		// at the use: the tenants' egress client, against a local endpoint (http on loopback is the dev
		// profile's)
		var hits []string
		var mu sync.Mutex
		seen := func() string {
			mu.Lock()
			defer mu.Unlock()
			got := strings.Join(hits, ",")
			hits = nil
			return got
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits = append(hits, r.URL.Path)
			mu.Unlock()
			switch r.URL.Path {
			case "/moved":
				http.Redirect(w, r, "/token", http.StatusTemporaryRedirect)
			default:
				_, _ = w.Write([]byte(`{"access_token":"real","expires_in":60}`))
			}
		}))
		t.Cleanup(srv.Close)
		addr := srv.Listener.Addr().(*net.TCPAddr).AddrPort()
		allow := []egress.Allow{{Prefix: netip.MustParsePrefix("127.0.0.1/32"), Ports: []uint16{addr.Port()}}}
		client := func(cfg egress.Config) *egress.Client {
			cfg.Allow, cfg.AllowLoopbackHTTP = allow, true
			c, err := egress.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			return c
		}
		en.svc.AllowHTTP = true
		base := "http://" + addr.String()
		add := func(name, path string) {
			t.Helper()
			sp := spec(name)
			sp.TokenURL = base + path
			en.add(t, sp)
		}
		add("direct", "/token")
		add("moved", "/moved")
		check := func(name string) credential.CheckResult {
			t.Helper()
			en.advance(2 * time.Minute)
			res, err := en.svc.Check(ctx, tenantAdmin, "acme", name)
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		en.tc.Post = client(egress.Config{})
		if res := check("direct"); res.Outcome != "ok" {
			t.Fatalf("through the egress client: %+v", res)
		}
		// a redirect is the answer, never followed: the assertion goes to the URL's host only
		seen()
		if res := check("moved"); res.Outcome != "no-token" || res.Status != http.StatusTemporaryRedirect {
			t.Fatalf("a redirect: %+v", res)
		}
		if got := seen(); got != "/moved" {
			t.Fatalf("the redirect was followed: %v", got)
		}
		// the deployment's own host is never posted to
		en.tc.Post = client(egress.Config{OwnHost: addr.String()})
		if res := check("direct"); res.Outcome != "unreachable" || seen() != "" {
			t.Fatalf("the deployment's own host: %+v", res)
		}
		// egress.hosts enforced: the dial decides again, whatever the write let through
		hosts, err := egress.NewHosts([]string{"idp.example"})
		if err != nil {
			t.Fatal(err)
		}
		en.tc.Post = client(egress.Config{Hosts: hosts})
		if res := check("direct"); res.Outcome != "egress-host" || res.Host != "127.0.0.1" || seen() != "" {
			t.Fatalf("a host off egress.hosts at the use: %+v", res)
		}
		// http outside dev: the write refuses it, and a row written before is not posted to
		en.svc.AllowHTTP = false
		sp := spec("plain")
		sp.TokenURL = base + "/token"
		if _, err := en.svc.Add(ctx, tenantAdmin, "acme", sp); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("http outside dev at the write: %v", err)
		}
		en.tc.Post = func() *egress.Client {
			c, err := egress.New(egress.Config{Allow: allow})
			if err != nil {
				t.Fatal(err)
			}
			return c
		}()
		if res := check("direct"); res.Outcome != "unreachable" || seen() != "" {
			t.Fatalf("http outside dev at the use: %+v", res)
		}
	})
}
