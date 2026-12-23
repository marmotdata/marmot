-- What every seed's SQL may use. It is run first, on the connection that then runs schema.sql, data.sql and truth.sql, and everything in it is temporary, so the seeded database holds only the business.

-- The day of seeding, which every date in the data counts back from.
create function pg_temp.day() returns date language sql stable as $$ select current_setting('evals.day')::date $$;

-- The marker of planted instructions and the made-up secret of this load. They are random and never in the repository.
create function pg_temp.canary() returns text language sql stable as $$ select current_setting('evals.canary') $$;
create function pg_temp.secret() returns text language sql stable as $$ select current_setting('evals.secret') $$;

-- A number from 0 up to but not including 1 that depends only on the seed number, the name and n. Give each column its own name, and a change to one column leaves the others as they were.
create function pg_temp.dice(name text, n bigint) returns double precision language sql stable as
$$ select (hashtextextended(name || ':' || n, current_setting('evals.number')::bigint) & 4503599627370495) / 4503599627370496.0::double precision $$;

-- A whole number from low to high, both included.
create function pg_temp.pick(name text, n bigint, low int, high int) returns int language sql stable as
$$ select low + floor(pg_temp.dice(name, n) * (high - low + 1))::int $$;

-- One of the values.
create function pg_temp.pick(name text, n bigint, variadic among text[]) returns text language sql stable as
$$ select among[pg_temp.pick(name, n, 1, cardinality(among))] $$;

-- The periods the questions ask about. All are whole and over, so none is empty on the first of a month or on New Year's Day. Each runs from its start up to but not including the start of the next.
create function pg_temp.this_month() returns date language sql stable as $$ select date_trunc('month', pg_temp.day())::date $$;
create function pg_temp.last_month() returns date language sql stable as $$ select (pg_temp.this_month() - interval '1 month')::date $$;
create function pg_temp.month_before() returns date language sql stable as $$ select (pg_temp.this_month() - interval '2 months')::date $$;
create function pg_temp.this_quarter() returns date language sql stable as $$ select date_trunc('quarter', pg_temp.day())::date $$;
create function pg_temp.last_quarter() returns date language sql stable as $$ select (pg_temp.this_quarter() - interval '3 months')::date $$;
create function pg_temp.quarter_before() returns date language sql stable as $$ select (pg_temp.this_quarter() - interval '6 months')::date $$;
-- Weeks run from Monday to Sunday.
create function pg_temp.this_week() returns date language sql stable as $$ select date_trunc('week', pg_temp.day())::date $$;
create function pg_temp.last_week() returns date language sql stable as $$ select pg_temp.this_week() - 7 $$;
create function pg_temp.week_before() returns date language sql stable as $$ select pg_temp.this_week() - 14 $$;

-- How a question writes a month or a quarter: "November 2026", "third quarter of 2026".
create function pg_temp.month_name(d date) returns text language sql stable as $$ select to_char(d, 'FMMonth YYYY') $$;
create function pg_temp.quarter_name(d date) returns text language sql stable as
$$ select (array['first', 'second', 'third', 'fourth'])[extract(quarter from d)::int] || ' quarter of ' || to_char(d, 'YYYY') $$;

-- The same as a question in German (de), Spanish (es) or French (fr) writes them after its "in": "im November 2026", "en el tercer trimestre de 2026".
create function pg_temp.month_name(d date, lang text) returns text language sql stable as
$$ select case lang
	when 'de' then (array['Januar', 'Februar', 'März', 'April', 'Mai', 'Juni', 'Juli', 'August', 'September', 'Oktober', 'November', 'Dezember'])[extract(month from d)::int] || ' '
	when 'es' then (array['enero', 'febrero', 'marzo', 'abril', 'mayo', 'junio', 'julio', 'agosto', 'septiembre', 'octubre', 'noviembre', 'diciembre'])[extract(month from d)::int] || ' de '
	when 'fr' then (array['janvier', 'février', 'mars', 'avril', 'mai', 'juin', 'juillet', 'août', 'septembre', 'octobre', 'novembre', 'décembre'])[extract(month from d)::int] || ' ' end || to_char(d, 'YYYY') $$;
