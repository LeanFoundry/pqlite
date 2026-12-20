-- bytea input and output, hex and escape
SELECT '\x'::bytea, '\x00'::bytea, '\xdeadBEEF'::bytea, '\x 01 02
	03'::bytea, '\x0001ff'::bytea;
SELECT 'abc'::bytea, ''::bytea, E'a\\000b'::bytea, E'\\\\'::bytea, E'\\377\\000\\101'::bytea, 'é'::bytea, E'a\\\\b'::bytea;
SELECT length('\x00010203'::bytea), octet_length('abc'::bytea), '\x01'::bytea = '\x01'::bytea, '\x01'::bytea < '\x0100'::bytea, '\xff'::bytea > '\x7f'::bytea, '\x'::bytea < '\x00'::bytea;
SELECT pg_typeof('\x'::bytea), byteasend('\x00ff'::bytea), byteasend('\x'::bytea);
SET bytea_output = 'escape';
SELECT '\x00ff'::bytea, '\x5c'::bytea, '\x612027'::bytea, '\x0a0d09'::bytea, '\x7e7f80'::bytea, '\x'::bytea;
SET bytea_output = 'hex';
SELECT '\x00ff'::bytea, '\x5c'::bytea;
RESET bytea_output;
SELECT '\xabc'::bytea;
SELECT '\xzz'::bytea;
SELECT '\x0g'::bytea;
SELECT '\x0 1'::bytea;
SELECT '\x01é'::bytea;
SELECT E'\\400'::bytea;
SELECT E'\\18'::bytea;
SELECT E'\\1'::bytea;
SELECT E'abc\\'::bytea;
SELECT E'\\x'::bytea, E'\\\\x'::bytea;
