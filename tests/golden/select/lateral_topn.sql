-- LATERAL sub-selects: top-n per group with ORDER BY, LIMIT and OFFSET, in LEFT JOIN, CROSS JOIN, JOIN ... ON and the comma form
CREATE TABLE l1_author (id int PRIMARY KEY, name text NOT NULL, country text);
CREATE TABLE l1_post (id int PRIMARY KEY, author_id int REFERENCES l1_author, title text NOT NULL, score int, created date NOT NULL);
CREATE INDEX l1_post_author ON l1_post (author_id, created);
INSERT INTO l1_author VALUES (1, 'ann', 'de'), (2, 'bob', 'us'), (3, 'cy', NULL), (4, 'di', 'us');
INSERT INTO l1_post VALUES (10, 1, 'a1', 5, '2024-01-01'), (11, 1, 'a2', 9, '2024-01-05'), (12, 1, 'a3', NULL, '2024-02-01'), (13, 1, 'a4', 7, '2024-03-01'), (20, 2, 'b1', 3, '2024-01-02'), (21, 2, 'b2', 3, '2024-01-03'), (30, 3, 'c1', 8, '2024-04-01'), (40, NULL, 'orphan', 1, '2024-05-01');
-- top-n per group
SELECT a.id, a.name, p.id AS post_id, p.title FROM l1_author a LEFT JOIN LATERAL (SELECT * FROM l1_post WHERE author_id = a.id ORDER BY created DESC LIMIT 1) p ON true ORDER BY a.id;
SELECT a.id, p.title, p.created FROM l1_author a LEFT JOIN LATERAL (SELECT title, created FROM l1_post WHERE author_id = a.id ORDER BY created DESC LIMIT 2) p ON true ORDER BY a.id, p.created DESC;
SELECT a.name, p.title FROM l1_author a CROSS JOIN LATERAL (SELECT title, created FROM l1_post WHERE author_id = a.id ORDER BY created LIMIT 2) p ORDER BY a.name, p.created;
SELECT a.name, p.title FROM l1_author a, LATERAL (SELECT title FROM l1_post WHERE author_id = a.id ORDER BY score DESC NULLS LAST, id LIMIT 1) p ORDER BY 1;
SELECT a.name, p.title FROM l1_author a JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = a.id ORDER BY score DESC, id LIMIT 1) p ON true ORDER BY 1;
SELECT a.id, p.title FROM l1_author a LEFT JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = a.id ORDER BY created OFFSET 1 LIMIT 2) p ON true ORDER BY a.id, p.title;
SELECT a.id, p.title FROM l1_author a LEFT JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = a.id ORDER BY created OFFSET 3) p ON true ORDER BY a.id, p.title;
SELECT a.id, p.title FROM l1_author a LEFT JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = a.id ORDER BY created LIMIT 0) p ON true ORDER BY a.id;
SELECT a.id, p.title FROM l1_author a LEFT JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = a.id ORDER BY created DESC FETCH FIRST 1 ROW ONLY) p ON true ORDER BY a.id;
SELECT a.id, p.id AS post_id FROM l1_author a LEFT JOIN LATERAL (SELECT id, score FROM l1_post WHERE author_id = a.id ORDER BY score FETCH FIRST 1 ROW WITH TIES) p ON true ORDER BY 1, 2;
SELECT a.id, p.title FROM l1_author a LEFT JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = a.id ORDER BY created LIMIT 1 + 1) p ON true ORDER BY 1, 2;
SELECT a.id, p.title FROM l1_author a LEFT JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = a.id ORDER BY created LIMIT ALL) p ON true ORDER BY 1, 2;
-- ON conditions
SELECT a.id, p.title FROM l1_author a LEFT JOIN LATERAL (SELECT title, score FROM l1_post WHERE author_id = a.id ORDER BY created DESC LIMIT 2) p ON p.score > 5 ORDER BY a.id, p.title;
SELECT a.id, p.title FROM l1_author a JOIN LATERAL (SELECT title, score FROM l1_post WHERE author_id = a.id) p ON p.score >= a.id * 3 ORDER BY 1, 2;
SELECT a.id, p.title FROM l1_author a LEFT JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = a.id) p ON false ORDER BY a.id;
SELECT a.id, p.title FROM l1_author a LEFT JOIN LATERAL (SELECT title, author_id FROM l1_post ORDER BY id LIMIT 3) p ON p.author_id = a.id ORDER BY 1, 2;
SELECT a.name FROM l1_author a LEFT JOIN LATERAL (SELECT id FROM l1_post WHERE author_id = a.id LIMIT 1) p ON true WHERE p.id IS NULL ORDER BY 1;
SELECT a.name, p.title FROM l1_author a LEFT JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = a.id AND created >= DATE '2024-01-03' ORDER BY created LIMIT 1) p ON true WHERE a.country = 'us' OR p.title IS NOT NULL ORDER BY 1;
-- outer columns in the select list and the ORDER BY of the sub-select
SELECT a.id, p.label FROM l1_author a LEFT JOIN LATERAL (SELECT a.name || ':' || title AS label FROM l1_post WHERE author_id = a.id ORDER BY id LIMIT 1) p ON true ORDER BY 1;
SELECT a.id, p.x, p.title FROM l1_author a CROSS JOIN LATERAL (SELECT a.id * 100 AS x, title FROM l1_post ORDER BY id LIMIT 2) p ORDER BY 1, 3;
SELECT a.id, p.title FROM l1_author a CROSS JOIN LATERAL (SELECT title FROM l1_post ORDER BY abs(score - a.id * 3), id LIMIT 1) p ORDER BY 1;
-- the columns of the item
SELECT a.id, p.* FROM l1_author a LEFT JOIN LATERAL (SELECT id, title, score FROM l1_post WHERE author_id = a.id ORDER BY id LIMIT 1) p ON true ORDER BY a.id;
SELECT a.id, p.pid, p.t FROM l1_author a LEFT JOIN LATERAL (SELECT id, title FROM l1_post WHERE author_id = a.id ORDER BY id DESC LIMIT 1) AS p(pid, t) ON true ORDER BY a.id;
SELECT a.name, p.created FROM l1_author a LEFT JOIN LATERAL (SELECT created FROM l1_post WHERE author_id = a.id ORDER BY created DESC LIMIT 1) p ON true ORDER BY p.created DESC NULLS LAST, a.id LIMIT 3;
SELECT a.country, count(p.id) AS n, max(p.score) AS best FROM l1_author a LEFT JOIN LATERAL (SELECT id, score FROM l1_post WHERE author_id = a.id ORDER BY created DESC LIMIT 2) p ON true GROUP BY a.country ORDER BY a.country NULLS LAST;
SELECT * FROM l1_author a LEFT JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = a.id ORDER BY id LIMIT 1) p ON true ORDER BY 1;
-- DISTINCT and DISTINCT ON
SELECT a.id, s.score FROM l1_author a LEFT JOIN LATERAL (SELECT DISTINCT score FROM l1_post WHERE author_id = a.id ORDER BY score LIMIT 2) s ON true ORDER BY 1, 2;
SELECT a.id, s.score, s.title FROM l1_author a CROSS JOIN LATERAL (SELECT DISTINCT ON (score) score, title FROM l1_post WHERE author_id = a.id ORDER BY score, id DESC) s ORDER BY 1, 2;
-- several LATERAL items, and items that use two earlier items
SELECT a.id, f.title AS first_title, l.title AS last_title FROM l1_author a LEFT JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = a.id ORDER BY created LIMIT 1) f ON true LEFT JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = a.id ORDER BY created DESC LIMIT 1) l ON true ORDER BY 1;
SELECT a.id, f.created, n.later FROM l1_author a LEFT JOIN LATERAL (SELECT id, created FROM l1_post WHERE author_id = a.id ORDER BY created LIMIT 1) f ON true LEFT JOIN LATERAL (SELECT count(*) AS later FROM l1_post WHERE author_id = a.id AND created > f.created) n ON true ORDER BY 1;
SELECT p.id, prev.title FROM l1_author a JOIN l1_post p ON p.author_id = a.id LEFT JOIN LATERAL (SELECT q.title FROM l1_post q WHERE q.author_id = a.id AND q.created < p.created ORDER BY q.created DESC LIMIT 1) prev ON true ORDER BY p.id;
SELECT p.id, a.name, n.c FROM l1_post p LEFT JOIN l1_author a ON a.id = p.author_id LEFT JOIN LATERAL (SELECT count(*) AS c FROM l1_post q WHERE q.author_id = a.id) n ON true ORDER BY p.id;
SELECT p.id, r.rnk FROM l1_post p CROSS JOIN LATERAL (SELECT count(*) AS rnk FROM l1_post q WHERE q.author_id = p.author_id AND q.created <= p.created) r WHERE p.author_id IS NOT NULL ORDER BY p.id;
-- the outer item is a sub-select or a VALUES list
SELECT c.country, c.n, f.name FROM (SELECT country, count(*) AS n FROM l1_author GROUP BY country) c LEFT JOIN LATERAL (SELECT name FROM l1_author WHERE country IS NOT DISTINCT FROM c.country ORDER BY name LIMIT 1) f ON true ORDER BY c.country NULLS FIRST;
SELECT v.aid, p.title FROM (VALUES (1), (3), (9)) v(aid) LEFT JOIN LATERAL (SELECT title FROM l1_post WHERE author_id = v.aid ORDER BY id DESC LIMIT 1) p ON true ORDER BY 1;
SELECT v.aid, p.id FROM (VALUES (2), (2)) v(aid) CROSS JOIN LATERAL (SELECT id FROM l1_post WHERE author_id = v.aid ORDER BY id LIMIT 1) p ORDER BY 1, 2;
-- sub-selects without FROM, and VALUES
SELECT a.id, s.m FROM l1_author a LEFT JOIN LATERAL (SELECT a.id + 1 AS m) s ON true ORDER BY 1;
SELECT a.id, s.m FROM l1_author a LEFT JOIN LATERAL (SELECT a.id + 1 AS m) s ON s.m > 3 ORDER BY 1;
SELECT a.id, s.x FROM l1_author a LEFT JOIN LATERAL (SELECT a.id AS x WHERE a.country = 'us') s ON true ORDER BY 1;
SELECT a.id, s.x FROM l1_author a, LATERAL (SELECT a.id AS x OFFSET 0) s ORDER BY 1;
SELECT a.id, s.x FROM l1_author a, LATERAL (SELECT a.country AS x LIMIT 1) s WHERE s.x IS NOT NULL ORDER BY 1;
SELECT a.id, v.k, v.val FROM l1_author a CROSS JOIN LATERAL (VALUES ('name', a.name), ('country', a.country)) v(k, val) ORDER BY 1, 2;
SELECT a.id, p.id AS first_post FROM l1_author a LEFT JOIN LATERAL (SELECT id FROM l1_post ORDER BY id LIMIT 1) p ON true ORDER BY 1;
