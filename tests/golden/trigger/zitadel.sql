-- The resource count triggers of Zitadel (migration steps 57 and 63 and the count_trigger and
-- delete_parent_counts_trigger templates), with their functions as they are: a trigger function that runs
-- EXECUTE ... INTO ... USING NEW or OLD, INSERT ... ON CONFLICT DO UPDATE on the table of the counts, WHEN
-- conditions, UPDATE triggers with an argument, and TRUNCATE.
CREATE SCHEMA projections;

CREATE TABLE IF NOT EXISTS projections.resource_counts
(
    id SERIAL PRIMARY KEY, -- allows for easy pagination
    instance_id TEXT NOT NULL,
    table_name TEXT NOT NULL, -- needed for trigger matching, not in reports
    parent_type TEXT NOT NULL,
    parent_id TEXT NOT NULL,
    resource_name TEXT NOT NULL, -- friendly name for reporting
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    amount INTEGER NOT NULL DEFAULT 1 CHECK (amount >= 0),

	UNIQUE (instance_id, parent_type, parent_id, table_name)
);

ALTER TABLE projections.resource_counts
    DROP CONSTRAINT resource_counts_instance_id_parent_type_parent_id_table_nam_key;

ALTER TABLE projections.resource_counts
    ADD CONSTRAINT unique_resource
        UNIQUE (instance_id, parent_type, parent_id, table_name, resource_name);

CREATE OR REPLACE FUNCTION projections.count_resource()
    RETURNS trigger
    LANGUAGE 'plpgsql' VOLATILE
AS $$
DECLARE
	-- trigger variables
	tg_table_name TEXT := TG_TABLE_SCHEMA || '.' || TG_TABLE_NAME;
	tg_parent_type TEXT := TG_ARGV[0];
	tg_instance_id_column TEXT := TG_ARGV[1];
	tg_parent_id_column TEXT := TG_ARGV[2];
	tg_resource_name TEXT := TG_ARGV[3];
	tg_update_method TEXT := coalesce(TG_ARGV[4], '');

	tg_instance_id TEXT;
	tg_parent_id TEXT;

	select_ids TEXT := format('SELECT ($1).%I, ($1).%I', tg_instance_id_column, tg_parent_id_column);
BEGIN
	IF (TG_OP = 'INSERT' OR (TG_OP = 'UPDATE' and tg_update_method = 'UP')) THEN
		EXECUTE select_ids INTO tg_instance_id, tg_parent_id USING NEW;

		INSERT INTO projections.resource_counts(instance_id, table_name, parent_type, parent_id, resource_name)
		VALUES (tg_instance_id, tg_table_name, tg_parent_type, tg_parent_id, tg_resource_name)
		ON CONFLICT (instance_id, table_name, parent_type, parent_id, resource_name) DO
		UPDATE SET updated_at = now(), amount = projections.resource_counts.amount + 1;

		RETURN NEW;
	ELSEIF (TG_OP = 'DELETE' OR (TG_OP = 'UPDATE' and tg_update_method = 'DOWN')) THEN
		EXECUTE select_ids INTO tg_instance_id, tg_parent_id USING OLD;

		UPDATE projections.resource_counts
		SET updated_at = now(), amount = amount - 1
		WHERE instance_id = tg_instance_id
			AND table_name = tg_table_name
			AND parent_type = tg_parent_type
			AND parent_id = tg_parent_id
			AND resource_name = tg_resource_name
			AND amount > 0; -- prevent check failure on negative amount.

		RETURN OLD;
	END IF;
END
$$;

CREATE OR REPLACE FUNCTION projections.delete_table_counts()
	RETURNS trigger
	LANGUAGE 'plpgsql'
AS $$
DECLARE
	-- trigger variables
	tg_table_name TEXT := TG_TABLE_SCHEMA || '.' || TG_TABLE_NAME;
BEGIN
	DELETE FROM projections.resource_counts
	WHERE table_name = tg_table_name;
