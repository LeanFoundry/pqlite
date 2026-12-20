-- Trigger DDL, pg_trigger, pg_get_triggerdef, ALTER/DROP TRIGGER (WP6 Part 7)
CREATE TABLE trig_t (id int, a int, b text);
CREATE FUNCTION trig_fn() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN NEW; END;$$;
CREATE FUNCTION trig_fn2() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN NEW; END;$$;
CREATE FUNCTION not_trig_fn() RETURNS int LANGUAGE sql AS 'select 1';

-- Accepted forms: BEFORE/AFTER, INSERT/UPDATE [OF cols]/DELETE with OR, FOR EACH ROW/STATEMENT, args
CREATE TRIGGER t_bi BEFORE INSERT ON trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn();
CREATE TRIGGER t_au AFTER UPDATE OF a, b ON trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn('x', 'y');
CREATE TRIGGER t_bdiu BEFORE DELETE OR INSERT OR UPDATE ON trig_t FOR EACH STATEMENT EXECUTE PROCEDURE trig_fn();
CREATE TRIGGER t_default AFTER DELETE ON trig_t EXECUTE FUNCTION trig_fn('only_one');

-- Catalog inspection
SELECT tgname, tgtype, tgenabled, tgnargs, tgattr FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname;
SELECT relhastriggers FROM pg_class WHERE oid = 'trig_t'::regclass;
SELECT tgname, pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname;

-- CREATE OR REPLACE TRIGGER
CREATE OR REPLACE TRIGGER t_bi AFTER INSERT ON trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn2('replaced');
SELECT tgname, tgtype, pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass AND tgname = 't_bi';

-- Errors
CREATE TRIGGER t_bi BEFORE INSERT ON trig_t FOR EACH ROW EXECUTE FUNCTION trig_fn();
CREATE TRIGGER t_bad_ret BEFORE INSERT ON trig_t FOR EACH ROW EXECUTE FUNCTION not_trig_fn();
CREATE TRIGGER t_missing_fn BEFORE INSERT ON trig_t FOR EACH ROW EXECUTE FUNCTION no_such_trig_fn();
SELECT trig_fn();

-- DISABLE / ENABLE TRIGGER
ALTER TABLE trig_t DISABLE TRIGGER t_bi;
SELECT tgname, tgenabled FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname;
ALTER TABLE trig_t ENABLE ALWAYS TRIGGER t_bi;
ALTER TABLE trig_t ENABLE REPLICA TRIGGER t_au;
SELECT tgname, tgenabled FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname;
ALTER TABLE trig_t DISABLE TRIGGER USER;
SELECT tgname, tgenabled FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname;
ALTER TABLE trig_t ENABLE TRIGGER ALL;
SELECT tgname, tgenabled FROM pg_trigger WHERE tgrelid = 'trig_t'::regclass ORDER BY tgname;

-- ALTER TABLE RENAME keeps the trigger
ALTER TABLE trig_t RENAME TO trig_t2;
SELECT tgname, pg_get_triggerdef(oid) FROM pg_trigger WHERE tgrelid = 'trig_t2'::regclass ORDER BY tgname;

-- DROP TRIGGER, IF EXISTS, missing (42704)
DROP TRIGGER t_default ON trig_t2;
DROP TRIGGER t_default ON trig_t2;
DROP TRIGGER IF EXISTS t_default ON trig_t2;

-- DROP FUNCTION with dependent trigger (2BP01) and CASCADE
DROP FUNCTION trig_fn();
DROP FUNCTION trig_fn() CASCADE;
SELECT tgname FROM pg_trigger WHERE tgrelid = 'trig_t2'::regclass ORDER BY tgname;
SELECT relhastriggers FROM pg_class WHERE oid = 'trig_t2'::regclass;

-- DROP TABLE removes remaining triggers
DROP TABLE trig_t2;
SELECT count(*) FROM pg_trigger WHERE tgname = 't_bi';

DROP FUNCTION trig_fn2();
DROP FUNCTION not_trig_fn();
