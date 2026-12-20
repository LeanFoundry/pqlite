CREATE TABLE dyn_t (id int, a text, b text);
INSERT INTO dyn_t VALUES (1,'x','y');
CREATE FUNCTION dyn_basic(tbl text) RETURNS text LANGUAGE plpgsql AS $$
DECLARE n bigint; x text; y text; f1 boolean;
BEGIN
  PERFORM 1 WHERE false;
  EXECUTE 'SELECT count(*) FROM ' || quote_ident(tbl) INTO n;
  f1 := FOUND;
  EXECUTE format('SELECT %I, %I FROM %I WHERE id = $1', 'a', 'b', tbl) INTO x, y USING 1;
  EXECUTE 'INSERT INTO dyn_t VALUES ($1, $2, $3)' USING 2, 'p', 'q';
  EXECUTE 'UPDATE dyn_t SET a = $1 WHERE id = $2' USING 'pp', 2;
  RETURN n || ':' || x || y || ':' || f1;
END $$;
SELECT dyn_basic('dyn_t');
SELECT * FROM dyn_t ORDER BY id;
CREATE FUNCTION dyn_err(mode int) RETURNS text LANGUAGE plpgsql AS $$
DECLARE x text;
BEGIN
  IF mode = 1 THEN EXECUTE 'SELECT a FROM dyn_t WHERE id = 99' INTO STRICT x; END IF;
  IF mode = 2 THEN EXECUTE NULL; END IF;
  IF mode = 3 THEN EXECUTE 'SELECT a FROM dyn_t' INTO STRICT x; END IF;
  IF mode = 4 THEN EXECUTE 'SELEC 1'; END IF;
  RETURN 'ok';
END $$;
SELECT dyn_err(1);
SELECT dyn_err(2);
SELECT dyn_err(3);
SELECT dyn_err(4);
DO $$ BEGIN EXECUTE 'CREATE TABLE ' || quote_ident('dyn_new') || ' (id int)'; END $$;
SELECT to_regclass('dyn_new') IS NOT NULL;
DROP TABLE dyn_new; DROP FUNCTION dyn_basic(text); DROP FUNCTION dyn_err(int); DROP TABLE dyn_t;
