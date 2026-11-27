UPDATE procurement
SET status = CASE WHEN status = 'awaiting_open' THEN 'unknown' ELSE status END,
    summary = CASE WHEN summary->>'status' = 'awaiting_open'
        THEN jsonb_set(summary, '{status}', '"unknown"'::JSONB) ELSE summary END
WHERE status = 'awaiting_open' OR summary->>'status' = 'awaiting_open';
