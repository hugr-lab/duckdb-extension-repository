package credential_test

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential/credspec"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-4: the server's credential rows are a server administrator's alone: what is
// read back, If-Match, the server events' members, the upstreams of every tenant that name a row,
// and a removal refused while one does.
func TestCredentialService(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
		sp := spec("enterest")
		sp.Scope, sp.Audience = "install", "aud"
		// no tenant principal writes or reads a row, its own tenant's administrator included
		for name, a := range map[string]authz.Actor{"a tenant's administrator": tenantAdmin, "an auditor": auditor, "a stranger": stranger} {
			if _, err := en.svc.Add(ctx, a, sp); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("%s added a row: %v", name, err)
			}
			if _, err := en.svc.List(ctx, a); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("%s listed the rows: %v", name, err)
			}
		}
		v, err := en.svc.Add(ctx, osAdmin, sp)
		if err != nil {
			t.Fatal(err)
		}
		// read back: every member, used_by
		if v.Name != "enterest" || v.TokenURL != tokenURL || v.ClientID != "client-1" || v.Scope != "install" || v.Audience != "aud" ||
			v.Prefix != prefix || v.AllowPublic || v.Version != 1 || v.CreatedBy != osAdmin.String() || len(v.UsedBy) != 0 {
			t.Fatalf("added: %+v", v)
		}
		// a server event, none in a tenant
		ev, err := en.st.LastEvent(ctx, audit.ServerTenant, "credential.add")
		if err != nil || ev.Subject != "credential:enterest" || ev.Actor != osAdmin.String() ||
			ev.Data != `{"allow_public":false,"audience":"aud","client_id":"client-1","name":"enterest","prefix":"`+prefix+
				`","scope":"install","token_url":"`+tokenURL+`"}` {
			t.Fatalf("credential.add: %+v %v", ev, err)
		}
		if _, err := en.svc.Add(ctx, osAdmin, sp); !errors.Is(err, store.ErrExists) {
			t.Fatalf("the same name twice: %v", err)
		}
		en.upstream(t, "mirror-b", "enterest")
		en.upstream(t, "mirror-a", "enterest")
		en.upstream(t, "theirs", "enterest")
		en.upstream(t, "server", "configured") // a file entry's name is no row's
		// spec 0053 phase 5b-6: the server's upstreams, by name
		uses := []store.CredentialUse{{Upstream: "mirror-a"}, {Upstream: "mirror-b"}, {Upstream: "theirs"}}

		got, err := en.svc.Get(ctx, osAdmin, "enterest")
		if err != nil || got.Credential != v.Credential || !slices.Equal(got.UsedBy, uses) {
			t.Fatalf("read: %+v %v", got, err)
		}
		vs, err := en.svc.List(ctx, osAdmin)
		if err != nil || len(vs) != 1 || vs[0].Name != "enterest" || !slices.Equal(vs[0].UsedBy, uses) {
			t.Fatalf("listed: %+v %v", vs, err)
		}
		for name, a := range map[string]authz.Actor{"a tenant's administrator": tenantAdmin, "an auditor": auditor, "a stranger": stranger} {
			if _, err := en.svc.Get(ctx, a, "enterest"); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("%s read a row: %v", name, err)
			}
		}
		if _, err := en.svc.Get(ctx, osAdmin, "nosuch"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("no such row: %v", err)
		}

		// a change: every member stated, If-Match, the members that moved
		ch := sp
		ch.TokenURL, ch.Scope, ch.Audience, ch.AllowPublic = "https://idp.example/v2/token", "", "aud", true
		for name, a := range map[string]authz.Actor{"a tenant's administrator": tenantAdmin, "an auditor": auditor, "a stranger": stranger} {
			if _, err := en.svc.Put(ctx, a, ch, 0); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("%s changed a row: %v", name, err)
			}
		}
		if _, err := en.svc.Put(ctx, osAdmin, ch, v.Version+1); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a stale If-Match: %v", err)
		}
		w, err := en.svc.Put(ctx, osAdmin, ch, v.Version)
		if err != nil {
			t.Fatal(err)
		}
		if w.Version != 2 || w.TokenURL != "https://idp.example/v2/token" || w.Scope != "" || w.Audience != "aud" || !w.AllowPublic ||
			w.ChangedBy != osAdmin.String() || !slices.Equal(w.UsedBy, uses) {
			t.Fatalf("changed: %+v", w)
		}
		ev, err = en.st.LastEvent(ctx, audit.ServerTenant, "credential.change")
		if err != nil || ev.Subject != "credential:enterest" ||
			ev.Data != `{"allow_public":true,"audience":"aud","changed":["token_url","scope","allow_public"],"client_id":"client-1","name":"enterest",`+
				`"prefix":"`+prefix+`","scope":"","token_url":"https://idp.example/v2/token"}` {
			t.Fatalf("credential.change: %+v %v", ev, err)
		}
		// and in no tenant (spec 0053 phase 5b-6: the upstreams that name the row are the server's)
		for _, tn := range []store.Tenant{en.acme, en.other} {
			evs, err := en.st.ListEvents(ctx, tn.ID, store.EventFilter{Kinds: []string{"credential.change"}, Limit: 10})
			if err != nil || len(evs) != 0 {
				t.Fatalf("credential.change in %s: %+v %v", tn.Name, evs, err)
			}
		}
		// the prefix does not change: another prefix is another credential
		moved := ch
		moved.Prefix = "https://source.example/beta"
		if _, err := en.svc.Put(ctx, osAdmin, moved, 0); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "prefix does not change") {
			t.Fatalf("a prefix in a PUT: %v", err)
		}
		missing := ch
		missing.Name = "nosuch"
		if _, err := en.svc.Put(ctx, osAdmin, missing, 0); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a PUT of no row: %v", err)
		}
		missing.Name = "No Such"
		if _, err := en.svc.Put(ctx, osAdmin, missing, 0); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a PUT at a path that names none: %v", err)
		}
		// a PUT that states what is there writes nothing: no version, no event
		n, _ := store.CountRaw(ctx, en.st, "events", "kind = 'credential.change'")
		if same, err := en.svc.Put(ctx, osAdmin, ch, w.Version); err != nil || same.Version != w.Version {
			t.Fatalf("an unchanged PUT: %+v %v", same, err)
		}
		if m, _ := store.CountRaw(ctx, en.st, "events", "kind = 'credential.change'"); m != n {
			t.Fatalf("an unchanged PUT wrote %d events", m-n)
		}

		// removal: refused while an upstream names it, naming them (spec 0053 phase 5b-6: the server's)
		for name, a := range map[string]authz.Actor{"a tenant's administrator": tenantAdmin, "an auditor": auditor, "a stranger": stranger} {
			if err := en.svc.Remove(ctx, a, "enterest", 0); !errors.Is(err, authz.ErrDenied) {
				t.Fatalf("%s removed a row: %v", name, err)
			}
		}
		err = en.svc.Remove(ctx, osAdmin, "enterest", 0)
		if !errors.Is(err, credential.ErrInUse) || !strings.Contains(err.Error(), "the upstreams mirror-a, mirror-b, theirs name") {
			t.Fatalf("a removal while in use: %v", err)
		}
		if _, err := en.svc.Get(ctx, osAdmin, "enterest"); err != nil {
			t.Fatalf("the refused removal removed it: %v", err)
		}
		if err := store.ExecRaw(ctx, en.st, "UPDATE upstreams SET credential = NULL WHERE credential = 'enterest' AND name <> 'theirs'"); err != nil {
			t.Fatal(err)
		}
		// a tenant's deletion leaves an upstream naming the row in use: upstreams are the server's
		if err := store.ExecRaw(ctx, en.st, "UPDATE tenants SET deleting_at = created_at WHERE name = 'other'"); err != nil {
			t.Fatal(err)
		}
		if err := en.svc.Remove(ctx, osAdmin, "enterest", 0); !errors.Is(err, credential.ErrInUse) || !strings.Contains(err.Error(), "the upstreams theirs name") {
			t.Fatalf("a removal while the server's upstream names it: %v", err)
		}
		if err := store.ExecRaw(ctx, en.st, "UPDATE upstreams SET credential = NULL WHERE credential = 'enterest'"); err != nil {
			t.Fatal(err)
		}
		if err := en.svc.Remove(ctx, osAdmin, "enterest", w.Version+5); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a stale If-Match: %v", err)
		}
		if err := en.svc.Remove(ctx, osAdmin, "enterest", w.Version); err != nil {
			t.Fatal(err)
		}
		ev, err = en.st.LastEvent(ctx, audit.ServerTenant, "credential.remove")
		if err != nil || ev.Subject != "credential:enterest" || ev.Data != `{"name":"enterest"}` {
			t.Fatalf("credential.remove: %+v %v", ev, err)
		}
		if err := en.svc.Remove(ctx, osAdmin, "enterest", 0); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("removed twice: %v", err)
		}
		// a row's add and removal are the server's alone: a removal proceeds only when no live tenant's
		// upstream names it
		if n, err := store.CountRaw(ctx, en.st, "events", "kind <> 'credential.change' AND kind LIKE 'credential.%' AND tenant_id <> ?",
			audit.ServerTenant); err != nil || n != 0 {
			t.Fatalf("%d credential events in a tenant (%v)", n, err)
		}
	})
}

