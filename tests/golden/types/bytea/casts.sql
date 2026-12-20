-- casts to and from bytea
SELECT 'abc'::bytea::text, '\x616263'::bytea::text, '\x00'::bytea::text, '\xff'::bytea::varchar;
SELECT '\x616263'::bytea::bpchar || '|', '\x'::bytea::text = '';
SELECT 'abc'::text::bytea, 'é'::varchar::bytea, 'ab'::bpchar::bytea, 'x'::name::bytea;
SELECT '\x6162'::bytea::name, '\x0a'::bytea::text;
SELECT '\x00'::bytea::int4;
SELECT 1::int4::bytea;
SELECT '\x01'::bytea::bool;
SELECT '\x01'::bytea::float8;
SELECT '\x00'::bytea::oid;
SELECT '\xc3'::bytea::text;
SELECT '\xc328'::bytea::varchar;
SELECT '\x6100'::bytea::text;
SELECT '\xe282'::bytea::text;
SELECT '\x00'::bytea::name;
