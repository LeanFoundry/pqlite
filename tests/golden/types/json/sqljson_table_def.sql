-- pg_get_viewdef, \sv, \d+ and pg_views.definition of views over JSON_TABLE.

CREATE VIEW jsonb_table_view2 AS
SELECT * FROM
	JSON_TABLE(
		jsonb 'null', 'lax $[*]' PASSING 1 + 2 AS a, json '"foo"' AS "b c"
		COLUMNS (
			"int" int PATH '$',
			"text" text PATH '$',
			"char(4)" char(4) PATH '$',
			"bool" bool PATH '$',
			"numeric" numeric PATH '$'));

CREATE VIEW jsonb_table_view3 AS
SELECT * FROM
	JSON_TABLE(
		jsonb 'null', 'lax $[*]' PASSING 1 + 2 AS a, json '"foo"' AS "b c"
		COLUMNS (
			js json PATH '$',
			jb jsonb PATH '$',
			jst text    FORMAT JSON  PATH '$',
			jsc char(4) FORMAT JSON  PATH '$',
			jsv varchar(4) FORMAT JSON  PATH '$'));

CREATE VIEW jsonb_table_view4 AS
SELECT * FROM
	JSON_TABLE(
		jsonb 'null', 'lax $[*]' PASSING 1 + 2 AS a, json '"foo"' AS "b c"
		COLUMNS (
            jsb jsonb   FORMAT JSON PATH '$',
            jsbq jsonb FORMAT JSON PATH '$' OMIT QUOTES,
            aaa int, -- implicit path '$."aaa"',
            aaa1 int PATH '$.aaa'));

CREATE VIEW jsonb_table_view5 AS
SELECT * FROM
	JSON_TABLE(
		jsonb 'null', 'lax $[*]' PASSING 1 + 2 AS a, json '"foo"' AS "b c"
		COLUMNS (
			exists1 bool EXISTS PATH '$.aaa',
			exists2 int EXISTS PATH '$.aaa' TRUE ON ERROR,
			exists3 text EXISTS PATH 'strict $.aaa' UNKNOWN ON ERROR));

CREATE VIEW jsonb_table_view6 AS
SELECT * FROM
	JSON_TABLE(
		jsonb 'null', 'lax $[*]' PASSING 1 + 2 AS a, json '"foo"' AS "b c"
		COLUMNS (
			js2 json PATH '$',
			jsb2w jsonb PATH '$' WITH WRAPPER,
			jsb2q jsonb PATH '$' OMIT QUOTES));

\sv jsonb_table_view2
\sv jsonb_table_view3
\sv jsonb_table_view4
\sv jsonb_table_view5
\sv jsonb_table_view6
SELECT pg_get_viewdef('jsonb_table_view2'::regclass, true);
SELECT pg_get_viewdef('jsonb_table_view5'::regclass);
SELECT definition FROM pg_views WHERE viewname = 'jsonb_table_view6';
\d+ jsonb_table_view4
DROP VIEW jsonb_table_view2, jsonb_table_view3, jsonb_table_view4, jsonb_table_view5, jsonb_table_view6;

-- PASSING with a sublink
CREATE VIEW jsonb_table_view_passing_sublink AS
SELECT *
FROM JSON_TABLE(
	jsonb '[1,2,3]',
	'$[*] ? (@ < $x)'
		PASSING (SELECT 3) AS x
		COLUMNS (a int PATH '$', b bool EXISTS PATH '$ ? (@ == $x - 1)')
	) jt;
\sv jsonb_table_view_passing_sublink
DROP VIEW jsonb_table_view_passing_sublink;

-- NESTED PATH, with generated and given path names
CREATE VIEW jsonb_table_view_nested AS
SELECT * FROM
	JSON_TABLE(
		jsonb 'null', 'lax $[*]' PASSING 1 + 2 AS a, json '"foo"' AS "b c"
		COLUMNS (
			id FOR ORDINALITY,
			NESTED PATH '$[1]' AS p1 COLUMNS (
				a1 int,
				NESTED PATH '$[*]' AS "p1 1" COLUMNS (
					a11 text
				),
				b1 text
			),
			NESTED PATH '$[2]' AS p2 COLUMNS (
				NESTED PATH '$[*]' AS "p2:1" COLUMNS (
					a21 text
				),
				NESTED PATH '$[*]' AS p22 COLUMNS (
					a22 text
				)
			)
		)
	);
