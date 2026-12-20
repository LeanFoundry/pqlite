CREATE SCHEMA zdo;
DO $$ BEGIN IF to_regclass('zdo.t1') IS NOT NULL THEN RAISE duplicate_table; END IF; END $$;
CREATE TABLE zdo.t1 (id int, name text);
DO $$ BEGIN IF to_regclass('zdo.t1') IS NOT NULL THEN RAISE duplicate_table; END IF; END $$;
DO $$ BEGIN IF to_regclass('zdo.t1_name_idx') IS NULL THEN CREATE INDEX IF NOT EXISTS t1_name_idx ON zdo.t1 (name); END IF; END $$;
DO $$ BEGIN IF to_regclass('zdo.t1_name_idx') IS NULL THEN CREATE INDEX IF NOT EXISTS t1_name_idx ON zdo.t1 (name); END IF; END $$;
SELECT to_regclass('zdo.t1_name_idx') IS NOT NULL AS idx;
BEGIN;
SAVEPOINT exec_stmt;
DO $$ BEGIN IF to_regclass('zdo.t1') IS NOT NULL THEN RAISE duplicate_table; END IF; END $$;
ROLLBACK TO SAVEPOINT exec_stmt;
CREATE TABLE zdo.t2 (id int);
COMMIT;
SELECT to_regclass('zdo.t2') IS NOT NULL AS t2;
DO $do$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_class WHERE oid = to_regclass('zdo.t1') AND relpersistence = 'p') THEN
        ALTER TABLE IF EXISTS zdo.t1 ADD COLUMN IF NOT EXISTS extra int;
    END IF;
    IF to_regclass('zdo.nope') IS NOT NULL THEN
        CREATE TABLE IF NOT EXISTS zdo.never (id int);
    END IF;
END
$do$;
SELECT attname FROM pg_attribute WHERE attrelid = 'zdo.t1'::regclass AND attnum > 0 ORDER BY attnum;
CREATE TABLE zdo.mig (line text, version bigint);
INSERT INTO zdo.mig VALUES ('main', 1), ('main', 2);
DO $body$
BEGIN
  IF (SELECT to_regclass('zdo.mig') IS NOT NULL) THEN
    ALTER TABLE zdo.mig RENAME TO mig_old;
    CREATE TABLE zdo.mig (line text NOT NULL, version bigint NOT NULL, created_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY (line, version));
    INSERT INTO zdo.mig (line, version) SELECT line, version FROM zdo.mig_old;
    DROP TABLE zdo.mig_old;
  END IF;
END;
$body$ LANGUAGE 'plpgsql';
SELECT line, version FROM zdo.mig ORDER BY version;
SELECT to_regclass('zdo.mig_old');
DO $$ BEGIN CREATE TABLE zdo.t3 (id int); CREATE TABLE zdo.t1 (id int); EXCEPTION WHEN duplicate_table THEN RAISE NOTICE 'caught %', SQLSTATE; END $$;
SELECT to_regclass('zdo.t3');
DROP TABLE zdo.mig; DROP TABLE zdo.t2; DROP TABLE zdo.t1; DROP SCHEMA zdo;
