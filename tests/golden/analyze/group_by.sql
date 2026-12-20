-- GROUP BY, HAVING and aggregates over fixed initdb catalogs
SET search_path = pg_catalog;
SELECT amtype, count(*) FROM pg_am GROUP BY amtype ORDER BY amtype;
SELECT amtype AS t, count(*) AS n FROM pg_am GROUP BY t HAVING count(*) > 1 ORDER BY 1;
SELECT count(*), count(DISTINCT amtype), min(amname), max(amname) FROM pg_am;
SELECT string_agg(amname, ',' ORDER BY amname) FROM pg_am;
SELECT count(*) FILTER (WHERE amtype = 'i') FROM pg_am;
SELECT length(amname), count(*) FROM pg_am GROUP BY length(amname) ORDER BY 1;
SELECT count(*) FROM pg_am HAVING count(*) > 0;
SELECT amname FROM pg_am GROUP BY amtype;
SELECT amtype, amname FROM pg_am GROUP BY 1;
SELECT count(*) FROM pg_am WHERE count(*) > 1;
SELECT count(count(*)) FROM pg_am;
SELECT amname FROM pg_am GROUP BY 5;
SELECT count(*) FROM pg_am GROUP BY count(*);
SELECT string_agg(DISTINCT amname, ',' ORDER BY amtype) FROM pg_am;
SELECT lanname, (SELECT count(*) FROM pg_am WHERE amname > lanname) FROM pg_language WHERE lanname <> 'plpgsql' GROUP BY lanname ORDER BY 1;
SELECT lanpltrusted FROM pg_language l GROUP BY lanpltrusted HAVING (SELECT l.lanname) IS NULL;
