-- PL/pgSQL basic interpreter (WP6 Part 4)
CREATE TABLE pl_t (id serial PRIMARY KEY, val text);
INSERT INTO pl_t (val) VALUES ('one'), ('two');

-- DECLARE, IF/ELSIF/ELSE, assignment v := v + 1
CREATE FUNCTION pl_classify(n int) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
    v int := 0;
BEGIN
    v := v + 1;
    IF n < 0 THEN
        RETURN 'neg:' || v::text;
    ELSIF n = 0 THEN
        RETURN 'zero:' || v::text;
    ELSE
        RETURN 'pos:' || (v + n)::text;
    END IF;
END;
$$;
SELECT pl_classify(-5), pl_classify(0), pl_classify(3);

-- SELECT count(*) INTO n, SELECT INTO no row (NULL, FOUND false)
CREATE FUNCTION pl_lookup(k int) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
    cnt bigint;
    res pl_t.val%TYPE;
BEGIN
    SELECT count(*) INTO cnt FROM pl_t;
    SELECT val INTO res FROM pl_t WHERE id = k;
    IF NOT FOUND THEN
        RETURN 'missing(total=' || cnt::text || ',res=' || coalesce(res, '<null>') || ')';
    END IF;
    RETURN res || '(total=' || cnt::text || ')';
END;
$$;
SELECT pl_lookup(1), pl_lookup(99);

-- SELECT INTO STRICT: 1 row ok, 0 rows P0002, 2 rows P0003
CREATE FUNCTION pl_strict(min_id int, max_id int) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
    res text;
BEGIN
    SELECT val INTO STRICT res FROM pl_t WHERE id BETWEEN min_id AND max_id;
    RETURN res;
END;
$$;
SELECT pl_strict(1, 1);
SELECT pl_strict(10, 20);
SELECT pl_strict(1, 2);

-- UPDATE + IF NOT FOUND, INSERT RETURNING INTO, PERFORM
CREATE FUNCTION pl_upsert_val(k int, v text) RETURNS int LANGUAGE plpgsql AS $$
DECLARE
    new_id int;
BEGIN
    UPDATE pl_t SET val = v WHERE id = k;
    IF NOT FOUND THEN
        INSERT INTO pl_t (val) VALUES (v) RETURNING id INTO new_id;
        RETURN new_id;
    END IF;
    PERFORM 1 + 1;
    RETURN k;
END;
$$;
SELECT pl_upsert_val(2, 'TWO');
SELECT pl_upsert_val(99, 'three');
SELECT id, val FROM pl_t ORDER BY id;

-- record variable and r.col
CREATE FUNCTION pl_rec(k int) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
    r record;
BEGIN
    SELECT id, val INTO r FROM pl_t WHERE id = k;
    IF NOT FOUND THEN
        RETURN 'none';
    END IF;
    RETURN r.id::text || '=' || r.val;
END;
$$;
SELECT pl_rec(1), pl_rec(99);

-- Missing RETURN (2F005)
CREATE FUNCTION pl_no_ret(x int) RETURNS int LANGUAGE plpgsql AS $$
BEGIN
    IF x > 0 THEN
        RETURN x;
    END IF;
END;
$$;
SELECT pl_no_ret(5);
SELECT pl_no_ret(0);

-- SELECT without INTO (42601 with HINT)
CREATE FUNCTION pl_bad_select() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    SELECT 1;
END;
$$;
SELECT pl_bad_select();

-- Variable/column ambiguity (42702)
CREATE FUNCTION pl_ambig(val text) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
    out_v text;
BEGIN
    SELECT val INTO out_v FROM pl_t WHERE id = 1;
    RETURN out_v;
END;
$$;
SELECT pl_ambig('arg');

-- Unknown table fails at call, not at CREATE (42P01 with CONTEXT)
CREATE FUNCTION pl_missing_tbl() RETURNS int LANGUAGE plpgsql AS $$
DECLARE
    n int;
BEGIN
    SELECT count(*) INTO n FROM no_such_pl_table;
    RETURN n;
END;
$$;
SELECT pl_missing_tbl();

-- Called per row in SELECT and inside INSERT ... SELECT
CREATE TABLE pl_dst (id int, tag text);
SELECT id, pl_classify(id) FROM pl_t ORDER BY id;
INSERT INTO pl_dst SELECT id, pl_classify(id) FROM pl_t ORDER BY id;
SELECT id, tag FROM pl_dst ORDER BY id;

-- Recursion limit (54001)
CREATE FUNCTION pl_inf(n int) RETURNS int LANGUAGE plpgsql AS $$
BEGIN
    RETURN pl_inf(n + 1);
END;
$$;
\set VERBOSITY sqlstate
SELECT pl_inf(0);
\set VERBOSITY default

-- Cleanup
DROP TABLE pl_dst;
DROP TABLE pl_t;
DROP FUNCTION pl_classify(int);
DROP FUNCTION pl_lookup(int);
DROP FUNCTION pl_strict(int, int);
DROP FUNCTION pl_upsert_val(int, text);
DROP FUNCTION pl_rec(int);
DROP FUNCTION pl_no_ret(int);
DROP FUNCTION pl_bad_select();
DROP FUNCTION pl_ambig(text);
DROP FUNCTION pl_missing_tbl();
DROP FUNCTION pl_inf(int);
