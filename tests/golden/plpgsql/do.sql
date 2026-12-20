-- PL/pgSQL DO blocks (WP6 Part 6)
-- Enum guard run twice
DO $$
BEGIN
    CREATE TYPE wp6_mood AS ENUM ('a', 'b');
EXCEPTION WHEN duplicate_object THEN
    NULL;
END
$$;
DO $$
BEGIN
    CREATE TYPE wp6_mood AS ENUM ('a', 'b');
EXCEPTION WHEN duplicate_object THEN
    NULL;
END
$$;
SELECT enumlabel FROM pg_enum WHERE enumtypid = 'wp6_mood'::regtype ORDER BY enumsortorder;

-- DO with DECLARE and RAISE NOTICE
DO $$
DECLARE
    x int := 41;
BEGIN
    x := x + 1;
    RAISE NOTICE 'answer is %', x;
END
$$;

-- DO with uncaught error and inline_code_block CONTEXT
DO $$
BEGIN
    RAISE EXCEPTION 'do boom';
END
$$;

-- DO inside a transaction that is then rolled back
CREATE TABLE do_t (id int);
BEGIN;
DO $$
BEGIN
    INSERT INTO do_t VALUES (1), (2);
END
$$;
SELECT count(*) FROM do_t;
ROLLBACK;
SELECT count(*) FROM do_t;

-- Unsupported / unknown language
DO LANGUAGE no_such_lang $$ BEGIN NULL; END $$;

DROP TABLE do_t;
DROP TYPE wp6_mood;