END
$$;

CREATE OR REPLACE FUNCTION projections.delete_parent_counts()
	RETURNS trigger
	LANGUAGE 'plpgsql'
AS $$
DECLARE
	-- trigger variables
	tg_parent_type TEXT := TG_ARGV[0];
	tg_instance_id_column TEXT := TG_ARGV[1];
	tg_parent_id_column TEXT := TG_ARGV[2];

	tg_instance_id TEXT;
	tg_parent_id TEXT;

	select_ids TEXT := format('SELECT ($1).%I, ($1).%I', tg_instance_id_column, tg_parent_id_column);
BEGIN
	EXECUTE select_ids INTO tg_instance_id, tg_parent_id USING OLD;

	DELETE FROM projections.resource_counts
		WHERE instance_id = tg_instance_id
		AND parent_type = tg_parent_type
		AND parent_id = tg_parent_id;

	RETURN OLD;
END
$$;

CREATE TABLE projections.orgs (instance_id TEXT NOT NULL, id TEXT NOT NULL, state SMALLINT NOT NULL, PRIMARY KEY (instance_id, id));
CREATE TABLE projections.users (instance_id TEXT NOT NULL, resource_owner TEXT NOT NULL, id TEXT NOT NULL, state SMALLINT NOT NULL, PRIMARY KEY (instance_id, id));

-- Rows exist before the triggers do: the populate step of the template counts them.
INSERT INTO projections.users VALUES ('i1', 'o1', 'u0', 1), ('i1', 'o1', 'u00', 0), ('i1', 'o2', 'u000', 1);

BEGIN;
CREATE OR REPLACE TRIGGER count_user_insert
    AFTER INSERT
    ON projections.users
    FOR EACH ROW
    WHEN (NEW.state = 1)
    EXECUTE FUNCTION projections.count_resource(
        'organization',
        'instance_id',
        'resource_owner',
        'user'
    );

CREATE OR REPLACE TRIGGER count_user_delete
    AFTER DELETE
    ON projections.users
    FOR EACH ROW
    WHEN (OLD.state = 1)
    EXECUTE FUNCTION projections.count_resource(
        'organization',
        'instance_id',
        'resource_owner',
        'user'
    );

CREATE OR REPLACE TRIGGER count_user_update_up
    AFTER UPDATE
    ON projections.users
    FOR EACH ROW
    WHEN (NEW.state = 1 AND OLD.state <> 1)
    EXECUTE FUNCTION projections.count_resource(
        'organization',
        'instance_id',
        'resource_owner',
        'user',
        'UP'
    );

CREATE OR REPLACE TRIGGER count_user_update_down
    AFTER UPDATE
    ON projections.users
    FOR EACH ROW
    WHEN (NEW.state <> 1 AND OLD.state = 1)
    EXECUTE FUNCTION projections.count_resource(
        'organization',
        'instance_id',
        'resource_owner',
        'user',
        'DOWN'
    );

CREATE OR REPLACE TRIGGER truncate_user_counts
    AFTER TRUNCATE
    ON projections.users
    FOR EACH STATEMENT
    EXECUTE FUNCTION projections.delete_table_counts();

LOCK TABLE projections.users IN SHARE MODE;

INSERT INTO projections.resource_counts(
	instance_id,
    table_name,
    parent_type,
    parent_id,
    resource_name,
    amount
)
SELECT
    instance_id,
    'projections.users',
    'organization',
    resource_owner,
    'user',
    COUNT(*) AS amount
FROM projections.users
WHERE state = 1
GROUP BY (instance_id, resource_owner)
ON CONFLICT (instance_id, table_name, parent_type, parent_id, resource_name) DO
UPDATE SET updated_at = now(), amount = EXCLUDED.amount;
COMMIT;