// Spec 0053 phase 5b-4: one name space with the configuration file's entries: a row is refused a
// file entry's name (409's ErrFileEntry), and a file entry is neither changed, removed nor checked
// here; the name client-key is the client key's route; a row is written only with a client key, and
// removed without one; a name both a file entry and a row (the file gained it since) is reported.
func TestCredentialNameSpace(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
		reg, err := credential.New([]config.Credential{{Name: "configured", Prefixes: []string{prefix},
			Kind: "token_file", TokenFile: "/run/token"}}, credential.Deps{})
		if err != nil {
			t.Fatal(err)
		}
		en.svc.Configured = reg
		if _, err := en.svc.Add(ctx, osAdmin, spec("configured")); !errors.Is(err, credential.ErrFileEntry) {
			t.Fatalf("a row of a file entry's name: %v", err)
		}
		if _, err := en.svc.Put(ctx, osAdmin, spec("configured"), 0); !errors.Is(err, credential.ErrFileEntry) {
			t.Fatalf("a PUT of a file entry: %v", err)
		}
		if err := en.svc.Remove(ctx, osAdmin, "configured", 0); !errors.Is(err, credential.ErrFileEntry) {
			t.Fatalf("a removal of a file entry: %v", err)
		}
		if _, err := en.svc.Check(ctx, osAdmin, "configured"); !errors.Is(err, credential.ErrFileEntry) {
			t.Fatalf("a check of a file entry: %v", err)
		}
		// a stranger learns nothing of the file's names
		if _, err := en.svc.Add(ctx, stranger, spec("configured")); !errors.Is(err, authz.ErrDenied) {
			t.Fatalf("a stranger: %v", err)
		}
		if _, err := en.svc.Add(ctx, osAdmin, spec(credspec.Reserved)); !errors.Is(err, store.ErrInvalid) ||
			!strings.Contains(err.Error(), "route of the server's client key") {
			t.Fatalf("a row named client-key: %v", err)
		}
		// without a client key no row is written (nothing would sign it), but one is removed
		en.add(t, spec("kept"))
		en.ks.Client = nil
		if _, err := en.svc.Add(ctx, osAdmin, spec("another")); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "upstreams.client_key") {
			t.Fatalf("a row without a client key: %v", err)
		}
		changed := spec("kept")
		changed.ClientID = "other"
		if _, err := en.svc.Put(ctx, osAdmin, changed, 0); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "upstreams.client_key") {
			t.Fatalf("a change without a client key: %v", err)
		}
		nokey := *en.svc
		nokey.ClientKey = nil
		if _, err := nokey.Add(ctx, osAdmin, spec("another")); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("a service told of no client key: %v", err)
		}
		if err := en.svc.Remove(ctx, osAdmin, "kept", 0); err != nil {
			t.Fatalf("a removal without a client key: %v", err)
		}
		// a row the file gained the name of since refuses kista's start: internal/app's TestStartCredentials
	})
}

