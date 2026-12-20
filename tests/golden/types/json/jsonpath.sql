-- jsonpath input and canonical output: the cases of the regression files jsonpath and jsonpath_encoding, the token a syntax error names, like_regex, storage and arrays.
--jsonpath io

select ''::jsonpath;
select '$'::jsonpath;
select 'strict $'::jsonpath;
select 'lax $'::jsonpath;
select '$.a'::jsonpath;
select '$.a.v'::jsonpath;
select '$.a.*'::jsonpath;
select '$.*[*]'::jsonpath;
select '$.a[*]'::jsonpath;
select '$.a[*][*]'::jsonpath;
select '$[*]'::jsonpath;
select '$[0]'::jsonpath;
select '$[*][0]'::jsonpath;
select '$[*].a'::jsonpath;
select '$[*][0].a.b'::jsonpath;
select '$.a.**.b'::jsonpath;
select '$.a.**{2}.b'::jsonpath;
select '$.a.**{2 to 2}.b'::jsonpath;
select '$.a.**{2 to 5}.b'::jsonpath;
select '$.a.**{0 to 5}.b'::jsonpath;
select '$.a.**{5 to last}.b'::jsonpath;
select '$.a.**{last}.b'::jsonpath;
select '$.a.**{last to 5}.b'::jsonpath;
select '$+1'::jsonpath;
select '$-1'::jsonpath;
select '$--+1'::jsonpath;
select '$.a/+-1'::jsonpath;
select '1 * 2 + 4 % -3 != false'::jsonpath;

select '"\b\f\r\n\t\v\"\''\\"'::jsonpath;
select '"\x50\u0067\u{53}\u{051}\u{00004C}"'::jsonpath;
select '$.foo\x50\u0067\u{53}\u{051}\u{00004C}\t\"bar'::jsonpath;
select '"\z"'::jsonpath;  -- unrecognized escape is just the literal char

select '$.g ? ($.a == 1)'::jsonpath;
select '$.g ? (@ == 1)'::jsonpath;
select '$.g ? (@.a == 1)'::jsonpath;
select '$.g ? (@.a == 1 || @.a == 4)'::jsonpath;
select '$.g ? (@.a == 1 && @.a == 4)'::jsonpath;
select '$.g ? (@.a == 1 || @.a == 4 && @.b == 7)'::jsonpath;
select '$.g ? (@.a == 1 || !(@.a == 4) && @.b == 7)'::jsonpath;
select '$.g ? (@.a == 1 || !(@.x >= 123 || @.a == 4) && @.b == 7)'::jsonpath;
select '$.g ? (@.x >= @[*]?(@.a > "abc"))'::jsonpath;
select '$.g ? ((@.x >= 123 || @.a == 4) is unknown)'::jsonpath;
select '$.g ? (exists (@.x))'::jsonpath;
select '$.g ? (exists (@.x ? (@ == 14)))'::jsonpath;
select '$.g ? ((@.x >= 123 || @.a == 4) && exists (@.x ? (@ == 14)))'::jsonpath;
select '$.g ? (+@.x >= +-(+@.a + 2))'::jsonpath;

select '$a'::jsonpath;
select '$a.b'::jsonpath;
select '$a[*]'::jsonpath;
select '$.g ? (@.zip == $zip)'::jsonpath;
select '$.a[1,2, 3 to 16]'::jsonpath;
select '$.a[$a + 1, ($b[*]) to -($[0] * 2)]'::jsonpath;
select '$.a[$.a.size() - 3]'::jsonpath;
select 'last'::jsonpath;
select '"last"'::jsonpath;
select '$.last'::jsonpath;
select '$ ? (last > 0)'::jsonpath;
select '$[last]'::jsonpath;
select '$[$[0] ? (last > 0)]'::jsonpath;

