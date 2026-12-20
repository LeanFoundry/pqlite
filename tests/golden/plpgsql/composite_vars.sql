CREATE TYPE cv_cmd AS (instance_id text, owner text, enforce_owner boolean);
CREATE TYPE cv_latest AS (instance_id text, owner text, seq bigint);
CREATE FUNCTION cv_owners(cmds cv_cmd[]) RETURNS text LANGUAGE plpgsql AS $$
DECLARE latest cv_latest[]; cmd cv_cmd; i int; s text := '';
BEGIN
  SELECT array_agg(ROW(c.instance_id, c.owner, 0)::cv_latest) INTO latest FROM UNNEST(cmds) AS c;
  FOR cmd IN SELECT * FROM UNNEST(cmds) LOOP
    IF NOT cmd.enforce_owner THEN
      SELECT owner INTO cmd.owner FROM UNNEST(latest) AS e WHERE e.instance_id = cmd.instance_id;
    ELSE
      FOR i IN 1..array_length(latest, 1) LOOP
        IF latest[i].instance_id = cmd.instance_id THEN
          latest[i].owner := cmd.owner;
          EXIT;
        END IF;
      END LOOP;
    END IF;
    s := s || cmd.owner || ';';
  END LOOP;
  RETURN s || latest::text;
END $$;
SELECT cv_owners(ARRAY[ROW('i1','o1',false)::cv_cmd, ROW('i1','o2',true)::cv_cmd, ROW('i2','o3',false)::cv_cmd]);
SELECT cv_owners('{"(i1,o1,f)","(i1,o2,t)"}'::cv_cmd[]);
CREATE TABLE cv_t (id int, name text);
INSERT INTO cv_t VALUES (1, 'x');
DO $$ DECLARE r cv_t%ROWTYPE; c cv_cmd; arr cv_cmd[] := ARRAY[]::cv_cmd[];
BEGIN
  SELECT * INTO r FROM cv_t WHERE id = 1;
  r.name := r.name || 'y';
  c := ROW('i', 'o', true);
  c.owner := 'p';
  arr := array_append(arr, c);
  arr[2] := ROW('j', 'q', false)::cv_cmd;
  RAISE NOTICE '% % % %', r, c, arr, arr[2].owner;
END $$;
DO $$ DECLARE c cv_cmd; BEGIN c.nope := 1; END $$;
CREATE TYPE dyn_pair AS (instance_id text, parent_id text);
DO $$ DECLARE i text; p text; BEGIN EXECUTE format('SELECT ($1).%I, ($1).%I', 'instance_id', 'parent_id') INTO i, p USING ROW('i1', 'p1')::dyn_pair; RAISE NOTICE '% %', i, p; END $$;
DROP FUNCTION cv_owners(cv_cmd[]); DROP TABLE cv_t; DROP TYPE dyn_pair; DROP TYPE cv_latest; DROP TYPE cv_cmd;
