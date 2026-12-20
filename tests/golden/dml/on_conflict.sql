-- INSERT ... ON CONFLICT
CREATE TABLE dml_oc_t (a integer PRIMARY KEY, b text, c integer DEFAULT 0, d integer, UNIQUE (d));
INSERT INTO dml_oc_t VALUES (1, 'one', 1, 10), (2, 'two', 2, 20);
INSERT INTO dml_oc_t VALUES (1, 'uno') ON CONFLICT DO NOTHING;
INSERT INTO dml_oc_t VALUES (3, 'three') ON CONFLICT DO NOTHING;
INSERT INTO dml_oc_t VALUES (4, 'four', 0, 10) ON CONFLICT (a) DO NOTHING;
INSERT INTO dml_oc_t VALUES (4, 'four', 0, 10) ON CONFLICT (d) DO NOTHING;
SELECT a, b, c, d FROM dml_oc_t ORDER BY a;
-- DO UPDATE with EXCLUDED and the existing row
INSERT INTO dml_oc_t VALUES (1, 'uno', 5) ON CONFLICT (a) DO UPDATE SET b = EXCLUDED.b, c = dml_oc_t.c + EXCLUDED.c;
INSERT INTO dml_oc_t AS t VALUES (2, 'dos', 7), (5, 'five', 7) ON CONFLICT (a) DO UPDATE SET c = t.c * 10;
INSERT INTO dml_oc_t VALUES (3, 'tres') ON CONFLICT (a) DO UPDATE SET b = EXCLUDED.b WHERE dml_oc_t.c > 100;
INSERT INTO dml_oc_t VALUES (9, 'nine', 9, 20) ON CONFLICT ON CONSTRAINT dml_oc_t_d_key DO UPDATE SET b = 'via d';
SELECT a, b, c, d FROM dml_oc_t ORDER BY a;
-- RETURNING reports inserted and updated rows, not skipped ones
INSERT INTO dml_oc_t VALUES (1, 'x'), (6, 'six') ON CONFLICT (a) DO UPDATE SET b = EXCLUDED.b || '!' RETURNING a, b;
INSERT INTO dml_oc_t VALUES (1, 'y'), (7, 'seven') ON CONFLICT DO NOTHING RETURNING a, b;
-- a row proposed twice in one command
INSERT INTO dml_oc_t VALUES (8, 'a'), (8, 'b') ON CONFLICT (a) DO UPDATE SET b = EXCLUDED.b;
INSERT INTO dml_oc_t VALUES (8, 'a'), (8, 'b') ON CONFLICT (a) DO NOTHING;
SELECT a, b FROM dml_oc_t WHERE a = 8;
-- errors
INSERT INTO dml_oc_t VALUES (1) ON CONFLICT (b) DO NOTHING;
INSERT INTO dml_oc_t VALUES (1) ON CONFLICT DO UPDATE SET b = 'x';
INSERT INTO dml_oc_t VALUES (1) ON CONFLICT ON CONSTRAINT nosuch DO NOTHING;
INSERT INTO dml_oc_t VALUES (1) ON CONFLICT (a) DO UPDATE SET a = 1, a = 2;
INSERT INTO dml_oc_t VALUES (1) ON CONFLICT (a) DO UPDATE SET nosuch = 1;
-- a composite key, in either order of the target
CREATE TABLE dml_oc_k (a integer, b integer, v text, PRIMARY KEY (a, b));
INSERT INTO dml_oc_k VALUES (1, 1, 'x'), (1, 2, 'y');
INSERT INTO dml_oc_k VALUES (1, 2, 'z'), (2, 1, 'w') ON CONFLICT (a, b) DO UPDATE SET v = EXCLUDED.v;
INSERT INTO dml_oc_k VALUES (1, 1, 'q') ON CONFLICT (b, a) DO NOTHING;
SELECT a, b, v FROM dml_oc_k ORDER BY a, b;
-- a partial index is the target only with its predicate
CREATE TABLE dml_oc_p (a integer, b text);
CREATE UNIQUE INDEX dml_oc_p_a ON dml_oc_p (a) WHERE b IS NOT NULL;
INSERT INTO dml_oc_p VALUES (1, 'x');
INSERT INTO dml_oc_p VALUES (1, 'y') ON CONFLICT (a) WHERE b IS NOT NULL DO UPDATE SET b = EXCLUDED.b;
INSERT INTO dml_oc_p VALUES (1, NULL) ON CONFLICT (a) WHERE b IS NOT NULL DO NOTHING;
INSERT INTO dml_oc_p VALUES (1, 'z') ON CONFLICT (a) DO NOTHING;
SELECT a, b FROM dml_oc_p ORDER BY b NULLS LAST;
-- NULLS NOT DISTINCT: a NULL key conflicts
CREATE TABLE dml_oc_n (a integer, b integer, UNIQUE NULLS NOT DISTINCT (a));
INSERT INTO dml_oc_n VALUES (NULL, 1);
INSERT INTO dml_oc_n VALUES (NULL, 2) ON CONFLICT (a) DO UPDATE SET b = EXCLUDED.b;
INSERT INTO dml_oc_n VALUES (NULL, 3) ON CONFLICT DO NOTHING;
SELECT a, b FROM dml_oc_n ORDER BY a;
-- INSERT ... SELECT, and DO UPDATE WHERE true and false
CREATE TABLE dml_oc_s (a integer PRIMARY KEY, b text);
INSERT INTO dml_oc_s VALUES (1, 'one'), (2, 'two');
INSERT INTO dml_oc_s SELECT a + 1, b || '+' FROM dml_oc_s ON CONFLICT (a) DO UPDATE SET b = EXCLUDED.b;
INSERT INTO dml_oc_s VALUES (1, 'w') ON CONFLICT (a) DO UPDATE SET b = EXCLUDED.b WHERE true;
INSERT INTO dml_oc_s VALUES (1, 'v') ON CONFLICT (a) DO UPDATE SET b = EXCLUDED.b WHERE false;
SELECT a, b FROM dml_oc_s ORDER BY a;
-- a NOT NULL violation, of the proposed row and of the row that DO UPDATE makes
CREATE TABLE dml_oc_nn (a integer PRIMARY KEY, n integer NOT NULL);
INSERT INTO dml_oc_nn VALUES (1, 1);
INSERT INTO dml_oc_nn VALUES (1, NULL) ON CONFLICT (a) DO NOTHING;
INSERT INTO dml_oc_nn VALUES (1, 2) ON CONFLICT (a) DO UPDATE SET n = NULL;
SELECT a, n FROM dml_oc_nn ORDER BY a;
-- DO UPDATE re-checks a NOT VALID CHECK, and a CHECK of the row it makes
CREATE TABLE dml_oc_p5 (a integer PRIMARY KEY, b integer, c integer);
INSERT INTO dml_oc_p5 VALUES (1, -1, 0);
ALTER TABLE dml_oc_p5 ADD CONSTRAINT dml_oc_p5_ck CHECK (b > 0) NOT VALID;
INSERT INTO dml_oc_p5 VALUES (1, 5, 0) ON CONFLICT (a) DO UPDATE SET c = 2;
CREATE TABLE dml_oc_r1 (id integer PRIMARY KEY, email text UNIQUE, bal integer CHECK (bal >= 0));
INSERT INTO dml_oc_r1 VALUES (1, 'a@x', 3);
INSERT INTO dml_oc_r1 VALUES (1, 'a@x', 5) ON CONFLICT (id) DO UPDATE SET bal = dml_oc_r1.bal - EXCLUDED.bal;
-- the row that DO UPDATE makes breaks a unique index that is not the target
CREATE TABLE dml_oc_p3 (a integer PRIMARY KEY, d integer UNIQUE);
INSERT INTO dml_oc_p3 VALUES (1, 1), (2, 2);
INSERT INTO dml_oc_p3 VALUES (1, 5) ON CONFLICT (a) DO UPDATE SET d = 2;
-- foreign keys: a referenced key that DO UPDATE changes, and rows of one statement that update and insert
CREATE TABLE dml_oc_p11 (id integer PRIMARY KEY, v integer);
CREATE TABLE dml_oc_p11c (pid integer REFERENCES dml_oc_p11);
INSERT INTO dml_oc_p11 VALUES (1, 0);
INSERT INTO dml_oc_p11c VALUES (1);
INSERT INTO dml_oc_p11 VALUES (1, 5) ON CONFLICT (id) DO UPDATE SET id = 6;
CREATE TABLE dml_oc_r3p (id integer PRIMARY KEY);
CREATE TABLE dml_oc_r3 (id integer PRIMARY KEY, pid integer REFERENCES dml_oc_r3p (id));
INSERT INTO dml_oc_r3p VALUES (1);
INSERT INTO dml_oc_r3 VALUES (1, 1), (2, 1), (3, 1);
INSERT INTO dml_oc_r3 VALUES (3, 1), (4, 98) ON CONFLICT (id) DO UPDATE SET pid = 99;
-- ON CONSTRAINT needs a constraint with an index, and names the table, not its alias, when it is missing
CREATE TABLE dml_oc_p2 (a integer PRIMARY KEY, p integer REFERENCES dml_oc_p2 (a));
INSERT INTO dml_oc_p2 VALUES (1, NULL) ON CONFLICT ON CONSTRAINT dml_oc_p2_p_fkey DO NOTHING;
CREATE TABLE dml_oc_s1 (a integer);
INSERT INTO dml_oc_s1 AS x VALUES (1) ON CONFLICT ON CONSTRAINT nosuch DO NOTHING;
-- clean up
DROP TABLE dml_oc_s1;
DROP TABLE dml_oc_p2;
DROP TABLE dml_oc_r3;
DROP TABLE dml_oc_r3p;
DROP TABLE dml_oc_p11c;
DROP TABLE dml_oc_p11;
DROP TABLE dml_oc_p3;
DROP TABLE dml_oc_r1;
DROP TABLE dml_oc_p5;
DROP TABLE dml_oc_nn;
DROP TABLE dml_oc_s;
DROP TABLE dml_oc_n;
DROP TABLE dml_oc_p;
DROP TABLE dml_oc_k;
DROP TABLE dml_oc_t;
SELECT count(*) FROM pg_class WHERE relname LIKE 'dml_oc%';