select 'null.type()'::jsonpath;
select '1.type()'::jsonpath;
select '(1).type()'::jsonpath;
select '1.2.type()'::jsonpath;
select '"aaa".type()'::jsonpath;
select 'true.type()'::jsonpath;
select '$.double().floor().ceiling().abs()'::jsonpath;
select '$.keyvalue().key'::jsonpath;
select '$.datetime()'::jsonpath;
select '$.datetime("datetime template")'::jsonpath;
select '$.bigint().integer().number().decimal()'::jsonpath;
select '$.boolean()'::jsonpath;
select '$.date()'::jsonpath;
select '$.decimal(4,2)'::jsonpath;
select '$.string()'::jsonpath;
select '$.time()'::jsonpath;
select '$.time(6)'::jsonpath;
select '$.time_tz()'::jsonpath;
select '$.time_tz(4)'::jsonpath;
select '$.timestamp()'::jsonpath;
select '$.timestamp(2)'::jsonpath;
select '$.timestamp_tz()'::jsonpath;
select '$.timestamp_tz(0)'::jsonpath;

select '$ ? (@ starts with "abc")'::jsonpath;
select '$ ? (@ starts with $var)'::jsonpath;

select '$ ? (@ like_regex "(invalid pattern")'::jsonpath;
select '$ ? (@ like_regex "pattern")'::jsonpath;
select '$ ? (@ like_regex "pattern" flag "")'::jsonpath;
select '$ ? (@ like_regex "pattern" flag "i")'::jsonpath;
select '$ ? (@ like_regex "pattern" flag "is")'::jsonpath;
select '$ ? (@ like_regex "pattern" flag "isim")'::jsonpath;
select '$ ? (@ like_regex "pattern" flag "xsms")'::jsonpath;
select '$ ? (@ like_regex "pattern" flag "q")'::jsonpath;
select '$ ? (@ like_regex "pattern" flag "iq")'::jsonpath;
select '$ ? (@ like_regex "pattern" flag "smixq")'::jsonpath;
select '$ ? (@ like_regex "pattern" flag "a")'::jsonpath;

select '$ < 1'::jsonpath;
select '($ < 1) || $.a.b <= $x'::jsonpath;
select '@ + 1'::jsonpath;

select '($).a.b'::jsonpath;
select '($.a.b).c.d'::jsonpath;
select '($.a.b + -$.x.y).c.d'::jsonpath;
select '(-+$.a.b).c.d'::jsonpath;
select '1 + ($.a.b + 2).c.d'::jsonpath;
select '1 + ($.a.b > 2).c.d'::jsonpath;
select '($)'::jsonpath;
select '(($))'::jsonpath;
select '((($ + 1)).a + ((2)).b ? ((((@ > 1)) || (exists(@.c)))))'::jsonpath;

select '$ ? (@.a < 1)'::jsonpath;
select '$ ? (@.a < -1)'::jsonpath;
select '$ ? (@.a < +1)'::jsonpath;
select '$ ? (@.a < .1)'::jsonpath;
select '$ ? (@.a < -.1)'::jsonpath;
select '$ ? (@.a < +.1)'::jsonpath;
select '$ ? (@.a < 0.1)'::jsonpath;
select '$ ? (@.a < -0.1)'::jsonpath;
select '$ ? (@.a < +0.1)'::jsonpath;
select '$ ? (@.a < 10.1)'::jsonpath;
select '$ ? (@.a < -10.1)'::jsonpath;
select '$ ? (@.a < +10.1)'::jsonpath;
select '$ ? (@.a < 1e1)'::jsonpath;
select '$ ? (@.a < -1e1)'::jsonpath;
select '$ ? (@.a < +1e1)'::jsonpath;
select '$ ? (@.a < .1e1)'::jsonpath;
select '$ ? (@.a < -.1e1)'::jsonpath;
select '$ ? (@.a < +.1e1)'::jsonpath;
select '$ ? (@.a < 0.1e1)'::jsonpath;
select '$ ? (@.a < -0.1e1)'::jsonpath;
select '$ ? (@.a < +0.1e1)'::jsonpath;
select '$ ? (@.a < 10.1e1)'::jsonpath;
select '$ ? (@.a < -10.1e1)'::jsonpath;
select '$ ? (@.a < +10.1e1)'::jsonpath;
select '$ ? (@.a < 1e-1)'::jsonpath;
select '$ ? (@.a < -1e-1)'::jsonpath;
select '$ ? (@.a < +1e-1)'::jsonpath;
select '$ ? (@.a < .1e-1)'::jsonpath;
select '$ ? (@.a < -.1e-1)'::jsonpath;
select '$ ? (@.a < +.1e-1)'::jsonpath;
select '$ ? (@.a < 0.1e-1)'::jsonpath;
select '$ ? (@.a < -0.1e-1)'::jsonpath;
select '$ ? (@.a < +0.1e-1)'::jsonpath;
select '$ ? (@.a < 10.1e-1)'::jsonpath;
select '$ ? (@.a < -10.1e-1)'::jsonpath;
select '$ ? (@.a < +10.1e-1)'::jsonpath;
select '$ ? (@.a < 1e+1)'::jsonpath;
select '$ ? (@.a < -1e+1)'::jsonpath;
select '$ ? (@.a < +1e+1)'::jsonpath;
select '$ ? (@.a < .1e+1)'::jsonpath;
select '$ ? (@.a < -.1e+1)'::jsonpath;
select '$ ? (@.a < +.1e+1)'::jsonpath;
select '$ ? (@.a < 0.1e+1)'::jsonpath;
select '$ ? (@.a < -0.1e+1)'::jsonpath;
select '$ ? (@.a < +0.1e+1)'::jsonpath;
select '$ ? (@.a < 10.1e+1)'::jsonpath;
select '$ ? (@.a < -10.1e+1)'::jsonpath;
select '$ ? (@.a < +10.1e+1)'::jsonpath;

