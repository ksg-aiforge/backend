ALTER TABLE procurement_list_unit
    ADD COLUMN list_visible BOOL NOT NULL DEFAULT false,
    ADD COLUMN list_public_status STRING NOT NULL DEFAULT 'processing',
    ADD COLUMN list_status_rank INT8 NOT NULL DEFAULT 0,
    ADD COLUMN list_score INT8,
    ADD COLUMN list_queue_score INT8 NOT NULL DEFAULT 1,
    ADD COLUMN list_queue_nmc DECIMAL NOT NULL DEFAULT 1,
    ADD COLUMN list_payment_risk INT8 NOT NULL DEFAULT 3,
    ADD COLUMN list_vendor_risk INT8 NOT NULL DEFAULT 1,
    ADD COLUMN list_vendors STRING[] NOT NULL DEFAULT '{}',
    ADD COLUMN list_vendor_sort INT8,
    ADD COLUMN list_published_unix_nano INT8 NOT NULL DEFAULT 0,
    ADD COLUMN list_lot_number STRING NOT NULL DEFAULT '',
    ADD COLUMN list_settings_fingerprint STRING NOT NULL DEFAULT '';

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
        list_queue_score ASC,
        list_payment_risk ASC,
        list_vendor_risk ASC,
        list_queue_nmc ASC,
        deadline_unix_nano ASC,
        source ASC,
        number ASC,
        list_lot_number ASC,
        external_id ASC,
        lot ASC
    )
    STORING (
        public_source,
        list_public_status,
        list_status_rank,
        list_score,
        nmc,
        list_vendors,
        list_vendor_sort,
        list_published_unix_nano,
        search_text,
        title_sort,
        customer_sort,
        source_sort,
        list_settings_fingerprint
    )
    WHERE list_visible;

CREATE INVERTED INDEX procurement_list_vendor_product_idx
    ON procurement_list_unit (vendor_product_ids);

