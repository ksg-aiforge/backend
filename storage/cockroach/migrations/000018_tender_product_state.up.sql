ALTER TABLE procurement_list_unit ADD COLUMN IF NOT EXISTS list_product_state STRING NOT NULL DEFAULT 'not_calculated';
ALTER TABLE procurement_list_unit ADD COLUMN IF NOT EXISTS list_product_scope STRING NOT NULL DEFAULT '';
