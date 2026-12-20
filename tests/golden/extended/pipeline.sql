-- pipeline mode: statements are sent without waiting, an error skips to the next sync
CREATE TABLE ext_pipeline_t (a integer PRIMARY KEY, b text NOT NULL);
\startpipeline
SELECT $1::int AS x \bind 1 \sendpipeline
SELECT $1::int AS x \bind 2 \sendpipeline
\endpipeline
\startpipeline
INSERT INTO ext_pipeline_t VALUES ($1, $2) \bind 1 one \sendpipeline
INSERT INTO ext_pipeline_t VALUES ($1, $2) \bind 2 two \sendpipeline
\syncpipeline
INSERT INTO ext_pipeline_t VALUES ($1, $2) \bind 3 three \sendpipeline
INSERT INTO ext_pipeline_t VALUES (1, 'dup') \bind \sendpipeline
INSERT INTO ext_pipeline_t VALUES ($1, $2) \bind 4 four \sendpipeline
\endpipeline
SELECT a, b FROM ext_pipeline_t ORDER BY a;
DROP TABLE ext_pipeline_t;