\sv jsonb_table_view_nested
DROP VIEW jsonb_table_view_nested;

CREATE VIEW jt_unnamed AS
SELECT * FROM
	JSON_TABLE(
		jsonb '{"a": [{"b": [1, 2]}, {"b": [3]}], "c": [4]}', '$'
		COLUMNS (
			NESTED PATH '$.a[*]' COLUMNS (
				x int PATH '$.k' DEFAULT 5 ON EMPTY,
				NESTED PATH '$.b[*]' COLUMNS (y int PATH '$')
			),
			NESTED PATH '$.c[*]' AS named COLUMNS (z int PATH '$'),
			NESTED PATH '$.c[*]' COLUMNS (w int PATH '$')
		)
	) jt;
\sv jt_unnamed
SELECT * FROM jt_unnamed;
DROP VIEW jt_unnamed;

CREATE TABLE s (js jsonb);
CREATE OR REPLACE VIEW jsonb_table_view7 AS
SELECT sub.* FROM s,
	(values(23)) x(x),
	generate_series(13, 13) y,
	JSON_TABLE(js, '$' AS c1 PASSING x AS x, y AS y
	COLUMNS (
		xx1 int PATH '$.c',
		NESTED PATH '$.a.za[2]' COLUMNS (NESTED PATH '$.z22[*]' as z22 COLUMNS (c int PATH '$' WITHOUT WRAPPER OMIT QUOTES)),
		NESTED PATH '$.a.za[1]' COLUMNS (d json PATH '$ ? (@.z21[*] == ($"x" -1))' WITH WRAPPER),
		NESTED PATH '$.a.za[0]' COLUMNS (NESTED PATH '$.z1[*] ? (@ >= ($"x" -2))' as z1 COLUMNS (a int PATH '$' KEEP QUOTES)),
		NESTED PATH '$.a.za[1]' COLUMNS
			(NESTED PATH '$.z21[*] ? (@ >= ($"y" +121))' as z21 COLUMNS (b int PATH '$ ? (@ > ($"x" +111))' DEFAULT 0 ON EMPTY))
	)) sub;
\sv jsonb_table_view7
DROP VIEW jsonb_table_view7;

-- Default ON ERROR / ON EMPTY behavior is not printed
CREATE VIEW json_table_view8 AS SELECT * from JSON_TABLE('"a"', '$' COLUMNS (a text PATH '$'));
\sv json_table_view8;
CREATE VIEW json_table_view9 AS SELECT * from JSON_TABLE('"a"', '$' COLUMNS (a text PATH '$') ERROR ON ERROR);
\sv json_table_view9;
DROP VIEW json_table_view8, json_table_view9;
CREATE VIEW json_table_view8 AS SELECT * from JSON_TABLE('"a"', '$' COLUMNS (a text PATH '$') EMPTY ON ERROR);
\sv json_table_view8;
CREATE VIEW json_table_view9 AS SELECT * from JSON_TABLE('"a"', '$' COLUMNS (a text PATH '$') EMPTY ARRAY ON ERROR);
\sv json_table_view9;
DROP VIEW json_table_view8, json_table_view9;

-- Alias, column aliases, LATERAL, joins, columns of the table elsewhere in the query
INSERT INTO s VALUES ('[{"k": 1, "v": "x"}, {"k": 2}]');
CREATE VIEW jt_alias AS SELECT jt.k, jt.v FROM JSON_TABLE(jsonb '[{"k": 1, "v": "x"}]', '$[*]' COLUMNS (k int, v text)) AS jt (k, v);
\sv jt_alias
CREATE VIEW jt_alias2 AS SELECT a, b FROM JSON_TABLE(jsonb '[{"k": 1, "v": "x"}]', '$[*]' COLUMNS (k int, v text)) AS jt (a, b);
\sv jt_alias2
CREATE VIEW jt_alias3 AS SELECT * FROM JSON_TABLE(jsonb '[{"k": 1, "v": "x"}]', '$[*]' COLUMNS (k int, v text)) AS jt (a);
\sv jt_alias3
CREATE VIEW jt_noalias AS SELECT k, v FROM JSON_TABLE(jsonb '[{"k": 1, "v": "x"}]', '$[*]' COLUMNS (k int, v text));
\sv jt_noalias
CREATE VIEW jt_lat AS SELECT s.js, jt.* FROM s, JSON_TABLE(s.js, '$[*]' COLUMNS (k int PATH '$.k', v text PATH '$.v' DEFAULT 'none' ON EMPTY)) jt WHERE jt.k > 0;
\sv jt_lat
SELECT * FROM jt_lat ORDER BY k;
CREATE VIEW jt_left AS SELECT s.js, jt.* FROM s LEFT JOIN JSON_TABLE(s.js, '$[*]' COLUMNS (k int PATH '$.k' ERROR ON ERROR, v text PATH '$.v' ERROR ON EMPTY NULL ON ERROR)) jt ON true;
\sv jt_left
CREATE VIEW jt_two AS SELECT a.k, b.k AS k2 FROM JSON_TABLE(jsonb '[1]', '$[*]' COLUMNS (k int PATH '$')) a, JSON_TABLE(jsonb '[2]', '$[*]' COLUMNS (k int PATH '$')) b;
\sv jt_two
DROP VIEW jt_alias, jt_alias2, jt_alias3, jt_noalias, jt_lat, jt_left, jt_two;

