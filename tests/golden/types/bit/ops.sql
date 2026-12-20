-- bit operators, comparison, functions, columns and the bit mask function of River's job states
select B'1' || B'01', B'1100' & B'1010', B'1100' | B'1010', B'1100' # B'1010', ~B'1100', B'1100' << 1, B'1100' >> 1, B'1100' << 9, B'1100' >> -1;
select B'11' & B'1';
select get_bit(B'1010', 0), get_bit(B'1010', 3), set_bit(B'1010', 0, 0), set_bit(B'1010', 3, 1);
select get_bit(B'1010', 4);
select set_bit(B'1010', 1, 2);
select length(B'10101'), bit_length(B'10101'), octet_length(B'10101'), bit_count(B'1011');
select B'101' = B'101', B'101' < B'11', B'1' < B'10', B'0' < B'00', B'1' <> B'1', B'01' < B'1';
select B'1' = '1'::varbit, B'101' || '0'::varbit, '1'::varbit || B'0';
select B'101' < ANY (ARRAY[B'11']), B'101' = ANY ('{101,111}'::bit(3)[]);
select B'1' IS DISTINCT FROM B'1', B'1' IS NOT DISTINCT FROM NULL::bit;
create table bt (id int, b bit(8), v varbit(5));
insert into bt values (1, B'10101010', B'101'), (2, X'FF', B''), (3, null, null);
insert into bt values (4, B'1', B'1');
insert into bt values (4, B'10101010', B'101010');
select * from bt order by b, id;
select * from bt where b = B'11111111';
select b::text, get_bit(b, 7) from bt where b is not null order by id;
select id from bt order by v;
select b, count(*) from bt group by b order by b;
select distinct b from bt order by 1 desc;
select array_agg(b order by id) from bt;
select id from bt where b in (B'10101010', B'00000000') order by 1;
select id from bt where b between B'00000000' and B'10101010' order by 1;
select pg_typeof(b), pg_typeof(v) from bt limit 1;
select attname, format_type(atttypid, atttypmod) from pg_attribute where attrelid = 'bt'::regclass and attnum > 0;
create unique index bt_b on bt(b);
insert into bt values (9, B'10101010', null);
update bt set b = set_bit(b, 0, 1) where id = 1;
select id, b from bt order by id;
CREATE TYPE jstate AS ENUM ('available', 'cancelled', 'completed');
CREATE FUNCTION jb_state_in_bitmask(bitmask BIT(8), state jstate) RETURNS boolean LANGUAGE SQL IMMUTABLE AS $$
    SELECT CASE state
        WHEN 'available' THEN get_bit(bitmask, 7)
        WHEN 'cancelled' THEN get_bit(bitmask, 6)
        WHEN 'completed' THEN get_bit(bitmask, 5)
    END >= 1;
$$;
SELECT jb_state_in_bitmask(B'10000000', 'available'), jb_state_in_bitmask(B'00000001', 'available'), jb_state_in_bitmask(B'00000010', 'cancelled');
CREATE TABLE jj (id int, state jstate, mask bit(8) DEFAULT B'00000000');
INSERT INTO jj (id, state, mask) VALUES (1, 'available', B'00000001'), (2, 'cancelled', B'00000010');
INSERT INTO jj (id, state) VALUES (3, 'completed');
SELECT id, mask, jb_state_in_bitmask(mask, state) FROM jj ORDER BY id;
SELECT id FROM jj WHERE get_bit(mask, 7) = 1;
