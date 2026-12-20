-- casts between boolean and other types
SELECT true::int4, false::int4, true::int2, true::int8;
SELECT 0::bool, 1::bool, 2::bool, (-1)::bool, 0::int2::bool, 5::int8::bool;
SELECT true::text, false::text, true::varchar, true::bpchar, true::char(1);
SELECT 'true'::text::bool, ' off '::varchar::bool, 'yes'::bpchar::bool;
SELECT 'maybe'::text::bool;
SELECT true::float8;
SELECT 1.5::float8::bool;
SELECT true::bytea;
