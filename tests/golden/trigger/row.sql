-- Row triggers (WP6 Part 8)
CREATE TABLE tr_items (
    id serial PRIMARY KEY,
    name text NOT NULL,
    upper_name text,
    score int CHECK (score >= 0),
    updated_at timestamptz
);
CREATE TABLE tr_audit (
    seq serial PRIMARY KEY,
    tname text,
    twhen text,
    tlevel text,
    top text,
    tbl text,
    arg0 text,
    old_name text,
    new_name text
);

-- BEFORE INSERT: fill upper_name from NEW, skip rows where name = 'skip', set updated_at
CREATE FUNCTION tr_bi_fn() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.name = 'skip' THEN
        RETURN NULL;
    END IF;
    NEW.upper_name := upper(NEW.name);
    NEW.updated_at := '2026-01-01 00:00:00+00'::timestamptz;
    RETURN NEW;
END;
$$;
CREATE TRIGGER tr_a_bi BEFORE INSERT ON tr_items FOR EACH ROW EXECUTE FUNCTION tr_bi_fn();

-- Second BEFORE INSERT trigger (name order: tr_a_bi then tr_b_bi)
CREATE FUNCTION tr_bi_fn2() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.upper_name := NEW.upper_name || '!';
    RETURN NEW;
END;
$$;
CREATE TRIGGER tr_b_bi BEFORE INSERT ON tr_items FOR EACH ROW EXECUTE FUNCTION tr_bi_fn2();

-- BEFORE UPDATE: updated_at trigger + modify NEW (seen by RETURNING and CHECK)
CREATE FUNCTION tr_bu_fn() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.updated_at := '2026-06-01 12:00:00+00'::timestamptz;
    NEW.upper_name := upper(NEW.name);
    IF NEW.name = 'neg_score' THEN
        NEW.score := -1;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER tr_bu BEFORE UPDATE ON tr_items FOR EACH ROW EXECUTE FUNCTION tr_bu_fn();

-- BEFORE DELETE: skip delete when name = 'keep'
CREATE FUNCTION tr_bd_fn() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.name = 'keep' THEN
        RETURN NULL;
    END IF;
    RETURN OLD;
END;
$$;
CREATE TRIGGER tr_bd BEFORE DELETE ON tr_items FOR EACH ROW EXECUTE FUNCTION tr_bd_fn();

-- AFTER trigger writing to audit table with TG_* variables
CREATE FUNCTION tr_after_fn() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    oname text;
    nname text;
BEGIN
    IF TG_OP = 'INSERT' THEN
        oname := NULL;
        nname := NEW.name;
    ELSIF TG_OP = 'DELETE' THEN
        oname := OLD.name;
        nname := NULL;
    ELSE
        oname := OLD.name;
        nname := NEW.name;
    END IF;
    INSERT INTO tr_audit (tname, twhen, tlevel, top, tbl, arg0, old_name, new_name)
    VALUES (TG_NAME, TG_WHEN, TG_LEVEL, TG_OP, TG_TABLE_NAME, TG_ARGV[0], oname, nname);
    RETURN NULL;
END;
$$;
CREATE TRIGGER tr_after AFTER INSERT OR UPDATE OR DELETE ON tr_items
    FOR EACH ROW EXECUTE FUNCTION tr_after_fn('v1');

-- Multi-row INSERT with a skipped row (serial advances, RETURNING & row count skip it)
INSERT INTO tr_items (name, score) VALUES ('alpha', 10), ('skip', 20), ('keep', 30) RETURNING id, name, upper_name;
SELECT id, name, upper_name, score FROM tr_items ORDER BY id;

-- BEFORE UPDATE seen by RETURNING
UPDATE tr_items SET name = 'alpha2' WHERE name = 'alpha' RETURNING id, name, upper_name, updated_at;

-- BEFORE UPDATE changing NEW fails CHECK (23514) and rolls back statement
UPDATE tr_items SET name = 'neg_score' WHERE name = 'alpha2';
SELECT id, name, score FROM tr_items ORDER BY id;

-- BEFORE DELETE returning NULL skips 'keep', deletes 'alpha2'
DELETE FROM tr_items RETURNING id, name;
SELECT id, name FROM tr_items ORDER BY id;

