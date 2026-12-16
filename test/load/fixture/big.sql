-- 5,000 catalog objects for the concurrent plugin-run scenario: 50 schemas, each with 80 tables of 5 to 14 columns, and 1,000 views over them.
DO $$
DECLARE s int; t int; c int; cols text; n int := 0;
BEGIN
  FOR s IN 0..49 LOOP
    EXECUTE format('CREATE SCHEMA sch_%s', lpad(s::text, 2, '0'));
    FOR t IN 0..79 LOOP
      cols := 'id bigint PRIMARY KEY';
      FOR c IN 1..(4 + (s * 80 + t) % 10) LOOP
        cols := cols || format(', col_%s %s', c, (ARRAY['text','integer','numeric','timestamptz','boolean'])[1 + (c % 5)]);
      END LOOP;
      EXECUTE format('CREATE TABLE sch_%s.tbl_%s (%s)', lpad(s::text, 2, '0'), lpad(t::text, 3, '0'), cols);
      EXECUTE format('COMMENT ON TABLE sch_%s.tbl_%s IS %L', lpad(s::text, 2, '0'), lpad(t::text, 3, '0'), 'load fixture table ' || n);
      n := n + 1;
    END LOOP;
  END LOOP;
  FOR t IN 0..999 LOOP
    EXECUTE format('CREATE VIEW sch_%s.v_%s AS SELECT id, col_1 FROM sch_%s.tbl_%s', lpad((t % 50)::text, 2, '0'), lpad(t::text, 4, '0'), lpad((t % 50)::text, 2, '0'), lpad((t / 50 * 4)::text, 3, '0'));
  END LOOP;
END $$;
ANALYZE;
