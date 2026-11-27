UPDATE procurement p
SET status = 'awaiting_open',
    analysis_pending = true,
    next_refresh = LEAST(COALESCE(next_refresh, now()), now())
WHERE p.status = 'unknown'
  AND COALESCE(
    NULLIF((
        SELECT v.card->>'deadline' FROM procurement_card_version v
        WHERE (v.source,v.external_id,v.hash) = (p.source,p.external_id,p.card_hash)
    ), ''),
    NULLIF(p.summary->>'deadline', '')
  )::TIMESTAMPTZ > now();

UPDATE procurement_work w
SET lease_token = NULL, lease_until = NULL,
    attempts = CASE WHEN w.lease_until > now() THEN greatest(0, w.attempts-1) ELSE w.attempts END
FROM procurement p
WHERE (p.source,p.external_id) = (w.source,w.external_id) AND p.status = 'awaiting_open'
  AND w.stage = 'attachment' AND w.lease_token IS NOT NULL;

UPDATE procurement_qualification q
SET lease_token = NULL, lease_until = NULL,
    attempts = CASE WHEN q.lease_until > now() THEN greatest(0, q.attempts-1) ELSE q.attempts END
FROM procurement p
WHERE (p.source,p.external_id) = (q.source,q.external_id) AND p.status = 'awaiting_open'
  AND q.lease_token IS NOT NULL;

UPDATE procurement_match_work w
SET token = '', lease_until = now(),
    attempts = CASE WHEN w.lease_until > now() THEN greatest(0, w.attempts-1) ELSE w.attempts END
FROM procurement p
WHERE (p.source,p.external_id) = (w.source,w.external_id) AND p.status = 'awaiting_open' AND w.token <> '';
