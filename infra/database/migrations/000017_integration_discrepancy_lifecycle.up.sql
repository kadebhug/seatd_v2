-- Give each discrepancy a lifecycle: operators can resolve it, and a conflict
-- that is still going on keeps one row instead of gaining one per check.
ALTER TABLE integration_discrepancies
    ADD COLUMN IF NOT EXISTS last_seen_at timestamptz,
    ADD COLUMN IF NOT EXISTS resolved_at timestamptz,
    ADD COLUMN IF NOT EXISTS resolved_by text,
    -- Set once Seatd and the POS agree again. A resolved row without it is a
    -- reviewed conflict that is still going on.
    ADD COLUMN IF NOT EXISTS ended_at timestamptz;

ALTER TABLE integration_discrepancies
    DROP CONSTRAINT IF EXISTS integration_discrepancies_resolution_state_check;
ALTER TABLE integration_discrepancies
    ADD CONSTRAINT integration_discrepancies_resolution_state_check
    CHECK (resolution_state IN ('auto_corrected', 'review_required', 'ignored', 'resolved'));

-- One statement, so the admin setting that row-level security needs covers the
-- updates whether or not the file runs inside a transaction.
DO $$
BEGIN
    PERFORM set_config('seatd.platform_admin', 'true', true);

    UPDATE integration_discrepancies
    SET last_seen_at = created_at
    WHERE last_seen_at IS NULL;

    -- Keep the newest open row per external table and close the repeats.
    UPDATE integration_discrepancies d
    SET resolution_state = 'resolved',
        resolved_at = now(),
        resolved_by = 'system:duplicate',
        ended_at = now(),
        updated_at = now()
    FROM (
        SELECT id, row_number() OVER (
            PARTITION BY connection_id, external_table_id
            ORDER BY created_at DESC, id DESC
        ) AS position
        FROM integration_discrepancies
        WHERE resolution_state = 'review_required'
    ) ranked
    WHERE d.id = ranked.id AND ranked.position > 1;

    PERFORM set_config('seatd.platform_admin', 'false', true);
END $$;

ALTER TABLE integration_discrepancies
    ALTER COLUMN last_seen_at SET DEFAULT now(),
    ALTER COLUMN last_seen_at SET NOT NULL;

ALTER TABLE integration_discrepancies
    DROP CONSTRAINT IF EXISTS integration_discrepancies_resolved_check;
ALTER TABLE integration_discrepancies
    ADD CONSTRAINT integration_discrepancies_resolved_check
    CHECK ((resolution_state = 'resolved') = (resolved_at IS NOT NULL)
        AND (resolved_at IS NULL) = (resolved_by IS NULL)
        AND (ended_at IS NULL OR resolution_state = 'resolved'));

CREATE UNIQUE INDEX IF NOT EXISTS integration_discrepancies_ongoing
    ON integration_discrepancies (connection_id, external_table_id)
    WHERE ended_at IS NULL AND resolution_state IN ('review_required', 'resolved');
