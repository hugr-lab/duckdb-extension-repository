-- +min_reader 74
-- spec 0053 phase 5b-5: every tenant reads every source, so an upstream's name is unique among the
-- live upstreams of the whole server (it was unique among its tenant's): upstream:<name> names one
-- source wherever it is read. A removed upstream's row keeps its name, free for a new upstream; a
-- tenant source's name is its tenant's, unique for good (tenants.name). The precheck (Go:
-- upstreamNames) refuses a store where two tenants' live upstreams share a name, naming them: one is
-- removed with the binary before this one. An older replica resolves upstream:<name> within a tenant
-- and reads a tenant's sources only, so it no longer runs here.
DROP INDEX ux_sources_upstream ON sources
-- +statement
CREATE UNIQUE INDEX ux_sources_upstream ON sources (name) WHERE kind = 'upstream' AND removed_at IS NULL
