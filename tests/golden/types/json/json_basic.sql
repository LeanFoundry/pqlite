-- json (not jsonb): input and output, columns, to_json of scalar types and arrays, constructors, json_agg and json_object_agg, operators and simple functions.
SELECT '{"a": 1, "b": [true, null, "x"]}'::json, '  [1, 2.50, -3e2]  '::json, '"stré\n"'::json, 'null'::json, pg_typeof('1'::json);
SELECT '{"a":1}'::json::text, '[1,2]'::text::json;
CREATE TABLE doc (id int PRIMARY KEY, j json, t text, n numeric(6,2), d date, ts timestamp, b bool, arr int[]);
INSERT INTO doc VALUES
 (1, '{"name": "ann", "tags": ["a", "b"], "age": 30}', 'he said "hi"', 1.50, '2024-02-29', '2024-02-29 13:45:00.5', true, '{1,2}'),
 (2, '{"name": "bob", "tags": [], "age": null}', E'tab\there', -2.00, '1999-12-31', '1999-12-31 23:59:59', false, '{}'),
 (3, '[1, {"k": "v"}]', NULL, NULL, NULL, NULL, NULL, NULL);
SELECT id, j FROM doc ORDER BY id;
SELECT to_json(t), to_json(n), to_json(d), to_json(ts), to_json(b), to_json(arr), to_json(id) FROM doc ORDER BY id;
SELECT to_json('x'::text), to_json(NULL::text), to_json(1.0::float8), to_json('NaN'::float8), to_json(ARRAY['a', NULL]), to_json('{"x":1}'::json);
SELECT json_build_object('id', id, 'name', t, 'n', n, 'ok', b), json_build_array(id, t, NULL, arr) FROM doc ORDER BY id;
SELECT json_build_object(), json_build_array(), json_object('{a,1,b,2}'::text[]), json_object('{a,b}'::text[], '{1,2}'::text[]);
SELECT json_agg(id ORDER BY id DESC), json_agg(t ORDER BY id), json_agg(n ORDER BY id) FILTER (WHERE n > 0), json_object_agg(id, t ORDER BY id) FROM doc;
SELECT json_agg(j ORDER BY id) FROM doc;
SELECT json_agg(x) FROM (SELECT 1 AS x WHERE false) s;
SELECT b, json_agg(id ORDER BY id) FROM doc GROUP BY b ORDER BY b;
SELECT id, j -> 'name', j ->> 'name', j -> 'tags' -> 0, j #> '{tags,1}', j #>> '{tags,1}', j -> 1, j ->> 'missing' FROM doc ORDER BY id;
SELECT id, json_typeof(j), json_typeof(j -> 'age'), json_array_length(j -> 'tags') FROM doc WHERE id < 3 ORDER BY id;
SELECT json_array_length('[1,[2,3],{}]'), json_typeof('1.5'), json_typeof('"s"'), json_typeof('false'), json_typeof('null');
SELECT id FROM doc WHERE j ->> 'name' = 'ann';
SELECT json_strip_nulls('{"a":null,"b":{"c":null,"d":1},"e":[null]}');
-- Errors.
SELECT '{"a":'::json;
SELECT '{a:1}'::json;
SELECT json_build_object('a');
SELECT json_build_object(NULL, 1);
SELECT json_array_length('{}');
SELECT json_object('{a}'::text[]);
SELECT '1'::json = '1'::json;
DROP TABLE doc;
