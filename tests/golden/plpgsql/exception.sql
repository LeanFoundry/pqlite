-- PL/pgSQL EXCEPTION blocks (WP6 Part 5)
CREATE TABLE exc_t (id int PRIMARY KEY, note text);
CREATE SEQUENCE exc_seq;

-- Catch unique_violation: earlier INSERT inside block rolled back, INSERT before block stays, variable keeps value, sequence stays advanced
CREATE FUNCTION exc_dup() RETURNS text LANGUAGE plpgsql AS $$
DECLARE
    v text := 'start';
    seqv bigint;
BEGIN
    INSERT INTO exc_t VALUES (1, 'before');
    BEGIN
        INSERT INTO exc_t VALUES (2, 'in_block');
        seqv := nextval('exc_seq');
        v := 'changed:' || seqv::text;
        INSERT INTO exc_t VALUES (1, 'dup');
    EXCEPTION WHEN unique_violation THEN
        RETURN 'caught:' || v || ':' || SQLSTATE;
    END;
    RETURN 'not_caught';
END;
$$;
SELECT exc_dup();
SELECT id, note FROM exc_t ORDER BY id;
SELECT nextval('exc_seq');

-- division_by_zero, WHEN SQLSTATE, OTHERS with SQLSTATE/SQLERRM, class condition
CREATE FUNCTION exc_kinds(mode int) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
    x int;
BEGIN
    IF mode = 1 THEN
        BEGIN
            x := 1 / 0;
        EXCEPTION WHEN division_by_zero THEN
            RETURN 'div0:' || SQLSTATE;
        END;
    ELSIF mode = 2 THEN
        BEGIN
            INSERT INTO exc_t VALUES (1, 'dup2');
        EXCEPTION WHEN SQLSTATE '23505' THEN
            RETURN 'sqlstate:' || SQLSTATE;
        END;
    ELSIF mode = 3 THEN
        BEGIN
            x := 1 / 0;
        EXCEPTION WHEN data_exception THEN
            RETURN 'class22:' || SQLSTATE;
        END;
    ELSIF mode = 4 THEN
        BEGIN
            RAISE EXCEPTION 'hello err';
        EXCEPTION WHEN OTHERS THEN
            RETURN 'others:' || SQLSTATE || ':' || SQLERRM;
        END;
    END IF;
    RETURN 'ok';
END;
$$;
SELECT exc_kinds(1), exc_kinds(2), exc_kinds(3), exc_kinds(4);

-- Nested blocks with bare RAISE re-raise
CREATE FUNCTION exc_reraise() RETURNS text LANGUAGE plpgsql AS $$
BEGIN
    BEGIN
        BEGIN
            RAISE EXCEPTION 'inner fail' USING ERRCODE = '22003';
        EXCEPTION WHEN numeric_value_out_of_range THEN
            RAISE NOTICE 'inner saw %', SQLSTATE;
            RAISE;
        END;
    EXCEPTION WHEN numeric_value_out_of_range THEN
        RETURN 'outer caught:' || SQLSTATE || ':' || SQLERRM;
    END;
END;
$$;
SELECT exc_reraise();

-- WHEN undefined_function around PERFORM of missing function (Hasura shape)
CREATE FUNCTION exc_hasura() RETURNS text LANGUAGE plpgsql AS $$
BEGIN
    BEGIN
        PERFORM no_such_hasura_fn_wp6(1, 2);
    EXCEPTION WHEN undefined_function THEN
        RETURN 'missing_fn_caught';
    END;
    RETURN 'ok';
END;
$$;
SELECT exc_hasura();

-- Unknown condition name (42704 at CREATE)
CREATE FUNCTION exc_bad_cond() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    NULL;
EXCEPTION WHEN no_such_condition_xyz THEN
    NULL;
END;
$$;

DROP TABLE exc_t;
DROP SEQUENCE exc_seq;
DROP FUNCTION exc_dup();
DROP FUNCTION exc_kinds(int);
DROP FUNCTION exc_reraise();
DROP FUNCTION exc_hasura();
