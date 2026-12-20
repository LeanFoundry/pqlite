-- numeric literals: the type, the display scale and the value
SELECT 1.5, 1.50, 1e3, 1E3, 1.5e3, .5, 5., 0.0, 00012.5, 1e-3, 1.5e-10;
SELECT pg_typeof(1.5), pg_typeof(1e3), pg_typeof(.5), pg_typeof(5.), pg_typeof(9223372036854775808), pg_typeof(1), pg_typeof(2147483648);
SELECT 9223372036854775807, 9223372036854775808, -9223372036854775808, 123456789012345678901234567890, 123456789012345678901234567890.5;
SELECT 1_000.5, 1_000.000_1e1_0, 1_000;
SELECT -1.5, - 1.5, +1.5, -(1.5), -1e3;
SELECT 1.5::float8, 1.5::float4, 0.1::float8, 0.1::float4, 1e3::float8;
SELECT 1e400::float8;
SELECT 1e-400::float8;
SELECT 1e39::float4;
SELECT 1.5::int4, 2.5::int4, (-2.5)::int4, 1e3::int4, 1.5::numeric, 1.5::decimal, 2::dec;
SELECT 1 + 1.5, pg_typeof(1 + 1.5), 1::int2 + 1.5, 2::int8 * 1.25, 3 / 2.0, 1.5 + 1.5, 1.5 + 2.50;
SELECT 1.5 = 1.50, 1 = 1.0, 2147483647 + 1.0, 1.5 > 1, 1 < 1.5, 2 <> 2.0;
SELECT 1.5 + 1.5::float8, pg_typeof(1.5 + 1.5::float8), 1.5::float4 + 1;
SELECT 1e131072;
SELECT 1e-16384;
SELECT 1e999999999;