// Spec 0049: the grammar of each member, each length the column's width, and no control character
// in any of them; the name client-key is the client key's route (spec 0053 phase 5b-4).
func TestCredentialGrammar(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
		n := 0
		try := func(mut func(*credential.Spec)) error {
			n++
			sp := spec(fmt.Sprintf("c%d", n))
			mut(&sp)
			_, err := en.svc.Add(ctx, osAdmin, sp)
			if err == nil {
				if err := en.svc.Remove(ctx, osAdmin, sp.Name, 0); err != nil {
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
			{"a name that is the client key's route", func(s *credential.Spec) { s.Name = "client-key" }, false},
			{"a name like it", func(s *credential.Spec) { s.Name = "client-keys" }, true},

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
			_, err := en.svc.Put(ctx, osAdmin, sp, 0)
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
		if n, err := store.CountRaw(ctx, en.st, "credentials", "name <> 'kept'"); err != nil || n != 0 {
			t.Fatalf("rows left: %d %v", n, err)
		}
	})
}

// Spec 0053 phase 5b-4: the ceiling, limits.ceilings.credentials, counts the server's rows.
func TestCredentialCeiling(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
		was := store.CurrentCeilings()
		c := was
		c.Credentials = 3
		store.SetCeilings(c)
		t.Cleanup(func() { store.SetCeilings(was) })
		for _, name := range []string{"one", "two", "three"} {
			en.add(t, spec(name))
		}
		if _, err := en.svc.Add(ctx, osAdmin, spec("four")); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "at most 3 credential rows") {
			t.Fatalf("over the ceiling: %v", err)
		}
		if err := en.svc.Remove(ctx, osAdmin, "three", 0); err != nil {
			t.Fatal(err)
		}
		if _, err := en.svc.Add(ctx, osAdmin, spec("four")); err != nil {
			t.Fatalf("below the ceiling again: %v", err)
		}
	})
}

