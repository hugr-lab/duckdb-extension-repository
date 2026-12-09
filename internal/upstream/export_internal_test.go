package upstream

import (
	"context"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// RecordCell is recordCell without an event (tests only): a fetch's record of a cell over the record
// it started from, a refused body's version checked again.
func (s *Service) RecordCell(ctx context.Context, tenantID string, rec, prev store.UpstreamCell, refusedVersion string) (bool, error) {
	return s.recordCell(ctx, tenantID, rec, prev, refusedVersion, func(*store.Tx) error { return nil })
}

// HostGateCaps are the capacities of the host gates made so far, by key (tests only): an upstream
// host's (runs and pull-through), and "ask <tenant> <host>" (a lazy mirror's first requests).
func (s *Service) HostGateCaps() map[string]int {
	g := s.gates()
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[string]int{}
	for k, c := range g.hosts {
		out[k] = cap(c)
	}
	return out
}

// ForgetHostGates drops the host gates made so far (tests only): the next fetch makes its gate again.
func (s *Service) ForgetHostGates() {
	g := s.gates()
	g.mu.Lock()
	defer g.mu.Unlock()
	clear(g.hosts)
}
