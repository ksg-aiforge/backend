DROP INDEX procurement_list_unit@procurement_list_default_queue_idx;
DROP TABLE procurement_list_projection;

ALTER TABLE procurement_list_unit
    DROP COLUMN list_visible,
    DROP COLUMN public_status,
    DROP COLUMN status_rank,
    DROP COLUMN score,
    DROP COLUMN queue_score,
    DROP COLUMN queue_nmc,
    DROP COLUMN payment_risk,
    DROP COLUMN vendor_risk,
    DROP COLUMN vendors,
    DROP COLUMN vendor_sort,
    DROP COLUMN effective_published_unix_nano,
    DROP COLUMN effective_lot_number,
    DROP COLUMN settings_fingerprint;

