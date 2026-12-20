CREATE TABLE gdt1 (id int PRIMARY KEY, a int, b text, g int GENERATED ALWAYS AS (a * 2) STORED, h text GENERATED ALWAYS AS (upper(b) || a::text) STORED);
INSERT INTO gdt1 (id, a, b) VALUES (1, 10, 'x') RETURNING *;
INSERT INTO gdt1 (id, a, b, g) VALUES (2, 20, 'y', DEFAULT) RETURNING g, h;
INSERT INTO gdt1 VALUES (3, 30, 'z', DEFAULT, DEFAULT), (4, 40, 'w', DEFAULT, DEFAULT) RETURNING *;
INSERT INTO gdt1 (id, a, b, g) VALUES (5, 5, 'v', 1);
INSERT INTO gdt1 (id, a, b, g) VALUES (5, 5, 'v', 1) RETURNING *;
INSERT INTO gdt1 (id, a, b, g) OVERRIDING SYSTEM VALUE VALUES (5, 5, 'v', 1);
INSERT INTO gdt1 (id, a, b, g) VALUES (5, 5, 'v', DEFAULT), (6, 6, 'u', 1);
INSERT INTO gdt1 (id, a, b, g) SELECT 7, 7, 'q', 3;
INSERT INTO gdt1 (id, a, b, g) SELECT 7, 7, 'q', DEFAULT;
INSERT INTO gdt1 (id, a, b) SELECT 7, 7, 'q' RETURNING g;
SELECT * FROM gdt1 ORDER BY id;
WITH u AS (UPDATE gdt1 SET a = a + 1 WHERE id <= 2 RETURNING id, g, h) SELECT * FROM u ORDER BY id;
UPDATE gdt1 SET g = 5 WHERE id = 1;
WITH u AS (UPDATE gdt1 SET g = DEFAULT RETURNING id, g) SELECT * FROM u ORDER BY id;
UPDATE gdt1 SET g = DEFAULT, a = 100 WHERE id = 1 RETURNING id, g, h;
UPDATE gdt1 SET b = 'k' FROM (VALUES (2)) AS v(n) WHERE id = v.n RETURNING id, h;
INSERT INTO gdt1 (id, a, b) VALUES (1, 1, 'c') ON CONFLICT (id) DO UPDATE SET b = excluded.b RETURNING id, g, h;
INSERT INTO gdt1 (id, a, b) VALUES (1, 3, 'd') ON CONFLICT (id) DO UPDATE SET a = excluded.a RETURNING id, g, h;
INSERT INTO gdt1 (id, a, b) VALUES (1, 4, 'e') ON CONFLICT (id) DO UPDATE SET b = excluded.h RETURNING id, g, h;
INSERT INTO gdt1 (id, a, b) VALUES (1, 4, 'f') ON CONFLICT (id) DO UPDATE SET a = excluded.g RETURNING id, g, h;
INSERT INTO gdt1 (id, a, b) VALUES (1, 4, 'f') ON CONFLICT (id) DO UPDATE SET g = DEFAULT RETURNING id, g, h;
INSERT INTO gdt1 (id, a, b) VALUES (1, 4, 'f') ON CONFLICT (id) DO UPDATE SET g = 3;
INSERT INTO gdt1 (id, a, b) VALUES (9, 4, 'f') ON CONFLICT DO NOTHING RETURNING id, g;
INSERT INTO gdt1 (id, a, b) VALUES (9, 4, 'f') ON CONFLICT DO NOTHING RETURNING id, g;
DELETE FROM gdt1 WHERE g > 100 RETURNING id, g;
SELECT * FROM gdt1 ORDER BY id;
CREATE TABLE gdt2 (id int, a int, g int GENERATED ALWAYS AS (a * 2) STORED CHECK (g < 100), n text GENERATED ALWAYS AS (nullif(a::text, '7')) STORED NOT NULL);
INSERT INTO gdt2 (id, a) VALUES (1, 10);
INSERT INTO gdt2 (id, a) VALUES (2, 60);
INSERT INTO gdt2 (id, a) VALUES (3, 7);
UPDATE gdt2 SET a = 70;
UPDATE gdt2 SET a = 7;
INSERT INTO gdt2 (id, a) VALUES (4, 1), (5, 70);
INSERT INTO gdt2 (id, a) SELECT 6, 80;
SELECT * FROM gdt2 ORDER BY id;
COPY gdt1 (id, a, b) FROM STDIN;
20	1	x
21	2	y
\.
COPY gdt1 FROM STDIN;
22	3	z
\.
COPY gdt1 (id, a, b, g) FROM STDIN;
23	3	z	4
\.
CREATE TABLE gdt3 (id int, a int, g int GENERATED ALWAYS AS (a * 2) STORED);
INSERT INTO gdt3 (id, a) VALUES (1, 4);
COPY gdt3 TO STDOUT;
COPY gdt3 (id, g) TO STDOUT;
COPY gdt3 (id, a) TO STDOUT;
SELECT id, g, h FROM gdt1 WHERE id >= 20 ORDER BY id;
