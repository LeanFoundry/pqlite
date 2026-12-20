-- indexes, primary keys and foreign keys of partitioned tables: the roots only, a partition has clones in PostgreSQL
CREATE TABLE pai_s (cache_name varchar NOT NULL, id uuid NOT NULL, created_at timestamptz NOT NULL DEFAULT now(), payload jsonb, PRIMARY KEY (cache_name, id)) PARTITION BY LIST (cache_name);
CREATE TABLE pai_k (cache_name varchar NOT NULL, id uuid NOT NULL, key text NOT NULL, PRIMARY KEY (cache_name, key), FOREIGN KEY (cache_name, id) REFERENCES pai_s (cache_name, id) ON DELETE CASCADE) PARTITION BY LIST (cache_name);
CREATE INDEX IF NOT EXISTS pai_k_id_idx ON pai_k (cache_name, id);
CREATE INDEX IF NOT EXISTS pai_k_id_idx ON pai_k (cache_name, id);
CREATE TABLE pai_s_a PARTITION OF pai_s FOR VALUES IN ('a');
CREATE TABLE pai_k_a PARTITION OF pai_k FOR VALUES IN ('a');
SELECT c.relname, c.relkind, c.relhasindex, c.relispartition, c.relam FROM pg_class c WHERE c.relname IN ('pai_s', 'pai_k', 'pai_s_pkey', 'pai_k_pkey', 'pai_k_id_idx') ORDER BY 1;
SELECT indrelid::regclass, indexrelid::regclass, indnatts, indnkeyatts, indisunique, indisprimary, indisvalid, indisready, indislive, indkey, indclass, indcollation, indoption FROM pg_index WHERE indrelid IN ('pai_s'::regclass, 'pai_k'::regclass) ORDER BY 2;
SELECT conrelid::regclass, conname, contype, conindid::regclass, confrelid::regclass, confupdtype, confdeltype, conkey, confkey, connoinherit, conislocal, coninhcount FROM pg_constraint WHERE conrelid IN ('pai_s'::regclass, 'pai_k'::regclass) AND conislocal ORDER BY 1, 2;
SELECT indexrelid::regclass, pg_get_indexdef(indexrelid) FROM pg_index WHERE indrelid IN ('pai_s'::regclass, 'pai_k'::regclass) ORDER BY 1;
-- the partition key must be in a unique index
CREATE TABLE pai_e1 (a int, b int, PRIMARY KEY (b)) PARTITION BY LIST (a);
CREATE TABLE pai_e2 (a int, b int, UNIQUE (b)) PARTITION BY LIST (a);
CREATE TABLE pai_e3 (a int, b int) PARTITION BY LIST (a);
CREATE UNIQUE INDEX ON pai_e3 (b);
CREATE UNIQUE INDEX ON pai_e3 ((a + b));
CREATE UNIQUE INDEX ON pai_e3 (a, b);
CREATE INDEX ON pai_e3 (b);
CREATE INDEX ON pai_e3 (b) WHERE b > 1;
CREATE INDEX ON pai_e3 ((b + 1));
CREATE INDEX CONCURRENTLY ON pai_e3 (b);
SELECT c.relname, c.relkind, c.relispartition FROM pg_class c WHERE c.relname LIKE 'pai\_e3\_%' AND c.relkind = 'I' ORDER BY 1;
-- other statements on a partitioned index
ALTER INDEX pai_k_id_idx RENAME TO pai_k_id_idx2;
COMMENT ON INDEX pai_k_id_idx2 IS 'c';
SELECT obj_description('pai_k_id_idx2'::regclass, 'pg_class');
ALTER INDEX pai_k_id_idx2 OWNER TO CURRENT_USER;
ALTER INDEX pai_k_id_idx2 SET (fillfactor = 70);
DROP INDEX pai_k_id_idx2;
DROP INDEX pai_k_pkey;
SELECT indexrelid::regclass FROM pg_index WHERE indrelid = 'pai_k'::regclass ORDER BY 1;
CREATE TABLE pai_f (a varchar, b uuid, FOREIGN KEY (a, b) REFERENCES pai_s (cache_name, id));
SELECT conrelid::regclass, conname, contype, confrelid::regclass, connoinherit FROM pg_constraint WHERE conrelid = 'pai_f'::regclass AND contype = 'f' AND conislocal;
