BEGIN;

-- The public download route returned the same application shell in place of distinct files.
WITH invalid AS (
    UPDATE procurement_file
    SET content_hash = NULL, etag = '', last_modified = ''
    WHERE source = 'bidzaar'
      AND active
      AND content_hash = 'ea0cab17fd9c7563bd5810fe32d2265fad6db98b9219951ecc0cfb62c9c0e548'
      AND file->>'url' LIKE 'https://bidzaar.com/app/files/download/%'
    RETURNING source, external_id, file_key
)
INSERT INTO procurement_work (source, external_id, stage, file_key, last_error)
SELECT source, external_id, 'attachment', file_key, 'attachment_invalid_content' FROM invalid
ON CONFLICT (source, external_id, stage, file_key) DO UPDATE
SET retry_at = NULL, lease_token = NULL, lease_until = NULL, attempts = 0,
    last_error = 'attachment_invalid_content';

-- The file bytes are unchanged, so invalidate only verdicts that can read a newly recoverable type.
WITH affected AS (
SELECT q.source, q.external_id
FROM procurement_qualification q
JOIN procurement p ON (p.source, p.external_id) = (q.source, q.external_id)
JOIN procurement_card_version c ON (c.source, c.external_id, c.hash) = (p.source, p.external_id, p.card_hash)
WHERE q.source = 'roseltorg'
  AND q.input_version <> 'recover-attachment-format-v1'
  AND p.status = 'open'
  AND (c.card->>'deadline' IS NULL OR (c.card->>'deadline')::TIMESTAMPTZ > now())
  AND EXISTS (
      SELECT 1
      FROM jsonb_array_elements(q.admission) a(decision),
           LATERAL jsonb_array_elements(decision->'conditions') b(criterion)
      WHERE decision->>'state' = 'review' AND criterion->>'reasonCode' = 'incomplete_source'
  )
  AND EXISTS (
      SELECT 1
      FROM procurement_file f
      JOIN procurement_file_version v ON (v.source, v.external_id, v.file_key, v.hash)
                                      = (f.source, f.external_id, f.file_key, f.content_hash)
      WHERE (f.source, f.external_id) = (q.source, q.external_id)
        AND f.active
        AND lower(btrim(f.file->>'name')) !~ '\.(doc|docx|pdf|xls|xlsx|txt|rtf|odt|csv|html?|xml|png|jpe?g|tiff)$'
        AND (
            lower(btrim(split_part(v.object->>'mediaType', ';', 1))) IN (
                'application/pdf',
                'application/msword',
                'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
                'application/vnd.ms-excel',
                'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
                'application/vnd.oasis.opendocument.text',
                'application/rtf', 'text/rtf', 'text/csv', 'text/plain', 'text/xml', 'application/xml',
                'image/png', 'image/jpeg', 'image/tiff'
            )
            OR (
                lower(btrim(split_part(v.object->>'mediaType', ';', 1))) IN ('', 'application/octet-stream')
                AND lower(split_part(split_part(f.file->>'url', '?', 1), '#', 1))
                    ~ '^https://com\.roseltorg\.ru/file/get/t/[^/]+/id/[^/]+/name/[^/]+\.(doc|docx|pdf|xls|xlsx|txt|rtf|odt|csv|xml|png|jpe?g|tiff)$'
            )
        )
  )
ORDER BY q.external_id
LIMIT 200
)
UPDATE procurement_qualification q
SET input_version = 'recover-attachment-format-v1', retry_at = now(), attempts = 0,
    lease_token = NULL, lease_until = NULL
FROM affected
WHERE (q.source, q.external_id) = (affected.source, affected.external_id);

COMMIT;
