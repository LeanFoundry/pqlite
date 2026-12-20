-- psql \copy with the data inline in the script (the client-side forms; no client files)
CREATE TABLE cpp_t (id int, name text, note text);
\copy cpp_t from stdin
1	one	first
2	two	\N
3	t\tab	a\\b
\.
SELECT id, name, note FROM cpp_t ORDER BY id;
-- a column list, options in parentheses, pstdin
\copy cpp_t (note, id, name) FROM STDIN WITH (NULL 'NA')
n4	4	four
NA	5	five
\.
\copy cpp_t from pstdin with (delimiter '|')
6|six|n6
\.
-- legacy option syntax
\copy cpp_t from stdin with delimiter ';' null as '-'
7;seven;-
\.
\copy cpp_t from stdin delimiter ':'
8:eight:n8
\.
\copy cpp_t (id, name) from stdin
9	nine
\.
SELECT id, name, note FROM cpp_t ORDER BY id;
-- no rows
\copy cpp_t from stdin
\.
-- \copy to stdout and pstdout, a table, a column list and a query
\copy cpp_t to stdout
\copy cpp_t (name, id) to stdout
\copy cpp_t to pstdout with (header, delimiter ',')
\copy (select id, upper(name) from cpp_t where id < 4 order by id) to stdout
\copy (select 1 where false) to stdout
\copy (insert into cpp_t values (10, 'ten', null) returning id, name) to stdout
-- the COPY n tag
\set QUIET off
\copy cpp_t from stdin
11	eleven	n11
\.
\copy cpp_t from stdin
\.
\copy (select id from cpp_t where id > 9 order by id) to stdout
\set QUIET on
-- data lines that look like SQL or psql commands are data
CREATE TABLE cpp_sql (id int, v text);
\copy cpp_sql from stdin
1	select 1;
2	\\q
3	-- not a comment
4	a\.b
\.
SELECT id, v FROM cpp_sql ORDER BY id;
-- a blank line and spaces are data
CREATE TABLE cpp_blank (v text);
\copy cpp_blank from stdin
 
ab

  b  
\.
SELECT v, length(v) AS len FROM cpp_blank ORDER BY length(v);
-- errors while the data is read: psql prefixes the message with \copy:
\copy cpp_t from stdin
12	twelve	n12
x	bad id	n
\.
\copy cpp_t from stdin
13	thirteen
\.
\copy cpp_t from stdin
1	duplicate	x
\.
SELECT count(*) FROM cpp_t WHERE id >= 12;
-- errors before the data is read: no data lines follow
\copy cpp_nosuch from stdin
\.
\copy cpp_t (nope) from stdin
\.
\copy cpp_t from stdin with (foo)
\.
\copy cpp_t from stdin with (format foo)
\.
\copy cpp_t from stdin with (delimiter 'ab')
\.
CREATE VIEW cpp_view AS SELECT id FROM cpp_t;
\copy cpp_view from stdin
\.
\copy cpp_view to stdout
-- inside a transaction
BEGIN;
\copy cpp_t from stdin
20	twenty	n20
\.
SELECT count(*) FROM cpp_t WHERE id = 20;
ROLLBACK;
SELECT count(*) FROM cpp_t WHERE id = 20;
BEGIN;
\copy cpp_t from stdin
21	twenty-one	n21
\.
SAVEPOINT s;
\copy cpp_t from stdin
22	twenty-two	n22
\.
ROLLBACK TO s;
COMMIT;
SELECT id FROM cpp_t WHERE id >= 20 ORDER BY id;
BEGIN READ ONLY;
\copy cpp_t from stdin
\.
ROLLBACK;
\copy (select count(*) from cpp_t) to stdout
