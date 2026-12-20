CREATE TYPE cu AS (instance_id text, owner text, seq int8);
SELECT * FROM unnest('{"(i1,o1,1)","(i2,,2)"}'::cu[]);
SELECT * FROM unnest('{"(i1,o1,1)","(i2,,2)"}'::cu[]) WITH ORDINALITY AS c;
SELECT c.owner, c.ordinality FROM unnest(ARRAY[ROW('i1','o1',1)::cu, NULL]) WITH ORDINALITY AS c;
SELECT c.*, CAST(ROW_NUMBER() OVER () AS INTEGER) AS in_tx_order FROM unnest('{"(i1,o1,1)","(i2,o2,2)"}'::cu[]) AS c;
SELECT x, y, seq FROM unnest('{"(i1,o1,1)"}'::cu[]) AS c(x, y);
SELECT * FROM unnest('{"(i1,o1,1)"}'::cu[], ARRAY[10,20]);
SELECT unnest('{"(i1,o1,1)","(i2,o2,2)"}'::cu[]);
CREATE TABLE ev (instance_id text, owner text, seq int8);
INSERT INTO ev VALUES ('i1','o-old',7);
SELECT c.instance_id, ROW(c.instance_id, COALESCE(e.owner, c.owner), COALESCE(e.seq, 0))::cu AS res
  FROM unnest('{"(i1,o1,0)","(i2,o2,0)"}'::cu[]) AS c LEFT JOIN ev e ON e.instance_id = c.instance_id ORDER BY 1;
SELECT array_agg(res ORDER BY res_id) FROM (SELECT c.instance_id AS res_id,
       ROW(c.instance_id, COALESCE(e.owner, c.owner), COALESCE(e.seq, 0))::cu AS res
  FROM unnest('{"(i1,o1,0)","(i2,o2,0)"}'::cu[]) AS c LEFT JOIN ev e ON e.instance_id = c.instance_id) x;
SELECT c.instance_id, e.owner FROM unnest('{"(i1,o1,0)","(i3,o3,0)"}'::cu[]) AS c
  LEFT JOIN unnest(ARRAY[ROW('i1','o-old',7)::cu]) AS e ON e.instance_id = c.instance_id ORDER BY 1;
SELECT DISTINCT ON (c.instance_id) c.instance_id, c.seq
  FROM unnest('{"(i1,o1,3)","(i1,o1,5)","(i2,o2,1)"}'::cu[]) AS c ORDER BY c.instance_id, c.seq DESC;
