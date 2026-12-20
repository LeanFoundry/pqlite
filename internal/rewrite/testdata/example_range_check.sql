SELECT relpages + 1, (relpages + 1) * 2, relnatts - 1::int2, relnatts + 1, relnatts::int4 * 3 FROM pg_class WHERE relnatts + 1::int2 > 5::int2 AND relname = 'pg_class'
