-- PL/pgSQL RAISE (WP6 Part 5)
-- Levels, % and %%
CREATE FUNCTION pl_raise_levels() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    RAISE DEBUG 'debug msg';
    RAISE LOG 'log msg';
    RAISE INFO 'info msg: %', 1;
    RAISE NOTICE 'notice: % and %% and %', 'a', NULL;
    RAISE WARNING 'warn: %', 42;
END;
$$;
SELECT pl_raise_levels();

-- client_min_messages filtering
SET client_min_messages = warning;
SELECT pl_raise_levels();
RESET client_min_messages;

-- Compile-time parameter count errors (42601)
CREATE FUNCTION pl_raise_few() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    RAISE NOTICE 'two: % %', 1;
END;
$$;
CREATE FUNCTION pl_raise_many() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    RAISE NOTICE 'one: %', 1, 2;
END;
$$;

-- RAISE EXCEPTION default (P0001) and USING options
CREATE FUNCTION pl_raise_exc(mode int) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    IF mode = 1 THEN
        RAISE EXCEPTION 'boom %', mode;
    ELSIF mode = 2 THEN
        RAISE EXCEPTION 'custom err' USING ERRCODE = 'unique_violation', DETAIL = 'dup key', HINT = 'try another';
    ELSIF mode = 3 THEN
        RAISE EXCEPTION USING ERRCODE = '22012', MESSAGE = 'my div0', DETAIL = 'd', HINT = 'h';
    ELSIF mode = 4 THEN
        RAISE unique_violation;
    ELSIF mode = 5 THEN
        RAISE SQLSTATE '22012';
    END IF;
END;
$$;
SELECT pl_raise_exc(1);
SELECT pl_raise_exc(2);
SELECT pl_raise_exc(3);
SELECT pl_raise_exc(4);
SELECT pl_raise_exc(5);
\set VERBOSITY sqlstate
SELECT pl_raise_exc(1);
SELECT pl_raise_exc(2);
SELECT pl_raise_exc(3);
SELECT pl_raise_exc(4);
SELECT pl_raise_exc(5);
\set VERBOSITY default

DROP FUNCTION pl_raise_levels();
DROP FUNCTION pl_raise_exc(int);
