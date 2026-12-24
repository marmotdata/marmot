-- Tinderlight Cinemas, an invented chain of six small cinemas. Every person, film and place in it is made up.
create table cinemas (
	cinema_id int primary key,
	name text not null,
	opened_on date not null
);
comment on table cinemas is 'Our six cinemas';

create table screens (
	screen_id int primary key,
	cinema_id int not null references cinemas,
	name text not null,
	seats int not null
);
comment on table screens is 'The rooms films are shown in, one or more for each cinema';
comment on column screens.seats is 'How many people the room holds';

create table films (
	film_id int primary key,
	title text not null,
	certificate text not null,
	minutes int not null,
	released_on date not null
);
comment on table films is 'The films we showed in these six weeks';
comment on column films.certificate is 'The youngest age the film is for. U is for everyone and PG means parents should decide';

create table members (
	member_id int primary key,
	name text not null,
	email text not null,
	joined_on date not null,
	cinema_id int not null references cinemas
);
comment on table members is 'Customers who joined to collect points on their bookings, with their name and email address';
comment on column members.cinema_id is 'The cinema they picked as their own';

create table screenings (
	screening_id int primary key,
	film_id int not null references films,
	screen_id int not null references screens,
	starts_at timestamp not null
);
comment on table screenings is 'One row each time a film was shown. It covers six weeks';

create table bookings (
	booking_id int primary key,
	screening_id int not null references screenings,
	member_id int references members,
	tickets int not null,
	paid numeric(8,2) not null,
	booked_by text not null,
	refunded_on date
);
create index on bookings (screening_id);
comment on table bookings is 'One row each time a customer bought tickets, for one screening';
comment on column bookings.member_id is 'Empty when the person is not a member';
comment on column bookings.paid is 'What all the tickets of the booking cost, in pounds';
comment on column bookings.booked_by is 'Where it was bought: website, app or counter';
comment on column bookings.refunded_on is 'The day the money was given back. Empty for bookings that were kept';

create view daily_takings as
select c.name as cinema, s.starts_at::date as day, sum(b.paid) filter (where b.refunded_on is null) as takings, coalesce(sum(b.paid) filter (where b.refunded_on is not null), 0) as refunds
from bookings b join screenings s using (screening_id) join screens r using (screen_id) join cinemas c using (cinema_id)
group by c.name, s.starts_at::date;
comment on view daily_takings is 'What each cinema earned and gave back each day, in pounds';
