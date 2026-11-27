DROP INDEX procurement_list_unit@procurement_list_default_queue_idx;
DROP INDEX procurement_list_unit@procurement_list_vendor_product_idx;
DROP TABLE procurement_list_projection;

ALTER TABLE procurement_list_unit
    DROP COLUMN list_visible,
    DROP COLUMN list_public_status,
    DROP COLUMN list_status_rank,
    DROP COLUMN list_score,
    DROP COLUMN list_queue_score,
    DROP COLUMN list_queue_nmc,
    DROP COLUMN list_payment_risk,
    DROP COLUMN list_vendor_risk,
    DROP COLUMN list_vendors,
    DROP COLUMN list_vendor_sort,
    DROP COLUMN list_published_unix_nano,
    DROP COLUMN list_lot_number,
    DROP COLUMN list_settings_fingerprint;

