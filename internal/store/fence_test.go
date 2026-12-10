package store_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

func suspended(t *testing.T, s *store.Store, name string) {
	t.Helper()
	inTx(t, s, func(tx *store.Tx) error {
		cur, err := tx.GetTenantForUpdate(ctx, name)
		if err != nil {
			return err
		}
		return tx.SetTenantState(ctx, &cur, store.TenantSuspended)
	})
}

// startDeletion starts a tenant's deletion; started (when given) closes once StartDeletion returns,
// its writes made and uncommitted, and the transaction stays open until hold closes (nil: at once).
func startDeletion(s *store.Store, name string, started chan<- struct{}, hold <-chan struct{}) error {
	return s.InTx(ctx, "", func(tx *store.Tx) error {
		cur, err := tx.GetTenantAnyForUpdate(ctx, name)
		if err != nil {
			return err
		}
		if _, err := tx.StartDeletion(ctx, &cur, "os:1:t"); err != nil {
			return err
		}
		if started != nil {
			close(started)
		}
		if hold != nil {
			<-hold
		}
		return nil
	})
}

// lockWaits is the query counting the sessions of the test's database waiting for a lock.
var lockWaits = map[string]string{
	"postgres":  "SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()",
	"sqlserver": "SELECT COUNT(*) FROM sys.dm_exec_requests WHERE blocking_session_id <> 0 AND database_id = DB_ID()",
}

// waitsForLock reports whether a transaction of the store's database comes to wait for a lock
// (true) before ch answers (false, the answer kept in got): what shows one transaction waits for
// another, without guessing how long that takes.
func waitsForLock(t *testing.T, s *store.Store, engine string, ch <-chan error, got *error) bool {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-ch:
			*got = err
			return false
		default:
		}
		var n int
		if err := store.QueryRowRaw(ctx, s, lockWaits[engine], &n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no lock wait, nor an answer, in 30s")
	return false
}

// Spec 0053 phase 5a-4, the deletion fence, on the engines that run transactions concurrently: a
// build whose source is read (its row locked) when the tenant's deletion starts lands, the deletion
// waiting for it (A); a build that reads its source while the deletion is uncommitted waits, then
// is refused as the closed tenant (B); a build that records its licence keys after its source's
// read never deadlocks with the deletion (C: the key record reads the same sources row, never
// tenants). Each wait is seen in the database's lock waits, never assumed from a delay.
func TestDeletionFence(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		if e.Name == "sqlite" {
			t.Skip("SQLite serialises every writer")
		}
		// an answer that never comes (a lock never released) fails the case, not the whole run
		answer := func(ch <-chan error, what string) error {
			t.Helper()
			select {
			case err := <-ch:
				return err
			case <-time.After(30 * time.Second):
				t.Fatalf("%s: no answer in 30s", what)
				return nil
			}
		}
		// A
		s := e.Open(t)
		tn, _ := fixture(t, s)
		suspended(t, s, tn.Name)
		read, release := make(chan struct{}), make(chan struct{})
		built := make(chan error, 1)
		go func() {
			built <- s.InTx(ctx, "", func(tx *store.Tx) error {
				if _, err := tx.SourceLive(ctx, store.TenantSource(tn.ID)); err != nil {
					return err
				}
				close(read)
				<-release
				b := cppBuild(tn, "geo", "1.0", "a")
				return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b)
			})
		}()
		<-read
		deleted := make(chan error, 1)
		go func() { deleted <- startDeletion(s, tn.Name, nil, nil) }()
		var delErr error
		waited := waitsForLock(t, s, e.Name, deleted, &delErr)
		if !waited {
			t.Errorf("A: the deletion did not wait for the build in flight: %v", delErr)
		}
		close(release)
		if err := answer(built, "A: the build"); err != nil {
			t.Errorf("A: the build in flight: %v", err)
		}
		if waited {
			delErr = answer(deleted, "A: the deletion")
		}
		if delErr != nil {
			t.Errorf("A: the deletion: %v", delErr)
		}

		// B
		s2 := e.Open(t)
		tn2, _ := fixture(t, s2)
		suspended(t, s2, tn2.Name)
		started, hold := make(chan struct{}), make(chan struct{})
		deleted2 := make(chan error, 1)
		go func() { deleted2 <- startDeletion(s2, tn2.Name, started, hold) }()
		select { // the deletion's writes are made, uncommitted
		case <-started:
		case err := <-deleted2:
			t.Fatalf("B: the deletion: %v", err)
		}
		built2 := make(chan error, 1)
		go func() {
			built2 <- s2.InTx(ctx, "", func(tx *store.Tx) error {
				b := cppBuild(tn2, "geo", "1.0", "b")
				return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b)
			})
		}()
		var buildErr error
		waited = waitsForLock(t, s2, e.Name, built2, &buildErr)
		if !waited {
			t.Errorf("B: the build did not wait for the deletion: %v", buildErr)
		}
		close(hold)
		if err := answer(deleted2, "B: the deletion"); err != nil {
			t.Errorf("B: the deletion: %v", err)
		}
		if waited {
			buildErr = answer(built2, "B: the build")
		}
		if !errors.Is(buildErr, store.ErrDeleting) {
			t.Errorf("B: a build after the deletion started: %v", buildErr)
		}

		// C
		s3 := e.Open(t)
		tn3, _ := fixture(t, s3)
		b := cppBuild(tn3, "geo", "1.0", "c")
		inTx(t, s3, func(tx *store.Tx) error { return tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b) })
		suspended(t, s3, tn3.Name)
		read3, release3 := make(chan struct{}), make(chan struct{})
		attempts := 0
		recorded := make(chan error, 1)
		go func() {
			recorded <- s3.InTx(ctx, "", func(tx *store.Tx) error {
				attempts++
				if _, err := tx.SourceLive(ctx, store.TenantSource(tn3.ID)); err != nil {
					return err
				}
				if attempts == 1 {
					close(read3)
					<-release3
				}
				_, err := tx.RecordLicenseKeys(ctx, b.ID, store.KeySourceTenant, tn3.ID,
					[]store.LicenseKey{{Kid: "sha256:" + strings.Repeat("1", 64), PEM: "pem"}})
				return err
			})
		}()
		<-read3
		deleted3 := make(chan error, 1)
		go func() { deleted3 <- startDeletion(s3, tn3.Name, nil, nil) }()
		// the deletion reaches the sources row the build holds, and waits there
		delErr = nil
		waited = waitsForLock(t, s3, e.Name, deleted3, &delErr)
		if !waited {
			t.Errorf("C: the deletion did not wait for the build in flight: %v", delErr)
		}
		close(release3)
		if err := answer(recorded, "C: the key record"); err != nil || attempts != 1 {
			t.Errorf("C: the key record: %v after %d attempts", err, attempts)
		}
		if waited {
			delErr = answer(deleted3, "C: the deletion")
		}
		if delErr != nil {
			t.Errorf("C: the deletion: %v", delErr)
		}
		if n, _ := store.CountRaw(ctx, s3, "build_license_keys", "build_id = ?", b.ID); n != 1 {
			t.Errorf("C: the keys recorded before the deletion: %d", n)
		}
	})
}

