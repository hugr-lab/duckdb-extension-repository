package credential

// Sources is how many token sources the replica keeps.
func (t *Tenants) Sources() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.sources)
}

// Paces is how many credential names the replica remembers a budget for.
func (t *Tenants) Paces() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.paces)
}
