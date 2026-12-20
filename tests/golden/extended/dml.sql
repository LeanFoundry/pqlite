-- parameterized INSERT, UPDATE and DELETE: RETURNING, tags and constraint errors with DETAIL
CREATE TABLE ext_dml_p (id integer PRIMARY KEY);
CREATE TABLE ext_dml_t (a integer PRIMARY KEY, b text NOT NULL, c integer CHECK (c > 0), p integer REFERENCES ext_dml_p (id));
INSERT INTO ext_dml_p VALUES (1), (2);
INSERT INTO ext_dml_t VALUES ($1, $2, $3, $4) RETURNING a, b, c, p \bind 1 x 1 1 \g
INSERT INTO ext_dml_t VALUES ($1, $2, $3, $4) RETURNING a, b, c, p \bind 2 y 2 2 \g
INSERT INTO ext_dml_t VALUES ($1, NULL, $2, $3) \bind 3 1 1 \g
INSERT INTO ext_dml_t VALUES ($1, $2, $3, $4) \bind 3 z 0 1 \g
INSERT INTO ext_dml_t VALUES ($1, $2, $3, $4) \bind 1 z 1 1 \g
INSERT INTO ext_dml_t VALUES ($1, $2, $3, $4) \bind 3 z 1 99 \g
INSERT INTO ext_dml_t VALUES ($1, $2, $3, $4), ($1 + 1, $2, $3, $4), ($1, $2, $3, $4) \bind 5 w 1 1 \g
UPDATE ext_dml_t SET b = $2 WHERE a = $1 RETURNING a, b \bind 1 xx \g
UPDATE ext_dml_t SET c = $2 WHERE a = $1 \bind 1 0 \g
UPDATE ext_dml_t SET p = $2 WHERE a = $1 \bind 1 99 \g
UPDATE ext_dml_t SET a = $2 WHERE a = $1 \bind 2 1 \g
DELETE FROM ext_dml_p WHERE id = $1 \bind 1 \g
DELETE FROM ext_dml_t WHERE a = $1 RETURNING a, b \bind 2 \g
INSERT INTO ext_dml_t VALUES ($1, $2, $3, $4) ON CONFLICT (a) DO UPDATE SET c = $5 \bind 1 x 1 1 0 \g
SELECT a, b, c, p FROM ext_dml_t ORDER BY a;
DROP TABLE ext_dml_t, ext_dml_p;
