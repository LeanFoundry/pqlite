-- INSERT: values, column lists, defaults and SELECT sources
CREATE TABLE dml_ins_t (a integer, b text DEFAULT 'dflt', c bigint DEFAULT 7, d boolean);
INSERT INTO dml_ins_t VALUES (1, 'one', 10, true);
INSERT INTO dml_ins_t VALUES (2, 'two', DEFAULT, DEFAULT), (3, 'three', 30, DEFAULT), (4, 'four', 40, false);
INSERT INTO dml_ins_t (d, a) VALUES (false, 5);
INSERT INTO dml_ins_t (a, b) VALUES (6, DEFAULT), (7, 'seven');
INSERT INTO dml_ins_t VALUES (8, DEFAULT, DEFAULT, DEFAULT);
INSERT INTO dml_ins_t DEFAULT VALUES;
INSERT INTO dml_ins_t (a) VALUES (9 + 1);
SELECT a, b, c, d FROM dml_ins_t ORDER BY a NULLS FIRST;
-- SELECT sources
CREATE TABLE dml_ins_u (x integer, y text);
INSERT INTO dml_ins_u SELECT a, b FROM dml_ins_t WHERE a < 4;
INSERT INTO dml_ins_u (y, x) SELECT 'from ' || b, a * 100 FROM dml_ins_t WHERE a = 7;
INSERT INTO dml_ins_u SELECT * FROM (VALUES (20, 'v20'), (21, 'v21')) AS v(p, q);
INSERT INTO dml_ins_u SELECT a, b FROM dml_ins_t WHERE false;
SELECT x, y FROM dml_ins_u ORDER BY x;
-- assignment casts
CREATE TABLE dml_ins_c (i bigint, s smallint, v varchar(5), ch char(4), f float8);
INSERT INTO dml_ins_c VALUES (2147483648, '12', 'abc', 'ab', 1);
INSERT INTO dml_ins_c VALUES (1, 2, 'abcde   ', 'xy  ', '2.5');
SELECT i, s, v, length(v), ch, octet_length(ch), f FROM dml_ins_c ORDER BY i;
INSERT INTO dml_ins_c (s) VALUES (40000);
INSERT INTO dml_ins_c (v) VALUES ('abcdef');
INSERT INTO dml_ins_c (ch) VALUES ('abcde');
INSERT INTO dml_ins_c (i) VALUES ('x');
-- serial columns
CREATE TABLE dml_ins_s (id serial, n text);
INSERT INTO dml_ins_s (n) VALUES ('a'), ('b');
INSERT INTO dml_ins_s VALUES (DEFAULT, 'c');
INSERT INTO dml_ins_s (n) SELECT y FROM dml_ins_u WHERE x >= 20;
SELECT id, n FROM dml_ins_s ORDER BY id;
SELECT currval('dml_ins_s_id_seq');
-- transaction blocks
BEGIN;
INSERT INTO dml_ins_u VALUES (50, 'rolled back');
SELECT count(*) FROM dml_ins_u WHERE x = 50;
ROLLBACK;
SELECT count(*) FROM dml_ins_u WHERE x = 50;
BEGIN;
INSERT INTO dml_ins_u VALUES (51, 'kept');
COMMIT;
SELECT x, y FROM dml_ins_u WHERE x > 50 ORDER BY x;
-- errors
INSERT INTO dml_ins_t VALUES (1, 'a', 2, true, 'extra');
INSERT INTO dml_ins_t (a, b) VALUES (1);
INSERT INTO dml_ins_t (a) VALUES (1, 2);
INSERT INTO dml_ins_t (nosuch) VALUES (1);
INSERT INTO dml_ins_t (a, a) VALUES (1, 2);
INSERT INTO dml_ins_t (d) VALUES (3);
INSERT INTO dml_ins_nosuch VALUES (1);
INSERT INTO dml_ins_t SELECT 1, 2, 3, 4, 5;
INSERT INTO dml_ins_t VALUES (1), (2, 'b', 3, true, 5);
-- clean up
DROP TABLE dml_ins_t, dml_ins_u, dml_ins_c, dml_ins_s;
SELECT count(*) FROM pg_class WHERE relname LIKE 'dml_ins%';