// Spec 0053 phase 5b-4: the lock. A row's removal and an upstream's write that names it (the
// upstream service's add or credential change, reading the row inside its transaction under
// store.CredentialLock) each read what guards them in their own transaction: whichever order they
// take, an upstream never names a row that is gone.
func TestRemoveRacesNaming(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
		for i := range 12 {
			en.add(t, spec("raced"))
			var wg sync.WaitGroup
			var removeErr, nameErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				removeErr = en.svc.Remove(ctx, osAdmin, "raced", 0)
			}()
			go func() {
				defer wg.Done()
				nameErr = en.st.InTxLocks(ctx, []string{store.CredentialLock()}, func(tx *store.Tx) error {
					if _, err := en.res.ForTx(ctx, tx, "raced", prefix); err != nil {
						return err
					}
					u := store.Upstream{Name: fmt.Sprintf("up-%d", i), Kind: store.UpstreamRepo, Prefix: prefix,
						Mode: store.ModeMirror, Visibility: store.Private, State: store.UpstreamActive, CreatedBy: "os:1:t", Credential: "raced",
						Keys: []string{"sha256:" + strings.Repeat("a", 64)}, Platforms: []string{"linux_amd64"}}
					return tx.InsertUpstream(ctx, &u)
				})
			}()
			wg.Wait()
			// exactly one of the two holds: the upstream names the row and the row is there, or the row
			// is gone and nothing names it
			if (removeErr == nil) == (nameErr == nil) {
				t.Fatalf("round %d: the removal %v, the naming %v", i, removeErr, nameErr)
			}
			if removeErr != nil && !errors.Is(removeErr, credential.ErrInUse) || nameErr != nil && !errors.Is(nameErr, credential.ErrUnknown) {
				t.Fatalf("round %d: the removal %v, the naming %v", i, removeErr, nameErr)
			}
			if n, err := store.CountRaw(ctx, en.st, "upstreams", "credential = 'raced' AND credential NOT IN (SELECT name FROM credentials)"); err != nil || n != 0 {
				t.Fatalf("round %d: %d upstreams name a row that is gone (%v)", i, n, err)
			}
			if nameErr == nil { // free the name for the next round
				if err := store.ExecRaw(ctx, en.st, "UPDATE upstreams SET credential = NULL WHERE credential = 'raced'"); err != nil {
					t.Fatal(err)
				}
				if err := en.svc.Remove(ctx, osAdmin, "raced", 0); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}

// Spec 0049: where a request may go. The token endpoint and the prefix are checked against
// egress.hosts at the write, with nothing resolved; at a use the tenants' egress client (the rows',
// not the file entries' own) decides again: its host list, no redirect, never the deployment's own
// host.
func TestCredentialEgress(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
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
			_, err := en.svc.Add(ctx, osAdmin, sp)
			var he *egress.HostError
			if !errors.As(err, &he) || he.Host != "rogue.example" {
				t.Fatalf("%s off egress.hosts at an add: %v", name, err)
			}
		}
		moved := spec("listed")
		moved.TokenURL = "https://rogue.example/token"
		var he *egress.HostError
		if _, err := en.svc.Put(ctx, osAdmin, moved, 0); !errors.As(err, &he) || he.Host != "rogue.example" {
			t.Fatalf("token_url off egress.hosts at a change: %v", err)
		}
		if !strings.Contains(en.logs.String(), "host=rogue.example") || !strings.Contains(en.logs.String(), "credential=rogue") {
			t.Fatalf("the refusal is logged with its credential:\n%s", en.logs)
		}
		if n, _ := store.CountRaw(ctx, en.st, "credentials", "name = 'rogue'"); n != 0 {
			t.Fatal("a refused credential was stored")
		}
		// a change that keeps the token endpoint is not checked again (coordinator's post-PR review of
		// 5b-4): a host taken off the list since does not hold back allow_public, say
		en.svc.Hosts = hostList{"source.example": true}
		kept := spec("listed")
		kept.AllowPublic = true
		if _, err := en.svc.Put(ctx, osAdmin, kept, 0); err != nil {
			t.Fatalf("a change keeping token_url: %v", err)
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
			res, err := en.svc.Check(ctx, osAdmin, name)
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		en.rs.Post = client(egress.Config{})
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
		en.rs.Post = client(egress.Config{OwnHost: addr.String()})
		if res := check("direct"); res.Outcome != "unreachable" || seen() != "" {
			t.Fatalf("the deployment's own host: %+v", res)
		}
		// egress.hosts enforced: the dial decides again, whatever the write let through
		hosts, err := egress.NewHosts([]string{"idp.example"})
		if err != nil {
			t.Fatal(err)
		}
		en.rs.Post = client(egress.Config{Hosts: hosts})
		if res := check("direct"); res.Outcome != "egress-host" || res.Host != "127.0.0.1" || seen() != "" {
			t.Fatalf("a host off egress.hosts at the use: %+v", res)
		}
		// http outside dev: the write refuses it, and a row written before is not posted to
		en.svc.AllowHTTP = false
		sp := spec("plain")
		sp.TokenURL = base + "/token"
		if _, err := en.svc.Add(ctx, osAdmin, sp); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("http outside dev at the write: %v", err)
		}
		en.rs.Post = func() *egress.Client {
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
