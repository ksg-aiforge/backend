ALTER TABLE procurement_source_state ADD COLUMN IF NOT EXISTS last_reconciled_at TIMESTAMPTZ;
