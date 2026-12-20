-- errors of operator resolution: message, hint and cursor position
SET search_path = pg_catalog;
SELECT 1::int2 + 1::oid;
SELECT 1::oid + 1::int4;
SELECT 1::oid + 1::oid;
SELECT '1' + '2';
SELECT 1 + true;
SELECT true = 1;
SELECT 1 || 2;
SELECT 'a' < 1;
SELECT 1 < 'a';
SELECT - 'a';
SELECT - '1';
SELECT ~ '1';
SELECT @ 'x';
SELECT 1 + NULL::text;
SELECT 1 !!! 2;
SELECT 1 OPERATOR(nosuch.+) 2;
SELECT 1 OPERATOR(pg_catalog.+) 2;
SELECT 1 +
  true;
SELECT relfrozenxid < relfrozenxid FROM pg_class WHERE false;
SELECT relname + 1 FROM pg_class WHERE false;
SELECT 1 + 2 * 'a';
SELECT 1 AND true;
SELECT NOT 1;
SELECT NOT 'a';
SELECT true AND 'a';
SELECT 1 IS TRUE;
