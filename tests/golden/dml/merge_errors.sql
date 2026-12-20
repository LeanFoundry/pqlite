-- MERGE statements that parse analysis refuses, in the order that parse_merge.c checks them
CREATE TABLE mg_t (a integer, b varchar(5));
CREATE TABLE mg_s (a integer, c text);
CREATE SEQUENCE mg_seq;
-- WITH RECURSIVE and WHEN clauses that cannot be reached, which have no position
WITH RECURSIVE c AS (SELECT 1 AS a) MERGE INTO mg_t t USING c ON true WHEN MATCHED THEN DELETE;
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED THEN DELETE WHEN MATCHED THEN DO NOTHING;
MERGE INTO mg_t t USING mg_s s ON true WHEN NOT MATCHED THEN DO NOTHING WHEN NOT MATCHED THEN INSERT DEFAULT VALUES;
MERGE INTO mg_t t USING mg_s s ON true WHEN NOT MATCHED BY SOURCE THEN DELETE WHEN NOT MATCHED BY SOURCE AND t.a > 1 THEN DELETE;
-- the target and the source
MERGE INTO mg_seq t USING mg_s s ON true WHEN MATCHED THEN DELETE;
MERGE INTO nosuch t USING mg_s s ON true WHEN MATCHED THEN DELETE;
MERGE INTO mg_t t USING nosuch s ON true WHEN MATCHED THEN DELETE;
MERGE INTO mg_t t USING mg_t t ON true WHEN MATCHED THEN DELETE;
MERGE INTO mg_t USING mg_t ON true WHEN MATCHED THEN DELETE;
MERGE INTO mg_t t USING (SELECT t.a) s ON true WHEN MATCHED THEN DELETE;
-- the join condition
MERGE INTO mg_t t USING mg_s s ON t.nosuch = 1 WHEN MATCHED THEN DELETE;
MERGE INTO mg_t t USING mg_s s ON a = a WHEN MATCHED THEN DELETE;
MERGE INTO mg_t t USING mg_s s ON count(*) > 0 WHEN MATCHED THEN DELETE;
-- RETURNING and merge_action()
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED THEN DELETE RETURNING nosuch;
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED THEN DELETE RETURNING count(*);
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED THEN DELETE RETURNING generate_series(1, 2);
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED THEN UPDATE SET a = merge_action()::integer;
SELECT merge_action();
SELECT merge_action() FROM mg_t;
-- what each WHEN clause sees
MERGE INTO mg_t t USING mg_s s ON true WHEN NOT MATCHED BY SOURCE THEN UPDATE SET a = s.a;
MERGE INTO mg_t t USING mg_s s ON true WHEN NOT MATCHED BY SOURCE AND s.a > 0 THEN DELETE;
MERGE INTO mg_t t USING mg_s s ON true WHEN NOT MATCHED THEN INSERT (a) VALUES (t.a);
MERGE INTO mg_t t USING mg_s s ON true WHEN NOT MATCHED AND t.a > 0 THEN DO NOTHING;
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED AND count(*) > 0 THEN DELETE;
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED AND sum(t.a) OVER () > 0 THEN DELETE;
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED AND generate_series(1, 2) > 0 THEN DELETE;
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED AND t.xmin::text = '1' THEN DELETE;
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED THEN UPDATE SET a = t.xmin;
-- INSERT and UPDATE actions
MERGE INTO mg_t t USING mg_s s ON true WHEN NOT MATCHED THEN INSERT (a) VALUES (1, 2);
MERGE INTO mg_t t USING mg_s s ON true WHEN NOT MATCHED THEN INSERT (a, a) VALUES (1, 2);
MERGE INTO mg_t t USING mg_s s ON true WHEN NOT MATCHED THEN INSERT (nosuch) VALUES (1);
MERGE INTO mg_t t USING mg_s s ON true WHEN NOT MATCHED THEN INSERT VALUES (1, 'x', 3);
MERGE INTO mg_t t USING mg_s s ON true WHEN NOT MATCHED THEN INSERT (a) VALUES ('x');
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED THEN UPDATE SET a = 1, a = 2;
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED THEN UPDATE SET nosuch = 1;
MERGE INTO mg_t t USING mg_s s ON true WHEN MATCHED THEN UPDATE SET a = 'x';
MERGE INTO mg_t t USING mg_s s ON t.a = s.a WHEN MATCHED THEN UPDATE SET a = a;
MERGE INTO mg_t t USING mg_s s ON t.a = s.a WHEN MATCHED THEN UPDATE SET a = $1;
