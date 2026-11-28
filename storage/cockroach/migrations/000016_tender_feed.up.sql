CREATE TABLE tender_feed (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    source STRING NOT NULL,
    external_id STRING NOT NULL,
    lot STRING NOT NULL,
    author_name STRING NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    text STRING NOT NULL CHECK (length(text) > 0),
    CONSTRAINT tender_feed_procurement_fk
        FOREIGN KEY (source, external_id) REFERENCES procurement (source, external_id) ON DELETE CASCADE,
    INDEX tender_feed_lot_created_idx (source, external_id, lot, created_at, id)
);
