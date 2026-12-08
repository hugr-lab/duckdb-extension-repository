package upstream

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
