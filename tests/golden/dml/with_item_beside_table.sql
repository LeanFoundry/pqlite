-- The main statement of a WITH reads a table that a data-modifying item changed as the statement found it, also when
-- one expression reads both the table and the item
CREATE TABLE dml_wx_t (k integer PRIMARY KEY, v integer);
CREATE TABLE dml_wx_r (n integer);
INSERT INTO dml_wx_t VALUES (1, 10), (2, 20);
WITH b AS (UPDATE dml_wx_t SET v = v + 1 RETURNING k) SELECT (SELECT sum(v) FROM dml_wx_t) + (SELECT count(*) FROM b) AS s;
SELECT sum(v) FROM dml_wx_t;
UPDATE dml_wx_t SET v = v - 1;
WITH b AS (UPDATE dml_wx_t SET v = v + 1 RETURNING k) SELECT (SELECT count(*) FROM b) + (SELECT sum(v) FROM dml_wx_t) AS s;
UPDATE dml_wx_t SET v = v - 1;
WITH b AS (UPDATE dml_wx_t SET v = v + 1 RETURNING k) SELECT 'w' AS w WHERE (SELECT sum(v) FROM dml_wx_t) + (SELECT count(*) FROM b) = 32;
UPDATE dml_wx_t SET v = v - 1;
WITH b AS (UPDATE dml_wx_t SET v = v + 1 RETURNING k) SELECT x FROM (SELECT 'j') s(x) JOIN b ON (SELECT sum(v) FROM dml_wx_t) + (SELECT count(*) FROM b) = 32;
UPDATE dml_wx_t SET v = v - 1;
WITH b AS (UPDATE dml_wx_t SET v = v + 1 RETURNING k) SELECT abs((SELECT sum(v) FROM dml_wx_t) - (SELECT count(*) FROM b)) AS a;
UPDATE dml_wx_t SET v = v - 1;
WITH b AS (UPDATE dml_wx_t SET v = v + 1 RETURNING k) SELECT abs((SELECT sum(v) - (SELECT count(*) FROM b) FROM dml_wx_t)) AS a;
UPDATE dml_wx_t SET v = v - 1;
WITH b AS (UPDATE dml_wx_t SET v = v + 1 RETURNING k) SELECT CASE WHEN (SELECT sum(v) FROM dml_wx_t) = 30 THEN (SELECT count(*) FROM b) END AS c;
UPDATE dml_wx_t SET v = v - 1;
WITH b AS (UPDATE dml_wx_t SET v = v + 1 RETURNING k) INSERT INTO dml_wx_r SELECT (SELECT sum(v) FROM dml_wx_t) + (SELECT count(*) FROM b) RETURNING n;
UPDATE dml_wx_t SET v = v - 1;
WITH b AS (UPDATE dml_wx_t SET v = v + 1 RETURNING k) UPDATE dml_wx_r SET n = (SELECT sum(v) FROM dml_wx_t) + (SELECT count(*) FROM b) RETURNING n;
UPDATE dml_wx_t SET v = v - 1;
WITH b AS (UPDATE dml_wx_t SET v = v + 1 RETURNING k) DELETE FROM dml_wx_r WHERE n = (SELECT sum(v) FROM dml_wx_t) + (SELECT count(*) FROM b) RETURNING n;
SELECT count(*) FROM dml_wx_r;
