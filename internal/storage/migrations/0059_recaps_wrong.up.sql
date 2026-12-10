-- Which highlights a member said got something wrong, by position. Apart
-- from noise, which says the topic wasn't wanted: these never shape the
-- notes (improve.go), and are for whoever works on recaps to look at.
ALTER TABLE recaps_feedback ADD COLUMN wrong INTEGER[] NOT NULL DEFAULT '{}';
