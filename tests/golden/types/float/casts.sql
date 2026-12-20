-- casts between the float types and to and from other types
SELECT 1.5::float4::float8, 1.5::float8::float4, 'NaN'::float8::float4, '-Infinity'::float4::float8;
SELECT 1e39::float8::float4;
SELECT 1e-50::float8::float4;
SELECT (-1e39)::float8::float4;
SELECT 1.5::float8::text, 'NaN'::float4::text, '-0'::float8::varchar, 1e100::float8::bpchar;
SELECT '1.5'::text::float8, ' 2e3 '::varchar::float4, 'Infinity'::text::float8;
SELECT 'one'::text::float8;
SELECT '1e400'::text::float8;
SELECT 7::int4::float8, 7::int2::float4, 9007199254740993::int8::float8, 16777217::int4::float4;
SELECT 1.5::float8::int2, 2.5::float8::int8, 'Infinity'::float8::int8;
SELECT 1e19::float8::int8;
SELECT 'NaN'::float4::int4;
SELECT 1.5::float8::bool;
SELECT 1.5::float8::bytea;
SELECT '-0'::float8 = 0::float8, 'NaN'::float8 = 'NaN'::float8, 'NaN'::float8 > 'Infinity'::float8, '-0'::float8 < 0::float8;
SELECT 1.1::float4 = 1.1::float8, 1.5::float4 = 1.5::float8, 1::float8 = 1::int4;
