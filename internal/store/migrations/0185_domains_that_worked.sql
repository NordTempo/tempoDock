-- Whether a domain has ever been active: a service's own one that has is
-- its address, also while a later check of it fails.
ALTER TABLE domains ADD COLUMN worked BOOLEAN NOT NULL DEFAULT 0;
UPDATE domains SET worked = 1 WHERE status = 'active';
