-- A separate checkpoint refreshes historical metadata and existing search terms.
-- Reapplying this migration preserves progress instead of restarting the scan.
INSERT IGNORE INTO ts_resource_search_state(id,last_resource_id) VALUES(2,0);
