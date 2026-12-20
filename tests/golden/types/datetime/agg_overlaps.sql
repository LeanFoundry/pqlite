-- sum and avg over interval
CREATE TABLE iv (g int, v interval);
INSERT INTO iv VALUES (1, '1 day 02:00'), (1, '3 hours'), (1, '1 mon -1 day'), (2, '1.5 seconds'), (2, NULL), (3, NULL), (4, 'infinity'), (4, '1 day'), (5, 'infinity'), (5, '-infinity');
SELECT g, sum(v), avg(v), count(v) FROM iv WHERE g <= 4 GROUP BY g ORDER BY g;
SELECT sum(v) FROM iv WHERE g = 5;
SELECT avg(v) FROM iv WHERE g = 5;
SELECT sum(v), avg(v) FROM iv WHERE g <= 2;
SELECT sum(v) FILTER (WHERE g = 1), avg(DISTINCT v) FILTER (WHERE g = 1) FROM iv;
SELECT avg(v) FROM iv WHERE false;
SELECT avg(x) FROM (VALUES ('1 mon'::interval), ('1 day'), ('1 sec')) t(x);
SELECT sum(x) FROM (VALUES ('178000000 years'::interval), ('178000000 years')) t(x);
SELECT avg(x) FROM (VALUES ('1 us'::interval), ('2 us'), ('2 us')) t(x);
DROP TABLE iv;
-- other aggregates over date and time types
CREATE TABLE ev (id int, d date, ts timestamp, tz timestamptz, t time, z timetz);
INSERT INTO ev VALUES (1, '2024-02-29', '2024-02-29 13:45', '2024-07-01 12:00+00', '13:45', '13:45+00'), (2, '1999-01-08', '1999-01-08 04:05', '1999-01-08 04:05+00', '04:05', '04:05-08'), (3, NULL, NULL, NULL, NULL, NULL);
SELECT min(d), max(d), min(ts), max(ts), min(tz), max(tz), min(t), max(t), min(z), max(z), count(*) FROM ev;
SELECT max(ts) - min(ts), avg(ts - '1999-01-01') FROM ev;
SELECT date_trunc('year', d) AS y, count(*) FROM ev GROUP BY 1 ORDER BY 1;
DROP TABLE ev;
-- OVERLAPS
SELECT ('2024-01-01'::date, '2024-02-01'::date) OVERLAPS ('2024-01-15'::date, '2024-03-01'::date), ('2024-01-01'::date, '2024-02-01'::date) OVERLAPS ('2024-02-01'::date, '2024-03-01'::date);
SELECT ('2024-02-01'::date, '2024-01-01'::date) OVERLAPS ('2024-01-15'::date, '2024-01-16'::date), ('2024-01-01'::date, '2024-01-01'::date) OVERLAPS ('2024-01-01'::date, '2024-01-02'::date);
SELECT ('2024-01-01 10:00'::timestamp, '2024-01-01 12:00'::timestamp) OVERLAPS ('2024-01-01 11:00'::timestamp, interval '2 hours'), ('2024-01-01 10:00'::timestamp, interval '1 hour') OVERLAPS ('2024-01-01 11:00'::timestamp, interval '1 hour');
SELECT ('2024-01-01 10:00+00'::timestamptz, '2024-01-01 12:00+00'::timestamptz) OVERLAPS ('2024-01-01 03:30-08'::timestamptz, '2024-01-01 05:00-08'::timestamptz);
SELECT ('10:00'::time, '12:00'::time) OVERLAPS ('11:00'::time, '13:00'::time), ('10:00'::time, interval '1 hour') OVERLAPS ('11:00'::time, interval '1 hour');
SELECT ('10:00+00'::timetz, '12:00+00'::timetz) OVERLAPS ('11:00+00'::timetz, '13:00+00'::timetz);
SELECT ('2024-01-01'::date, NULL::date) OVERLAPS ('2024-01-01'::date, '2024-01-02'::date), ('2024-01-01'::date, NULL::date) OVERLAPS ('2023-12-01'::date, '2023-12-02'::date), (NULL::date, NULL::date) OVERLAPS ('2024-01-01'::date, '2024-01-02'::date);
SELECT ('2024-01-01'::timestamp, NULL::timestamp) OVERLAPS ('2024-01-01'::timestamp, '2024-01-01'::timestamp);
SELECT ('2024-01-01'::date, '2024-02-01'::date, '2024-03-01'::date) OVERLAPS ('2024-01-15'::date, '2024-03-01'::date);
SELECT overlaps('2024-01-01'::timestamp, '2024-02-01'::timestamp, '2024-01-15'::timestamp, '2024-03-01'::timestamp);
CREATE TABLE bk (id int, s timestamp, e timestamp);
INSERT INTO bk VALUES (1, '2024-01-01 09:00', '2024-01-01 10:00'), (2, '2024-01-01 09:30', '2024-01-01 11:00'), (3, '2024-01-01 10:00', '2024-01-01 10:30');
SELECT a.id, b.id FROM bk a JOIN bk b ON a.id < b.id AND (a.s, a.e) OVERLAPS (b.s, b.e) ORDER BY 1, 2;
DROP TABLE bk;
-- pg_sleep_for and pg_sleep_until
SELECT pg_sleep_for('10 milliseconds'), pg_sleep_until(now() + '10 milliseconds'::interval);
SELECT pg_sleep_for('-1 second'), pg_sleep_until('2000-01-01');
-- an application-style table
CREATE TABLE orders (id serial PRIMARY KEY, placed timestamptz NOT NULL DEFAULT now(), due date, window_len interval DEFAULT '2 days', note text);
INSERT INTO orders (placed, due, note) VALUES ('2024-02-28 23:30-08', '2024-03-01', 'a'), ('2024-03-01 00:15+00', '2024-03-05', 'b'), ('2024-03-10 01:30-08', NULL, 'c');
INSERT INTO orders (due, window_len, note) VALUES (CURRENT_DATE + 7, '1 week', 'd');
SELECT id, placed, due, window_len, placed + window_len AS expires, due - placed::date AS days FROM orders WHERE note <> 'd' ORDER BY placed;
SELECT note FROM orders WHERE placed >= now() - interval '1 hour' ORDER BY id;
SELECT date_trunc('month', placed) AS m, count(*), min(placed), max(due) FROM orders WHERE note <> 'd' GROUP BY 1 ORDER BY 1;
SELECT DISTINCT placed::date FROM orders WHERE note <> 'd' ORDER BY 1;
SELECT extract(dow FROM placed) AS dow, count(*) FROM orders WHERE note <> 'd' GROUP BY 1 ORDER BY 1;
UPDATE orders SET due = due + interval '1 day' WHERE id = 1 RETURNING id, due;
DROP TABLE orders;
