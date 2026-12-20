-- Triggers under ON CONFLICT, data-modifying CTEs, and COPY (WP6 Part 9)
CREATE TABLE ucc_t (id int PRIMARY KEY, val text, touched int DEFAULT 0);

CREATE FUNCTION ucc_bi() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE NOTICE 'BI id=% val=%', NEW.id, NEW.val;
    IF NEW.val = 'skip' THEN
        RETURN NULL;
    END IF;
    IF NEW.val = 'fail' THEN
        RAISE EXCEPTION 'copy fail on id=%', NEW.id;
    END IF;
    NEW.val := NEW.val || '_bi';
    RETURN NEW;
END;
$$;

CREATE FUNCTION ucc_ai() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE NOTICE 'AI id=% val=%', NEW.id, NEW.val;
    RETURN NULL;
END;
$$;

CREATE FUNCTION ucc_bu() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE NOTICE 'BU id=% old=% new=%', NEW.id, OLD.val, NEW.val;
    NEW.touched := OLD.touched + 1;
    RETURN NEW;
END;
$$;

CREATE FUNCTION ucc_au() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE NOTICE 'AU id=% val=% touched=%', NEW.id, NEW.val, NEW.touched;
    RETURN NULL;
END;
$$;

CREATE FUNCTION ucc_stmt() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE NOTICE 'STMT % %', TG_WHEN, TG_OP;
    RETURN NULL;
END;
$$;

CREATE TRIGGER tr_bs BEFORE INSERT ON ucc_t FOR EACH STATEMENT EXECUTE FUNCTION ucc_stmt();
CREATE TRIGGER tr_bi BEFORE INSERT ON ucc_t FOR EACH ROW EXECUTE FUNCTION ucc_bi();
CREATE TRIGGER tr_ai AFTER INSERT ON ucc_t FOR EACH ROW EXECUTE FUNCTION ucc_ai();
CREATE TRIGGER tr_bu BEFORE UPDATE ON ucc_t FOR EACH ROW EXECUTE FUNCTION ucc_bu();
CREATE TRIGGER tr_au AFTER UPDATE ON ucc_t FOR EACH ROW EXECUTE FUNCTION ucc_au();
CREATE TRIGGER tr_as AFTER INSERT ON ucc_t FOR EACH STATEMENT EXECUTE FUNCTION ucc_stmt();

-- Seed row 1
INSERT INTO ucc_t (id, val) VALUES (1, 'first');

-- ON CONFLICT DO NOTHING: BEFORE INSERT fires for conflicting row, AFTER INSERT does not
INSERT INTO ucc_t (id, val) VALUES (1, 'dup'), (2, 'second') ON CONFLICT (id) DO NOTHING;
SELECT id, val, touched FROM ucc_t ORDER BY id;

-- ON CONFLICT DO UPDATE: conflicting row fires BI -> BU -> AU (not AI)
INSERT INTO ucc_t (id, val) VALUES (1, 'upd'), (3, 'third')
    ON CONFLICT (id) DO UPDATE SET val = EXCLUDED.val
    RETURNING id, val, touched;
SELECT id, val, touched FROM ucc_t ORDER BY id;

-- Data-modifying CTE with BEFORE trigger changing rows
WITH ins AS (
    INSERT INTO ucc_t (id, val) VALUES (4, 'cte') RETURNING id, val
)
SELECT id, val FROM ins;

-- COPY FROM stdin: statement triggers fire once, BEFORE trigger skips 'skip' line
COPY ucc_t (id, val) FROM stdin;
5	five
6	skip
7	seven
\.
SELECT id, val, touched FROM ucc_t ORDER BY id;

-- COPY line failing inside a trigger shows both CONTEXT lines
COPY ucc_t (id, val) FROM stdin;
8	eight
9	fail
\.
SELECT id, val, touched FROM ucc_t ORDER BY id;

DROP TABLE ucc_t;
DROP FUNCTION ucc_bi();
DROP FUNCTION ucc_ai();
DROP FUNCTION ucc_bu();
DROP FUNCTION ucc_au();
DROP FUNCTION ucc_stmt();
