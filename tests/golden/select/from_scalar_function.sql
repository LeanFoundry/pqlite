-- A function that returns one value, or a record of OUT parameters, in FROM is one row, also after LATERAL, in ROWS FROM
-- and with WITH ORDINALITY; pg_input_error_info gives the soft error of an input function.
select * from upper('a');
select upper from upper('a');
select * from upper('a') as u;
select * from upper('a') as u(x);
select * from upper(NULL::text);
select * from abs(-3) with ordinality;
select s, pg_typeof(s) from sin(0.5) as t(s);
select * from rows from (upper('a'), generate_series(1, 2)) as r(a, b);
select * from rows from (upper('a'), lower('B')) with ordinality;
select v.s, x from (values ('a'), ('b')) v(s), upper(v.s) x order by 1;
select v.s, x from (values ('a'), (null)) v(s) left join lateral upper(v.s) x on true order by 1;
select * from pg_input_error_info('junk', 'bool');
select * from pg_input_error_info('42', 'int4');
select * from pg_input_error_info(NULL, 'int4');
select message, sql_error_code from pg_input_error_info('1e400', 'float4');
select * from pg_input_error_info('junk', 'int4') with ordinality;
select * from pg_input_error_info('200', 'int2');
select * from pg_input_error_info('{1,2', 'int4[]');
select * from pg_input_error_info('x', 'numeric(3,1)');
select * from pg_input_error_info('999', 'numeric(3,1)');
select * from pg_input_error_info('Nonexistent', 'regnamespace');
select * from pg_input_error_info('1', 'nosuchtype');
select * from pg_input_error_info('1', 'int4') f(a, b);
select * from pg_input_error_info('junk', 'bool') f(a, b);
select * from pg_input_error_info('junk', 'bool') f(a, b, c, d, e);
select a.* from (select 1) s, pg_input_error_info('junk','bool') a;
select * from rows from (pg_input_error_info('junk', 'bool'), generate_series(1, 2)) as r(a, b, c, d, e);