-- numeric literals

select '0'::jsonpath;
select '00'::jsonpath;
select '0755'::jsonpath;
select '0.0'::jsonpath;
select '0.000'::jsonpath;
select '0.000e1'::jsonpath;
select '0.000e2'::jsonpath;
select '0.000e3'::jsonpath;
select '0.0010'::jsonpath;
select '0.0010e-1'::jsonpath;
select '0.0010e+1'::jsonpath;
select '0.0010e+2'::jsonpath;
select '.001'::jsonpath;
select '.001e1'::jsonpath;
select '1.'::jsonpath;
select '1.e1'::jsonpath;
select '1a'::jsonpath;
select '1e'::jsonpath;
select '1.e'::jsonpath;
select '1.2a'::jsonpath;
select '1.2e'::jsonpath;
select '1.2.e'::jsonpath;
select '(1.2).e'::jsonpath;
select '1e3'::jsonpath;
select '1.e3'::jsonpath;
select '1.e3.e'::jsonpath;
select '1.e3.e4'::jsonpath;
select '1.2e3'::jsonpath;
select '1.2e3a'::jsonpath;
select '1.2.e3'::jsonpath;
select '(1.2).e3'::jsonpath;
select '1..e'::jsonpath;
select '1..e3'::jsonpath;
select '(1.).e'::jsonpath;
select '(1.).e3'::jsonpath;
select '1?(2>3)'::jsonpath;

-- nondecimal
select '0b100101'::jsonpath;
select '0o273'::jsonpath;
select '0x42F'::jsonpath;

-- error cases
select '0b'::jsonpath;
select '1b'::jsonpath;
select '0b0x'::jsonpath;

select '0o'::jsonpath;
select '1o'::jsonpath;
select '0o0x'::jsonpath;

select '0x'::jsonpath;
select '1x'::jsonpath;
select '0x0y'::jsonpath;

-- underscores
select '1_000_000'::jsonpath;
select '1_2_3'::jsonpath;
select '0x1EEE_FFFF'::jsonpath;
select '0o2_73'::jsonpath;
select '0b10_0101'::jsonpath;

select '1_000.000_005'::jsonpath;
select '1_000.'::jsonpath;
select '.000_005'::jsonpath;
select '1_000.5e0_1'::jsonpath;

-- error cases
select '_100'::jsonpath;
select '100_'::jsonpath;
select '100__000'::jsonpath;

select '_1_000.5'::jsonpath;
select '1_000_.5'::jsonpath;
select '1_000._5'::jsonpath;
select '1_000.5_'::jsonpath;
select '1_000.5e_1'::jsonpath;

-- underscore after prefix not allowed in JavaScript (but allowed in SQL)
select '0b_10_0101'::jsonpath;
select '0o_273'::jsonpath;
select '0x_42F'::jsonpath;

-- checks for double-quoted values

-- basic unicode input
SELECT '"\u"'::jsonpath;		-- ERROR, incomplete escape
SELECT '"\u00"'::jsonpath;		-- ERROR, incomplete escape
SELECT '"\u000g"'::jsonpath;	-- ERROR, g is not a hex digit
SELECT '"\u0000"'::jsonpath;	-- OK, legal escape
SELECT '"\uaBcD"'::jsonpath;	-- OK, uppercase and lower case both OK

