SELECT relname FROM pg_class WHERE relnatts IN (1, 2) AND relname = 'pg_am'::text AND reltuples >= 0::float8 AND relpages <= 5::int8
