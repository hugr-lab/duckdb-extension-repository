-- spec 0051: the short-prefix mark. A single-tenant server marks its tenant's row at its first
-- start and never starts single-tenant with another row marked: a host's short prefixes
-- (<public_url>/<channel>) name one tenant's channels for the life of the store. Additive (a
-- nullable column): an older replica reads tenants by their columns and is multi-tenant, so it runs
-- beside this level (min_reader kept).
ALTER TABLE tenants ADD COLUMN short_prefix_at timestamptz
