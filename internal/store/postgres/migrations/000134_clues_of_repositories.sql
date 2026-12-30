-- What the files of a repository name, such as the image of a database, is a clue as well.
ALTER TABLE source_clues DROP CONSTRAINT IF EXISTS source_clues_kind_check;
ALTER TABLE source_clues ADD CONSTRAINT source_clues_kind_check CHECK (kind IN ('container', 'repository', 'ignored'));

---- create above / drop below ----

DELETE FROM source_clues WHERE kind = 'repository';
ALTER TABLE source_clues DROP CONSTRAINT IF EXISTS source_clues_kind_check;
ALTER TABLE source_clues ADD CONSTRAINT source_clues_kind_check CHECK (kind IN ('container', 'ignored'));