// Spec 0053 phase 5a-4: the last build of an entry takes its decisions only, of its source (phase
// 5b-1: its purge leaves a tombstone, which the same body revives); the trim takes no tenant source's
// landed builds.
func TestTrimPerSource(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		a, _ := fixture(t, s)
		b := store.Tenant{Name: "beta", DisplayName: "Beta"}
		inTx(t, s, func(tx *store.Tx) error { return tx.CreateTenant(ctx, &b) })
		const typ = "duckdb_extension"
		srcA, srcB := store.TenantSource(a.ID), store.TenantSource(b.ID)
		landed := func(tn store.Tenant, ver, body string) store.Build {
			t.Helper()
			bd := cppBuild(tn, "geo", ver, body)
			inTx(t, s, func(tx *store.Tx) error {
				if err := tx.FindOrInsertBuild(ctx, store.SourceTenant(bd.Source), &bd); err != nil {
					return err
				}
				return tx.SetLanded(ctx, bd.ID)
			})
			return bd
		}
		ga := landed(a, "1.0", "1")
		landed(b, "1.0", "1")
		landed(b, "2.0", "2")
		landed(b, "3.0", "3")
		for _, d := range []store.Decision{
			{TenantID: a.ID, PackageType: typ, Kind: store.DecisionDismiss, Source: srcA, Name: "geo", Situation: `{"a":1}`, DecidedBy: "x"},
			{TenantID: b.ID, PackageType: typ, Kind: store.DecisionDismiss, Source: srcB, Name: "geo", Situation: `{"b":1}`, DecidedBy: "x"},
		} {
			inTx(t, s, func(tx *store.Tx) error { _, _, err := tx.SetDecision(ctx, &d); return err })
		}
		inTx(t, s, func(tx *store.Tx) error { _, err := tx.PurgeBuild(ctx, a.ID, ga.ID); return err })
		if n, _ := store.CountRaw(ctx, s, "decisions", "tenant_id = ?", b.ID); n != 1 {
			t.Errorf("B's decision went with A's entry's last build: %d", n)
		}
		if n, _ := store.CountRaw(ctx, s, "decisions", "tenant_id = ?", a.ID); n != 0 {
			t.Errorf("A's decision stayed: %d", n)
		}
		// the same body revives A's tombstone, its id kept
		if got := landed(a, "1.0", "1"); got.ID != ga.ID || !got.Inserted || got.Purged() {
			t.Errorf("revived: %+v", got)
		}
		landed(a, "2.0", "2")
		// spec 0053 phase 5b-1: a tenant source's builds stay landed until purged; the trim reads none
		if up, err := s.UpstreamLanded(ctx); err != nil || len(up) != 0 {
			t.Errorf("the trim's landed builds: %+v %v", up, err)
		}
		if n, _ := store.CountRaw(ctx, s, "builds", "landed = ? AND source IN (?, ?)", true, srcA, srcB); n != 5 {
			t.Errorf("landed: %d", n)
		}
	})
}