-- handling of unicode surrogate pairs
select '"\ud83d\ude04\ud83d\udc36"'::jsonpath as correct_in_utf8;
select '"\ud83d\ud83d"'::jsonpath; -- 2 high surrogates in a row
select '"\ude04\ud83d"'::jsonpath; -- surrogates in wrong order
select '"\ud83dX"'::jsonpath; -- orphan high surrogate
select '"\ude04X"'::jsonpath; -- orphan low surrogate

--handling of simple unicode escapes
select '"the Copyright \u00a9 sign"'::jsonpath as correct_in_utf8;
select '"dollar \u0024 character"'::jsonpath as correct_everywhere;
select '"dollar \\u0024 character"'::jsonpath as not_an_escape;
select '"null \u0000 escape"'::jsonpath as not_unescaped;
select '"null \\u0000 escape"'::jsonpath as not_an_escape;

-- checks for quoted key names

-- basic unicode input
SELECT '$."\u"'::jsonpath;		-- ERROR, incomplete escape
SELECT '$."\u00"'::jsonpath;	-- ERROR, incomplete escape
SELECT '$."\u000g"'::jsonpath;	-- ERROR, g is not a hex digit
SELECT '$."\u0000"'::jsonpath;	-- OK, legal escape
SELECT '$."\uaBcD"'::jsonpath;	-- OK, uppercase and lower case both OK

-- handling of unicode surrogate pairs
select '$."\ud83d\ude04\ud83d\udc36"'::jsonpath as correct_in_utf8;
select '$."\ud83d\ud83d"'::jsonpath; -- 2 high surrogates in a row
select '$."\ude04\ud83d"'::jsonpath; -- surrogates in wrong order
select '$."\ud83dX"'::jsonpath; -- orphan high surrogate
select '$."\ude04X"'::jsonpath; -- orphan low surrogate

--handling of simple unicode escapes
select '$."the Copyright \u00a9 sign"'::jsonpath as correct_in_utf8;
select '$."dollar \u0024 character"'::jsonpath as correct_everywhere;
select '$."dollar \\u0024 character"'::jsonpath as not_an_escape;
select '$."null \u0000 escape"'::jsonpath as not_unescaped;
select '$."null \\u0000 escape"'::jsonpath as not_an_escape;

-- test non-error-throwing API (the errors that pg_input_is_valid raises are numeric_in and pg_strtoint32)
SELECT str AS jsonpath, pg_input_is_valid(str, 'jsonpath') AS ok
FROM unnest(ARRAY['$ ? (@ like_regex "pattern" flag "smixq")'::text,
                  '$ ? (@ like_regex "pattern" flag "a")',
                  '@ + 1', '00', '1a', '', '$.', '$ ? (@ like_regex "(")', '"\u0000"', '$.a[last]', 'last',
                  '$ ? (@ like_regex "a" flag "x")', '$ ? (@ like_regex "a" flag "xq")']) str;
SELECT pg_input_is_valid('$ ? (@ > 1e1000000)', 'jsonpath');
SELECT pg_input_is_valid('$.**{2147483648}', 'jsonpath');
SELECT pg_input_is_valid('$.a.b.c.d', 'jsonpath'), pg_input_is_valid('strict', 'jsonpath');
SELECT '$ ? (@ > 1e1000000)'::jsonpath;
SELECT '$.**{2147483648}'::jsonpath;

