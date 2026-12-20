-- json of whole rows, more sources and sinks: column aliases, CTE, VALUES, d.*, to_json, pretty flag, nesting.
CREATE TABLE doc (id int PRIMARY KEY, t text, n numeric, ts timestamp);
INSERT INTO doc VALUES (1, 'a', 1.50, '2026-01-02 03:04:05'), (2, NULL, NULL, NULL);
SELECT row_to_json(d) FROM doc AS d (k, v) ORDER BY k;
SELECT row_to_json(d.*) FROM doc d WHERE id = 1;
SELECT to_json(s) FROM (SELECT id, t FROM doc) s ORDER BY s.id;
SELECT row_to_json(s, true) FROM (SELECT id, t FROM doc WHERE id = 1) s;
SELECT row_to_json(s, false) FROM (SELECT id, t FROM doc WHERE id = 1) s;
WITH c AS (SELECT id, n FROM doc) SELECT json_agg(c ORDER BY c.id) FROM c;
SELECT json_agg(v ORDER BY v.a) FROM (VALUES (2, 'y'), (1, 'x')) v (a, b);
SELECT json_agg(v ORDER BY v.column1) FROM (VALUES (2, 'y'), (1, 'x')) v;
SELECT json_build_object('r', s, 'k', s.id) FROM (SELECT id, ts FROM doc) s ORDER BY s.id;
SELECT json_build_array(s) FROM (SELECT id FROM doc WHERE id = 2) s;
SELECT count(s), json_agg(s) FILTER (WHERE s.t IS NOT NULL) FROM (SELECT id, t FROM doc) s;
SELECT pg_typeof(d), pg_typeof(s) FROM doc d, (SELECT 1 AS one) s WHERE d.id = 1;
SELECT row_to_json(o) FROM (SELECT d.id, (SELECT row_to_json(i) FROM (SELECT d.t AS inner_t) i) AS sub FROM doc d) o ORDER BY o.id;
SELECT json_agg(s) FROM (SELECT id FROM doc WHERE id > 5) s;
SELECT json_object_agg(s.id, s ORDER BY s.id) FROM (SELECT id, t FROM doc) s;
DROP TABLE doc;
