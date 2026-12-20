-- values that become values of a domain: INSERT, UPDATE, defaults, casts, functions and PL/pgSQL
CREATE DOMAIN ddl_dme_pos AS integer CHECK (VALUE > 0);
CREATE DOMAIN ddl_dme_even AS ddl_dme_pos CONSTRAINT ddl_dme_even_chk CHECK (VALUE % 2 = 0);
CREATE DOMAIN ddl_dme_nn AS text NOT NULL DEFAULT 'none';
CREATE DOMAIN ddl_dme_nn2 AS integer NOT NULL;
CREATE DOMAIN ddl_dme_len AS varchar(5) CHECK (length(VALUE) >= 2);
CREATE DOMAIN ddl_dme_num AS numeric(8,2);
CREATE DOMAIN ddl_dme_twochecks AS integer CONSTRAINT b_second CHECK (VALUE < 10) CONSTRAINT a_first CHECK (VALUE > 20);
CREATE TABLE ddl_dme_t (id integer, p ddl_dme_pos, e ddl_dme_even, n ddl_dme_nn, l ddl_dme_len, m ddl_dme_num);
INSERT INTO ddl_dme_t VALUES (1, 5, 4, 'x', 'ab', 1.25);
INSERT INTO ddl_dme_t (id) VALUES (2);
SELECT * FROM ddl_dme_t ORDER BY id;
INSERT INTO ddl_dme_t (id, p) VALUES (3, 0);
INSERT INTO ddl_dme_t (id, e) VALUES (3, 3);
INSERT INTO ddl_dme_t (id, e) VALUES (3, -2);
INSERT INTO ddl_dme_t (id, n) VALUES (3, NULL);
INSERT INTO ddl_dme_t (id, l) VALUES (3, 'a');
INSERT INTO ddl_dme_t (id, l) VALUES (3, 'abcdef');
INSERT INTO ddl_dme_t (id, p) VALUES (3, NULL);
UPDATE ddl_dme_t SET p = -1 WHERE id = 1;
UPDATE ddl_dme_t SET n = NULL WHERE id = 1;
UPDATE ddl_dme_t SET e = 8 WHERE id = 1;
SELECT id, p, e FROM ddl_dme_t ORDER BY id;
-- casts, parameters and expressions
SELECT 5::ddl_dme_pos;
SELECT 0::ddl_dme_pos;
SELECT NULL::ddl_dme_pos;
SELECT NULL::ddl_dme_nn;
SELECT 3::ddl_dme_even;
SELECT '4'::ddl_dme_even;
SELECT 25::ddl_dme_twochecks;
SELECT 5::ddl_dme_twochecks;
SELECT CAST(1.256 AS ddl_dme_num);
SELECT pg_typeof(1::ddl_dme_pos), pg_typeof(1.5::ddl_dme_num);
SELECT 3::ddl_dme_pos + 4;
SELECT (3::ddl_dme_pos) = 3, (3::ddl_dme_pos) < 4;
PREPARE ddl_dme_ins(integer) AS INSERT INTO ddl_dme_t (id, p) VALUES (10, $1);
EXECUTE ddl_dme_ins(7);
EXECUTE ddl_dme_ins(-7);
SELECT id, p FROM ddl_dme_t WHERE id = 10;
-- functions and PL/pgSQL
CREATE FUNCTION ddl_dme_f(x ddl_dme_pos) RETURNS ddl_dme_pos LANGUAGE sql AS 'SELECT x * 2';
SELECT ddl_dme_f(4);
SELECT ddl_dme_f(0);
CREATE FUNCTION ddl_dme_g(x integer) RETURNS ddl_dme_pos LANGUAGE sql AS 'SELECT x - 10';
SELECT ddl_dme_g(11);
SELECT ddl_dme_g(3);
CREATE FUNCTION ddl_dme_h(x integer) RETURNS integer LANGUAGE plpgsql AS $$
DECLARE v ddl_dme_pos := 1;
BEGIN
  v := x;
  RETURN v;
END $$;
SELECT ddl_dme_h(3);
SELECT ddl_dme_h(-3);
SELECT ddl_dme_h(NULL);
CREATE FUNCTION ddl_dme_k() RETURNS integer LANGUAGE plpgsql AS $$
DECLARE v ddl_dme_nn2;
BEGIN
  RETURN 1;
END $$;
SELECT ddl_dme_k();
-- ordering and indexes follow the base type
CREATE TABLE ddl_dme_o (a ddl_dme_num, b ddl_dme_len);
INSERT INTO ddl_dme_o VALUES (10, 'bb'), (9.5, 'ab'), (9.50, 'cc'), (2, 'dd');
SELECT a, count(*) FROM ddl_dme_o GROUP BY a ORDER BY a;
SELECT a, b FROM ddl_dme_o ORDER BY a, b;
CREATE UNIQUE INDEX ddl_dme_o_b ON ddl_dme_o (b);
INSERT INTO ddl_dme_o VALUES (1, 'bb');
-- the default of a column that has none is the default of its domain
CREATE TABLE ddl_dme_d (a ddl_dme_nn, b ddl_dme_pos DEFAULT 3);
INSERT INTO ddl_dme_d DEFAULT VALUES;
SELECT * FROM ddl_dme_d;
ALTER TABLE ddl_dme_d ADD COLUMN c ddl_dme_nn;
SELECT * FROM ddl_dme_d;
ALTER TABLE ddl_dme_d ADD COLUMN d ddl_dme_nn2;
DELETE FROM ddl_dme_d;
ALTER TABLE ddl_dme_d ADD COLUMN d ddl_dme_nn2;
-- COPY
COPY ddl_dme_t (id, p) FROM STDIN;
20	3
\.
SELECT id, p FROM ddl_dme_t WHERE id >= 20 ORDER BY id;
-- a client sees a domain column as its base type
SELECT a, b FROM ddl_dme_o LIMIT 0;
