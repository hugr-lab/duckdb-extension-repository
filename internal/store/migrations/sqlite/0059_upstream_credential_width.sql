-- spec 0049: an upstream names a tenant's credential as tenant:<name>, up to 39 characters: the column
-- is widened to 64 in PostgreSQL and SQL Server. Here it is TEXT: nothing changes, and the file keeps
-- the three dialects' numbers in step.
SELECT 1
