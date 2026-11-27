CREATE TABLE procurement_list_unit (
    source STRING NOT NULL,
    external_id STRING NOT NULL,
    lot STRING NOT NULL,
    public_source STRING NOT NULL,
    number STRING NOT NULL,
    title STRING NOT NULL,
    customer STRING NOT NULL,
    published_unix_nano INT8,
    deadline_unix_nano INT8 NOT NULL,
    nmc DECIMAL,
    lot_number STRING,
    search_text STRING NOT NULL,
    source_sort BYTES NOT NULL,
    title_sort BYTES NOT NULL,
    customer_sort BYTES NOT NULL,
    contract_format STRING NOT NULL,
    has_tech_spec BOOL,
    admission_state STRING,
    evaluation_state STRING,
    match_input_version STRING,
    payment_kind STRING NOT NULL DEFAULT 'unknown',
    payment_days INT,
    required_delivery_days INT,
    offer_validity_days INT,
    payment_terms STRING,
    vendor_product_ids INT8[] NOT NULL DEFAULT '{}',
    PRIMARY KEY (source, external_id, lot),
    CONSTRAINT procurement_list_unit_procurement_fk
        FOREIGN KEY (source, external_id) REFERENCES procurement (source, external_id) ON DELETE CASCADE
);

CREATE INDEX procurement_list_unit_deadline_idx
    ON procurement_list_unit (deadline_unix_nano, source, external_id, lot);

CREATE INDEX procurement_list_unit_source_idx
    ON procurement_list_unit (public_source, source, external_id, lot);

CREATE INDEX procurement_open_fresh_idx
    ON procurement (last_seen DESC, source, external_id)
    STORING (analysis_pending, status)
    WHERE status IN ('open', 'unknown');
