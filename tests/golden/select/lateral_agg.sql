-- LATERAL sub-selects with aggregates, GROUP BY, json, windows, set operations and sub-selects; LATERAL inside sub-selects and in INSERT, UPDATE and DELETE
CREATE TABLE l2_cust (id int PRIMARY KEY, name text NOT NULL, tier text);
CREATE TABLE l2_ord (id int PRIMARY KEY, cust_id int NOT NULL REFERENCES l2_cust, status text NOT NULL, total numeric(10,2) NOT NULL);
CREATE TABLE l2_item (ord_id int NOT NULL REFERENCES l2_ord, sku text NOT NULL, qty int NOT NULL, PRIMARY KEY (ord_id, sku));
INSERT INTO l2_cust VALUES (1, 'acme', 'gold'), (2, 'bolt', 'free'), (3, 'core', NULL);
INSERT INTO l2_ord VALUES (100, 1, 'paid', 25.50), (101, 1, 'open', 10.00), (102, 1, 'paid', 4.25), (200, 2, 'void', 99.99);
INSERT INTO l2_item VALUES (100, 'x', 2), (100, 'y', 1), (101, 'x', 5), (200, 'z', 1);
-- aggregates without GROUP BY: one row for every outer row, count 0 over no rows
SELECT c.id, s.n FROM l2_cust c CROSS JOIN LATERAL (SELECT count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id) s ORDER BY 1;
SELECT c.name, s.n, s.total, s.top FROM l2_cust c LEFT JOIN LATERAL (SELECT count(*) AS n, sum(total) AS total, max(total) AS top FROM l2_ord o WHERE o.cust_id = c.id) s ON true ORDER BY 1;
SELECT c.name, s.paid FROM l2_cust c, LATERAL (SELECT coalesce(sum(total), 0) AS paid FROM l2_ord o WHERE o.cust_id = c.id AND o.status = 'paid') s ORDER BY 1;
SELECT c.name, s.paid, s.other FROM l2_cust c, LATERAL (SELECT count(*) FILTER (WHERE status = 'paid') AS paid, count(*) FILTER (WHERE status <> 'paid') AS other FROM l2_ord o WHERE o.cust_id = c.id) s ORDER BY 1;
SELECT c.name, s.label FROM l2_cust c, LATERAL (SELECT c.name || '/' || count(*)::text AS label FROM l2_ord o WHERE o.cust_id = c.id) s ORDER BY 1;
SELECT c.name, s.any_paid FROM l2_cust c LEFT JOIN LATERAL (SELECT bool_or(status = 'paid') AS any_paid FROM l2_ord o WHERE o.cust_id = c.id) s ON true ORDER BY 1;
SELECT c.name, s.n FROM l2_cust c LEFT JOIN LATERAL (SELECT count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id HAVING count(*) > 0) s ON true ORDER BY 1;
SELECT c.name FROM l2_cust c JOIN LATERAL (SELECT count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id) s ON s.n = 0 ORDER BY 1;
SELECT c.tier, sum(s.n) AS orders FROM l2_cust c CROSS JOIN LATERAL (SELECT count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id) s GROUP BY c.tier ORDER BY 1 NULLS FIRST;
SELECT o.id, s.skus, s.qty FROM l2_ord o LEFT JOIN LATERAL (SELECT string_agg(sku, ',' ORDER BY sku) AS skus, sum(qty) AS qty FROM l2_item i WHERE i.ord_id = o.id) s ON true ORDER BY 1;
SELECT c.id, s.ids FROM l2_cust c LEFT JOIN LATERAL (SELECT array_agg(o.id ORDER BY o.id DESC) AS ids FROM l2_ord o WHERE o.cust_id = c.id) s ON true ORDER BY 1;
-- json
SELECT c.id, s.orders FROM l2_cust c LEFT JOIN LATERAL (SELECT json_agg(o.id ORDER BY o.id) AS orders FROM l2_ord o WHERE o.cust_id = c.id) s ON true ORDER BY 1;
SELECT c.id, s.orders FROM l2_cust c LEFT JOIN LATERAL (SELECT coalesce(json_agg(json_build_object('id', o.id, 'status', o.status) ORDER BY o.id), '[]'::json) AS orders FROM l2_ord o WHERE o.cust_id = c.id) s ON true ORDER BY 1;
SELECT c.id, s.data FROM l2_cust c LEFT JOIN LATERAL (SELECT coalesce(json_agg(row_to_json(t) ORDER BY t.id), '[]'::json) AS data FROM (SELECT o.id, o.status, o.total FROM l2_ord o WHERE o.cust_id = c.id) t) s ON true ORDER BY 1;
SELECT c.id, s.data FROM l2_cust c LEFT JOIN LATERAL (SELECT json_agg(json_build_object('id', o.id, 'items', i.items) ORDER BY o.id) AS data FROM l2_ord o LEFT JOIN LATERAL (SELECT coalesce(json_agg(json_build_object('sku', it.sku, 'qty', it.qty) ORDER BY it.sku), '[]'::json) AS items FROM l2_item it WHERE it.ord_id = o.id) i ON true WHERE o.cust_id = c.id) s ON true ORDER BY 1;
SELECT c.id, row_to_json(s) FROM l2_cust c CROSS JOIN LATERAL (SELECT count(*) AS n, min(total) AS lo FROM l2_ord o WHERE o.cust_id = c.id) s ORDER BY 1;
SELECT json_agg(json_build_object('name', c.name, 'orders', s.n) ORDER BY c.id) FROM l2_cust c, LATERAL (SELECT count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id) s;
SELECT c.id, json_build_object('name', c.name, 'last', s.j) FROM l2_cust c LEFT JOIN LATERAL (SELECT row_to_json(o) AS j FROM l2_ord o WHERE o.cust_id = c.id ORDER BY o.id DESC LIMIT 1) s ON true ORDER BY 1;
-- GROUP BY: no row for an outer row without groups
SELECT c.id, g.status, g.n FROM l2_cust c LEFT JOIN LATERAL (SELECT status, count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id GROUP BY status) g ON true ORDER BY 1, 2;
SELECT c.id, g.status, g.t FROM l2_cust c CROSS JOIN LATERAL (SELECT status, sum(total) AS t FROM l2_ord o WHERE o.cust_id = c.id GROUP BY status HAVING count(*) > 1) g ORDER BY 1, 2;
SELECT c.id, g.status, g.t FROM l2_cust c LEFT JOIN LATERAL (SELECT status, sum(total) AS t FROM l2_ord o WHERE o.cust_id = c.id GROUP BY status ORDER BY sum(total) DESC, status LIMIT 1) g ON true ORDER BY 1;
SELECT c.id, g.k, g.n FROM l2_cust c, LATERAL (SELECT o.status = 'paid' AS k, count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id GROUP BY 1) g ORDER BY 1, 2;
-- window functions and set operations
SELECT c.id, w.id AS ord, w.rn FROM l2_cust c LEFT JOIN LATERAL (SELECT id, row_number() OVER (ORDER BY total DESC) AS rn FROM l2_ord o WHERE o.cust_id = c.id) w ON w.rn <= 2 ORDER BY 1, 3;
SELECT c.id, w.id AS ord, w.run FROM l2_cust c CROSS JOIN LATERAL (SELECT id, sum(total) OVER (ORDER BY id) AS run FROM l2_ord o WHERE o.cust_id = c.id) w ORDER BY 1, 2;
SELECT c.id, u.kind, u.v FROM l2_cust c CROSS JOIN LATERAL (SELECT 'name' AS kind, c.name AS v UNION ALL SELECT 'tier', c.tier) u ORDER BY 1, 2;
SELECT c.id, u.k FROM l2_cust c CROSS JOIN LATERAL (SELECT o.id AS k FROM l2_ord o WHERE o.cust_id = c.id AND o.status = 'paid' UNION ALL SELECT -1 WHERE c.tier IS NULL) u ORDER BY 1, 2;
SELECT c.id, u.s FROM l2_cust c LEFT JOIN LATERAL (SELECT status AS s FROM l2_ord o WHERE o.cust_id = c.id EXCEPT SELECT 'open') u ON true ORDER BY 1, 2;
-- sub-selects inside the LATERAL sub-select
SELECT c.id, x.id AS ord, x.items FROM l2_cust c LEFT JOIN LATERAL (SELECT o.id, (SELECT count(*) FROM l2_item it WHERE it.ord_id = o.id) AS items FROM l2_ord o WHERE o.cust_id = c.id) x ON true ORDER BY 1, 2;
SELECT c.id, x.id AS ord FROM l2_cust c, LATERAL (SELECT o.id FROM l2_ord o WHERE o.cust_id = c.id AND EXISTS (SELECT 1 FROM l2_item it WHERE it.ord_id = o.id AND it.qty > c.id)) x ORDER BY 1, 2;
SELECT c.id, x.n FROM l2_cust c, LATERAL (SELECT count(*) AS n FROM l2_item it WHERE it.ord_id IN (SELECT o.id FROM l2_ord o WHERE o.cust_id = c.id)) x ORDER BY 1;
-- nested LATERAL, and a LATERAL that uses two earlier items
SELECT c.id, o.id AS ord, i.sku FROM l2_cust c, LATERAL (SELECT id FROM l2_ord WHERE cust_id = c.id ORDER BY id LIMIT 2) o, LATERAL (SELECT sku FROM l2_item WHERE ord_id = o.id ORDER BY sku LIMIT 1) i ORDER BY 1, 2;
SELECT c.id, o.id AS ord, i.sku FROM l2_cust c LEFT JOIN LATERAL (SELECT id FROM l2_ord WHERE cust_id = c.id ORDER BY id DESC LIMIT 2) o ON true LEFT JOIN LATERAL (SELECT sku FROM l2_item WHERE ord_id = o.id ORDER BY sku LIMIT 1) i ON true ORDER BY 1, 2;
SELECT o.id, s.n FROM l2_cust c JOIN l2_ord o ON o.cust_id = c.id, LATERAL (SELECT count(*) AS n FROM l2_item it WHERE it.ord_id = o.id AND it.qty >= c.id) s ORDER BY 1;
SELECT c.id, s.top FROM l2_cust c, LATERAL (SELECT (SELECT t.sku FROM l2_ord o, LATERAL (SELECT sku, qty FROM l2_item it WHERE it.ord_id = o.id ORDER BY qty DESC, sku LIMIT 1) t WHERE o.cust_id = c.id ORDER BY t.qty DESC, t.sku LIMIT 1) AS top) s ORDER BY 1;
-- LATERAL inside sub-selects
SELECT c.id, (SELECT s.n FROM l2_ord o, LATERAL (SELECT count(*) AS n FROM l2_item it WHERE it.ord_id = o.id) s WHERE o.cust_id = c.id ORDER BY o.id LIMIT 1) AS first_items FROM l2_cust c ORDER BY 1;
SELECT x.id, x.n FROM (SELECT c.id, s.n FROM l2_cust c, LATERAL (SELECT count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id) s) x WHERE x.n > 0 ORDER BY 1;
WITH t AS (SELECT c.id, s.n FROM l2_cust c LEFT JOIN LATERAL (SELECT count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id AND o.status = 'paid') s ON true) SELECT * FROM t ORDER BY 1;
SELECT c.name FROM l2_cust c WHERE EXISTS (SELECT 1 FROM l2_ord o, LATERAL (SELECT count(*) AS n FROM l2_item it WHERE it.ord_id = o.id) s WHERE o.cust_id = c.id AND s.n = 0) ORDER BY 1;
SELECT c.name FROM l2_cust c WHERE c.id IN (SELECT o.cust_id FROM l2_ord o JOIN LATERAL (SELECT sum(qty) AS q FROM l2_item it WHERE it.ord_id = o.id) s ON s.q > 2) ORDER BY 1;
SELECT c.id, s.n FROM l2_cust c, LATERAL (SELECT count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id) s UNION ALL SELECT 0, count(*) FROM l2_ord ORDER BY 1;
-- a set-returning function in the select list, and a volatile function: once for every outer row
SELECT c.id, t.part FROM l2_cust c CROSS JOIN LATERAL (SELECT unnest(ARRAY[c.name, c.tier]) AS part) t ORDER BY 1, 2;
CREATE SEQUENCE l2_seq;
SELECT count(*), count(DISTINCT s.v), min(s.v), max(s.v) FROM l2_ord o, LATERAL (SELECT nextval('l2_seq') AS v WHERE o.id > 0) s;
-- INSERT, UPDATE and DELETE
CREATE TABLE l2_stat (cust_id int PRIMARY KEY, n bigint, total numeric);
INSERT INTO l2_stat SELECT c.id, s.n, s.t FROM l2_cust c, LATERAL (SELECT count(*) AS n, sum(total) AS t FROM l2_ord o WHERE o.cust_id = c.id) s;
SELECT * FROM l2_stat ORDER BY 1;
UPDATE l2_stat st SET n = s.n FROM l2_cust c, LATERAL (SELECT count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id AND o.status = 'paid') s WHERE st.cust_id = c.id;
SELECT cust_id, n FROM l2_stat ORDER BY 1;
UPDATE l2_stat st SET total = (SELECT s.t FROM l2_cust c, LATERAL (SELECT max(total) AS t FROM l2_ord o WHERE o.cust_id = c.id) s WHERE c.id = st.cust_id);
DELETE FROM l2_stat st USING l2_cust c, LATERAL (SELECT count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id) s WHERE st.cust_id = c.id AND s.n = 0;
SELECT cust_id, n, total FROM l2_stat ORDER BY 1;
UPDATE l2_stat st SET n = s.n FROM l2_cust c, LATERAL (SELECT count(*) AS n FROM l2_ord o WHERE o.cust_id = c.id) s WHERE st.cust_id = c.id AND c.id = 2 RETURNING st.cust_id, st.n, s.n AS counted;
