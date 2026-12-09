package credential_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0053 phase 5b-4 (coordinator's review): no silent adoption. A row is not added while an
// upstream names its name already (a file entry or a row gone since): that upstream would take it
// with no one naming it. The refusal names the upstreams; clearing their credential lets the row in.
// A build that arrived before a row of its credential's name was made came through another
// credential: the row allows nothing of it.
func TestNoAdoption(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
		en.upstream(t, en.other.ID, "theirs", "enterest")
		en.upstream(t, en.acme.ID, "ours", "enterest")
		_, err := en.svc.Add(ctx, osAdmin, spec("enterest"))
		if !errors.Is(err, credential.ErrInUse) || !strings.Contains(err.Error(), "acme/ours, other/theirs name enterest already") {
			t.Fatalf("a row an upstream would adopt: %v", err)
		}
		if _, err := en.st.GetCredential(ctx, "enterest"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the refused row was written: %v", err)
		}
		if err := store.ExecRaw(ctx, en.st, "UPDATE upstreams SET credential = NULL WHERE credential = 'enterest'"); err != nil {
			t.Fatal(err)
		}
		before := en.now()
		en.advance(time.Minute)
		sp := spec("enterest")
		sp.AllowPublic = true
		en.add(t, sp)
		if en.res.MayPublish(ctx, nil, "acme", "enterest", before) {
			t.Fatal("a build that arrived before the row is publishable through it")
		}
		if !en.res.MayPublish(ctx, nil, "acme", "enterest", en.now()) || !en.res.MayPublish(ctx, nil, "acme", "enterest", time.Time{}) {
			t.Fatal("the row's own builds")
		}
	})
}

// Spec 0053 phase 5b-4 (coordinator's review): a change of allow_public alone signs nothing, so it
// needs no client key; any other change does.
func TestAllowPublicWithoutClientKey(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
		v := en.add(t, spec("enterest"))
		en.ks.Client = nil
		sp := spec("enterest")
		sp.AllowPublic = true
		w, err := en.svc.Put(ctx, osAdmin, sp, v.Version)
		if err != nil || !w.AllowPublic {
			t.Fatalf("allow_public without a client key: %+v %v", w, err)
		}
		sp.ClientID = "client-2"
		if _, err := en.svc.Put(ctx, osAdmin, sp, w.Version); !errors.Is(err, store.ErrInvalid) || !strings.Contains(err.Error(), "upstreams.client_key") {
			t.Fatalf("a client id without a client key: %v", err)
		}
	})
}

// Spec 0053 phase 5b-4 (coordinator's review): the token path. A holder of a row removed and added
// again (a run that resolved it before) gets no token and never evicts the new row's source, so the
// new row's token is asked for once; a holder whose row changed asks, with no valid token cached,
// with the row's newest members; a holder of a row gone gets none.
func TestStaleHolders(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
		en.add(t, spec("enterest"))
		old := en.resolve(t, "enterest")
		if _, err := old.Token(ctx); err != nil {
			t.Fatal(err)
		}
		if err := en.svc.Remove(ctx, osAdmin, "enterest", 0); err != nil {
			t.Fatal(err)
		}
		sp := spec("enterest")
		sp.ClientID = "client-2"
		en.add(t, sp)
		en.advance(time.Second)
		cur := en.resolve(t, "enterest")
		requests := en.idp.requests()
		for range 3 {
			if tok, err := cur.Token(ctx); err != nil || tok == "" {
				t.Fatalf("the current row's token: %q %v", tok, err)
			}
			if _, err := old.Token(ctx); !errors.Is(err, credential.ErrUnknown) {
				t.Fatalf("a stale holder: %v", err)
			}
		}
		if n := en.idp.requests() - requests; n != 1 {
			t.Fatalf("%d token requests for the current row, want 1", n)
		}
		if _, form := en.idp.last(); form.Get("client_id") != "client-2" {
			t.Fatalf("asked as %s", form.Get("client_id"))
		}

		// a changed row: the holder resolved before asks with the newest members once no token is valid
		en.advance(time.Hour)
		sp.ClientID = "client-3"
		if _, err := en.svc.Put(ctx, osAdmin, sp, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := cur.Token(ctx); err != nil {
			t.Fatal(err)
		}
		if _, form := en.idp.last(); form.Get("client_id") != "client-3" {
			t.Fatalf("a changed row asked as %s", form.Get("client_id"))
		}
		// a row gone: none
		if err := en.svc.Remove(ctx, osAdmin, "enterest", 0); err != nil {
			t.Fatal(err)
		}
		en.advance(time.Hour)
		if _, err := cur.Token(ctx); !errors.Is(err, credential.ErrUnknown) || !credential.NotConfigured(err) {
			t.Fatalf("a holder of a removed row: %v", err)
		}
	})
}

