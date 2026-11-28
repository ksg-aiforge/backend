ALTER TABLE procurement_file_version ADD COLUMN IF NOT EXISTS pdf_object JSONB;
ALTER TABLE procurement_work ADD COLUMN IF NOT EXISTS pdf_source_hash STRING;
