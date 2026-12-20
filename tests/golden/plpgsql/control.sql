CREATE TABLE ctl_t (id int, grp text, amount int);
INSERT INTO ctl_t VALUES (1,'a',10),(2,'a',20),(3,'b',30);
CREATE FUNCTION ctl_loops(n int) RETURNS text LANGUAGE plpgsql AS $$
DECLARE s text := ''; i int; j int := 0;
BEGIN
  FOR i IN 1..n LOOP s := s || i; END LOOP;
  s := s || '|';
  FOR i IN REVERSE n..1 BY 2 LOOP s := s || i; END LOOP;
  s := s || '|' || coalesce(i::text, 'null');
  LOOP j := j + 1; EXIT WHEN j >= 3; END LOOP;
  WHILE j < 6 LOOP j := j + 1; CONTINUE WHEN j % 2 = 0; s := s || 'w' || j; END LOOP;
  <<outer>> FOR i IN 1..3 LOOP
    FOR k IN 1..3 LOOP
      IF k = 2 THEN EXIT; END IF;
      IF i = 3 THEN EXIT outer; END IF;
      s := s || '(' || i || ',' || k || ')';
    END LOOP;
  END LOOP;
  RETURN s;
END $$;
SELECT ctl_loops(4);
SELECT ctl_loops(0);
CREATE FUNCTION ctl_nullbound() RETURNS void LANGUAGE plpgsql AS $$ BEGIN FOR i IN 1..NULL LOOP END LOOP; END $$;
SELECT ctl_nullbound();
CREATE FUNCTION ctl_rec() RETURNS text LANGUAGE plpgsql AS $$
DECLARE r record; s text := ''; g text; a int;
BEGIN
  FOR r IN SELECT id, grp, amount FROM ctl_t ORDER BY id LOOP
    s := s || r.grp || r.amount || ';';
    UPDATE ctl_t SET amount = amount + 1 WHERE id = r.id + 1;
  END LOOP;
  FOR g, a IN SELECT grp, sum(amount) FROM ctl_t GROUP BY grp ORDER BY grp LOOP
    s := s || g || '=' || a || ';';
  END LOOP;
  RETURN s || FOUND;
END $$;
SELECT ctl_rec();
CREATE FUNCTION ctl_unassigned() RETURNS text LANGUAGE plpgsql AS $$ DECLARE r record; BEGIN RETURN r.id; END $$;
SELECT ctl_unassigned();
CREATE FUNCTION ctl_case(k text, n int) RETURNS text LANGUAGE plpgsql AS $$
BEGIN
  CASE k
    WHEN 'System' THEN RETURN 'sys';
    WHEN 'IAM', 'Org' THEN IF n > 0 THEN RETURN 'pos'; END IF; RETURN 'iam';
  END CASE;
  RETURN 'unreached';
END $$;
SELECT ctl_case('System', 0), ctl_case('Org', 1), ctl_case('IAM', 0);
SELECT ctl_case('Other', 0);
CREATE FUNCTION ctl_case2(n int) RETURNS text LANGUAGE plpgsql AS $$
BEGIN CASE WHEN n < 0 THEN RETURN 'neg'; WHEN n = 0 THEN RETURN 'zero'; ELSE RETURN 'pos'; END CASE; END $$;
SELECT ctl_case2(-1), ctl_case2(0), ctl_case2(5);
CREATE FUNCTION ctl_helper(x int) RETURNS int LANGUAGE plpgsql AS $$ BEGIN RETURN x * 10; END $$;
CREATE FUNCTION ctl_into() RETURNS text LANGUAGE plpgsql AS $$
DECLARE a int; b int; c int := 7;
BEGIN
  SELECT 1, 2 INTO a, b, c;
  SELECT * FROM (VALUES (5, 6, 9)) v INTO a, b;
  DECLARE d int := ctl_helper(a);
  BEGIN
    RETURN a || ',' || b || ',' || coalesce(c::text, 'null') || ',' || d;
  END;
END $$;
SELECT ctl_into();
DO $$ DECLARE payload json; BEGIN payload = json_build_object('queue', 'default'); RAISE NOTICE '%', payload::text; END $$;
CREATE FUNCTION ctl_badexit() RETURNS void LANGUAGE plpgsql AS $$ BEGIN EXIT; END $$;
CREATE FUNCTION ctl_badlabel() RETURNS void LANGUAGE plpgsql AS $$ BEGIN LOOP EXIT nolabel; END LOOP; END $$;
CREATE FUNCTION ctl_badfor() RETURNS void LANGUAGE plpgsql AS $$ DECLARE x int; BEGIN FOR x IN SELECT 1, 2 LOOP END LOOP; END $$;
SELECT ctl_badfor();
DROP FUNCTION ctl_loops(int); DROP FUNCTION ctl_nullbound(); DROP FUNCTION ctl_rec(); DROP FUNCTION ctl_unassigned();
DROP FUNCTION ctl_case(text, int); DROP FUNCTION ctl_case2(int); DROP FUNCTION ctl_into(); DROP FUNCTION ctl_helper(int);
DROP FUNCTION IF EXISTS ctl_badfor(); DROP TABLE ctl_t;
