-- Admin reports scan time ranges across all keys. Events are appended in
-- roughly created_at order, so a BRIN index answers those range scans at a
-- tiny fraction of a B-tree's size and write cost.
CREATE INDEX usage_events_created_brin ON usage_events USING brin (created_at);
