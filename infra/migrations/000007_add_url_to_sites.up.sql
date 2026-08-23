-- IF NOT EXISTS: 000006 already creates sites.url, so this is a no-op on
-- fresh databases and only applies to databases migrated before that column
-- was folded into 000006.
ALTER TABLE sites ADD COLUMN IF NOT EXISTS url TEXT NOT NULL DEFAULT '';
