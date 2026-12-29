DROP INDEX IF EXISTS integration_discrepancies_ongoing;

ALTER TABLE integration_discrepancies
    DROP CONSTRAINT IF EXISTS integration_discrepancies_resolved_check,
    DROP CONSTRAINT IF EXISTS integration_discrepancies_resolution_state_check;

DO $$
BEGIN
    PERFORM set_config('seatd.platform_admin', 'true', true);
    UPDATE integration_discrepancies
    SET resolution_state = 'ignored'
    WHERE resolution_state = 'resolved';
    PERFORM set_config('seatd.platform_admin', 'false', true);
END $$;

ALTER TABLE integration_discrepancies
    ADD CONSTRAINT integration_discrepancies_resolution_state_check
    CHECK (resolution_state IN ('auto_corrected', 'review_required', 'ignored')),
    DROP COLUMN IF EXISTS ended_at,
    DROP COLUMN IF EXISTS resolved_by,
    DROP COLUMN IF EXISTS resolved_at,
    DROP COLUMN IF EXISTS last_seen_at;
