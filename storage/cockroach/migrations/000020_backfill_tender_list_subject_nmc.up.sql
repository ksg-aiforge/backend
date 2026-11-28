WITH completed AS (
    SELECT q.source, q.external_id, coalesce(result->>'lotId', '') AS lot,
        coalesce(result->'conditions', '[]'::JSONB) AS conditions
    FROM procurement_qualification q
    CROSS JOIN LATERAL jsonb_array_elements(coalesce(nullif(q.admission, 'null'::JSONB), '[]'::JSONB)) AS a(result)
    WHERE q.retry_at IS NULL
      AND result->>'state' = 'admitted'
      AND coalesce(result->>'evaluationState', '') <> 'pending'
)
UPDATE procurement_list_unit AS u SET
    list_software_verdict = CASE
        WHEN c.conditions @> '[{"code":"software_subject","verdict":"no"}]'::JSONB THEN 'no'
        WHEN c.conditions @> '[{"code":"software_subject","verdict":"yes"}]'::JSONB THEN 'yes'
        ELSE 'unknown'
    END,
    list_nmc_state = CASE
        WHEN c.conditions @> '[{"code":"nmc_limit","verdict":"yes"}]'::JSONB THEN 'known'
        WHEN c.conditions @> '[{"code":"nmc_limit","verdict":"unknown","reasonCode":"price_absent"}]'::JSONB THEN 'absent'
    END
FROM completed AS c
WHERE (u.source,u.external_id,u.lot) = (c.source,c.external_id,c.lot)
  AND u.admission_state = 'admitted';
