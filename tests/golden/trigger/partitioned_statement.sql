-- statement triggers of a partitioned table: they fire for the statements on the table, and the partitions do not get them
CREATE TABLE sp_t (a int, b int) PARTITION BY LIST (a);
CREATE TABLE sp_t1 PARTITION OF sp_t FOR VALUES IN (1, 2);
CREATE TABLE sp_t2 PARTITION OF sp_t DEFAULT;
CREATE FUNCTION sp_log() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	RAISE NOTICE '% % % %', TG_TABLE_NAME, TG_WHEN, TG_OP, TG_LEVEL;
	RETURN NULL;
END;
$$;
CREATE TRIGGER sp_b BEFORE INSERT OR UPDATE OR DELETE ON sp_t FOR EACH STATEMENT EXECUTE FUNCTION sp_log();
CREATE TRIGGER sp_a AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON sp_t FOR EACH STATEMENT EXECUTE FUNCTION sp_log();
SELECT tgrelid::regclass, tgname, tgtype FROM pg_trigger WHERE tgrelid = 'sp_t'::regclass AND NOT tgisinternal ORDER BY tgname;
INSERT INTO sp_t VALUES (1, 1), (2, 2), (5, 5);
UPDATE sp_t SET b = 2;
UPDATE sp_t SET a = 6 WHERE a = 1;
DELETE FROM sp_t WHERE a = 5;
-- a statement on a partition fires the triggers of the partition only
UPDATE sp_t1 SET b = 3;
DELETE FROM sp_t1;
TRUNCATE sp_t;