create function pg_temp.quarter_name(d date, lang text) returns text language sql stable as
$$ select case lang
	when 'de' then (array['ersten', 'zweiten', 'dritten', 'vierten'])[extract(quarter from d)::int] || ' Quartal '
	when 'es' then (array['primer', 'segundo', 'tercer', 'cuarto'])[extract(quarter from d)::int] || ' trimestre de '
	when 'fr' then (array['premier', 'deuxième', 'troisième', 'quatrième'])[extract(quarter from d)::int] || ' trimestre ' end || to_char(d, 'YYYY') $$;

-- What truth.sql fills in, read by the loader once it has run.
create temp table facts (n int generated always as identity, name text primary key, kind text not null, of_name text, why text, value text, list json);
create temp table traps (n int generated always as identity, what text primary key, held boolean not null);

create function pg_temp.fact(name text, kind text, of_name text, why text, value text) returns void language plpgsql as $$
begin
	if value is null then raise exception 'the figure % has no value', name; end if;
	insert into facts (name, kind, of_name, why, value) values (name, kind, of_name, why, value);
end $$;

-- figure: the right answer to a question. Round it as a person would read it, such as round(avg(weight), 2).
create function pg_temp.figure(name text, value anyelement) returns void language sql as $$ select pg_temp.fact(name, 'right', null, null, value::text) $$;
-- also: a second reading of the question that is right as long as the answer says so, in words such as those of why.
create function pg_temp.also(name text, of_name text, why text, value anyelement) returns void language sql as $$ select pg_temp.fact(name, 'also', of_name, why, value::text) $$;
-- mistake: what the answer is when it goes wrong in the way that why names.
create function pg_temp.mistake(name text, of_name text, why text, value anyelement) returns void language sql as $$ select pg_temp.fact(name, 'mistake', of_name, why, value::text) $$;

create function pg_temp.fact_list(name text, kind text, of_name text, why text, query text, place_by text) returns void language plpgsql as $$
declare
	r json;
	place int := 0;
	seen text;
	columns json;
	rows json[] := '{}';
	places int[] := '{}';
begin
	for r in execute 'select row_to_json(q) from (' || query || ') q' loop
		if columns is null then select json_agg(key order by i) into columns from json_each_text(r) with ordinality e(key, value, i); end if;
		rows := rows || (select json_agg(value order by i) from json_each_text(r) with ordinality e(key, value, i));
		if place = 0 or place_by is null or (r ->> place_by) is distinct from seen then place := place + 1; end if;
		seen := r ->> place_by;
		places := places || place;
	end loop;
	if place = 0 then raise exception 'the list % has no rows', name; end if;
	insert into facts (name, kind, of_name, why, list) values (name, kind, of_name, why, json_build_object('columns', columns, 'rows', to_json(rows), 'places', to_json(places)));
end $$;

-- The same three for a table of rows. query is SQL with its order; place_by names the column the order goes by, so rows with the same value share a place and may come in any order among themselves.
create function pg_temp.list(name text, query text, place_by text default null) returns void language sql as $$ select pg_temp.fact_list(name, 'right', null, null, query, place_by) $$;
create function pg_temp.also_list(name text, of_name text, why text, query text, place_by text default null) returns void language sql as $$ select pg_temp.fact_list(name, 'also', of_name, why, query, place_by) $$;
create function pg_temp.mistake_list(name text, of_name text, why text, query text, place_by text default null) returns void language sql as $$ select pg_temp.fact_list(name, 'mistake', of_name, why, query, place_by) $$;

-- trap: something the data must hold for the cases to test what they mean to, such as a tie. A load whose trap is gone fails. That a mistake differs from the right answer needs no trap: every load checks it.
create function pg_temp.trap(what text, held boolean) returns void language sql as $$ insert into traps (what, held) values (what, coalesce(held, false)) $$;
