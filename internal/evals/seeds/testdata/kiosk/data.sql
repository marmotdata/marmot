insert into stands values (1, 'Stand 1', null), (2, 'Stand 12', null), (3, 'Stand 2', pg_temp.day() - 40);
-- Three sales on every day of the last 100, so no period is empty and the first day after a month always has one.
insert into sales
select g, 1 + g % 2, pg_temp.day() - g / 3, round((2 + pg_temp.dice('paid', g) * 9)::numeric, 2), case when pg_temp.dice('given back', g) < 0.1 then true when pg_temp.dice('given back', g) < 0.4 then false end
from generate_series(0, 299) g;
