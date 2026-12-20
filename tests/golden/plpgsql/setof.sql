CREATE TABLE sf_t (id int PRIMARY KEY, grp text);
INSERT INTO sf_t VALUES (1,'a'),(2,'a'),(3,'b');
CREATE FUNCTION sf_rows(n int) RETURNS SETOF sf_t LANGUAGE plpgsql STABLE PARALLEL SAFE ROWS 10 AS $$
BEGIN
  RETURN QUERY SELECT * FROM sf_t WHERE id <= n ORDER BY id;
  RETURN QUERY SELECT * FROM sf_t WHERE id > 100;
  RETURN QUERY SELECT 99, 'z';
END $$;
SELECT * FROM sf_rows(2);
SELECT s.id FROM sf_rows(3) s JOIN sf_t t USING (id) WHERE t.grp = 'a' ORDER BY 1;
SELECT proretset, prorows, procost, provolatile, proparallel FROM pg_proc WHERE proname = 'sf_rows';
CREATE FUNCTION sf_perms(permissions_json JSONB, permm TEXT)
RETURNS TABLE (member_type TEXT, aggregate_id TEXT, object_id TEXT) LANGUAGE 'plpgsql' IMMUTABLE AS $$
BEGIN
    RETURN QUERY
    SELECT res.member_type, res.aggregate_id, res.object_id FROM (
    SELECT (perm)->>'member_type' AS member_type, (perm)->>'aggregate_id' AS aggregate_id, (perm)->>'object_id' AS object_id, permission
        FROM jsonb_array_elements(permissions_json) AS perm
        CROSS JOIN jsonb_array_elements_text(perm->'permissions') AS permission) AS res
        WHERE res.permission = permm;
END;
$$;
SELECT * FROM sf_perms('[{"member_type":"IAM","aggregate_id":"i1","object_id":"","permissions":["iam.read","iam.write"]},{"member_type":"Organization","aggregate_id":"o1","permissions":["iam.read"]},{"member_type":"Organization","aggregate_id":"o2","permissions":["x"]}]', 'iam.read') ORDER BY 1, 2;
SELECT proretset, prorettype::regtype, proargmodes, proargnames FROM pg_proc WHERE proname = 'sf_perms';
CREATE FUNCTION sf_roles(req text, perm text, roles OUT text[]) LANGUAGE plpgsql STABLE AS $$
BEGIN SELECT array_agg(grp || id ORDER BY id) INTO roles FROM sf_t WHERE grp = req; END $$;
SELECT sf_roles('a', 'x');
SELECT * FROM sf_roles('a', 'x');
SELECT prorettype::regtype, proargmodes FROM pg_proc WHERE proname = 'sf_roles';
CREATE FUNCTION sf_check(perms jsonb, req text, perm text, instance_permitted OUT boolean, org_ids OUT text[]) LANGUAGE plpgsql IMMUTABLE AS $$
BEGIN
  instance_permitted := FALSE;
  org_ids := ARRAY[]::text[];
  DECLARE p RECORD;
  BEGIN
    FOR p IN SELECT member_type, aggregate_id, object_id FROM sf_perms(perms, perm) LOOP
      CASE p.member_type
        WHEN 'System' THEN instance_permitted := TRUE; RETURN;
        WHEN 'IAM' THEN IF p.aggregate_id = req THEN instance_permitted := TRUE; RETURN; END IF;
        WHEN 'Organization' THEN IF p.aggregate_id != '' THEN org_ids := array_append(org_ids, p.aggregate_id); END IF;
      END CASE;
    END LOOP;
  END;
END $$;
SELECT * FROM sf_check('[{"member_type":"IAM","aggregate_id":"i1","permissions":["iam.read"]}]', 'i1', 'iam.read');
SELECT * FROM sf_check('[{"member_type":"Organization","aggregate_id":"o1","permissions":["iam.read"]},{"member_type":"Organization","aggregate_id":"o2","permissions":["iam.read"]}]', 'i9', 'iam.read');
SELECT sf_check('[]', 'i1', 'iam.read');
CREATE FUNCTION sf_orgs(req text, perms jsonb, perm text, instance_permitted OUT boolean, org_ids OUT text[]) LANGUAGE plpgsql STABLE AS $$
BEGIN
  IF perms IS NOT NULL THEN
    SELECT p.instance_permitted, p.org_ids INTO instance_permitted, org_ids FROM sf_check(perms, req, perm) p;
    RETURN;
  END IF;
  DECLARE matched text[] := sf_roles(req, perm);
  BEGIN
    SELECT true INTO instance_permitted FROM sf_t t WHERE t.grp || t.id = ANY(matched) LIMIT 1;
    org_ids := ARRAY[]::text[];
    IF instance_permitted THEN RETURN; END IF;
    instance_permitted := FALSE;
  END;
