-- Six weeks of business that end the day before sample.day. The same day always gives the same rows.
create function pg_temp.day() returns date language sql stable as $$ select current_setting('sample.day')::date $$;

-- A number from 0 up to but not including 1 that depends only on the name and n.
create function pg_temp.dice(name text, n bigint) returns double precision language sql immutable as
$$ select (hashtextextended(name || ':' || n, 7) & 4503599627370495) / 4503599627370496.0::double precision $$;

insert into cinemas values
	(1, 'Caldmere', '2011-10-14'), (2, 'Ostleigh', '2014-05-02'), (3, 'Ambercombe', '2015-11-20'),
	(4, 'Quillbury', '1998-03-27'), (5, 'Marrowfield', '2018-09-07'), (6, 'Penbridge', '2020-02-14');

insert into screens values
	(1, 1, 'Screen 1', 320), (2, 1, 'Screen 2', 240), (3, 1, 'Screen 3', 180),
	(4, 2, 'Screen 1', 110), (5, 2, 'Screen 2', 80),
	(6, 3, 'Screen 1', 130), (7, 3, 'Screen 2', 90),
	(8, 4, 'The Old Hall', 64),
	(9, 5, 'Screen 1', 120), (10, 5, 'Screen 2', 85),
	(11, 6, 'Screen 1', 140), (12, 6, 'Screen 2', 100);

insert into films
select id, title, certificate, minutes, pg_temp.day() - 43 - 7 * weeks
from (values
	(1, 'Captain Biscuit and the Soggy Sea', 'U', 88, 0), (2, 'The Robot Gardener', 'U', 94, 1), (3, 'Nine Miles of Snow', '15', 121, 0),
	(4, 'Mrs Pell Takes the Case', '12', 107, 1), (5, 'The Cartographer''s Dog', 'PG', 101, 0), (6, 'Low Tide on Mercer Street', '15', 98, 2),
	(7, 'A Kettle for the Moon', 'PG', 112, 3), (8, 'The Clock at Orrin Junction', '12', 126, 0)) f (id, title, certificate, minutes, weeks);

insert into members
select n, first || ' ' || chr(65 + floor(pg_temp.dice('middle', n) * 26)::int) || '. ' || last, lower(first || '.' || last) || n || '@example.org', pg_temp.day() - 43 - floor(pg_temp.dice('joined', n) * 1500)::int, 1 + n % 6
from (
	select n,
		(array['Ada', 'Bram', 'Cerys', 'Dov', 'Elin', 'Farah', 'Goran', 'Hattie', 'Imran', 'Juno', 'Kofi', 'Lena', 'Mo', 'Nadia', 'Orla', 'Piotr', 'Quin', 'Rosa', 'Sunil', 'Tess'])[1 + floor(pg_temp.dice('first', n) * 20)::int] as first,
		(array['Ashdown', 'Birchall', 'Cobbold', 'Dunmore', 'Eastlake', 'Fennimore', 'Garrick', 'Holloway', 'Inglis', 'Jessop', 'Kerrigan', 'Lomax', 'Mistry', 'Norcott', 'Okafor', 'Pellow'])[1 + floor(pg_temp.dice('last', n) * 16)::int] as last
	from generate_series(1, 4000) n
) people;

-- Three showings a day on every screen. Afternoons are mostly for the two films anyone may see, and never for a 15.
insert into screenings
select n, case
		when slot = 1 then (array[1, 1, 1, 2, 2, 5])[1 + floor(roll * 6)::int]
		when slot = 2 then (array[1, 2, 4, 5, 7, 8])[1 + floor(roll * 6)::int]
		else (array[3, 3, 4, 6, 7, 8])[1 + floor(roll * 6)::int]
	end, screen_id, day + (array['14:00', '17:30', '20:15'])[slot]::time
from (
	select row_number() over (order by day, slot, screen_id)::int as n, day::date as day, slot, screen_id, pg_temp.dice('film', row_number() over (order by day, slot, screen_id)) as roll
	from generate_series(pg_temp.day() - 42, pg_temp.day() - 1, interval '1 day') day, generate_series(1, 3) slot, screens
) showings;

-- Members mostly go to the cinema they picked, which is 1 + member_id % 6. Each screening sells up to a share of its seats: how popular the cinema, the film and the day of the week are.
insert into bookings
select row_number() over (order by screening_id, n)::int, screening_id,
	case when pg_temp.dice('member', screening_id * 1000::bigint + n) < 0.35 then
		case when pg_temp.dice('home', screening_id * 1000::bigint + n) < 0.8 then 6 * (1 + floor(pg_temp.dice('who', screening_id * 1000::bigint + n) * 665)::int) + cinema_id - 1
		else 1 + floor(pg_temp.dice('who', screening_id * 1000::bigint + n) * 4000)::int end end,
	tickets, tickets * case when afternoon then 6.50 else 8.50 end,
	(array['website', 'website', 'app', 'counter'])[1 + floor(pg_temp.dice('where', screening_id * 1000::bigint + n) * 4)::int],
	-- The power kept failing at Ambercombe for five days, and most people there asked for their money back.
	case when pg_temp.dice('refund', screening_id * 1000::bigint + n) < case when cinema_id = 3 and day between pg_temp.day() - 20 and pg_temp.day() - 16 then 0.8 else 0.015 end then day end
from (
	select *, sum(tickets) over (partition by screening_id order by n) as sold
	from (
		select s.screening_id, r.cinema_id, s.starts_at::date as day, s.starts_at::time < '17:00' as afternoon, n,
			1 + floor(pg_temp.dice('tickets', s.screening_id * 1000::bigint + n) * 4)::int as tickets,
			least(1, (array[0.20, 0.36, 0.30, 0.66, 0.46, 0.41])[r.cinema_id]
				* (array[1.45, 1.05, 1.05, 0.90, 0.95, 0.75, 0.90, 1.00])[s.film_id]
				* (array[0.85, 0.75, 0.85, 0.95, 1.15, 1.35, 1.15])[extract(isodow from s.starts_at)::int]
				* (0.8 + 0.4 * pg_temp.dice('luck', s.screening_id))) * r.seats as most
		from screenings s join screens r using (screen_id), generate_series(1, 100) n
	) tries
) taken
where sold <= most;

analyze;
