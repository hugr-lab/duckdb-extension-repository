package main

import (
	"cmp"
	"context"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
)

// credential manages the server's credentials (spec 0053 phase 5c-4, P36): the configuration file's
// entries, read, and the credential rows a server administrator writes (spec 0049, simplified by
// phase 5b-4), through the credential service as the API's /api/v1/credentials routes do; and the
// server's client key, which signs every row's assertion.
func (a *adminCmd) credential(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("credential", flag.ContinueOnError)
	prefix := fs.String("prefix", "", "")
	tokenURL := fs.String("token-url", "", "")
	clientID := fs.String("client-id", "", "")
	scope := fs.String("scope", "", "")
	audience := fs.String("audience", "", "")
	allowPublic := fs.Bool("allow-public", false, "")
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	svc := a.svc.Credentials
	switch {
	case sub == "list" && len(pos) == 0 && len(set) == 0:
		return a.credentialList(ctx)
	case sub == "show" && len(pos) == 1 && len(set) == 0:
		if i, ok := a.fileEntry(pos[0]); ok { // a file entry, as GET /api/v1/credentials/{name} answers it
			fmt.Fprintf(a.out, "name: %s\norigin: file\nkind: %s\nprefixes: %s\nallow_public: %t\n", i.Name, i.Kind,
				strings.Join(i.Prefixes, ","), i.AllowPublic)
			return nil
		}
		v, err := svc.Get(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		a.showCredential(v)
	case sub == "add" && len(pos) == 1 && *prefix != "" && *tokenURL != "" && *clientID != "":
		v, err := svc.Add(ctx, a.actor, credential.Spec{Name: pos[0], TokenURL: *tokenURL, ClientID: *clientID, Scope: *scope,
			Audience: *audience, Prefix: *prefix, AllowPublic: *allowPublic})
		if err != nil {
			return err
		}
		a.logf("credential add %s", v.Name)
		a.showCredential(v)
	case sub == "set" && len(pos) == 1 && len(set) > 0 && !set["prefix"]:
		// the row read first, the flags given changing it and every other member kept (the API's PUT
		// states every member: one left out is cleared there), then written with the version read, so
		// a change made meanwhile is refused (store.ErrConflict), never overwritten
		if _, ok := a.fileEntry(pos[0]); ok { // before the read: no row has a file entry's name
			return fmt.Errorf("%w: %s is upstreams.credentials' entry: it is changed in the configuration file", credential.ErrFileEntry,
				pos[0])
		}
		cur, err := svc.Get(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		if credentialSetRead != nil {
			credentialSetRead()
		}
		sp := credential.Spec{Name: cur.Name, TokenURL: cur.TokenURL, ClientID: cur.ClientID, Scope: cur.Scope, Audience: cur.Audience,
			Prefix: cur.Prefix, AllowPublic: cur.AllowPublic}
		for name, m := range map[string]struct{ flag, out *string }{"token-url": {tokenURL, &sp.TokenURL},
			"client-id": {clientID, &sp.ClientID}, "scope": {scope, &sp.Scope}, "audience": {audience, &sp.Audience}} {
			if set[name] {
				*m.out = *m.flag
			}
		}
		if set["allow-public"] {
			sp.AllowPublic = *allowPublic
		}
		v, err := svc.Put(ctx, a.actor, sp, cur.Version)
		if err != nil {
			return err
		}
		if v.Version == cur.Version {
			fmt.Fprintln(a.errw, "the credential is as stated: nothing changed")
		} else {
			a.logf("credential set %s", v.Name)
		}
		a.showCredential(v)
	case sub == "remove" && len(pos) == 1 && len(set) == 0:
		if err := svc.Remove(ctx, a.actor, pos[0], 0); err != nil {
			return err
		}
		a.logf("credential remove %s", pos[0])
	case sub == "check" && len(pos) == 1 && len(set) == 0:
		res, err := svc.Check(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		// the members the API answers, by their names
		fmt.Fprintf(a.out, "outcome: %s\n", res.Outcome)
		if res.Status != 0 {
			fmt.Fprintf(a.out, "status: %d\n", res.Status)
		}
		for _, m := range []struct{ name, v string }{{"error", res.Error}, {"key_state", res.KeyState}, {"host", res.Host},
			{"checked_at", res.CheckedAt}} {
			if m.v != "" {
				fmt.Fprintf(a.out, "%s: %s\n", m.name, m.v)
			}
		}
		if res.Skew != nil {
			fmt.Fprintf(a.out, "clock_skew_seconds: %d\n", *res.Skew)
		}
		if res.RetryAfter != nil {
			fmt.Fprintf(a.out, "retry_after_seconds: %d\n", *res.RetryAfter)
		}
		if res.Outcome != credential.OutcomeOK { // a script's check fails as key check fails a key
			return fmt.Errorf("the check's outcome is %s", res.Outcome)
		}
	case sub == "client-key" && len(pos) == 0 && len(set) == 0:
		// GET /api/v1/credentials/client-key: a key not opened yet is opened now, with every check
		k, err := a.svc.Keys.OpenClientKey(ctx)
		if errors.Is(err, keys.ErrNoClientKey) {
			return errors.New("no client key: upstreams.client_key names the key that signs the credential rows' assertions")
		}
		if err != nil {
			return err
		}
		// the PKIX PEM block a token endpoint registers for the client, alone on standard output (so
		// > client.pub keeps it); its fingerprint and protection on standard error (the coordinator's
		// review)
		fmt.Fprint(a.out, string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: k.PublicKey})))
		fmt.Fprintf(a.errw, "fingerprint: %s\n", k.Fingerprint)
		if pr := keys.Protection(a.svc.Keys.Signers, k.Ref); pr != "" {
			fmt.Fprintf(a.errw, "protection: %s\n", pr) // spec 0026
		}
	default:
		return errUsage
	}
	return nil
}

