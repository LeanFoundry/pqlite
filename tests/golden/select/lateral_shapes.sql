-- LATERAL sub-selects: column types through the join, join shapes, kinds of outer items, and PostgreSQL's errors
CREATE TABLE l3_g (grp text PRIMARY KEY, cap int);
CREATE TABLE l3_t (id int PRIMARY KEY, grp text, n int, f float8, b bytea, flag boolean, amt numeric(8,3), ts timestamp, tags text[]);
INSERT INTO l3_g VALUES ('a', 15), ('b', 100), ('c', 0);
INSERT INTO l3_t VALUES (1, 'a', 10, 1.5, '\x00ff', true, 1.250, '2024-01-01 10:00:00', '{x,y}'), (2, 'a', 20, -0.25, '\x', false, 20.000, '2024-01-02 00:00:00', '{}'), (3, 'b', NULL, NULL, NULL, NULL, NULL, NULL, NULL), (4, 'b', 40, 1e300, '\xdeadbeef', true, 0.001, '2024-03-01 12:30:45', '{z,x}');
-- column types
SELECT g.grp, s.* FROM l3_g g LEFT JOIN LATERAL (SELECT id, n, f, b, flag, amt, ts, tags FROM l3_t t WHERE t.grp = g.grp ORDER BY id DESC LIMIT 1) s ON true ORDER BY 1;
SELECT g.grp, s.* FROM l3_g g CROSS JOIN LATERAL (SELECT id, n, f, b, flag, amt, ts, tags FROM l3_t t WHERE t.grp = g.grp ORDER BY id LIMIT 1) s ORDER BY 1;
SELECT g.grp, s.n + 1 AS n1, s.f * 2 AS f2, s.amt + 1 AS amt1, NOT s.flag AS nf, s.tags[1] AS tag1, s.b IS NULL AS bnull FROM l3_g g LEFT JOIN LATERAL (SELECT * FROM l3_t t WHERE t.grp = g.grp ORDER BY id LIMIT 1) s ON true ORDER BY 1;
SELECT g.grp, s.id FROM l3_g g, LATERAL (SELECT id, amt, flag FROM l3_t t WHERE t.grp = g.grp) s WHERE s.amt > 1 AND s.flag ORDER BY 1, 2;
SELECT s.id, s.amt FROM l3_g g, LATERAL (SELECT id, amt FROM l3_t t WHERE t.grp = g.grp) s ORDER BY s.amt DESC NULLS LAST, s.id;
SELECT s.flag, count(*) FROM l3_g g, LATERAL (SELECT flag FROM l3_t t WHERE t.grp = g.grp) s GROUP BY s.flag ORDER BY 1;
SELECT pg_typeof(s.n), pg_typeof(s.amt), pg_typeof(s.tags), pg_typeof(s.b) FROM l3_g g, LATERAL (SELECT n, amt, tags, b FROM l3_t t WHERE t.grp = g.grp ORDER BY id LIMIT 1) s WHERE g.grp = 'a';
SELECT s.* FROM (VALUES (1)) v(x), LATERAL (SELECT '' AS e, 'q"\' AS q, NULL::int AS z, 9223372036854775807 AS big, -1::smallint AS neg, 0.1::float4 AS f4, v.x WHERE v.x = 1) s;
SELECT g.grp, s.amt, s.ts FROM l3_g g LEFT JOIN LATERAL (SELECT sum(amt) AS amt, max(ts) AS ts FROM l3_t t WHERE t.grp = g.grp) s ON true ORDER BY 1;
SELECT g.grp FROM l3_g g, LATERAL (SELECT FROM l3_t t WHERE t.grp = g.grp) s ORDER BY 1;
SELECT count(*) FROM l3_g g, LATERAL (SELECT 1 FROM l3_t t WHERE t.grp = g.grp) s;
SELECT g.grp, s.one FROM l3_g g LEFT JOIN LATERAL (SELECT 1 AS one WHERE g.cap > 10) s ON true ORDER BY 1;
-- join shapes
SELECT g.grp, s.id, t2.id AS next_id FROM l3_g g JOIN LATERAL (SELECT id FROM l3_t t WHERE t.grp = g.grp ORDER BY id LIMIT 1) s ON true JOIN l3_t t2 ON t2.id = s.id + 1 ORDER BY 1;
SELECT g.grp, s.id, t2.n FROM l3_g g LEFT JOIN LATERAL (SELECT id FROM l3_t t WHERE t.grp = g.grp ORDER BY id DESC LIMIT 1) s ON true LEFT JOIN l3_t t2 ON t2.id = s.id ORDER BY 1;
SELECT g.grp, t.id, s.d FROM l3_g g LEFT JOIN (l3_t t JOIN LATERAL (SELECT t.n * 2 AS d WHERE t.n IS NOT NULL) s ON true) ON t.grp = g.grp ORDER BY 1, 2;
SELECT g.grp, t.id, s.c FROM l3_g g JOIN l3_t t ON t.grp = g.grp LEFT JOIN LATERAL (SELECT count(*) AS c FROM l3_t x WHERE x.grp = g.grp AND x.id < t.id) s ON s.c > 0 ORDER BY 1, 2;
SELECT j.id, s.c FROM (l3_t t JOIN l3_g g USING (grp)) j, LATERAL (SELECT count(*) AS c FROM l3_t x WHERE x.grp = j.grp AND x.n <= j.cap) s ORDER BY 1;
SELECT t.id, tag, s.c FROM l3_t t, LATERAL unnest(t.tags) AS tag, LATERAL (SELECT count(*) AS c FROM l3_t x WHERE tag = ANY (x.tags)) s ORDER BY 1, 2;
SELECT g.grp, s.id FROM l3_g g, LATERAL (SELECT id FROM l3_t t ORDER BY abs(t.n - g.cap), id LIMIT 1) s ORDER BY 1;
-- the outer item is a view, a WITH item, a set operation, DISTINCT or a window
CREATE VIEW l3_v AS SELECT grp, count(*) AS cnt FROM l3_t GROUP BY grp;
SELECT v.grp, v.cnt, s.id FROM l3_v v LEFT JOIN LATERAL (SELECT id FROM l3_t t WHERE t.grp = v.grp ORDER BY n DESC NULLS LAST, id LIMIT 1) s ON true ORDER BY 1;
CREATE VIEW l3_top AS SELECT g.grp, s.id, s.n FROM l3_g g LEFT JOIN LATERAL (SELECT id, n FROM l3_t t WHERE t.grp = g.grp ORDER BY n DESC NULLS LAST, id LIMIT 1) s ON true;
SELECT * FROM l3_top ORDER BY 1;
SELECT g.cap, v.id FROM l3_g g JOIN l3_top v ON v.grp = g.grp ORDER BY 1;
WITH c AS (SELECT grp FROM l3_g WHERE cap > 0) SELECT c.grp, s.m FROM c, LATERAL (SELECT max(n) AS m FROM l3_t t WHERE t.grp = c.grp) s ORDER BY 1;
SELECT u.grp, s.m FROM (SELECT 'a' AS grp UNION ALL SELECT 'zz') u LEFT JOIN LATERAL (SELECT min(n) AS m FROM l3_t t WHERE t.grp = u.grp) s ON true ORDER BY 1;
SELECT d.grp, s.ids FROM (SELECT DISTINCT grp FROM l3_t) d, LATERAL (SELECT array_agg(id ORDER BY id) AS ids FROM l3_t t WHERE t.grp = d.grp) s ORDER BY 1;
SELECT x.grp, x.rn, s.cap FROM (SELECT grp, row_number() OVER (ORDER BY id) AS rn FROM l3_t) x JOIN LATERAL (SELECT cap FROM l3_g g WHERE g.grp = x.grp AND x.rn % 2 = 1) s ON true ORDER BY 2;
-- comma items that are joins
SELECT g.grp, s.m, t2.id FROM l3_g g, LATERAL (SELECT max(n) AS m FROM l3_t t WHERE t.grp = g.grp) s LEFT JOIN l3_t t2 ON t2.n = s.m ORDER BY 1;
SELECT g.grp, t.id, s.above FROM l3_g g, l3_t t JOIN LATERAL (SELECT t.n > g.cap AS above WHERE t.grp = g.grp) s ON true ORDER BY 1, 2;
SELECT g.grp, t.id, s.c FROM l3_g g, l3_t t LEFT JOIN LATERAL (SELECT count(*) AS c FROM l3_t x WHERE x.grp = g.grp AND x.id < t.id) s ON true WHERE t.grp = g.grp ORDER BY 1, 2;
-- PostgreSQL's errors
SELECT * FROM l3_g g, (SELECT g.cap) s;
SELECT * FROM l3_g g RIGHT JOIN LATERAL (SELECT g.cap) s ON true;
UPDATE l3_t SET n = s.c FROM LATERAL (SELECT cap AS c FROM l3_g WHERE l3_g.grp = l3_t.grp) s;
SELECT * FROM l3_g g, LATERAL (SELECT max(g.cap) FROM l3_t) s;
