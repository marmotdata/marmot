select pg_temp.figure('last_month_name', pg_temp.month_name(pg_temp.last_month()));

select pg_temp.figure('last_month_paid', sum(paid)) from sales where sold_on >= pg_temp.last_month() and sold_on < pg_temp.this_month() and given_back is not true;
select pg_temp.also('last_month_paid_before_refunds', 'last_month_paid', 'what was given back is still in it', sum(paid)) from sales where sold_on >= pg_temp.last_month() and sold_on < pg_temp.this_month();
select pg_temp.mistake('last_month_paid_day_too_long', 'last_month_paid', 'the month one day too long', sum(paid)) from sales where sold_on >= pg_temp.last_month() and sold_on <= pg_temp.this_month() and given_back is not true;
select pg_temp.mistake('last_month_paid_false_only', 'last_month_paid', 'sales with an empty given_back left out', sum(paid)) from sales where sold_on >= pg_temp.last_month() and sold_on < pg_temp.this_month() and given_back = false;

select pg_temp.list('sales_by_stand', $$select stand_name, count(*) as sales from sales join stands using (stand_id) group by stand_name order by sales desc, stand_name$$, 'sales');
select pg_temp.trap('both stands sold as often', (select count(distinct n) = 1 from (select count(*) n from sales group by stand_id) s));