END $$;
CREATE FUNCTION sf_projects(req text, perms jsonb, perm text, instance_permitted OUT boolean, org_ids OUT text[], project_ids OUT text[]) LANGUAGE plpgsql STABLE AS $$
BEGIN
  IF perms IS NOT NULL THEN
    SELECT p.instance_permitted, p.org_ids INTO instance_permitted, org_ids, project_ids FROM sf_check(perms, req, perm) p;
    RETURN;
  END IF;
  SELECT * FROM sf_orgs(req, perms, perm) INTO instance_permitted, org_ids;
END $$;
SELECT * FROM sf_orgs('a', NULL, 'x');
SELECT * FROM sf_orgs('zz', NULL, 'x');
SELECT * FROM sf_projects('i1', '[{"member_type":"Organization","aggregate_id":"o1","permissions":["p"]}]', 'p');
SELECT * FROM sf_projects('zz', NULL, 'x');
SELECT t.id FROM sf_t t INNER JOIN sf_orgs('a', NULL, 'x') permissions ON (permissions.instance_permitted OR t.grp = ANY(permissions.org_ids)) ORDER BY 1;
SELECT t.id FROM sf_t t INNER JOIN sf_orgs($1, $2, $3) permissions ON (permissions.instance_permitted OR t.grp = ANY(permissions.org_ids)) ORDER BY 1 \bind 'zz' '[{"member_type":"Organization","aggregate_id":"b","permissions":["x"]}]' 'x' \g
CREATE TABLE sf_ev (id int, ord int, note text);
CREATE FUNCTION sf_gen(n int) RETURNS SETOF sf_ev LANGUAGE plpgsql AS $$
BEGIN RETURN QUERY SELECT x, n - x, 'e' || x FROM unnest(ARRAY[1,2,3,4]) x WHERE x <= n; END $$;
CREATE FUNCTION sf_push(n int) RETURNS SETOF sf_ev VOLATILE AS $$
INSERT INTO sf_ev SELECT * FROM sf_gen(n) ORDER BY ord RETURNING *
$$ LANGUAGE SQL;
SELECT id, ord FROM sf_push(3);
SELECT note FROM sf_push(1);
SELECT count(*) FROM sf_ev;
CREATE FUNCTION sf_bad_ret() RETURNS SETOF int LANGUAGE plpgsql AS $$ BEGIN RETURN 1; END $$;
CREATE FUNCTION sf_bad_out(a OUT int) LANGUAGE plpgsql AS $$ BEGIN RETURN 1; END $$;
CREATE FUNCTION sf_bad_type() RETURNS SETOF sf_t LANGUAGE plpgsql AS $$ BEGIN RETURN QUERY SELECT 1::bigint, 'x'; END $$;
SELECT * FROM sf_bad_type();
CREATE FUNCTION sf_sql_bad() RETURNS SETOF sf_t LANGUAGE sql AS $$ SELECT 1 $$;
CREATE FUNCTION sf_rows_noset(n int) RETURNS int LANGUAGE plpgsql ROWS 5 AS $$ BEGIN RETURN n; END $$;
CREATE OR REPLACE FUNCTION sf_roles(req text, perm text, roles OUT text[], extra OUT int) LANGUAGE plpgsql AS $$ BEGIN END $$;
DROP FUNCTION sf_projects;
DROP FUNCTION sf_orgs; DROP FUNCTION sf_check; DROP FUNCTION sf_roles; DROP FUNCTION sf_perms;
DROP FUNCTION sf_push(int); DROP FUNCTION sf_gen(int); DROP FUNCTION sf_rows(int); DROP FUNCTION sf_bad_type();
DROP TABLE sf_ev; DROP TABLE sf_t;
