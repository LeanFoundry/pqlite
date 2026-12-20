-- COPY of numeric columns, text format
CREATE TABLE num_copy (id int, a numeric(10,2), b numeric);
COPY num_copy FROM STDIN;
1	1.5	1.50
2	-0.005	0.000
3	99999999.99	123456789012345678901234567890.5
4	NaN	Infinity
5	\N	-Infinity
6	  7  	1e3
7	0x10	1_000.5
8	0	0.0000000000000000000000000001
\.
SELECT id, a, b FROM num_copy ORDER BY id;
COPY num_copy TO STDOUT;
COPY (SELECT id, b, a FROM num_copy WHERE id > 3 ORDER BY id) TO STDOUT;
COPY num_copy (b, id) TO STDOUT (NULL 'null');
-- the COPY n tag, which psql -q hides
\set QUIET off
COPY num_copy FROM STDIN;
9	1	1
10	2	2
\.
\set QUIET on
-- errors: overflow of numeric(10,2), bad text, infinity in numeric(10,2); a failed COPY loads nothing
COPY num_copy FROM STDIN;
11	100000000	1
\.
COPY num_copy FROM STDIN;
12	99999999.995	1
\.
COPY num_copy FROM STDIN;
13	abc	1
\.
COPY num_copy FROM STDIN;
14	1	1.5x
\.
COPY num_copy FROM STDIN;
15		1
\.
COPY num_copy FROM STDIN;
16	Infinity	1
\.
COPY num_copy FROM STDIN;
17	1	1e
\.
COPY num_copy FROM STDIN;
18	1	0x
\.
COPY num_copy FROM STDIN;
19	1	1
20	1	1
21	-Infinity	1
\.
SELECT count(*) FROM num_copy;
SELECT id, a, b FROM num_copy WHERE id >= 9 ORDER BY id;
-- plain numeric
CREATE TABLE num_copy2 (n numeric);
COPY num_copy2 FROM STDIN;
1e-5
-0
0.00
1E+3
.5
5.
NaN
-Infinity
0.1000
123456789012345678901234567890.123456789
\N
\.
SELECT n FROM num_copy2 ORDER BY n;
COPY num_copy2 TO STDOUT;
COPY num_copy2 FROM STDIN;
1.5
x
\.
COPY num_copy2 FROM STDIN;
1e999999999
\.
COPY num_copy2 FROM STDIN;
1__0
\.
SELECT count(*) FROM num_copy2;
-- a column list and a typmod: numeric(10,2) rounds, plain numeric keeps its scale
COPY num_copy (id, a) FROM STDIN;
30	1.005
31	1.015
32	-1.005
\.
SELECT id, a, b FROM num_copy WHERE id >= 30 ORDER BY id;
DROP TABLE num_copy2;
DROP TABLE num_copy;
