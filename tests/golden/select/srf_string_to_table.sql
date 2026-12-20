-- string_to_table in FROM and in the select list: the elements of string_to_array, with the NULL string, an empty
-- delimiter, a NULL delimiter and a NULL or empty input.
select * from string_to_table('a,b,c', ',');
select * from string_to_table('a,b,c', NULL);
select * from string_to_table('a,,c', ',', '');
select * from string_to_table('a,b,c', ',', 'b');
select * from string_to_table('', ',');
select * from string_to_table(NULL, ',');
select * from string_to_table('a,b', '');
select * from string_to_table('abc', NULL, 'b');
select s, n, pg_typeof(s) from string_to_table('x;y', ';') with ordinality as t(s, n);
select * from rows from (string_to_table('a b c', ' '), generate_series(1, 2)) as r(s, n);
select string_to_table('a,b', ','), generate_series(1, 3);
select string_to_table('a,b', ',') limit 1;
select v, t from (values ('a b'), ('c'), (null), ('')) x(v), string_to_table(v, ' ') t order by 1, 2;
select v, w, o from (values ('a b'), ('c')) x(v), lateral string_to_table(v, ' ') with ordinality t(w, o) order by 1, 3;
select count(*) from string_to_table(repeat('x,', 1000), ',');