// Spec 0053 phase 5b-4 (coordinator's review): the names a replica remembers are bounded by the
// ceiling, or by the rows the store holds when they are more (a ceiling lowered under them), so every
// row can still ask.
func TestRoomOverCeiling(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
		for _, n := range []string{"a1", "a2", "a3"} {
			en.add(t, spec(n))
		}
		was := store.CurrentCeilings()
		low := was
		low.Credentials = 1
		store.SetCeilings(low)
		defer store.SetCeilings(was)
		for _, n := range []string{"a1", "a2", "a3"} {
			if tok, err := en.resolve(t, n).Token(ctx); err != nil || tok == "" {
				t.Fatalf("%s over a lowered ceiling: %q %v", n, tok, err)
			}
		}
		if en.rs.Paces() != 3 {
			t.Fatalf("names remembered: %d", en.rs.Paces())
		}
	})
}

// Spec 0053 phase 5b-4 (coordinator's post-PR review): a stale holder is told by its row as read, not
// by the ids' order, so a row made again on a replica whose clock is behind (an id that sorts
// before the removed row's) is still the current one: its holders get its token, and the removed
// row's holder gets none and evicts nothing.
func TestStaleHolderNoClock(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
		insert := func(id, client string) {
			at := store.TimeArg(en.st, en.now())
			if err := store.ExecRaw(ctx, en.st, "INSERT INTO credentials (id, name, token_url, client_id, prefix, allow_public, version, "+
				"created_at, created_by, changed_at, changed_by) VALUES (?, 'enterest', ?, ?, ?, ?, 1, ?, 'os:1:t', ?, 'os:1:t')",
				id, tokenURL, client, prefix, false, at, at); err != nil {
				t.Fatal(err)
			}
		}
		insert("ffffffff-ffff-7fff-bfff-ffffffffffff", "client-old")
		old := en.resolve(t, "enterest")
		if _, err := old.Token(ctx); err != nil {
			t.Fatal(err)
		}
		if err := store.ExecRaw(ctx, en.st, "DELETE FROM credentials WHERE name = 'enterest'"); err != nil { // another replica's removal
			t.Fatal(err)
		}
		insert("00000000-0000-7000-8000-000000000000", "client-new")
		en.advance(time.Second)
		cur := en.resolve(t, "enterest")
		requests := en.idp.requests()
		for range 3 {
			if tok, err := cur.Token(ctx); err != nil || tok == "" {
				t.Fatalf("the current row, its id sorting first: %q %v", tok, err)
			}
			if _, err := old.Token(ctx); !errors.Is(err, credential.ErrUnknown) {
				t.Fatalf("the removed row's holder: %v", err)
			}
		}
		if n := en.idp.requests() - requests; n != 1 {
			t.Fatalf("%d token requests for the current row, want 1", n)
		}
		if _, form := en.idp.last(); form.Get("client_id") != "client-new" {
			t.Fatalf("asked as %s", form.Get("client_id"))
		}
	})
}

// Spec 0053 phase 5b-4 (coordinator's post-PR review): the resolve hands the row it read to the first
// token, which does not read it again: a store that fails after the resolve fails no token. A token
// asked for once more, none cached, reads the row again, and its failure is a ReadError.
func TestResolveHandsItsRow(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
		en.add(t, spec("enterest"))
		c := en.resolve(t, "enterest")
		real := en.rs.Store
		closed, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "closed.db"))
		if err != nil {
			t.Fatal(err)
		}
		closed.Close()
		en.rs.Store = closed
		defer func() { en.rs.Store = real }()
		tok, err := c.Token(ctx)
		if err != nil || tok == "" {
			t.Fatalf("the first token read the row again: %q %v", tok, err)
		}
		en.advance(time.Hour) // the token expired
		var re *credential.ReadError
		if _, err := c.Token(ctx); !errors.As(err, &re) {
			t.Fatalf("a token asked for again, with the row unreadable: %v", err)
		}
	})
}

// refusingOpener is a key source that refuses the key while err is set, else the file resolver's.
type refusingOpener struct {
	signer.Resolver
	err *error
}

func (p refusingOpener) OpenPurpose(ctx context.Context, ref, _ string) (signer.Signer, error) {
	if *p.err != nil {
		return nil, *p.err
	}
	_, name, _ := strings.Cut(ref, ":")
	return p.Open(ctx, "file:"+name)
}

// Spec 0053 phase 5b-4 (coordinator's post-PR review): a client key not opened at start, whose
// source then refuses it (a key that does not exist, disabled): a check and a token answer key/missing,
// the key's outcome, never a failed read.
func TestLateOpenRefused(t *testing.T) {
	rows(t, func(t *testing.T, en *tenv) {
		en.add(t, spec("enterest"))
		e := fmt.Errorf("%w: the key is Disabled", keysource.ErrKey)
		en.ks.Signers = refusingOpener{Resolver: signer.Resolver{FileDir: en.dir, AllowFile: true}, err: &e}
		en.ks.Client = keys.NewServerClientKey("kms:client.pem")
		res, err := en.svc.Check(ctx, osAdmin, "enterest")
		if err != nil || res.Outcome != credential.OutcomeKey || res.KeyState != "missing" {
			t.Fatalf("a check: %+v %v", res, err)
		}
		en.advance(time.Minute)
		_, err = en.resolve(t, "enterest").Token(ctx)
		var f *credential.Failure
		var re *credential.ReadError
		if !errors.As(err, &f) || f.Outcome != credential.OutcomeKey || errors.As(err, &re) {
			t.Fatalf("a token: %v", err)
		}
	})
}
