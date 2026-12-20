-- errors of column and table references: message, detail, hint and cursor position
SET search_path = pg_catalog;
SELECT amnam FROM pg_am;
SELECT a.amnam FROM pg_am a;
SELECT amname FROM pg_am a WHERE pg_am.amname = 'btree';
SELECT x.amname FROM pg_am a;
SELECT oid FROM pg_am, pg_language;
SELECT amname FROM pg_am a, (SELECT oid FROM pg_language WHERE amname = 'x') l;
SELECT lanname FROM pg_language l, (SELECT 1 FROM pg_am WHERE amname = lanname) s;
SELECT 1 FROM pg_am a, pg_am a;
SELECT 1 FROM nosuch;
SELECT 1 FROM nosuch.pg_am;
SELECT 1 FROM pg_am a(v, w, x, y, z);
SELECT 1 FROM pg_am JOIN pg_language USING (nosuch);
SELECT 1 FROM pg_am JOIN pg_language USING (oid, oid);
SELECT 1 FROM pg_am a JOIN pg_language l ON a.oid = l.oid JOIN pg_am b USING (oid);
SELECT *;
SELECT amname FROM pg_am LIMIT amname;