CREATE OR REPLACE TRIGGER count_organization_insert
    AFTER INSERT
    ON projections.orgs
    FOR EACH ROW
    EXECUTE FUNCTION projections.count_resource(
        'instance',
        'instance_id',
        'instance_id',
        'organization'
    );

CREATE OR REPLACE TRIGGER count_organization_delete
    AFTER DELETE
    ON projections.orgs
    FOR EACH ROW
    EXECUTE FUNCTION projections.count_resource(
        'instance',
        'instance_id',
        'instance_id',
        'organization'
    );

CREATE OR REPLACE TRIGGER delete_parent_counts_trigger
    AFTER DELETE
    ON projections.orgs
    FOR EACH ROW
    EXECUTE FUNCTION projections.delete_parent_counts(
        'organization',
        'instance_id',
        'id'
    );

CREATE VIEW projections.counts AS
    SELECT instance_id, table_name, parent_type, parent_id, resource_name, amount
    FROM projections.resource_counts;

SELECT * FROM projections.counts ORDER BY table_name, parent_id;

-- INSERT: one row per count up, in several statements and in one.
INSERT INTO projections.orgs VALUES ('i1', 'o1', 1), ('i1', 'o2', 1);
INSERT INTO projections.orgs VALUES ('i1', 'o3', 1);
INSERT INTO projections.users VALUES ('i1', 'o1', 'u1', 1), ('i1', 'o1', 'u2', 1), ('i1', 'o2', 'u3', 0), ('i1', 'o3', 'u4', 1);
SELECT * FROM projections.counts ORDER BY table_name, parent_id;

-- UPDATE: the WHEN conditions pick the trigger and the argument counts up or down.
UPDATE projections.users SET state = 0 WHERE id IN ('u1', 'u0');
SELECT * FROM projections.counts ORDER BY table_name, parent_id;
UPDATE projections.users SET state = 1 WHERE id IN ('u3', 'u00');
UPDATE projections.users SET state = 1 WHERE id = 'u4';
SELECT * FROM projections.counts ORDER BY table_name, parent_id;

-- ON CONFLICT DO UPDATE and DO NOTHING on a table with these triggers.
INSERT INTO projections.users VALUES ('i1', 'o3', 'u4', 0), ('i1', 'o3', 'u5', 1)
    ON CONFLICT (instance_id, id) DO UPDATE SET state = EXCLUDED.state;
INSERT INTO projections.users VALUES ('i1', 'o3', 'u5', 1), ('i1', 'o3', 'u6', 1)
    ON CONFLICT DO NOTHING;
SELECT * FROM projections.counts ORDER BY table_name, parent_id;

-- DELETE with RETURNING.
DELETE FROM projections.users WHERE id IN ('u2', 'u6') RETURNING id, state;
SELECT * FROM projections.counts ORDER BY table_name, parent_id;

-- The count of a resource does not go below zero.
DELETE FROM projections.resource_counts WHERE parent_id = 'o3' AND table_name = 'projections.users';
DELETE FROM projections.users WHERE resource_owner = 'o3';
SELECT * FROM projections.counts ORDER BY table_name, parent_id;

-- Deleting a parent removes the counts of its children.
DELETE FROM projections.orgs WHERE id = 'o1';
SELECT * FROM projections.counts ORDER BY table_name, parent_id;

-- The function of the TRUNCATE trigger has no RETURN, which fails the statement even for an AFTER trigger.
TRUNCATE projections.users;
SELECT * FROM projections.counts ORDER BY table_name, parent_id;
SELECT count(*) FROM projections.users;

-- A count that overflows fails the statement that fired the trigger, and its row goes with it.
INSERT INTO projections.users VALUES ('i1', 'o2', 'u7', 1);
UPDATE projections.resource_counts SET amount = 2147483647;
INSERT INTO projections.users VALUES ('i1', 'o2', 'u8', 1);
SELECT * FROM projections.counts ORDER BY table_name, parent_id;
SELECT id, state FROM projections.users ORDER BY id;

DROP SCHEMA projections CASCADE;
