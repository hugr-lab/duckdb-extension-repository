package store_test

import (
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

// Spec 0053 phase 5b-6 (the coordinator's review of the fan-out): a key taken by store.Shared is held
// by many transactions at once, and the key's exclusive lock waits for them all: an upstream's
// placements into many channels do not wait for each other, and its change waits for them.
func TestSharedLocks(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		if e.Name == "sqlite" {
			t.Skip("SQLite serialises every writer: locks are no-ops")
		}
		s := e.Open(t)
		const key = "kista/test/shared"
		hold := func(keys []string, in chan<- struct{}, release <-chan struct{}, done chan<- error) {
			done <- s.InTxLocks(ctx, keys, func(*store.Tx) error {
				in <- struct{}{}
				<-release
				return nil
			})
		}
		in1, in2, in3 := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
		rel1, rel2, rel3 := make(chan struct{}), make(chan struct{}), make(chan struct{})
		done1, done2, done3 := make(chan error, 1), make(chan error, 1), make(chan error, 1)
		go hold([]string{store.Shared(key)}, in1, rel1, done1)
		<-in1
		go hold([]string{store.Shared(key)}, in2, rel2, done2) // a second shared holder: in at once
		select {
		case <-in2:
		case <-time.After(time.Minute): // a slow engine's bound
			t.Fatal("a shared lock waits for another shared holder")
		}
		go hold([]string{key}, in3, rel3, done3) // exclusive: waits for both
		select {
		case <-in3:
			t.Fatal("the exclusive lock is taken while shared holders hold it")
		case <-time.After(300 * time.Millisecond):
		}
		close(rel1)
		noErr(t, <-done1)
		select {
		case <-in3:
			t.Fatal("the exclusive lock is taken while a shared holder holds it")
		case <-time.After(300 * time.Millisecond):
		}
		close(rel2)
		noErr(t, <-done2)
		select {
		case <-in3:
		case <-time.After(time.Minute): // a slow engine's bound
			t.Fatal("the exclusive lock is not taken once the shared holders ended")
		}
		close(rel3)
		noErr(t, <-done3)
	})
}
