-- COPY to and from server files; the directory comes from PG_COPY_DIR and never appears in the output
\getenv dir PG_COPY_DIR
\set f :dir '/copy_file_rt.data'
-- round trip of a table with escapes, NULL, an empty string, multibyte text
CREATE TABLE cpf_src (id int, name text, note text);
INSERT INTO cpf_src VALUES
  (1, 'plain', 'x'), (2, E'tab\there', NULL), (3, E'new\nline', E'back\\slash'),
  (4, '', 'é☃'), (5, '\N', 'literal'), (6, E'cr\rhere', E'\b\f\v');
\set QUIET off
COPY cpf_src TO :'f';
CREATE TABLE cpf_dst (id int, name text, note text);
COPY cpf_dst FROM :'f';
\set QUIET on
SELECT count(*) AS only_in_src FROM (SELECT * FROM cpf_src EXCEPT SELECT * FROM cpf_dst) x;
SELECT count(*) AS only_in_dst FROM (SELECT * FROM cpf_dst EXCEPT SELECT * FROM cpf_src) x;
SELECT id, name, note, name IS NULL AS name_null, note IS NULL AS note_null FROM cpf_dst ORDER BY id;
-- options, a column list and a query on files
COPY cpf_src (id, note) TO :'f' (DELIMITER '|', NULL 'nil', HEADER);
CREATE TABLE cpf_opt (id int, note text);
COPY cpf_opt FROM :'f' (DELIMITER '|', NULL 'nil', HEADER match);
SELECT id, note FROM cpf_opt ORDER BY id;
COPY (SELECT id * 10, upper(name) FROM cpf_src WHERE id < 3 ORDER BY id) TO :'f';
CREATE TABLE cpf_q (a int, b text);
COPY cpf_q FROM :'f';
SELECT a, b FROM cpf_q ORDER BY a;
-- COPY TO replaces the file: a shorter write leaves nothing of the earlier one
COPY (SELECT 1, 'only') TO :'f';
DELETE FROM cpf_q;
COPY cpf_q FROM :'f';
SELECT a, b FROM cpf_q ORDER BY a;
-- an empty file
COPY (SELECT 1 WHERE false) TO :'f';
DELETE FROM cpf_q;
\set QUIET off
COPY cpf_q FROM :'f';
\set QUIET on
-- COPY (... RETURNING) TO a file applies the change
CREATE TABLE cpf_ret (id int PRIMARY KEY, v text);
COPY (INSERT INTO cpf_ret VALUES (1, 'one'), (2, 'two') RETURNING id, v) TO :'f';
CREATE TABLE cpf_ret2 (id int, v text);
COPY cpf_ret2 FROM :'f';
SELECT id, v FROM cpf_ret ORDER BY id;
SELECT id, v FROM cpf_ret2 ORDER BY id;
-- a file whose data does not fit the table: the error has the CONTEXT line, nothing is loaded
CREATE TABLE cpf_int (a int);
COPY cpf_int FROM :'f';
SELECT count(*) FROM cpf_int;
-- the numbers 1 to 10000 for the generated files (a cross join of the digits)
CREATE TABLE cpf_d (n int);
INSERT INTO cpf_d VALUES (0), (1), (2), (3), (4), (5), (6), (7), (8), (9);
CREATE VIEW cpf_g AS SELECT a.n * 1000 + b.n * 100 + c.n * 10 + d.n + 1 AS g FROM cpf_d a, cpf_d b, cpf_d c, cpf_d d;
-- the COPY n tag for batch sizes around 500 rows
CREATE TABLE cpf_n (id int, label text, m int);
\set QUIET off
COPY (SELECT g, 'row ' || g, g % 7 FROM cpf_g WHERE g <= 1 ORDER BY cpf_g.g) TO :'f';
COPY cpf_n FROM :'f';
DELETE FROM cpf_n;
COPY (SELECT g, 'row ' || g, g % 7 FROM cpf_g WHERE g <= 499 ORDER BY cpf_g.g) TO :'f';
COPY cpf_n FROM :'f';
DELETE FROM cpf_n;
COPY (SELECT g, 'row ' || g, g % 7 FROM cpf_g WHERE g <= 500 ORDER BY cpf_g.g) TO :'f';
COPY cpf_n FROM :'f';
DELETE FROM cpf_n;
COPY (SELECT g, 'row ' || g, g % 7 FROM cpf_g WHERE g <= 501 ORDER BY cpf_g.g) TO :'f';
COPY cpf_n FROM :'f';
DELETE FROM cpf_n;
COPY (SELECT g, 'row ' || g, g % 7 FROM cpf_g WHERE g <= 1000 ORDER BY cpf_g.g) TO :'f';
COPY cpf_n FROM :'f';
DELETE FROM cpf_n;
COPY (SELECT g, 'row ' || g, g % 7 FROM cpf_g WHERE g <= 1001 ORDER BY cpf_g.g) TO :'f';
COPY cpf_n FROM :'f';
\set QUIET on
SELECT count(*), sum(id), min(id), max(id) FROM cpf_n;
-- 1200 rows in one COPY, across the batches of 500 rows
CREATE TABLE cpf_big (id int PRIMARY KEY, label text, m int);
\set QUIET off
COPY (SELECT g, 'row ' || g, g % 7 FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_big FROM :'f';
\set QUIET on
SELECT count(*), sum(id), min(id), max(id), count(DISTINCT m) AS ms FROM cpf_big;
SELECT id, label, m FROM cpf_big WHERE id IN (1, 499, 500, 501, 999, 1000, 1001, 1199, 1200) ORDER BY id;
-- a second load of the same file: the unique violation is at the first row, line 1
COPY cpf_big FROM :'f';
SELECT count(*) FROM cpf_big;
-- error at row 1100 (the third batch): conversion error, the CONTEXT has the line and the column
CREATE TABLE cpf_err (id int PRIMARY KEY, label text, m int);
COPY (SELECT g, 'row ' || g, CASE WHEN g = 1100 THEN 'oops' ELSE g::text END FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_err FROM :'f';
SELECT count(*) FROM cpf_err;
-- the same near the batch limits
\set bad 500
COPY (SELECT g, 'row ' || g, CASE WHEN g = :bad THEN 'oops' ELSE g::text END FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_err FROM :'f';
\set bad 501
COPY (SELECT g, 'row ' || g, CASE WHEN g = :bad THEN 'oops' ELSE g::text END FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_err FROM :'f';
\set bad 1000
COPY (SELECT g, 'row ' || g, CASE WHEN g = :bad THEN 'oops' ELSE g::text END FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_err FROM :'f';
\set bad 1001
COPY (SELECT g, 'row ' || g, CASE WHEN g = :bad THEN 'oops' ELSE g::text END FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_err FROM :'f';
\set bad 1200
COPY (SELECT g, 'row ' || g, CASE WHEN g = :bad THEN 'oops' ELSE g::text END FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_err FROM :'f';
\set bad 1
COPY (SELECT g, 'row ' || g, CASE WHEN g = :bad THEN 'oops' ELSE g::text END FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_err FROM :'f';
SELECT count(*) FROM cpf_err;
-- error at row 1100: unique violation of a key loaded in the first batch, the CONTEXT has only the line
COPY (SELECT CASE WHEN g = 1100 THEN 5 ELSE g END, 'row ' || g, g FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_err FROM :'f';
SELECT count(*) FROM cpf_err;
-- unique violation inside the second batch, and a duplicate of a row already in the table
COPY (SELECT CASE WHEN g = 1100 THEN 1050 ELSE g END, 'row ' || g, g FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_err FROM :'f';
INSERT INTO cpf_err VALUES (1100, 'existing', 0);
COPY (SELECT g, 'row ' || g, g FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_err FROM :'f';
SELECT id, label, m FROM cpf_err;
-- error at row 1100: check violation, the CONTEXT has the line text
CREATE TABLE cpf_chk (id int, label text, m int CHECK (m >= 0));
COPY (SELECT g, 'row ' || g, CASE WHEN g = 1100 THEN -1 ELSE g END FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_chk FROM :'f';
SELECT count(*) FROM cpf_chk;
-- error at row 1100: NULL into a NOT NULL column
CREATE TABLE cpf_nn (id int, label text, m int NOT NULL);
COPY (SELECT g, 'row ' || g, CASE WHEN g = 1100 THEN NULL ELSE g END FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_nn FROM :'f';
SELECT count(*) FROM cpf_nn;
-- a failed COPY of 1200 rows in a block with a savepoint: ROLLBACK TO keeps the rows loaded before
BEGIN;
COPY (SELECT g, 'row ' || g, g FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_nn FROM :'f';
SAVEPOINT s;
COPY (SELECT g + 2000, 'row ' || g, CASE WHEN g = 1100 THEN NULL ELSE g END FROM cpf_g WHERE g <= 1200 ORDER BY cpf_g.g) TO :'f';
COPY cpf_nn FROM :'f';
ROLLBACK TO s;
SELECT count(*), min(id), max(id) FROM cpf_nn;
COMMIT;
SELECT count(*), min(id), max(id) FROM cpf_nn;
-- relative paths: COPY TO refuses them (42602), COPY FROM opens them relative to the server's directory
COPY cpf_src TO 'copy_rel.data';
COPY cpf_src TO './copy_rel.data';
COPY (SELECT 1) TO 'copy_rel.data';
COPY (INSERT INTO cpf_ret VALUES (3, 'three') RETURNING id) TO 'copy_rel.data';
SELECT count(*) FROM cpf_ret;
COPY cpf_dst FROM 'copy_nosuch_rel.data';
-- files that cannot be opened: only the SQLSTATE is shown, the message has the path
\set VERBOSITY sqlstate
\set nofile :dir '/copy_nosuch.data'
COPY cpf_dst FROM :'nofile';
\set nodir :dir '/copy_nosuch_dir/x.data'
COPY cpf_src TO :'nodir';
COPY (SELECT 1) TO :'nodir';
COPY cpf_dst FROM :'nodir';
\set VERBOSITY default
-- a directory
COPY cpf_dst FROM '/';
-- a view is not a target of COPY with a file either
CREATE VIEW cpf_view AS SELECT id, name FROM cpf_src;
COPY cpf_view TO :'f';
COPY cpf_view FROM :'f';
SELECT count(*) FROM cpf_dst;
