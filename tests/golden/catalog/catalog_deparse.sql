-- deparse functions used by ORM schema introspection
CREATE TABLE dp_p (id int PRIMARY KEY, code text UNIQUE, a int, b int, CONSTRAINT dp_p_ab UNIQUE (a, b));
CREATE TABLE dp_c (
  id bigserial PRIMARY KEY,
  pid int NOT NULL REFERENCES dp_p ON DELETE CASCADE,
  pa int, pb int,
  qty numeric(10,2) DEFAULT 0 CHECK (qty >= 0),
  name varchar(40) DEFAULT 'x'::text,
  created timestamptz DEFAULT now(),
  flag boolean DEFAULT true NOT NULL,
  kind text CHECK (kind IN ('a', 'b')),
  lo int, hi int,
  CONSTRAINT dp_c_range CHECK (lo < hi AND lo > -1),
  CONSTRAINT dp_c_ab FOREIGN KEY (pa, pb) REFERENCES dp_p (a, b) ON UPDATE SET NULL DEFERRABLE INITIALLY DEFERRED,
  CONSTRAINT dp_c_code FOREIGN KEY (name) REFERENCES dp_p (code) ON DELETE SET NULL
);
ALTER TABLE dp_c ADD CONSTRAINT dp_c_nv CHECK (hi < 1000) NOT VALID;
CREATE INDEX dp_c_name ON dp_c (name);
CREATE UNIQUE INDEX dp_c_lower ON dp_c (lower(name), pid DESC NULLS LAST);
CREATE INDEX dp_c_part ON dp_c (created) WHERE flag;
CREATE INDEX dp_c_incl ON dp_c (pid) INCLUDE (qty);
CREATE INDEX dp_c_pat ON dp_c (kind text_pattern_ops);
CREATE INDEX dp_c_coll ON dp_c (name COLLATE "C" ASC NULLS FIRST);
SELECT conname, contype, pg_get_constraintdef(oid), pg_get_constraintdef(oid, true) FROM pg_constraint WHERE conrelid = 'dp_c'::regclass ORDER BY conname;
SELECT conname, pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid = 'dp_p'::regclass ORDER BY conname;
SELECT c.relname, pg_get_indexdef(i.indexrelid) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = 'dp_c'::regclass ORDER BY 1;
SELECT pg_get_indexdef('dp_c_lower'::regclass, 0, true), pg_get_indexdef('dp_c_lower'::regclass, 1, true), pg_get_indexdef('dp_c_lower'::regclass, 2, false), pg_get_indexdef('dp_c_lower'::regclass, 3, true);
SELECT a.attname, pg_get_expr(d.adbin, d.adrelid), pg_get_expr(d.adbin, d.adrelid, true) FROM pg_attrdef d JOIN pg_attribute a ON a.attrelid = d.adrelid AND a.attnum = d.adnum WHERE d.adrelid = 'dp_c'::regclass ORDER BY a.attnum;
SELECT c.relname, pg_get_expr(i.indpred, i.indrelid), pg_get_expr(i.indexprs, i.indrelid) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = 'dp_c'::regclass AND (i.indpred IS NOT NULL OR i.indexprs IS NOT NULL) ORDER BY 1;
SELECT conname, pg_get_expr(conbin, conrelid) FROM pg_constraint WHERE conrelid = 'dp_c'::regclass AND contype = 'c' ORDER BY 1;
SELECT schemaname, tablename, indexname, tablespace, indexdef FROM pg_indexes WHERE tablename IN ('dp_p', 'dp_c') ORDER BY indexname;
SELECT pg_get_constraintdef(0), pg_get_indexdef(0), pg_get_expr(NULL, 0);
SELECT pg_get_expr(adbin, 'dp_p'::regclass) FROM pg_attrdef WHERE adrelid = 'dp_c'::regclass AND adnum = 1;
CREATE SCHEMA "Dp";
CREATE TABLE "Dp"."T" ("Id" int PRIMARY KEY, "Ref" int REFERENCES "Dp"."T" ("Id"), "select" int CHECK ("select" <> 0));
CREATE INDEX "T Idx" ON "Dp"."T" ("Ref", "select");
SELECT conname, pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid = '"Dp"."T"'::regclass ORDER BY conname;
SELECT pg_get_indexdef('"Dp"."T Idx"'::regclass);
SET search_path = "Dp", public;
SELECT pg_get_indexdef('"T Idx"'::regclass);
SELECT conname, pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'T_Ref_fkey';
RESET search_path;
DROP SCHEMA "Dp" CASCADE;
-- advisory locks
SELECT pg_advisory_lock(42);
SELECT pg_try_advisory_lock(42), pg_try_advisory_lock(1, 2);
SELECT pg_advisory_unlock(42), pg_advisory_unlock(42), pg_advisory_unlock(42);
SELECT pg_advisory_unlock(7);
SELECT pg_advisory_unlock(1, 2);
SELECT pg_advisory_lock_shared(5), pg_try_advisory_lock_shared(5);
SELECT pg_advisory_unlock_shared(5), pg_advisory_unlock_shared(5), pg_advisory_unlock_shared(5);
SELECT pg_advisory_lock(9);
SELECT pg_advisory_unlock_all();
SELECT pg_advisory_unlock(9);
BEGIN;
SELECT pg_advisory_xact_lock(11), pg_try_advisory_xact_lock(12), pg_advisory_xact_lock_shared(13), pg_try_advisory_xact_lock_shared(14);
SELECT pg_advisory_unlock(11);
COMMIT;
SELECT pg_try_advisory_lock(11), pg_advisory_unlock(11);
DROP TABLE dp_c, dp_p;
