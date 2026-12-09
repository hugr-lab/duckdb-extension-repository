package buffer_test

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit/buffer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0010: a pass prunes by retention, then each log beyond its rows; spec 0053 phase 5b-1: the
// server's log loses its catalogue copies only to the overflow.
func TestPruner(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "kista.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	const tenant = "01a25b8a-0000-7000-8000-000000000001"
	for i, age := range []time.Duration{40 * 24 * time.Hour, 20 * 24 * time.Hour, time.Hour} {
		st.Now = func() time.Time { return now.Add(-age).Add(time.Duration(i)) }
		if err := st.InTx(ctx, "", func(tx *store.Tx) error {
			for _, tid := range []string{"", tenant} {
				if err := tx.Event(ctx, tid, "os:1:t", "version.add", "version:v", map[string]any{"version": "v"}); err != nil {
					return err
				}
			}
			// spec 0053 phase 5b-1: a tenant source's arrival, copied to the server's log
			return tx.Event(ctx, "", "os:1:t", "catalogue.arrival", "ext:geo", map[string]any{"name": "geo"})
		}); err != nil {
			t.Fatal(err)
		}
	}
	st.Now = func() time.Time { return now }
	p := &buffer.Pruner{Store: st, Holder: "test", Retention: 30 * 24 * time.Hour, MaxRowsPerTenant: 1, Log: slog.New(slog.DiscardHandler)}
	p.Once(ctx)
	// a tenant's log: retention, then the overflow beyond one row
	evs, err := st.ListEvents(ctx, tenant, store.EventFilter{})
	if err != nil || len(evs) != 1 || evs[0].At.Before(now.Add(-2*time.Hour)) {
		t.Fatalf("after a pass: %+v %v", evs, err)
	}
	// the server's: retention; then the overflow takes the catalogue's copies only, the server's own
	// events kept within retention however many they are
	evs, err = st.ListEvents(ctx, "00000000-0000-0000-0000-000000000000", store.EventFilter{})
	if err != nil || len(evs) != 2 || evs[0].Kind != "version.add" || evs[1].Kind != "version.add" || evs[1].At.Before(now.Add(-21*24*time.Hour)) {
		t.Fatalf("the server's log after a pass: %+v %v", evs, err)
	}
}