-- the token that a syntax error names
SELECT '$.a b'::jsonpath;
SELECT '$ ? (@.a == 1 b)'::jsonpath;
SELECT '$ ? (@ == 1 2)'::jsonpath;
SELECT '1abc'::jsonpath;
SELECT '$ ? (@ == 0x)'::jsonpath;
SELECT '$ ? (@ == 0b2)'::jsonpath;
SELECT '$ ? (@ == 1.e)'::jsonpath;
SELECT '$ ? (@ == 1e+)'::jsonpath;
SELECT '$ ? (@ == 12abc)'::jsonpath;
SELECT '$.a-b'::jsonpath;
SELECT '$.a - b'::jsonpath;
SELECT '$ ? (@ == "a" "b")'::jsonpath;
SELECT '$ ? (@ == "a'::jsonpath;
SELECT '$ /* open'::jsonpath;
SELECT '$ /* x */ . /* y */ a'::jsonpath;
SELECT '$.é'::jsonpath, '$.a€'::jsonpath, '$.😀'::jsonpath;
SELECT '$ ? (@ == 1 ?'::jsonpath;
SELECT '$ ? (@ ! 1)'::jsonpath;
SELECT '$ ? (@ = 1)'::jsonpath;
SELECT '$ ? (@ & 1)'::jsonpath;
SELECT '$ ? (@ | 1)'::jsonpath;
SELECT '$ ? (@ <> 1 && @ != 2 || !(@ < 3))'::jsonpath;
SELECT '$ ? (!(@ == 1) is unknown)'::jsonpath;
SELECT '$ ? (!@ == 1)'::jsonpath;
SELECT '$ ? ((@ == 1))'::jsonpath;
SELECT '($.a + 1) * 2'::jsonpath;
SELECT '-(1 + 2) % 3 / 4'::jsonpath;
SELECT '- - 1'::jsonpath, '+ + 1'::jsonpath, '-(-1)'::jsonpath;
SELECT '$.a ? (@ starts with "x")'::jsonpath;
SELECT '$.a ? (@ starts with $v)'::jsonpath;
SELECT '$.a ? (@ starts with 1)'::jsonpath;
SELECT '$.a.decimal(5, 2).decimal(3).decimal()'::jsonpath;
SELECT '$.a.decimal(1, 2, 3)'::jsonpath;
SELECT '$.a.decimal(1000, 2)'::jsonpath;
SELECT '$.a.datetime("YYYY").datetime().date().time(3).timestamp_tz(0)'::jsonpath;
SELECT '$.a.datetime(1)'::jsonpath;
SELECT '$.a.time_tz(1).time(1).timestamp(1)'::jsonpath;
SELECT '$.a.keyvalue().type().size().abs().floor().ceiling().double().number().string().boolean().bigint().integer().len()'::jsonpath;
SELECT '$.a.integer().bigint().boolean().number().string()'::jsonpath;
SELECT '$[1, 2 to 3, last - 1, $.x]'::jsonpath;
SELECT '$[1 to]'::jsonpath;
SELECT '$[*][*]?(@ > 1)'::jsonpath;
SELECT '$.**.a.**{2}.**{2 to 3}.**{last}.**{2 to last}.**{last to 5}'::jsonpath;
SELECT '$.**{}'::jsonpath;
SELECT '$ ? (exists(@.a) && @.b == null && @.c == true || @.d == false)'::jsonpath;
SELECT '$ ? ((@.a > 1) is unknown)'::jsonpath;
SELECT '$ ? ((@.a) is unknown)'::jsonpath;
SELECT '$ ? (@.a is unknown)'::jsonpath;
SELECT '$ ? (exists(@.a ? (@ > 1)))'::jsonpath;
SELECT '$ ? (@ like_regex "^a.*b$" flag "i")'::jsonpath;
SELECT '$ ? (@ like_regex "a" flag "ismq")'::jsonpath;
SELECT '$ ? (@ like_regex "a" flag "")'::jsonpath;
SELECT '$ ? (@ like_regex "(" )'::jsonpath;
SELECT '$ ? (@ like_regex "a)" )'::jsonpath;
SELECT '$ ? (@ like_regex "[a" )'::jsonpath;
SELECT '$ ? (@ like_regex "a{2,1}" )'::jsonpath;
SELECT '$ ? (@ like_regex "*a" )'::jsonpath;
SELECT '$ ? (@ like_regex "a**" )'::jsonpath;
SELECT '$ ? (@ like_regex "\\" )'::jsonpath;
SELECT '$ ? (@ like_regex "[z-a]" )'::jsonpath;
SELECT '$ ? (@ like_regex "[[:foo:]]" )'::jsonpath;
SELECT '$ ? (@ like_regex "(?i)abc" )'::jsonpath;
SELECT '$ ? (@ like_regex "(?z)abc" )'::jsonpath;
SELECT '$ ? (@ like_regex "\\1" )'::jsonpath;
SELECT '$ ? (@ like_regex "(a)\\1" )'::jsonpath;
SELECT '$ ? (@ like_regex "(" flag "q")'::jsonpath;
SELECT '$ ? (@ like_regex "(" flag "x")'::jsonpath;
SELECT '$ ? (@ like_regex "a" flag "qx")'::jsonpath;
SELECT '$ ? (@ like_regex "a" flag "iz")'::jsonpath;
SELECT '$ ? (@ like_regex "a" flag "ii")'::jsonpath;
SELECT '$ ? (@ like_regex $x)'::jsonpath;
SELECT '$ ? (@ like_regex "a" flag $x)'::jsonpath;
SELECT '$ ? (@ like_regex "a\"b" flag "i")'::jsonpath;
SELECT '$.a.b.c ? (@ > 1 && @ < 2)'::jsonpath;
SELECT '@.a'::jsonpath;
SELECT '$ ? (@.a == 1).b ? (@ == 2)'::jsonpath;
SELECT '$ ? (@ ? (@ == 1) == 2)'::jsonpath;
SELECT '$.a ? (last == 1)'::jsonpath;
SELECT '$[last ? (@ == 1)]'::jsonpath;
SELECT '$[$[last]]'::jsonpath;
SELECT '$[$ ? (@ == last)]'::jsonpath;
SELECT '$.a[last][last - 1].b'::jsonpath;
SELECT '$.1'::jsonpath;
SELECT '$.1e1'::jsonpath;
SELECT '$.a.1'::jsonpath;
SELECT '$.a.1a'::jsonpath;
SELECT '$.0x1f'::jsonpath, '0x1f + 0o17 + 0b11 + 1_000'::jsonpath;
SELECT '1.'::jsonpath, '.5'::jsonpath, '1.5e3'::jsonpath, '1e-3'::jsonpath, '100000000000000000000'::jsonpath;
SELECT '$.true.false.null.is.exists.like_regex.flag.last'::jsonpath;
SELECT '$.to'::jsonpath, '$.TO'::jsonpath, '$.Last'::jsonpath, '$.DECIMAL'::jsonpath;
SELECT 'IS'::jsonpath;
SELECT 'Lax $'::jsonpath, 'STRICT $'::jsonpath, 'LAX  STRICT $'::jsonpath;
SELECT 'strict'::jsonpath;
SELECT '"a" + 1'::jsonpath;
SELECT '$.a + "x"'::jsonpath;
SELECT '$ ? (1 == 1)'::jsonpath;
SELECT '$ ? (true)'::jsonpath;
SELECT '$ ? (@ == true && true)'::jsonpath;
SELECT '$ == 1'::jsonpath;
SELECT '$ ? (@.a == 1) ? (@.b == 2)'::jsonpath;
SELECT '$.a ? (@ == $x) ? (@ > $"var name")'::jsonpath;
SELECT '$"var \u0041"'::jsonpath;
SELECT '$a$b'::jsonpath;
SELECT '$ ? (@.a == @.b)'::jsonpath;
SELECT '$ ? (@ == null).*'::jsonpath;
SELECT '$.*'::jsonpath, '$.*.*'::jsonpath, '$[*].*'::jsonpath;
SELECT '$.a?(@>1)'::jsonpath;
SELECT E'$\t.\na'::jsonpath;
SELECT '$ ? (@ == "\b\f\n\r\t\v\x41\u0041\/")'::jsonpath;
SELECT '$ ? (@ == "\x4")'::jsonpath;
SELECT '$ ? (@ == "\u{41}")'::jsonpath;
SELECT '$ ? (@ == "\u{10FFFF}")'::jsonpath;
SELECT '$ ? (@ == "\u{110000}")'::jsonpath;
SELECT '$ ? (@ == "\u{}")'::jsonpath;
SELECT '$ ? (@ == "a\
b")'::jsonpath;
SELECT '$ ? (@ == "\q")'::jsonpath;
SELECT '$ ? (@ == "\0")'::jsonpath;
SELECT '$ ? (@ == "\")'::jsonpath;
SELECT '$.a\ b'::jsonpath;
SELECT '$.a\u0062'::jsonpath;
SELECT '$.a\x62c'::jsonpath;
SELECT '$.a\q'::jsonpath;

