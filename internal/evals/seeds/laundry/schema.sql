-- Brightwater Linen, an invented laundry that washes for hotels, restaurants, care homes and gyms. Nothing in it says what currency its money is in.
create table depots (
	depot_id int primary key,
	depot_name text not null,
	town text,
	opened_on date not null
);
comment on table depots is 'Where the linen is washed';

create table clients (
	client_id int primary key,
	client_name text not null,
	trade text not null,
	contact_email text,
	depot_id int not null references depots,
	signed_on date not null
);
comment on table clients is 'Who the linen belongs to';
comment on column clients.trade is 'What kind of business the client runs, whatever it is called';

create table vans (
	van_id int primary key,
	van_name text not null,
	depot_id int not null references depots,
	bought_on date,
	off_road_since date
);
comment on column vans.off_road_since is 'Empty while the van is on the road';

create table pickups (
	pickup_id int primary key,
	client_id int not null references clients,
	van_id int not null references vans,
	collected_on date not null,
	brought_back_on date,
	stage text not null,
	weight_kg numeric(7,1),
	express boolean,
	billed numeric(10,2)
);
comment on table pickups is 'One row each time a van collects linen from a client';
comment on column pickups.billed is 'What the client is billed for the pickup. Empty until it is washed';

create table pickup_items (
	item_id int primary key,
	pickup_id int not null references pickups,
	article text not null,
	pieces int not null,
	ruined boolean
);
comment on table pickup_items is 'What was in a pickup, one row for each lot of the same article';
comment on column pickup_items.pieces is 'How many there are in the lot';

create table machines (
	machine_id int primary key,
	machine_name text not null,
	kind text not null,
	depot_id int not null references depots,
	bought_on date
);

create table faults (
	fault_id int primary key,
	machine_id int not null references machines,
	noticed_at timestamptz not null,
	mended_on date,
	what text not null,
	bill numeric(10,2)
);
comment on table faults is 'Breakdowns of the machines and what mending them cost';
comment on column faults.mended_on is 'Empty while it is still broken';

create table notices (
	notice_id int primary key,
	depot_id int not null references depots,
	posted_on date not null,
	body text not null
);
comment on table notices is 'Notes pinned up at the depots';