-- ON ERROR and ON EMPTY of every kind, wrappers and quotes, types with a typmod
CREATE VIEW jt_opts AS SELECT * FROM JSON_TABLE(jsonb '[{"a": 1}]', 'strict $[*]' AS root PASSING 7 AS "Mix", 'x'::text AS t
	COLUMNS (
		i int PATH '$.a' ERROR ON EMPTY DEFAULT 9 ON ERROR,
		n numeric(8,2) PATH '$.a' DEFAULT 1.5 ON EMPTY,
		t varchar(5) PATH '$.t' NULL ON EMPTY ERROR ON ERROR,
		q text FORMAT JSON PATH '$.a' WITH CONDITIONAL WRAPPER,
		q2 jsonb PATH '$.a' WITH UNCONDITIONAL WRAPPER EMPTY ARRAY ON EMPTY,
		q3 jsonb PATH '$.a' EMPTY OBJECT ON ERROR,
		q4 text PATH '$.a' OMIT QUOTES,
		q5 text FORMAT JSON PATH '$.a' KEEP QUOTES,
		e1 bool EXISTS PATH '$.a' ERROR ON ERROR,
		e2 int EXISTS PATH '$.zz' UNKNOWN ON ERROR,
		ts timestamp(3) PATH '$.ts',
		"Quoted Col" int PATH '$."Quoted Col"',
		o FOR ORDINALITY
	) ERROR ON ERROR);
\sv jt_opts
SELECT pg_get_viewdef('jt_opts'::regclass, true);
DROP VIEW jt_opts;

-- The document and the path as expressions
CREATE VIEW jt_expr AS SELECT * FROM JSON_TABLE('{"a": [1, 2]}'::jsonb || '{"b": 3}'::jsonb, '$.a[*] ? (@ > $lo)' PASSING (SELECT count(*) FROM s) AS lo COLUMNS (x int PATH '$')) jt;
\sv jt_expr
CREATE VIEW jt_text AS SELECT * FROM JSON_TABLE('[1,2]', '$[*]' COLUMNS (x int PATH '$')) jt;
\sv jt_text
CREATE VIEW jt_sub AS SELECT * FROM (SELECT * FROM JSON_TABLE(jsonb '[1]', '$[*]' COLUMNS (x int PATH '$')) jt WHERE x > 0) sub, s;
\sv jt_sub
CREATE VIEW jt_outer AS SELECT (SELECT max(jt.x) FROM JSON_TABLE(s.js, '$[*]' COLUMNS (x int PATH '$.k')) jt) AS m FROM s;
\sv jt_outer
DROP VIEW jt_expr, jt_text, jt_sub, jt_outer;
DROP TABLE s;

-- An EXISTS column of a domain over integer is a JSON_TABLE column like any other
CREATE DOMAIN dint AS int CHECK (VALUE > 0);
CREATE VIEW jt_dom AS SELECT * FROM JSON_TABLE(jsonb '[1]', '$[*]' COLUMNS (a dint EXISTS PATH '$', b dint EXISTS PATH '$.x' ERROR ON ERROR, c int PATH '$'));
\sv jt_dom
SELECT * FROM jt_dom;
DROP VIEW jt_dom;
DROP DOMAIN dint;
