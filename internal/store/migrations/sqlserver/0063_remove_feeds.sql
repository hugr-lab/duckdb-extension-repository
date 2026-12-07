-- +min_reader 63
-- spec 0053 phase 3: feeds, the relay of documents, issuers' statements and attestation keys are
-- removed. A document is the tenant's own or a publisher's; the documents feeds brought go (their
-- objects are collected, spec 0016), and so does the grant verb feed: a grant left with no verb is
-- deleted, and so is one that became the same as another (the older stays). A feed run's lease goes.
-- Every bundle upload not yet imported (a failed one too, which could be imported again) that names
-- feeds is aborted, so it is never completed: feeds are gone, and one that names only feeds would
-- import into every bundle-mode upstream. An older replica runs feeds against the dropped tables
-- and offers statements, so it no longer runs here.
DROP TABLE feed_refusals
-- +statement
DROP TABLE feed_cursors
-- +statement
DROP TABLE feed_channels
-- +statement
DROP TABLE feed_keys
-- +statement
DROP TABLE feed_kept
-- +statement
DROP TABLE feeds
-- +statement
DROP TABLE statements
-- +statement
DROP TABLE statement_counters
-- +statement
DROP TABLE attestation_keys
-- +statement
DELETE FROM attachments WHERE origin = 'feed'
-- +statement
DELETE FROM leases WHERE name LIKE 'kista/feed/%'
-- +statement
UPDATE bundle_uploads SET state = 'aborted', error = 'feeds are removed (spec 0053): upload again'
WHERE state IN ('uploading', 'queued', 'importing', 'failed') AND options LIKE '%"feeds":[[]%'
-- +statement
UPDATE grants SET verbs = LTRIM(RTRIM(REPLACE(' ' + verbs + ' ', ' feed ', ' '))) WHERE ' ' + verbs + ' ' LIKE '% feed %'
-- +statement
UPDATE package_group_grants SET verbs = LTRIM(RTRIM(REPLACE(' ' + verbs + ' ', ' feed ', ' '))) WHERE ' ' + verbs + ' ' LIKE '% feed %'
-- +statement
DELETE FROM grants WHERE verbs = ''
-- +statement
DELETE FROM package_group_grants WHERE verbs = ''
-- +statement
DELETE FROM grants WHERE EXISTS (SELECT 1 FROM grants o WHERE o.tenant_id = grants.tenant_id
AND COALESCE(o.issuer_id, '') = COALESCE(grants.issuer_id, '') AND COALESCE(o.publisher_id, '') = COALESCE(grants.publisher_id, '')
AND o.kind = grants.kind AND o.value = grants.value AND COALESCE(o.channel_id, '') = COALESCE(grants.channel_id, '')
AND o.package_type = grants.package_type AND COALESCE(o.package, '') = COALESCE(grants.package, '') AND o.verbs = grants.verbs
AND (o.created_at < grants.created_at OR o.created_at = grants.created_at AND o.id < grants.id))
-- +statement
DELETE FROM package_group_grants WHERE EXISTS (SELECT 1 FROM package_group_grants o WHERE o.tenant_id = package_group_grants.tenant_id
AND o.group_id = package_group_grants.group_id AND COALESCE(o.issuer_id, '') = COALESCE(package_group_grants.issuer_id, '')
AND COALESCE(o.publisher_id, '') = COALESCE(package_group_grants.publisher_id, '') AND o.kind = package_group_grants.kind
AND o.value = package_group_grants.value AND COALESCE(o.channel_id, '') = COALESCE(package_group_grants.channel_id, '')
AND o.verbs = package_group_grants.verbs
AND (o.created_at < package_group_grants.created_at OR o.created_at = package_group_grants.created_at AND o.id < package_group_grants.id))
