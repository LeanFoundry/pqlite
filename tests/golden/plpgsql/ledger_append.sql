CREATE SCHEMA ledger;
CREATE TABLE ledger.entries (
    tenant TEXT NOT NULL,
    stream_kind TEXT NOT NULL,
    stream_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    seq BIGINT NOT NULL,
    version SMALLINT NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL,
    body JSONB,
    author TEXT NOT NULL,
    holder TEXT NOT NULL,
    pos NUMERIC NOT NULL,
    batch_order INTEGER NOT NULL,
    PRIMARY KEY (tenant, stream_kind, stream_id, seq)
);
-- Creating a type twice: the second block swallows duplicate_object.
DO $$
BEGIN
    CREATE TYPE ledger.change AS (tenant TEXT, stream_kind TEXT, stream_id TEXT, kind TEXT, version INT2, body JSONB, author TEXT, holder TEXT, force_holder BOOLEAN);
EXCEPTION WHEN duplicate_object THEN
    RAISE NOTICE 'ledger.change exists';
END
$$;
DO $$
BEGIN
    CREATE TYPE ledger.change AS (tenant TEXT, stream_kind TEXT, stream_id TEXT, kind TEXT, version INT2, body JSONB, author TEXT, holder TEXT, force_holder BOOLEAN);
EXCEPTION WHEN duplicate_object THEN
    RAISE NOTICE 'ledger.change exists';
END
$$;
CREATE TYPE ledger.stream_head AS (tenant TEXT, stream_kind TEXT, stream_id TEXT, holder TEXT, seq BIGINT);
-- plan turns a batch of changes into entries: each stream continues from its last stored seq, a change that forces
-- its holder makes it the holder of the stream, and every other change takes the stream's holder.
CREATE FUNCTION ledger.plan(changes ledger.change[])
    RETURNS SETOF ledger.entries
    LANGUAGE plpgsql VOLATILE PARALLEL SAFE ROWS 10
AS $$
DECLARE
    heads ledger.stream_head[];
    ch ledger.change;
    n INTEGER;
BEGIN
    SELECT array_agg(ROW(s.tenant, s.stream_kind, s.stream_id, COALESCE(last.holder, s.holder), COALESCE(last.seq, 0))::ledger.stream_head)
    INTO heads
    FROM (
        SELECT DISTINCT ON (u.tenant, u.stream_kind, u.stream_id) u.tenant, u.stream_kind, u.stream_id, u.holder
        FROM unnest(changes) WITH ORDINALITY AS u
        ORDER BY u.tenant, u.stream_kind, u.stream_id, u.ordinality
    ) AS s
    LEFT JOIN LATERAL (
        SELECT x.holder, x.seq
        FROM ledger.entries AS x
        WHERE x.tenant = s.tenant AND x.stream_kind = s.stream_kind AND x.stream_id = s.stream_id
        ORDER BY x.seq DESC
        LIMIT 1
    ) AS last ON true;

    FOR ch IN SELECT * FROM unnest(changes) LOOP
        IF ch.force_holder THEN
            FOR n IN 1..array_length(heads, 1) LOOP
                IF heads[n].tenant = ch.tenant AND heads[n].stream_kind = ch.stream_kind AND heads[n].stream_id = ch.stream_id THEN
                    heads[n].holder := ch.holder;
                    EXIT;
                END IF;
            END LOOP;
        ELSE
            SELECT h.holder INTO ch.holder
            FROM unnest(heads) AS h
            WHERE h.tenant = ch.tenant AND h.stream_kind = ch.stream_kind AND h.stream_id = ch.stream_id;
            IF ch.holder IS NULL THEN
                RAISE EXCEPTION 'stream %/% has no holder', ch.stream_kind, ch.stream_id;
            END IF;
        END IF;
    END LOOP;

    RETURN QUERY
    SELECT u.tenant, u.stream_kind, u.stream_id, u.kind,
        h.seq + ROW_NUMBER() OVER (PARTITION BY u.tenant, u.stream_kind, u.stream_id ORDER BY u.ordinality),
        u.version, statement_timestamp(), u.body, u.author,
        CASE WHEN u.force_holder THEN u.holder ELSE h.holder END,
        EXTRACT(EPOCH FROM clock_timestamp()),
        u.ordinality::integer
    FROM unnest(changes) WITH ORDINALITY AS u
    JOIN unnest(heads) AS h ON h.tenant = u.tenant AND h.stream_kind = u.stream_kind AND h.stream_id = u.stream_id
    ORDER BY u.ordinality;
END
$$;
CREATE FUNCTION ledger.append(changes ledger.change[]) RETURNS SETOF ledger.entries LANGUAGE sql VOLATILE AS $$
    INSERT INTO ledger.entries SELECT * FROM ledger.plan(changes) ORDER BY batch_order RETURNING *
$$;
SELECT holder, seq, batch_order FROM ledger.append(ARRAY[
    ROW('t1', 'doc', 'd1', 'created', 1, '{}', 'alice', 'team-a', false)::ledger.change,
    ROW('t1', 'doc', 'd1', 'renamed', 1, '{"to": "x"}', 'alice', 'team-z', false)::ledger.change,
    ROW('t1', 'doc', 'd2', 'created', 2, NULL, 'bob', 'team-b', true)::ledger.change]);
SELECT holder, seq, batch_order FROM ledger.append('{"(t1,doc,d1,moved,1,\"{}\",carol,team-c,t)","(t1,doc,d2,edited,1,\"{}\",carol,team-q,f)"}'::ledger.change[]);
-- A new stream whose first change has no holder.
SELECT holder, seq FROM ledger.append(ARRAY[ROW('t2', 'doc', 'd9', 'created', 1, NULL, 'dan', NULL, false)::ledger.change]);
select holder, recorded_at IS NOT NULL, seq, pos > 0, batch_order from ledger.append($1::ledger.change[]) \bind '{"(\\"\\",job,J1,job.queued,3,\\"{\\"\\"step\\"\\": \\"\\"one\\"\\"}\\",cron,ops,f)"}' \g
SELECT tenant, stream_id, kind, seq, holder, batch_order, body FROM ledger.entries ORDER BY tenant, stream_id, seq;
DROP FUNCTION ledger.append(ledger.change[]);
DROP FUNCTION ledger.plan(ledger.change[]);
DROP TABLE ledger.entries;
DROP TYPE ledger.stream_head;
DROP TYPE ledger.change;
DROP SCHEMA ledger;