-- storage, casts, arrays, binary
CREATE TABLE jp (id int PRIMARY KEY, p jsonpath);
INSERT INTO jp VALUES (1, '$.a  ?(@>1)'), (2, 'strict $[*]'), (3, NULL);
SELECT id, p, p::text, pg_typeof(p) FROM jp ORDER BY id;
SELECT p::text || '!', length(p::text) FROM jp WHERE id = 1;
SELECT ARRAY['$.a'::jsonpath, 'lax $'], pg_typeof(ARRAY['$']::jsonpath[]);
SELECT '{"$.a","strict $"}'::jsonpath[];
SELECT '{"$."}'::jsonpath[];
SELECT '$.a'::text::jsonpath, '$.a'::varchar::jsonpath, 'x'::jsonpath;
SELECT '$.a'::jsonpath::json;
SELECT '$.a'::jsonpath = '$.a'::jsonpath;
SELECT '$.a'::jsonpath < '$.b'::jsonpath;
SELECT DISTINCT p FROM jp;
SELECT p FROM jp ORDER BY p;
SELECT 1 WHERE '$'::jsonpath IS NOT NULL;
CREATE TABLE jp2 (p jsonpath NOT NULL DEFAULT '$.d');
INSERT INTO jp2 DEFAULT VALUES;
SELECT * FROM jp2;
INSERT INTO jp2 VALUES ('$.');
UPDATE jp SET p = '$.z' WHERE id = 3;
SELECT p FROM jp WHERE id = 3;
SELECT format_type('jsonpath'::regtype, NULL), 'jsonpath[]'::regtype, 'jsonpath'::regtype::oid;

