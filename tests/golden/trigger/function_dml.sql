-- INSERT, UPDATE and DELETE on a table with triggers, in a function that a statement calls once for each row
CREATE TABLE fd_t (k integer PRIMARY KEY, v integer);
CREATE TABLE fd_lg (id serial, line text);
INSERT INTO fd_t VALUES (1, 10), (2, 20);

CREATE FUNCTION fd_row() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO fd_lg (line) VALUES (TG_WHEN || ' ' || TG_OP || ' row ' || coalesce(NEW.k, OLD.k));
	IF TG_OP = 'DELETE' THEN
		RETURN OLD;
	END IF;
	RETURN NEW;
END;
$$;
CREATE FUNCTION fd_stmt() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	INSERT INTO fd_lg (line) VALUES (TG_WHEN || ' ' || TG_OP || ' statement');
	RETURN NULL;
END;
$$;
CREATE TRIGGER fd_bur BEFORE UPDATE ON fd_t FOR EACH ROW EXECUTE FUNCTION fd_row();
CREATE TRIGGER fd_bir BEFORE INSERT ON fd_t FOR EACH ROW EXECUTE FUNCTION fd_row();
CREATE TRIGGER fd_bdr BEFORE DELETE ON fd_t FOR EACH ROW EXECUTE FUNCTION fd_row();
CREATE TRIGGER fd_aur AFTER UPDATE ON fd_t FOR EACH ROW EXECUTE FUNCTION fd_row();
CREATE TRIGGER fd_air AFTER INSERT ON fd_t FOR EACH ROW EXECUTE FUNCTION fd_row();
CREATE TRIGGER fd_adr AFTER DELETE ON fd_t FOR EACH ROW EXECUTE FUNCTION fd_row();
CREATE TRIGGER fd_aus AFTER UPDATE ON fd_t FOR EACH STATEMENT EXECUTE FUNCTION fd_stmt();

CREATE FUNCTION fd_upd(integer) RETURNS integer LANGUAGE sql AS $$ UPDATE fd_t SET v = v + 1 WHERE k = $1 RETURNING v $$;
CREATE FUNCTION fd_ins(integer) RETURNS integer LANGUAGE sql AS $$ INSERT INTO fd_t VALUES ($1, $1 * 10) RETURNING v $$;
CREATE FUNCTION fd_del(integer) RETURNS integer LANGUAGE sql AS $$ DELETE FROM fd_t WHERE k = $1 RETURNING v $$;
CREATE FUNCTION fd_plupd(integer) RETURNS integer LANGUAGE plpgsql AS $$
DECLARE
	r integer;
BEGIN
	UPDATE fd_t SET v = v + 1 WHERE k = $1 RETURNING v INTO r;
	RETURN r;
END;
$$;

SELECT fd_upd(1) FROM generate_series(1, 2);
SELECT fd_upd(k) FROM generate_series(1, 2) AS k;
SELECT fd_ins(k) FROM generate_series(3, 4) AS k;
SELECT fd_del(k) FROM generate_series(3, 4) AS k;
SELECT fd_plupd(1) FROM generate_series(1, 2);
SELECT * FROM fd_t ORDER BY k;
SELECT line FROM fd_lg ORDER BY id;
-- the table is usable afterwards
UPDATE fd_t SET v = v + 100;
SELECT * FROM fd_t ORDER BY k;
