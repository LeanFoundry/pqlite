CREATE TABLE fe_t (id int, a text);
INSERT INTO fe_t VALUES (1, 'x'), (2, 'y'), (3, 'z');
CREATE FUNCTION fe_sum(tbl text, lim int) RETURNS text LANGUAGE plpgsql AS $$
DECLARE r record; s text := ''; i int; t text;
BEGIN
  FOR r IN EXECUTE format('SELECT id, a FROM %I WHERE id <= $1 ORDER BY id', tbl) USING lim LOOP
    s := s || r.id || r.a || ',';
  END LOOP;
  s := s || FOUND;
  FOR i, t IN EXECUTE 'SELECT id, a FROM fe_t WHERE id > $1 ORDER BY id DESC' USING lim LOOP
    s := s || i || t || ';';
    EXIT WHEN i = 2;
  END LOOP;
  FOR r IN EXECUTE 'SELECT 1 WHERE false' LOOP NULL; END LOOP;
  RETURN s || FOUND || coalesce(r::text, 'null');
END $$;
SELECT fe_sum('fe_t', 2);
SELECT fe_sum('fe_t', 5);
CREATE FUNCTION fe_ret() RETURNS text LANGUAGE plpgsql AS $$
DECLARE r record; s text := '';
BEGIN
  FOR r IN EXECUTE 'UPDATE fe_t SET a = a || $1 WHERE id < 3 RETURNING id, a' USING '!' LOOP
    s := s || r.id || r.a;
  END LOOP;
  RETURN s;
END $$;
SELECT fe_ret();
SELECT * FROM fe_t ORDER BY id;
CREATE FUNCTION fe_nested() RETURNS text LANGUAGE plpgsql AS $$
DECLARE r record; q record; s text := '';
BEGIN
  <<outer>>
  FOR r IN EXECUTE 'SELECT id FROM fe_t ORDER BY id' LOOP
    FOR q IN EXECUTE 'SELECT $1 * 10 AS v UNION ALL SELECT $1 * 100' USING r.id LOOP
      CONTINUE outer WHEN q.v = 100 AND r.id = 1;
      EXIT outer WHEN r.id = 3;
      s := s || q.v || ',';
    END LOOP;
  END LOOP;
  RETURN s;
END $$;
SELECT fe_nested();
CREATE FUNCTION fe_err(mode int) RETURNS text LANGUAGE plpgsql AS $$
DECLARE r record;
BEGIN
  IF mode = 1 THEN FOR r IN EXECUTE NULL LOOP NULL; END LOOP; END IF;
  IF mode = 2 THEN FOR r IN EXECUTE 'INSERT INTO fe_t VALUES (9, ''q'')' LOOP NULL; END LOOP; END IF;
  IF mode = 3 THEN FOR r IN EXECUTE 'SELECT 1; SELECT 2' LOOP NULL; END LOOP; END IF;
  IF mode = 4 THEN FOR r IN EXECUTE 'SELEC 1' LOOP NULL; END LOOP; END IF;
  IF mode = 5 THEN FOR r IN EXECUTE 'SELECT 1/0' LOOP NULL; END LOOP; END IF;
  IF mode = 6 THEN FOR r IN EXECUTE 'CREATE TABLE fe_new (a int)' LOOP NULL; END LOOP; END IF;
  IF mode = 7 THEN FOR r IN EXECUTE 'SELECT * FROM fe_nonesuch' LOOP NULL; END LOOP; END IF;
  IF mode = 8 THEN FOR r IN EXECUTE 'SELECT $1' USING 1, 2 LOOP NULL; END LOOP; END IF;
  RETURN 'ok';
END $$;
SELECT fe_err(1);
SELECT fe_err(2);
SELECT fe_err(3);
SELECT fe_err(4);
SELECT fe_err(5);
SELECT fe_err(6);
SELECT fe_err(7);
SELECT fe_err(8);
SELECT count(*) FROM fe_t;
DO $$ DECLARE x int; BEGIN FOR x IN EXECUTE 'SELECT 1' USING LOOP NULL; END LOOP; END $$;
DROP FUNCTION fe_sum(text, int); DROP FUNCTION fe_ret(); DROP FUNCTION fe_nested(); DROP FUNCTION fe_err(int); DROP TABLE fe_t;
