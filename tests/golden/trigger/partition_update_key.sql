-- a BEFORE UPDATE row trigger that gives the row of a partition the key of another partition: an UPDATE of the partition
-- fails the partition constraint after the trigger (ExecPartitionCheck), an UPDATE of the partitioned table moves the row
CREATE TABLE puk_t (a integer, b integer) PARTITION BY LIST (a);
CREATE TABLE puk_t1 PARTITION OF puk_t FOR VALUES IN (1, 2);
CREATE TABLE puk_t2 PARTITION OF puk_t FOR VALUES IN (3, 4);
INSERT INTO puk_t VALUES (1, 10), (2, 20), (3, 30);
CREATE FUNCTION puk_key() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.a := 3; RETURN NEW; END $$;
CREATE TRIGGER puk_t1_b BEFORE UPDATE ON puk_t1 FOR EACH ROW WHEN (OLD.a = 1) EXECUTE FUNCTION puk_key();
UPDATE puk_t1 SET b = 5 WHERE a = 1;
UPDATE puk_t1 SET b = 5 WHERE a = 1 RETURNING *;
UPDATE puk_t1 SET b = 6 WHERE a = 2;
SELECT tableoid::regclass, * FROM puk_t ORDER BY a;
UPDATE puk_t SET b = 7 WHERE a = 1;
SELECT tableoid::regclass, * FROM puk_t ORDER BY a, b;
