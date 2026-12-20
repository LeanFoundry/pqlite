-- casts between the integer types and to and from other types
SELECT 32767::int2::int4::int8, (-1)::int8::int4::int2, 70000::int4::int8;
SELECT 32768::int4::int2;
SELECT (-32769)::int4::int2;
SELECT 2147483648::int8::int4;
SELECT (-2147483649)::int8::int4;
SELECT 65536::int8::int2;
SELECT 5::int4::text, (-5)::int8::varchar, 5::int2::bpchar, 7::oid::text;
SELECT '12'::text::int4, ' 12 '::varchar::int8, '-7'::text::int2;
SELECT 'x'::text::int4;
SELECT '70000'::text::int2;
SELECT 5::int4::float8, 5::int8::float4, 16777217::int4::float4;
SELECT 2.5::float8::int4, 3.5::float8::int4, (-2.5)::float8::int4, 0.5::float4::int2;
SELECT 1e10::float8::int4;
SELECT 'NaN'::float8::int8;
SELECT 40000::float4::int2;
SELECT 5::oid::int8, 3000000000::int8::oid, (-1)::int4::oid;
SELECT (-1)::int8::oid;
SELECT 4294967296::int8::oid;
