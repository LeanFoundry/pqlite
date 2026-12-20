-- ORDER BY, DISTINCT and DISTINCT ON over fixed initdb catalogs
SET search_path = pg_catalog;
SELECT amname FROM pg_am ORDER BY amname;
SELECT amname AS n FROM pg_am ORDER BY n DESC;
SELECT amname, amtype FROM pg_am ORDER BY 2, 1;
SELECT amname FROM pg_am ORDER BY length(amname), amname USING >;
SELECT lanname FROM pg_language WHERE lanname <> 'plpgsql' ORDER BY lanpltrusted NULLS FIRST, lanname;
SELECT DISTINCT amtype FROM pg_am ORDER BY amtype;
SELECT DISTINCT ON (amtype) amtype, amname FROM pg_am ORDER BY amtype, amname;
SELECT amname FROM pg_am ORDER BY 3;
SELECT amname FROM pg_am ORDER BY 'x';
SELECT DISTINCT amtype FROM pg_am ORDER BY amname;
SELECT DISTINCT ON (amname) amtype FROM pg_am ORDER BY amtype;
SELECT amname FROM pg_am ORDER BY amname USING @@;
SELECT oid, amname FROM pg_am ORDER BY amname OFFSET 2 LIMIT 3;
SELECT amname FROM pg_am ORDER BY amname FETCH FIRST 2 ROWS WITH TIES;
