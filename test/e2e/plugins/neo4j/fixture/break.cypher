// Break: the index on Person.name is dropped, so the Person label's indexes no longer match expected.json.
DROP INDEX person_name IF EXISTS;
