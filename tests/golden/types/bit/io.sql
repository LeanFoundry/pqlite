-- bit and bit varying: literals, input and output, casts, typmod checks
select B'1010', X'1F', pg_typeof(B'1010'), B'', X'';
select '101'::bit(3), '101'::bit varying(5), '1'::bit, pg_typeof('1'::bit);
select '101'::bit;
select '101'::bit(4);
select '10101'::varbit(3);
select B'1x';
select X'1G';
select 5::bit(8), (-1)::bit(4), 5::bigint::bit(70), 255::bit(3);
select B'0101'::int4, B'11111111111111111111111111111111'::int4, B'1'::int8, B'1'::int4;
select '101'::text::bit(3), B'101'::text, B'101'::varchar;
select B'101'::bit(5), B'101'::varbit, B'10101'::bit(3);
select ARRAY[B'1', B'10'], pg_typeof(ARRAY[B'1']), '{101,010}'::bit(3)[];
select format_type(1560, 8), format_type(1562, 8), format_type(1562, -1);
select B'1'::bit(1)::int4, int4 '7'::bit(3)::int4, int8 '7'::bit(3)::int8, '7'::bit(3);
select mask::varbit(4), mask::bit(4), mask::bit varying from (values (B'00000001'::bit(8))) v(mask);
select B'100000000000000000000000000000000'::int4;
select 5::bit(0);
