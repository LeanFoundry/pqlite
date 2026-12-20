-- valid and invalid input per type
SELECT pg_input_is_valid('34', 'int2'), pg_input_is_valid('asdf', 'int2'), pg_input_is_valid('50000', 'int2');
SELECT pg_input_is_valid('34', 'int4'), pg_input_is_valid(' 34 ', 'integer'), pg_input_is_valid('1e3', 'int4'), pg_input_is_valid('3000000000', 'int4');
SELECT pg_input_is_valid('9223372036854775808', 'int8'), pg_input_is_valid('-9223372036854775808', 'bigint');
SELECT pg_input_is_valid('1.5', 'numeric'), pg_input_is_valid('1e', 'numeric'), pg_input_is_valid('1234.5', 'numeric(5,2)'), pg_input_is_valid('123.45', 'numeric(5,2)');
SELECT pg_input_is_valid('NaN', 'float8'), pg_input_is_valid('1e400', 'float8'), pg_input_is_valid('1e40', 'float4'), pg_input_is_valid('x', 'real');
SELECT pg_input_is_valid('true', 'bool'), pg_input_is_valid('yes', 'boolean'), pg_input_is_valid('maybe', 'bool');
SELECT pg_input_is_valid('abc', 'text'), pg_input_is_valid('abcd', 'varchar(3)'), pg_input_is_valid('abcd', 'char(3)'), pg_input_is_valid('abc', 'character varying(3)');
SELECT pg_input_is_valid('\x41', 'bytea'), pg_input_is_valid('\x4', 'bytea');
SELECT pg_input_is_valid('2024-02-29', 'date'), pg_input_is_valid('2023-02-29', 'date'), pg_input_is_valid('garbage', 'date'), pg_input_is_valid('6874898-01-01', 'date');
SELECT pg_input_is_valid('25:00:00', 'time'), pg_input_is_valid('12:00', 'time(2)'), pg_input_is_valid('15:36:39 America/New_York', 'timetz');
SELECT pg_input_is_valid('now', 'timestamp'), pg_input_is_valid('2001-01-01 00:00 Nehwon/Lankhmar', 'timestamptz'), pg_input_is_valid('294277-01-01', 'timestamp');
SELECT pg_input_is_valid('1 day', 'interval'), pg_input_is_valid('1 fortnight', 'interval'), pg_input_is_valid('@ 30 eons ago', 'interval'), pg_input_is_valid('1 2', 'interval day to minute');
SELECT pg_input_is_valid('{1,2}', 'int4[]'), pg_input_is_valid('{1,x}', 'int4[]'), pg_input_is_valid('{1,2', 'integer[]');
SELECT pg_input_is_valid('pg_class', 'regclass'), pg_input_is_valid('int4', 'regtype');
-- NULL arguments and qualified names
SELECT pg_input_is_valid(NULL, 'int4'), pg_input_is_valid('1', NULL);
SELECT pg_input_is_valid('1', 'pg_catalog.int4'), pg_input_is_valid('1', ' int4 '), pg_input_is_valid('1', 'INT4');
SELECT pg_input_is_valid('1', '"int4"'), pg_input_is_valid('1', 'double precision'), pg_input_is_valid('1', 'timestamp(3) with time zone');
-- column arguments
CREATE TABLE iv (s text, t text);
INSERT INTO iv VALUES ('1', 'int4'), ('x', 'int4'), ('2024-01-01', 'date'), ('2024-13-01', 'date'), (NULL, 'date');
SELECT s, t, pg_input_is_valid(s, t) FROM iv ORDER BY s NULLS LAST, t;
DROP TABLE iv;
-- the type name itself is not soft
SELECT pg_input_is_valid('1', 'nosuchtype');
SELECT pg_input_is_valid('1', 'int4(');
SELECT pg_input_is_valid('1', '');
SELECT pg_input_is_valid('1', 'int4, int4');
SELECT pg_input_is_valid('1', 'numeric(1000)');
SELECT pg_input_is_valid('1', 'int4(2)');
SELECT pg_input_is_valid(1, 'int4');
SELECT pg_input_is_valid('1');