// credentialSetRead runs between credential set's read and its write (tests: a change made between
// the two is refused, never overwritten).
var credentialSetRead func()

// fileEntry is the configuration file's credential of a name, when there is one: show reads it, set
// refuses it (the one name space, spec 0053 phase 5b-4).
func (a *adminCmd) fileEntry(name string) (credential.Info, bool) {
	for _, i := range a.svc.Upstreams.Credentials.Infos() {
		if i.Name == name {
			return i, true
		}
	}
	return credential.Info{}, false
}

// credentialList prints the file's entries, then the credential rows (spec 0053 phase 5b-4), each with
// the upstreams that name it ("-": none does).
func (a *adminCmd) credentialList(ctx context.Context) error {
	rows, err := a.svc.Credentials.List(ctx, a.actor) // first: a refusal prints no table
	if err != nil {
		return err
	}
	a.table("NAME\tKIND\tPREFIXES\tPUBLIC", func(w io.Writer) {
		for _, i := range a.svc.Upstreams.Credentials.Infos() {
			fmt.Fprintf(w, "%s\t%s\t%s\t%v\n", i.Name, i.Kind, strings.Join(i.Prefixes, ","), i.AllowPublic)
		}
	})
	if len(rows) == 0 {
		return nil
	}
	fmt.Fprintln(a.out)
	a.table("ROW\tPREFIX\tTOKEN HOST\tPUBLIC\tUSED BY", func(w io.Writer) {
		for _, c := range rows {
			host := ""
			if tu, err := url.Parse(c.TokenURL); err == nil {
				host = tu.Host
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%v\t%s\n", c.Name, c.Prefix, host, c.AllowPublic, usedBy(c))
		}
	})
	return nil
}

// usedBy names the upstreams that name a credential row, "-" for none.
func usedBy(v credential.View) string {
	used := make([]string, len(v.UsedBy))
	for i, u := range v.UsedBy {
		used[i] = u.Upstream
	}
	return cmp.Or(strings.Join(used, ","), "-")
}

// showCredential prints a credential row's members as the API names them, "-" for an optional one
// left empty, and who made and last changed it.
func (a *adminCmd) showCredential(v credential.View) {
	fmt.Fprintf(a.out, "name: %s\norigin: row\nkind: client_credentials\ntoken_url: %s\nclient_id: %s\nscope: %s\naudience: %s\n", v.Name,
		v.TokenURL, v.ClientID, dash(v.Scope), dash(v.Audience))
	fmt.Fprintf(a.out, "prefix: %s\nallow_public: %t\nused_by: %s\ncreated: %s by %s\nchanged: %s by %s\nversion: %d\n", v.Prefix,
		v.AllowPublic, usedBy(v), ts(v.CreatedAt), v.CreatedBy, ts(v.ChangedAt), v.ChangedBy, v.Version)
}
