CREATE TABLE catalog_search_index (
    name STRING PRIMARY KEY,
    attempt STRING NOT NULL,
    lease_until TIMESTAMPTZ NOT NULL,
    generation STRING NOT NULL DEFAULT '',
    document_count INT8 NOT NULL DEFAULT 0,
    completed_at TIMESTAMPTZ
);
