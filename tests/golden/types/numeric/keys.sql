-- indexes, PRIMARY KEY, UNIQUE and ON CONFLICT on numeric columns: keys compare by value
CREATE TABLE num_pk (id numeric PRIMARY KEY, v numeric(10,2) UNIQUE, n numeric UNIQUE NULLS NOT DISTINCT);
INSERT INTO num_pk VALUES (1, 1.50, 1.0), (2, 2.50, 2.0), (3, NULL, NULL);
SELECT id, v, n FROM num_pk ORDER BY id;
SELECT c.relname, i.indisunique, i.indisprimary, i.indnkeyatts FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = 'num_pk'::regclass ORDER BY 1;
SELECT conname, contype FROM pg_constraint WHERE conrelid = 'num_pk'::regclass ORDER BY 1;
-- a duplicate of a different scale: INSERT, UPDATE, multi-row INSERT, COPY
INSERT INTO num_pk VALUES (1.00, 9, 9);
INSERT INTO num_pk VALUES (4, 1.5, 7);
INSERT INTO num_pk VALUES (5, 3, 1.00);
INSERT INTO num_pk VALUES (6, 6, NULL);
INSERT INTO num_pk VALUES (7, NULL, 3);
UPDATE num_pk SET id = 1.000 WHERE id = 2;
UPDATE num_pk SET v = 1.5 WHERE id = 2;
UPDATE num_pk SET n = 1 WHERE id = 3;
UPDATE num_pk SET id = 2.00 WHERE id = 2;
INSERT INTO num_pk VALUES (10, 10, 10), (11.0, 11, 11), (10.00, 12, 12);
COPY num_pk (id, v, n) FROM STDIN;
20	20	20
21	21	21
1.0	22	22
\.
COPY num_pk (id, v, n) FROM STDIN;
20	20	20
21	21	21
\.
SELECT id, v, n FROM num_pk ORDER BY id;
-- ON CONFLICT
INSERT INTO num_pk VALUES (1.000, 100, 100) ON CONFLICT (id) DO NOTHING;
INSERT INTO num_pk VALUES (2.000, 101, 101) ON CONFLICT (id) DO UPDATE SET n = excluded.n RETURNING id, v, n;
INSERT INTO num_pk VALUES (50, 1.5, 50) ON CONFLICT ON CONSTRAINT num_pk_v_key DO UPDATE SET n = excluded.n RETURNING id, v, n;
INSERT INTO num_pk VALUES (2.0, 51, 51) ON CONFLICT ON CONSTRAINT num_pk_pkey DO NOTHING;
INSERT INTO num_pk VALUES (52, 52, NULL) ON CONFLICT (n) DO NOTHING;
INSERT INTO num_pk VALUES (70, 1.5, 70) ON CONFLICT (id) DO NOTHING;
INSERT INTO num_pk VALUES (1, 61, 61), (1.0, 62, 62) ON CONFLICT (id) DO UPDATE SET n = excluded.n;
SELECT id, v, n FROM num_pk ORDER BY id;
-- composite key (int, numeric)
CREATE TABLE num_ck (a int, b numeric, PRIMARY KEY (a, b));
INSERT INTO num_ck VALUES (1, 1.0), (1, 2.0), (2, 1.0);
INSERT INTO num_ck VALUES (1, 1.00);
INSERT INTO num_ck VALUES (3, 1.00);
INSERT INTO num_ck VALUES (2, 1.000) ON CONFLICT (a, b) DO NOTHING;
SELECT a, b FROM num_ck ORDER BY a, b;
-- CREATE INDEX: plain, DESC, hash, partial, expression
CREATE TABLE num_ix (id int, n numeric, m numeric(8,3));
INSERT INTO num_ix VALUES (1, 1.5, 1.5), (2, 1.50, 2), (3, -2, 3), (4, 0, NULL), (5, 'NaN', 4), (6, 'Infinity', 5), (7, NULL, 6), (8, 100.0, 7), (9, '-Infinity', 8);
CREATE INDEX num_ix_n ON num_ix (n);
SELECT id, n FROM num_ix WHERE n = 1.5 ORDER BY id;
SELECT id, n FROM num_ix WHERE n > 0 ORDER BY id;
SELECT id, n FROM num_ix WHERE n = 'NaN' ORDER BY id;
SELECT id, n FROM num_ix WHERE n BETWEEN -2 AND 1.5 ORDER BY id;
SELECT id, n FROM num_ix WHERE n IS NULL ORDER BY id;
CREATE INDEX num_ix_nd ON num_ix (n DESC);
SELECT id, n FROM num_ix WHERE n < 'Infinity' ORDER BY n DESC, id;
CREATE INDEX num_ix_h ON num_ix USING hash (n);
SELECT id, n FROM num_ix WHERE n = 100 ORDER BY id;
CREATE INDEX num_ix_p ON num_ix (n) WHERE n > 0;
SELECT id, n FROM num_ix WHERE n > 1 ORDER BY id;
CREATE INDEX num_ix_e ON num_ix ((n * 2));
SELECT id, n FROM num_ix WHERE n * 2 = 3 ORDER BY id;
INSERT INTO num_ix VALUES (10, 1.500, 9);
UPDATE num_ix SET n = 1.5 WHERE id = 4;
DELETE FROM num_ix WHERE n = 1.50;
SELECT id, n FROM num_ix ORDER BY id;
SELECT c.relname, i.indisunique, i.indisprimary, i.indnkeyatts FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = 'num_ix'::regclass ORDER BY 1;
-- CREATE UNIQUE INDEX over duplicates of one scale, over duplicates of different scale, and after the repair
CREATE TABLE num_dup (id int, n numeric);
INSERT INTO num_dup VALUES (1, 1.5), (2, 2.5), (3, 1.5);
CREATE UNIQUE INDEX num_dup_u ON num_dup (n);
DELETE FROM num_dup WHERE id = 3;
CREATE UNIQUE INDEX num_dup_u ON num_dup (n);
INSERT INTO num_dup VALUES (4, 1.50);
INSERT INTO num_dup VALUES (5, 3.0), (6, 3.00);
CREATE UNIQUE INDEX num_dup_p ON num_dup (n) WHERE id > 100;
DROP INDEX num_dup_u;
INSERT INTO num_dup VALUES (101, 5), (102, 5.00);
INSERT INTO num_dup VALUES (101, 5), (103, 6);
INSERT INTO num_dup VALUES (50, 5.00), (51, 5);
SELECT id, n FROM num_dup ORDER BY id;
-- PostgreSQL names the pair its sort compares first, so a mixed-scale duplicate prints a plan-dependent value; keep the scales equal here.
INSERT INTO num_ix VALUES (11, 100.0, 10);
CREATE UNIQUE INDEX num_ix_u ON num_ix (n);
-- ALTER TABLE ADD PRIMARY KEY, ADD UNIQUE, DROP CONSTRAINT
CREATE TABLE num_alt (id numeric, v numeric);
INSERT INTO num_alt VALUES (1.0, 5), (2.0, 5.0), (3.0, 5.00);
ALTER TABLE num_alt ADD UNIQUE (v);
ALTER TABLE num_alt ADD PRIMARY KEY (id);
INSERT INTO num_alt VALUES (1.00, 6);
SELECT c.relname, i.indisunique, i.indisprimary, i.indnkeyatts FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = 'num_alt'::regclass ORDER BY 1;
SELECT conname, contype FROM pg_constraint WHERE conrelid = 'num_alt'::regclass ORDER BY 1;
ALTER TABLE num_alt DROP CONSTRAINT num_alt_pkey;
INSERT INTO num_alt VALUES (1.00, 6);
ALTER TABLE num_alt ADD CONSTRAINT num_alt_id_key UNIQUE (id);
DELETE FROM num_alt WHERE v = 6;
ALTER TABLE num_alt ADD CONSTRAINT num_alt_id_key UNIQUE (id);
INSERT INTO num_alt VALUES (3.000, 7);
ALTER TABLE num_alt DROP CONSTRAINT num_alt_id_key;
SELECT id, v FROM num_alt ORDER BY id, v;
SELECT c.relname, i.indisunique, i.indisprimary, i.indnkeyatts FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = 'num_alt'::regclass ORDER BY 1;
SELECT conname, contype FROM pg_constraint WHERE conrelid = 'num_alt'::regclass ORDER BY 1;
-- ALTER COLUMN TYPE numeric on indexed int columns
CREATE TABLE num_at (id int PRIMARY KEY, k int UNIQUE);
INSERT INTO num_at VALUES (1, 10), (2, 20);
ALTER TABLE num_at ALTER COLUMN k TYPE numeric;
ALTER TABLE num_at ALTER COLUMN id TYPE numeric(10,2);
INSERT INTO num_at VALUES (3, 10.0);
INSERT INTO num_at VALUES (1.00, 30);
INSERT INTO num_at VALUES (3, 30.50);
SELECT id, k FROM num_at ORDER BY id;
SELECT id, k FROM num_at WHERE id = 3 ORDER BY id;
SELECT c.relname, i.indisunique, i.indisprimary, i.indnkeyatts FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = 'num_at'::regclass ORDER BY 1;
DROP TABLE num_at;
DROP TABLE num_alt;
DROP TABLE num_dup;
DROP TABLE num_ix;
DROP TABLE num_ck;
DROP TABLE num_pk;