-- Audit log from AFTER triggers
SELECT tname, twhen, tlevel, top, tbl, arg0, old_name, new_name FROM tr_audit ORDER BY seq;

-- RAISE EXCEPTION in trigger rolls back the whole statement
CREATE FUNCTION tr_fail_fn() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.name = 'boom' THEN
        RAISE EXCEPTION 'bad item: %', NEW.name;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER tr_c_fail BEFORE INSERT ON tr_items FOR EACH ROW EXECUTE FUNCTION tr_fail_fn();
INSERT INTO tr_items (name, score) VALUES ('ok_before_boom', 1), ('boom', 2);
SELECT id, name FROM tr_items ORDER BY id;

-- Disabled trigger does not fire
ALTER TABLE tr_items DISABLE TRIGGER tr_c_fail;
INSERT INTO tr_items (name, score) VALUES ('boom', 2) RETURNING name;
ALTER TABLE tr_items ENABLE TRIGGER tr_c_fail;

-- Nested triggers: trigger on tr_p inserts into tr_c which has its own trigger
CREATE TABLE tr_p (id int);
CREATE TABLE tr_c (id int, tag text);
CREATE FUNCTION tr_c_fn() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.tag := 'from_child_' || NEW.id::text;
    RETURN NEW;
END;
$$;
CREATE TRIGGER tr_c_bi BEFORE INSERT ON tr_c FOR EACH ROW EXECUTE FUNCTION tr_c_fn();
CREATE FUNCTION tr_p_fn() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO tr_c (id) VALUES (NEW.id * 10);
    RETURN NULL;
END;
$$;
CREATE TRIGGER tr_p_ai AFTER INSERT ON tr_p FOR EACH ROW EXECUTE FUNCTION tr_p_fn();
INSERT INTO tr_p VALUES (1), (2);
SELECT id, tag FROM tr_c ORDER BY id;

-- OLD in an INSERT trigger (55000)
CREATE TABLE tr_err_t (id int);
CREATE FUNCTION tr_old_in_ins() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    x int;
BEGIN
    x := OLD.id;
    RETURN NEW;
END;
$$;
CREATE TRIGGER tr_old_ins BEFORE INSERT ON tr_err_t FOR EACH ROW EXECUTE FUNCTION tr_old_in_ins();
INSERT INTO tr_err_t VALUES (1);
DROP TRIGGER tr_old_ins ON tr_err_t;

-- Trigger function ending without RETURN (2F005)
CREATE FUNCTION tr_no_ret() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NULL;
END;
$$;
CREATE TRIGGER tr_noret BEFORE INSERT ON tr_err_t FOR EACH ROW EXECUTE FUNCTION tr_no_ret();
INSERT INTO tr_err_t VALUES (1);
DROP TABLE tr_err_t;

-- Self-referencing foreign key inserted in child-first order on a table with a trigger
CREATE TABLE tr_tree (id int PRIMARY KEY, parent_id int REFERENCES tr_tree(id));
CREATE FUNCTION tr_tree_noop() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RETURN NEW;
END;
$$;
CREATE TRIGGER tr_tree_bi BEFORE INSERT ON tr_tree FOR EACH ROW EXECUTE FUNCTION tr_tree_noop();
INSERT INTO tr_tree VALUES (2, 1), (1, NULL);
SELECT id, parent_id FROM tr_tree ORDER BY id;

-- Cleanup
DROP TABLE tr_tree;
DROP TABLE tr_p;
DROP TABLE tr_c;
DROP TABLE tr_audit;
DROP TABLE tr_items;
DROP FUNCTION tr_bi_fn();
DROP FUNCTION tr_bi_fn2();
DROP FUNCTION tr_bu_fn();
DROP FUNCTION tr_bd_fn();
DROP FUNCTION tr_after_fn();
DROP FUNCTION tr_fail_fn();
DROP FUNCTION tr_c_fn();
DROP FUNCTION tr_p_fn();
DROP FUNCTION tr_old_in_ins();
DROP FUNCTION tr_no_ret();
DROP FUNCTION tr_tree_noop();
