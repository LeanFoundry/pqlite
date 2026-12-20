-- encode(bytea, text) and decode(text, text): formats hex, base64 and escape, any letter case, and their errors
SELECT encode('\x00010203ff'::bytea, 'hex'), encode('\x'::bytea, 'hex'), encode('abc', 'HEX');
SELECT encode('abc', 'base64'), encode('ab', 'base64'), encode('a', 'base64'), encode('', 'base64'), encode('abc', 'Base64');
SELECT encode('\x00ff10'::bytea, 'base64'), encode('\xfbff'::bytea, 'base64');
SELECT encode('\x00010203ff5c61'::bytea, 'escape'), encode('é', 'escape'), encode(E'a\\\\b'::bytea, 'escape'), encode('line
break', 'escape');
SELECT encode(repeat('x', 57)::bytea, 'base64') AS b57, length(encode(repeat('x', 57)::bytea, 'base64'));
SELECT encode(repeat('x', 100)::bytea, 'base64');
SELECT encode(repeat('x', 114)::bytea, 'base64') LIKE E'%\n';
SELECT length(encode(repeat('yz', 200)::bytea, 'base64'));
SELECT encode(NULL, 'hex') IS NULL, encode('abc', NULL) IS NULL, decode(NULL, 'hex') IS NULL, decode('61', NULL) IS NULL;
SELECT decode('00010203ff', 'hex'), decode('', 'hex'), decode('AbCdEf', 'hex'), decode(' 61
62	63 
', 'hex');
SELECT decode('6 1', 'hex');
SELECT decode('YWJj', 'base64'), decode('YWI=', 'base64'), decode('YQ==', 'base64'), decode('', 'base64'), decode('Y W
J	j', 'base64');
SELECT decode('YQ==YQ==', 'base64');
SELECT decode('YWJj
ZGVm', 'BASE64');
SELECT decode('abc\\def\101\000', 'escape'), decode('\\', 'escape'), decode('', 'escape');
SELECT encode(decode('abc\\def\101\000\377', 'escape'), 'hex');
SELECT encode('abc', 'base64url');
SELECT decode('abc', 'base64url');
SELECT encode('abc', '');
SELECT decode('abc', 'nope');
SELECT encode('abc', 'hex ');
SELECT decode('6', 'hex');
SELECT decode('6g', 'hex');
SELECT decode('g6', 'hex');
SELECT decode('é6', 'hex');
SELECT decode('61é', 'hex');
SELECT decode('YQ', 'base64');
SELECT decode('Y', 'base64');
SELECT decode('YWJ', 'base64');
SELECT decode('=YWJj', 'base64');
SELECT decode('Y=', 'base64');
SELECT decode('YQ=a', 'base64');
SELECT decode('YWJj*', 'base64');
SELECT decode('YWé=', 'base64');
SELECT decode('YQ=', 'base64');
SELECT decode('YWJj=', 'base64');
SELECT decode('YWJjYQ===', 'base64');
SELECT decode('a\', 'escape');
SELECT decode('a\1', 'escape');
SELECT decode('\400', 'escape');
SELECT decode('\18a', 'escape');
SELECT decode('\\\', 'escape');
SELECT decode('\12', 'escape');
SELECT decode('\123', 'escape'), decode('\3777', 'escape');
SELECT pg_typeof(encode('a', 'hex')), pg_typeof(decode('61', 'hex'));
SELECT encode(k, 'base64'), json_build_object('key', encode(k, 'base64')) FROM (VALUES ('\x3082010a02820101'::bytea)) AS t(k);
SELECT json_object_agg(n, encode(k, 'base64') ORDER BY n) FROM (VALUES (1, 'a'::bytea), (2, 'bc'::bytea)) AS t(n, k);
SELECT encode(k, 'hex') FROM (VALUES ('\x01'::bytea), (NULL), ('\xab'::bytea)) AS t(k);
SELECT encode(1, 'hex');
SELECT decode(61, 'hex');
