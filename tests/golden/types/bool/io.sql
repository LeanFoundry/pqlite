-- boolean input spellings and output
SELECT 't'::bool, 'true'::bool, 'TRUE'::bool, 'tr'::bool, 'y'::bool, 'yes'::bool, 'on'::bool, '1'::bool;
SELECT 'f'::bool, 'false'::bool, 'FALSE'::bool, 'fa'::bool, 'n'::bool, 'no'::bool, 'off'::bool, 'of'::bool, '0'::bool;
SELECT '  true  '::bool, E'\ttrue\n'::bool, ' no'::bool;
SELECT NULL::bool, true AND NULL, false AND NULL, true OR NULL, NOT true;
SELECT true < false, false < true, true = true, 't'::bool > 'f'::bool;
SELECT pg_typeof('t'::bool), pg_typeof(true), boolsend(true), boolsend(false);
SELECT 'o'::bool;
SELECT 'ye s'::bool;
SELECT 'truee'::bool;
SELECT ''::bool;
SELECT '2'::bool;
SELECT '11'::bool;
SELECT 'tru e'::bool;
