CREATE TABLE cv_t (id int, a text);
INSERT INTO cv_t VALUES (1, 'x'), (2, 'y'), (3, 'z'), (4, 'w');
-- a bound cursor with an argument, read by FETCH ... INTO until NOT FOUND
CREATE FUNCTION cv_bound(lo int) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
  c CURSOR (m int) FOR SELECT id, a FROM cv_t WHERE id >= m ORDER BY id;
  r record; s text := coalesce(c::text, 'null') || ':';
BEGIN
  OPEN c(lo);
  LOOP
    FETCH c INTO r;
    EXIT WHEN NOT FOUND;
    s := s || r.id || r.a || ',';
  END LOOP;
  s := s || FOUND;
  s := s || (c IS NOT NULL);
  CLOSE c;
  RETURN s;
END $$;
SELECT cv_bound(2);
SELECT cv_bound(9);
-- named arguments, and a loop over a bound cursor
CREATE FUNCTION cv_named() RETURNS text LANGUAGE plpgsql AS $$
DECLARE
  c CURSOR (lo int, hi int) FOR SELECT id FROM cv_t WHERE id BETWEEN lo AND hi ORDER BY id;
  r record; s text := '';
BEGIN
  FOR r IN c(hi := 3, lo => 2) LOOP s := s || r.id; END LOOP;
  FOR r IN c(1, 1) LOOP s := s || '/' || r.id; END LOOP;
  RETURN s;
END $$;
SELECT cv_named();
-- every direction, on an unbound cursor
CREATE FUNCTION cv_move() RETURNS text LANGUAGE plpgsql AS $$
DECLARE
  c refcursor; i int; s text := '';
BEGIN
  OPEN c SCROLL FOR SELECT id FROM cv_t ORDER BY id;
  FETCH LAST FROM c INTO i; s := s || i;
  FETCH PRIOR FROM c INTO i; s := s || i;
  FETCH FIRST FROM c INTO i; s := s || i;
  FETCH ABSOLUTE 3 FROM c INTO i; s := s || i;
  FETCH RELATIVE -2 FROM c INTO i; s := s || i;
  FETCH BACKWARD FROM c INTO i; s := s || coalesce(i::text, 'n') || FOUND;
  MOVE FORWARD 2 IN c; s := s || FOUND;
  FETCH NEXT FROM c INTO i; s := s || i;
  MOVE ALL FROM c; s := s || FOUND;
  FETCH c INTO i; s := s || coalesce(i::text, 'n') || FOUND;
  CLOSE c;
  RETURN s;
END $$;
SELECT cv_move();
-- the name of a cursor that has none is generated, and a refcursor goes to the client and to FETCH
CREATE FUNCTION cv_open(name refcursor, q text) RETURNS refcursor LANGUAGE plpgsql AS $$
BEGIN
  OPEN name FOR EXECUTE q USING 2;
  RETURN name;
END $$;
BEGIN;
SELECT cv_open('cv_c1', 'SELECT id, a FROM cv_t WHERE id > $1 ORDER BY id');
FETCH 2 FROM cv_c1;
SELECT cv_open(NULL, 'SELECT $1 AS n') IS NOT NULL;
FETCH ALL FROM cv_c1;
CLOSE cv_c1;
COMMIT;
-- a refcursor variable is the name of its cursor
CREATE FUNCTION cv_name() RETURNS text LANGUAGE plpgsql AS $$
DECLARE c1 refcursor := 'my_cur'; c2 refcursor; c3 CURSOR FOR SELECT 1;
BEGIN
  OPEN c1 FOR SELECT 1;
  OPEN c3;
  RETURN c1 || ',' || coalesce(c2, 'null') || ',' || (c3 IS NOT NULL);
END $$;
BEGIN;
SELECT cv_name();
FETCH my_cur;
ROLLBACK;
-- a cursor that is open cannot be opened again by its variable
CREATE FUNCTION cv_twice() RETURNS text LANGUAGE plpgsql AS $$
DECLARE c CURSOR FOR SELECT id FROM cv_t ORDER BY id; i int;
BEGIN
  OPEN c;
  FETCH c INTO i;
  BEGIN
    OPEN c;
  EXCEPTION WHEN duplicate_cursor THEN
    RETURN 'again' || i;
  END;
END $$;
SELECT cv_twice();
-- a cursor ends with the transaction
BEGIN;
SELECT cv_open('cv_c2', 'SELECT $1');
SAVEPOINT s1;
SELECT cv_open('cv_c3', 'SELECT $1');
ROLLBACK TO s1;
FETCH cv_c2;
FETCH cv_c3;
ROLLBACK;
FETCH cv_c2;
