ALTER TABLE procurement_list_unit
    ADD COLUMN list_visible BOOL NOT NULL DEFAULT false,
    ADD COLUMN public_status STRING NOT NULL DEFAULT 'processing',
    ADD COLUMN status_rank INT8 NOT NULL DEFAULT 0,
    ADD COLUMN score INT8,
    ADD COLUMN queue_score INT8 NOT NULL DEFAULT -1,
    ADD COLUMN queue_nmc DECIMAL NOT NULL DEFAULT -1,
    ADD COLUMN payment_risk INT8 NOT NULL DEFAULT 3,
    ADD COLUMN vendor_risk INT8 NOT NULL DEFAULT 1,
    ADD COLUMN vendors STRING[] NOT NULL DEFAULT '{}',
    ADD COLUMN vendor_sort INT8,
    ADD COLUMN effective_published_unix_nano INT8 NOT NULL DEFAULT 0,
    ADD COLUMN effective_lot_number STRING NOT NULL DEFAULT '',
    ADD COLUMN settings_fingerprint STRING NOT NULL DEFAULT '';

CREATE TABLE procurement_list_projection (
    singleton BOOL PRIMARY KEY DEFAULT true CHECK (singleton),
    fingerprint STRING NOT NULL,
    qualification_version STRING NOT NULL,
    index_name STRING NOT NULL,
    matching_pipeline STRING NOT NULL,
    matching_scope STRING NOT NULL,
    prepared BOOL NOT NULL DEFAULT false,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX procurement_list_default_queue_idx
    ON procurement_list_unit (
        queue_score DESC,
        payment_risk ASC,
        vendor_risk ASC,
        queue_nmc DESC,
        deadline_unix_nano ASC,
        source ASC,
        number ASC,
        effective_lot_number ASC,
        external_id ASC,
        lot ASC
    )
    STORING (
        public_source,
        public_status,
        status_rank,
        score,
        nmc,
        vendors,
        vendor_sort,
        effective_published_unix_nano,
        search_text,
        title_sort,
        customer_sort,
        source_sort,
        settings_fingerprint
    )
    WHERE list_visible;

