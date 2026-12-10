package api

// SetMetaRate replaces the actor's metadata write rate (spec 0036), for tests.
func (h *Handler) SetMetaRate(rate float64, burst int) { h.metaLimiter = newLimiter(rate, burst) }

// SetStatsRows replaces the statistics answers' row bound (maxStatsRows), for tests.
func (h *Handler) SetStatsRows(n int) { h.statsRows = n }