-- the soft errors that pg_input_error_info reports
SELECT str AS jsonpath, pg_input_is_valid(str, 'jsonpath') AS ok, errinfo.sql_error_code, errinfo.message, errinfo.detail, errinfo.hint
FROM unnest(ARRAY['$ ? (@ like_regex "pattern" flag "smixq")'::text,
                  '$ ? (@ like_regex "pattern" flag "a")',
                  '@ + 1', '00', '1a', '$.a.', '$ ? (@ like_regex "(")', '"\u0000"', 'last']) str,
     LATERAL pg_input_error_info(str, 'jsonpath') AS errinfo;
SELECT message, sql_error_code FROM pg_input_error_info('$ ? (@ > 1e1000000)', 'jsonpath');

-- arrays of jsonpath have no equality operator or ordering
SELECT ARRAY['$.a'::jsonpath] = ARRAY['$.a'::jsonpath];
SELECT ARRAY['$.a'::jsonpath] <> ARRAY['$.a'::jsonpath];
SELECT ARRAY['$.a'::jsonpath] < ARRAY['$.a'::jsonpath];
SELECT array_position(ARRAY['$.a'::jsonpath], '$.a'::jsonpath);
SELECT array_positions(ARRAY['$.a'::jsonpath], '$.a'::jsonpath);
SELECT array_remove(ARRAY['$.a'::jsonpath], '$.a'::jsonpath);
SELECT ARRAY['$.a'::jsonpath] @> ARRAY['$.a'::jsonpath];
SELECT ARRAY['$.a'::jsonpath] && ARRAY['$.a'::jsonpath];
SELECT array_length(ARRAY['$.a'::jsonpath, '$.b'], 1), (ARRAY['$.a'::jsonpath, '$.b'])[2], array_to_string(ARRAY['$.a'::jsonpath, '$.b'], ';');

-- regular expressions that are too complex for the automaton, and counts that nest
SELECT '$ ? (@ like_regex "(a{255}){255}")'::jsonpath;
SELECT '$ ? (@ like_regex "(a{255}b{255}){255}")'::jsonpath;
SELECT pg_input_is_valid('$ ? (@ like_regex "(a{255}){5}")', 'jsonpath'), pg_input_is_valid('$ ? (@ like_regex "(?:a{255}){4}")', 'jsonpath'),
       pg_input_is_valid('$ ? (@ like_regex "(((a{10}){10}){10}){10}")', 'jsonpath');
SELECT pg_input_is_valid('$ ? (@ like_regex "[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}[a-z]{1,255}")', 'jsonpath');
SELECT '$ ? (@ like_regex "(a{255}){255}(")'::jsonpath;
