DELETE FROM procurement_work WHERE stage = 'attachment_pdf';
ALTER TABLE procurement_work DROP COLUMN IF EXISTS pdf_source_hash;
ALTER TABLE procurement_file_version DROP COLUMN IF EXISTS pdf_object;
