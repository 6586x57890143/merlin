DROP TABLE IF EXISTS recaps_feedback;
ALTER TABLE recaps_config
    DROP COLUMN IF EXISTS notes,
    DROP COLUMN IF EXISTS candidate_notes,
    DROP COLUMN IF EXISTS notes_revised_at,
    DROP COLUMN IF EXISTS proposed_at,
    DROP COLUMN IF EXISTS tournament_at;
