-- varchar(n) and bpchar(n) columns: assignment length checks and stored values
CREATE TABLE tv(v varchar(3), c bpchar(3));
INSERT INTO tv VALUES ('abc', 'ab'), ('ab   ', 'a    '), ('é€', 'é€'), (NULL, NULL);
SELECT v, c || '|' AS c, octet_length(c) FROM tv ORDER BY v;
INSERT INTO tv(v) VALUES ('abcd');
INSERT INTO tv(v) VALUES ('é€€€');
INSERT INTO tv(c) VALUES ('abcd');
INSERT INTO tv(c) VALUES ('ab  x');
INSERT INTO tv(c) VALUES ('abc   ');
SELECT count(*) FROM tv;
DROP TABLE tv;
