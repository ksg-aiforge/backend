CREATE INDEX procurement_refresh_idx ON procurement (source, next_refresh) WHERE next_refresh IS NOT NULL;
CREATE INDEX procurement_work_retry_idx ON procurement_work (stage, retry_at) WHERE retry_at IS NOT NULL;
