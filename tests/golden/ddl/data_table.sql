-- CREATE TABLE: the table enforces what its definition says
CREATE TABLE ddl_table_data (a integer NOT NULL, b text DEFAULT 'x', c varchar(5) CHECK (length(c) > 1), d char(3), CONSTRAINT ddl_table_data_pos CHECK (a > 0 AND d <> 'x'));
INSERT INTO ddl_table_data (a, c, d) VALUES (1, 'ab', 'abc');
INSERT INTO ddl_table_data (a) VALUES (2);
INSERT INTO ddl_table_data (a, d) VALUES (3, NULL);
-- NOT NULL, the two checks (d is compared as char(3), so 'x' is 'x  ')
INSERT INTO ddl_table_data (b) VALUES ('y');
INSERT INTO ddl_table_data (a, c) VALUES (4, 'a');
INSERT INTO ddl_table_data (a, d) VALUES (0, 'abc');
INSERT INTO ddl_table_data (a, d) VALUES (5, 'x');
INSERT INTO ddl_table_data (a, c) VALUES (6, 'toolong');
SELECT a, b, c, d FROM ddl_table_data ORDER BY a;
-- a check that is NULL does not fail
INSERT INTO ddl_table_data (a, c, d) VALUES (7, NULL, NULL);
SELECT a, b, c, d FROM ddl_table_data ORDER BY a;
-- a row of a rolled-back transaction, and the table of one
BEGIN;
INSERT INTO ddl_table_data (a) VALUES (8);
CREATE TABLE ddl_table_data2 (a integer CHECK (a > 0));
INSERT INTO ddl_table_data2 VALUES (1);
INSERT INTO ddl_table_data2 VALUES (0);
ROLLBACK;
SELECT a FROM ddl_table_data ORDER BY a;
SELECT relname FROM pg_class WHERE relname = 'ddl_table_data2';
BEGIN;
CREATE TABLE ddl_table_data2 (a integer CHECK (a > 0));
INSERT INTO ddl_table_data2 VALUES (1);
COMMIT;
INSERT INTO ddl_table_data2 VALUES (-1);
SELECT a FROM ddl_table_data2 ORDER BY a;
DROP TABLE ddl_table_data, ddl_table_data2;
