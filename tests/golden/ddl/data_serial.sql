-- serial columns fill themselves from their sequences
CREATE TABLE ddl_ds_t (a serial, b bigserial, c text);
INSERT INTO ddl_ds_t (c) VALUES ('x'), ('y');
INSERT INTO ddl_ds_t (a, c) VALUES (10, 'z');
INSERT INTO ddl_ds_t (c) VALUES ('w') RETURNING a, b, c;
SELECT a, b, c FROM ddl_ds_t ORDER BY a;
SELECT currval('ddl_ds_t_a_seq'), lastval();
INSERT INTO ddl_ds_t (a, c) VALUES (NULL, 'n');
BEGIN;
INSERT INTO ddl_ds_t (c) VALUES ('r');
ROLLBACK;
INSERT INTO ddl_ds_t (c) VALUES ('v') RETURNING a, b;
UPDATE ddl_ds_t SET a = DEFAULT WHERE c = 'x' RETURNING a, c;
DROP TABLE ddl_ds_t;
SELECT count(*) FROM pg_class WHERE relname LIKE 'ddl_ds%';
