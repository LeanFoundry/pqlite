-- json of whole rows: row_to_json and json_agg over a sub-select's row, as ORMs send them.
CREATE TABLE doc (id int PRIMARY KEY, t text, b bool, arr int[]);
INSERT INTO doc VALUES (1, 'he said "hi"', true, '{1,2}'), (2, NULL, false, '{}'), (3, 'c', NULL, NULL);
SELECT row_to_json(s) FROM (SELECT id, t, arr FROM doc WHERE id = 1) s;
SELECT json_agg(s ORDER BY s.id) FROM (SELECT id, b FROM doc) s;
SELECT row_to_json(d) FROM doc d ORDER BY id;
SELECT coalesce(json_agg(x ORDER BY x.id), '[]') FROM (SELECT id, t FROM doc WHERE id > 1) x;
SELECT d.id, (SELECT json_agg(y) FROM (SELECT d.id AS parent, v FROM unnest(d.arr) v) y) FROM doc d ORDER BY d.id;
DROP TABLE doc;
