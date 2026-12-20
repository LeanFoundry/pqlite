-- casts between numeric and the other types
SELECT 1::int2::numeric, (-5)::int4::numeric, 9223372036854775807::int8::numeric, (-9223372036854775808)::int8::numeric, 0::int4::numeric;
SELECT pg_typeof(1::int2::numeric), pg_typeof(1::int4::numeric), pg_typeof(1::int8::numeric), 1::int4::numeric + 0.5;
-- numeric to integer rounds half away from zero
SELECT 1.5::int4, 2.5::int4, 3.5::int4, (-1.5)::int4, (-2.5)::int4, 0.5::int2, 0.49::int8, (-0.5)::int4, (-0.49)::int4, 1.4999::int2;
SELECT 32767.4::int2, (-32768.4)::int2, 2147483647.4::int4, (-2147483648.4)::int4, 9223372036854775807.4::int8, (-9223372036854775808.4)::int8, 1e3::int4, 100.00::int2;
SELECT 32767.5::int2;
SELECT (-32768.5)::int2;
SELECT 32768::numeric::int2;
SELECT (-32769)::numeric::int2;
SELECT 2147483647.5::int4;
SELECT (-2147483648.5)::int4;
SELECT 2147483648::numeric::int4;
SELECT 9223372036854775807.5::int8;
SELECT (-9223372036854775808.5)::int8;
SELECT 9223372036854775808::int8;
SELECT 1e30::numeric::int8;
SELECT 'NaN'::numeric::int2;
SELECT 'NaN'::numeric::int4;
SELECT 'NaN'::numeric::int8;
SELECT 'Infinity'::numeric::int2;
SELECT 'Infinity'::numeric::int4;
SELECT '-Infinity'::numeric::int8;
-- floating point: 15 significant digits for double precision, 6 for real
SELECT 1.5::float8::numeric, 0.1::float8::numeric, 1e15::float8::numeric, 123456789.123456789::float8::numeric, 1e-5::float8::numeric, 1e20::float8::numeric, 0::float8::numeric, (-2.5)::float8::numeric, 100::float8::numeric;
SELECT 0.1::float4::numeric, 16777216::float4::numeric, 1.5::float4::numeric, 3.4028235e38::float4::numeric = 3.40282e38::numeric, 1.23456789::float4::numeric, 1e-5::float4::numeric, (-0.1)::float4::numeric;
SELECT 'NaN'::float8::numeric, 'Infinity'::float8::numeric, '-Infinity'::float8::numeric, 'NaN'::float4::numeric, 'Infinity'::float4::numeric, '-Infinity'::float4::numeric;
SELECT pg_typeof(1.5::float8::numeric), pg_typeof(1.5::numeric::float8), pg_typeof(1.5::numeric::float4);
SELECT 1.5::numeric::float8, 0.1::numeric::float8, 1e20::numeric::float8, 123456789.123456789::numeric::float8, 1.5::numeric::float4, 0.1::numeric::float4, 16777217::numeric::float4, (-2.5)::numeric::float8, 0::numeric::float8;
SELECT 'NaN'::numeric::float8, 'Infinity'::numeric::float8, '-Infinity'::numeric::float8, 'NaN'::numeric::float4, 'Infinity'::numeric::float4, '-Infinity'::numeric::float4;
SELECT 1e39::numeric::float4;
SELECT 1e400::numeric::float8;
SELECT (-1e39)::numeric::float4;
SELECT 1.5::numeric + 1.5::float8, 1.5::numeric * 2::float4, 1.5::numeric = 1.5::float8, 0.1::numeric = 0.1::float8;
-- text and varchar go through the input and output functions
SELECT 1.50::numeric::text, 1.5::numeric::varchar, 'NaN'::numeric::text, '-Infinity'::numeric::text, 1e3::numeric::text, 0.00::numeric::text;
SELECT '12.50'::text::numeric, ' 7 '::varchar::numeric, '1e3'::text::numeric, 'NaN'::text::numeric, '-0'::text::numeric, '0x10'::text::numeric, '1_000'::text::numeric;
SELECT 'abc'::text::numeric;
SELECT ''::text::numeric;
SELECT '1.5x'::varchar::numeric;
-- no cast to or from boolean
SELECT 1::numeric::bool;
SELECT true::numeric;
SELECT 1.5::bool;
-- assignment casts: INSERT and UPDATE round to the column's integer type
CREATE TABLE num_cast (i2 int2, i4 int4, i8 int8, f4 float4, f8 float8, n numeric, t text, v varchar(8));
INSERT INTO num_cast(i2) VALUES (1.5);
INSERT INTO num_cast(i4) VALUES (2.5);
INSERT INTO num_cast(i8) VALUES (-2.5);
INSERT INTO num_cast(i2) VALUES (32767.5);
INSERT INTO num_cast(f4, f8, n) VALUES (1.1, 1.1, 1.1);
INSERT INTO num_cast(n) VALUES (1::int2), (2::int4), (3::int8), (4.5::float4), (0.1::float8);
INSERT INTO num_cast(t, v) VALUES (1.50, 2.50);
INSERT INTO num_cast(v) VALUES (123456789.5);
SELECT i2, i4, i8, f4, f8, n, t, v FROM num_cast ORDER BY n, i2, i4, i8;
SELECT i2 + 1.5, i4 * 2.5, i8 - 0.5 FROM num_cast WHERE i2 IS NOT NULL OR i4 IS NOT NULL OR i8 IS NOT NULL ORDER BY i2, i4, i8;
UPDATE num_cast SET n = i4 WHERE i4 IS NOT NULL;
UPDATE num_cast SET i4 = n WHERE n = 3;
SELECT i2, i4, i8, n FROM num_cast ORDER BY n, i2, i4, i8;
DROP TABLE num_cast;
