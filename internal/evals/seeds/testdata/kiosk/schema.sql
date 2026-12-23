-- A coffee kiosk with two stands: the smallest seed that works, to copy from and to test the format with.
create table stands (stand_id int primary key, stand_name text not null, closed_on date);
comment on table stands is 'Where the kiosk sells';
create table sales (sale_id int primary key, stand_id int not null references stands, sold_on date not null, paid numeric(8,2) not null, given_back boolean);
comment on table sales is 'One row per sale';
comment on column sales.given_back is 'True when the money was given back. Empty means it was not.';
