package upstream_test

import (
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 5b-4 (coordinator's review): the credential rows' lock, through the services. While
// a transaction holds it, a server administrator's credential change or add naming a row waits; raced
// against the row's removal, a credential change or an add naming the row and the removal never both
// succeed, so no upstream is left naming a row that is gone (PostgreSQL and SQL Server take the lock;
// SQLite serialises every write).
func TestCredentialLockThroughServices(t *testing.T) {
	for _, e := range storetest.Engines(t) {
		t.Run(e.Name, func(t *testing.T) {
			te := newRowEnv(t, e)
			if _, err := te.up.Add(ctx, admin, "acme", te.spec(store.UpstreamEntry{Name: "tresor"})); err != nil {
				t.Fatal(err)
			}
			// while a transaction holds the lock, a write naming a row waits for it, and is made once it is
			// free: a credential change, and an add (coordinator's post-PR review)
			waits := func(what string, write func() error) {
				t.Helper()
				held, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
				go func() {
					done <- te.st.InTx(ctx, store.CredentialLock(), func(*store.Tx) error {
						close(held)
						<-release
						return nil
					})
				}()
				<-held
				named := make(chan error, 1)
				go func() { named <- write() }()
				select {
				case err := <-named:
					close(release)
					<-done
					t.Fatalf("%s named a row while its lock was held: %v", what, err)
				case <-time.After(300 * time.Millisecond):
				}
				close(release)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if err := <-named; err != nil {
					t.Fatalf("%s, once the lock was free: %v", what, err)
				}
			}
			waits("a credential change", func() error {
				_, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "enterest", 0)
				return err
			})
			if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "", 0); err != nil {
				t.Fatal(err)
			}
			waits("an add", func() error {
				sp := te.spec(store.UpstreamEntry{Name: "tresor"})
				sp.Name, sp.Credential = "locked", "enterest"
				_, err := te.up.Add(ctx, admin, "acme", sp)
				return err
			})
			if err := te.up.Remove(ctx, admin, "acme", "locked", 0); err != nil {
				t.Fatal(err)
			}

			dangling := func(round int, what string, removeErr, nameErr error) {
				n, err := store.CountRaw(ctx, te.st, "upstreams", "credential = 'raced' AND credential NOT IN (SELECT name FROM credentials)")
				if err != nil {
					t.Fatal(err)
				}
				if n > 0 {
					t.Fatalf("round %d, %s: an upstream names a removed row (remove %v, name %v)", round, what, removeErr, nameErr)
				}
			}
			for i := range 15 {
				// a credential change against the removal
				te.credential(t, "raced", te.repo.srv.URL, false)
				var wg sync.WaitGroup
				var removeErr, nameErr error
				wg.Add(2)
				go func() { defer wg.Done(); removeErr = te.creds.Remove(ctx, admin, "raced", 0) }()
				go func() {
					defer wg.Done()
					_, nameErr = te.up.SetCredential(ctx, admin, "acme", "acme-repo", "raced", 0)
				}()
				wg.Wait()
				dangling(i, "a credential change", removeErr, nameErr)
				if _, err := te.up.SetCredential(ctx, admin, "acme", "acme-repo", "", 0); err != nil {
					t.Fatal(err)
				}
				_ = te.creds.Remove(ctx, admin, "raced", 0)

				// an add against the removal
				te.credential(t, "raced", te.repo.srv.URL, false)
				sp := te.spec(store.UpstreamEntry{Name: "tresor"})
				sp.Name, sp.Credential = "added", "raced"
				wg.Add(2)
				go func() { defer wg.Done(); removeErr = te.creds.Remove(ctx, admin, "raced", 0) }()
				go func() { defer wg.Done(); _, nameErr = te.up.Add(ctx, admin, "acme", sp) }()
				wg.Wait()
				dangling(i, "an add", removeErr, nameErr)
				if nameErr == nil {
					if err := te.up.Remove(ctx, admin, "acme", "added", 0); err != nil {
						t.Fatal(err)
					}
				}
				_ = te.creds.Remove(ctx, admin, "raced", 0)
			}
		})
	}
}
