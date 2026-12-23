-- Towpath Boat Hire, an invented firm that hires out canal boats. Its money is in pounds, and the data says so.
create table bases (
	base_id int primary key,
	base_name text not null,
	waterway text not null,
	county text
);
comment on table bases is 'Where boats are kept and hires start and end';
comment on column bases.waterway is 'The canal or river the base is on';

create table boats (
	boat_id int primary key,
	boat_name text not null,
	base_id int not null references bases,
	boat_class text not null,
	berths int not null,
	built_year int,
	withdrawn_on date
);
comment on table boats is 'Every boat the firm has had';
comment on column boats.withdrawn_on is 'The day the boat leaves the fleet, which can still be ahead. Empty when none is set';

create table hirers (
	hirer_id int primary key,
	full_name text not null,
	email text,
	home_country text,
	joined_on date not null
);
comment on table hirers is 'People who have hired a boat or booked one';

create table hires (
	hire_id int primary key,
	boat_id int not null references boats,
	hirer_id int not null references hirers,
	booked_at timestamptz not null,
	start_on date not null,
	nights int not null,
	party_size int,
	state text not null,
	charge numeric(10,2) not null,
	currency text not null
);
comment on table hires is 'One row for each hire, with what it is charged in pounds. Hires still to come are in it too';
comment on column hires.booked_at is 'When the hirer made the booking';
comment on column hires.start_on is 'The day the hire begins';

-- This table has no description on purpose.
create table extras (
	extra_id int primary key,
	hire_id int not null references hires,
	kind text not null,
	quantity int not null,
	unit_charge numeric(8,2) not null,
	refunded boolean
);
comment on column extras.unit_charge is 'What one of them is charged';
comment on column extras.refunded is 'True when the money went back to the hirer. Empty means it did not';

create table repairs (
	repair_id int primary key,
	boat_id int not null references boats,
	fault text not null,
	reported_on date not null,
	finished_on date,
	cost numeric(10,2),
	notes text
);
comment on table repairs is 'Work on the boats and what it cost in pounds';
comment on column repairs.cost is 'Empty until the bill has come';
comment on column repairs.finished_on is 'Empty while the work is not finished';

create table logbook (
	entry_id int primary key,
	boat_id int not null references boats,
	written_on date not null,
	entry text not null
);
