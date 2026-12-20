-- A second database, so discovery is seen to visit every database and not only the one it connects to first.
CREATE TABLE daily (day DATE PRIMARY KEY, revenue NUMERIC);
