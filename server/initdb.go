package server

import (
	"context"
	"database/sql/driver"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/exec"
	"github.com/LeanFoundry/pqlite/internal/initsql"
	"github.com/LeanFoundry/pqlite/internal/pgoid"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/rewrite"
	"github.com/LeanFoundry/pqlite/internal/sched"
	"github.com/LeanFoundry/pqlite/internal/session"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
	"github.com/LeanFoundry/pqlite/internal/wire"
)

// InitProcess prepares SQLite for pqlite: memory statistics must be on before SQLite's first use in the process,
// so a program that uses SQLite itself (another driver, a backup check) before it opens a pqlite database calls it
// first. The first call wins: tmpDir, when not empty, sets SQLITE_TMPDIR as Config.Dir does at Open.
func InitProcess(tmpDir string) error { return sqlitex.InitProcess(tmpDir) }

// Init creates the data directory dir and a database in it, with the system catalogs and the objects of the
// system SQL files that pqlite can create; user names the superuser. It returns how many statements of those files
// ran and how many of them it skipped.
func Init(dir, user string) (total, skipped int, err error) {
	res, err := createDatabase(dir, user)
	return res.total, len(res.skipped), err
}

// initResult says how many statements of the system SQL files initdb ran, and which of them it
// skipped.
type initResult struct {
	total   int
	skipped []initsql.Skip
}

// createDatabase makes the database in dir and fills it: catalog.Init, then the statements of
// system_functions.sql, system_views.sql and information_schema.sql, in the order of initdb.c. If
// filling it fails, the database file and its -wal and -shm are removed. A failure before that
// (the directory, the lock, a database already there, opening the file) leaves everything as it
// was, and so does a failure to close the finished database, which is returned with its result.
func createDatabase(dir, user string) (initResult, error) {
	return createWith(dir, user, populate)
}

// fillFunc fills a new database, as populate does.
type fillFunc func(ctx context.Context, db *sqlitex.DB, h *session.Handler, poolSize int, user string) (initResult, error)

// createWith is createDatabase with the function that fills the database.
func createWith(dir, user string, fill fillFunc) (initResult, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return initResult{}, err
	}
	path := filepath.Join(dir, DBFile)
	lock, err := Lock(path)
	if err != nil {
		return initResult{}, err
	}
	defer lock.Close()
	if _, err := os.Stat(path); err == nil {
		return initResult{}, fmt.Errorf("database %s already exists", path)
	}
	h, err := session.NewHandler(session.Config{})
	if err != nil {
		return initResult{}, err
	}
	goLimit, hard, soft := MemoryShares(h.Int("pqlite.memory_limit") << 10)
	debug.SetMemoryLimit(goLimit)
	poolSize := int(h.Int("pqlite.pool_size"))
	db, err := sqlitex.Open(sqlitex.Options{
		Path:          path,
		PoolSize:      poolSize,
		TmpDir:        dir,
		HardHeapLimit: hard,
		SoftHeapLimit: soft,
		Call:          session.Dispatch,
		Agg:           exec.AggDispatch,
	})
	if err != nil {
		return initResult{}, err
	}
	res, err := fill(context.Background(), db, h, poolSize, user)
	if err != nil {
		db.Close()
		for _, suffix := range []string{"", "-wal", "-shm"} {
			os.Remove(path + suffix)
		}
		return res, err
	}
	return res, db.Close()
}

// setupSchema are the two statements of setup_schema (initdb.c:1976, 1981) that follow
// information_schema.sql. The first needs the table that file creates; the second needs COPY.
const setupSchema = `UPDATE information_schema.sql_implementation_info
  SET character_value = '18.07.0000'
  WHERE implementation_info_name = 'DBMS VERSION';

COPY information_schema.sql_features
  (feature_id, feature_name, sub_feature_id,
  sub_feature_name, is_supported, comments)
  FROM E'sql_features.txt';

`

// pqliteViews are pg_available_extensions and pg_prepared_xacts, the views of system_views.sql (:403, :417)
// over a constant list of the one extension that pqlite has and over no rows: pqlite cannot call the
// set-returning functions that those views read, pg_available_extensions() and pg_prepared_xact()
// (it has no two-phase commit). They are also the views tables, columns and views of information_schema
// (information_schema.sql:1948, :667, :2599), domains and domain_constraints (:966, :915), which need SQL functions and the privilege
// functions that pqlite does not have: the helper functions are inlined, and there is no privilege filter,
// because the one user that can connect owns everything. The domains of information_schema.sql exist, so the
// tables, views and domain_constraints that it made, which need pg_relation_is_updatable and pg_has_role, are dropped for these.
// view_definition is pqlite_get_viewdef of the view, which is pg_get_viewdef but NULL for a view that it refuses (a function that
// pqlite_get_viewdef alone provides, created first below), and a view always reports YES for insertable and updatable.
//
// information_schema.sql ends with the search_path information_schema, since its first command, which creates the
// schema, now succeeds; the first command here sets it back, as the views of pg_catalog need it.
const pqliteViews = `SET search_path TO pg_catalog;

CREATE FUNCTION pg_catalog.pqlite_get_viewdef(oid) RETURNS text AS 'pqlite', 'pqlite_get_viewdef' LANGUAGE C STABLE STRICT;

CREATE VIEW pg_available_extensions AS
    SELECT E.name, E.default_version, X.extversion AS installed_version,
           E.comment
      FROM (SELECT 'plpgsql'::name AS name, '1.0'::text AS default_version,
                   'PL/pgSQL procedural language'::text AS comment) AS E
           LEFT JOIN pg_extension AS X ON E.name = X.extname;

CREATE VIEW pg_prepared_xacts AS
    SELECT P.transaction, P.gid, P.prepared,
           U.rolname AS owner, D.datname AS database
    FROM (SELECT NULL::xid AS transaction, NULL::text AS gid, NULL::timestamptz AS prepared,
                 NULL::oid AS ownerid, NULL::oid AS dbid WHERE false) AS P
         LEFT JOIN pg_authid U ON P.ownerid = U.oid
         LEFT JOIN pg_database D ON P.dbid = D.oid;

DROP VIEW information_schema.tables;
DROP VIEW information_schema.views;
DROP VIEW information_schema.domain_constraints;

CREATE VIEW information_schema.tables AS
    SELECT CAST(current_database() AS name) AS table_catalog,
           CAST(nc.nspname AS name) AS table_schema,
           CAST(c.relname AS name) AS table_name,

           CAST(
             CASE WHEN nc.oid = pg_my_temp_schema() THEN 'LOCAL TEMPORARY'
                  WHEN c.relkind IN ('r', 'p') THEN 'BASE TABLE'
                  WHEN c.relkind = 'v' THEN 'VIEW'
                  WHEN c.relkind = 'f' THEN 'FOREIGN'
                  ELSE null END
             AS varchar) AS table_type,

           CAST(null AS name) AS self_referencing_column_name,
           CAST(null AS varchar) AS reference_generation,

           CAST(CASE WHEN t.typname IS NOT NULL THEN current_database() ELSE null END AS name) AS user_defined_type_catalog,
           CAST(nt.nspname AS name) AS user_defined_type_schema,
           CAST(t.typname AS name) AS user_defined_type_name,

           CAST(CASE WHEN c.relkind IN ('r', 'p') THEN 'YES' ELSE 'NO' END AS varchar(3)) AS is_insertable_into,

           CAST(CASE WHEN t.typname IS NOT NULL THEN 'YES' ELSE 'NO' END AS varchar(3)) AS is_typed,
           CAST(null AS varchar) AS commit_action

    FROM pg_namespace nc JOIN pg_class c ON (nc.oid = c.relnamespace)
           LEFT JOIN (pg_type t JOIN pg_namespace nt ON (t.typnamespace = nt.oid)) ON (c.reloftype = t.oid)

    WHERE c.relkind IN ('r', 'v', 'f', 'p')
          AND (NOT pg_is_other_temp_schema(nc.oid));

CREATE VIEW information_schema.columns AS
    SELECT CAST(current_database() AS name) AS table_catalog,
           CAST(nc.nspname AS name) AS table_schema,
           CAST(c.relname AS name) AS table_name,
           CAST(a.attname AS name) AS column_name,
           CAST(a.attnum AS int4) AS ordinal_position,
           CAST(CASE WHEN a.attgenerated = '' THEN pg_get_expr(ad.adbin, ad.adrelid) END AS varchar) AS column_default,
           CAST(CASE WHEN a.attnotnull OR (t.typtype = 'd' AND t.typnotnull) THEN 'NO' ELSE 'YES' END
             AS varchar(3))
             AS is_nullable,

           CAST(
             CASE WHEN t.typtype = 'd' THEN
               CASE WHEN bt.typelem <> 0 AND bt.typlen = -1 THEN 'ARRAY'
                    WHEN nbt.nspname = 'pg_catalog' THEN format_type(t.typbasetype, null)
                    ELSE 'USER-DEFINED' END
             ELSE
               CASE WHEN t.typelem <> 0 AND t.typlen = -1 THEN 'ARRAY'
                    WHEN nt.nspname = 'pg_catalog' THEN format_type(a.atttypid, null)
                    ELSE 'USER-DEFINED' END
             END
             AS varchar)
             AS data_type,

           CAST(
             CASE WHEN tt.typmod = -1 THEN null
                  WHEN tt.typid IN (1042, 1043) THEN tt.typmod - 4
                  WHEN tt.typid IN (1560, 1562) THEN tt.typmod
                  ELSE null END
             AS int4)
             AS character_maximum_length,

           CAST(
             CASE WHEN tt.typid IN (25, 1042, 1043)
                  THEN CASE WHEN tt.typmod = -1 THEN CAST(2^30 AS integer)
                            ELSE (tt.typmod - 4) * 4 END
                  ELSE null END
             AS int4)
             AS character_octet_length,

           CAST(
             CASE tt.typid
               WHEN 21 THEN 16
               WHEN 23 THEN 32
               WHEN 20 THEN 64
               WHEN 1700 THEN CASE WHEN tt.typmod = -1 THEN null ELSE ((tt.typmod - 4) >> 16) & 65535 END
               WHEN 700 THEN 24
               WHEN 701 THEN 53
               ELSE null END
             AS int4)
             AS numeric_precision,

           CAST(
             CASE WHEN tt.typid IN (21, 23, 20, 700, 701) THEN 2
                  WHEN tt.typid = 1700 THEN 10
                  ELSE null END
             AS int4)
             AS numeric_precision_radix,

           CAST(
             CASE WHEN tt.typid IN (21, 23, 20) THEN 0
                  WHEN tt.typid = 1700 THEN CASE WHEN tt.typmod = -1 THEN null ELSE (tt.typmod - 4) & 65535 END
                  ELSE null END
             AS int4)
             AS numeric_scale,

           CAST(
             CASE WHEN tt.typid = 1082 THEN 0
                  WHEN tt.typid IN (1083, 1114, 1184, 1266) THEN CASE WHEN tt.typmod < 0 THEN 6 ELSE tt.typmod END
                  WHEN tt.typid = 1186 THEN CASE WHEN tt.typmod < 0 OR tt.typmod & 65535 = 65535 THEN 6 ELSE tt.typmod & 65535 END
                  ELSE null END
             AS int4)
             AS datetime_precision,

           CAST(
             CASE WHEN tt.typid = 1186 AND format_type(tt.typid, tt.typmod) LIKE 'interval %'
                  THEN upper(substr(format_type(tt.typid, tt.typmod), 10))
                  ELSE null END
             AS varchar)
             AS interval_type,
           CAST(null AS int4) AS interval_precision,

           CAST(null AS name) AS character_set_catalog,
           CAST(null AS name) AS character_set_schema,
           CAST(null AS name) AS character_set_name,

           CAST(CASE WHEN nco.nspname IS NOT NULL THEN current_database() END AS name) AS collation_catalog,
           CAST(nco.nspname AS name) AS collation_schema,
           CAST(co.collname AS name) AS collation_name,

           CAST(CASE WHEN t.typtype = 'd' THEN current_database() ELSE null END
             AS name) AS domain_catalog,
           CAST(CASE WHEN t.typtype = 'd' THEN nt.nspname ELSE null END
             AS name) AS domain_schema,
           CAST(CASE WHEN t.typtype = 'd' THEN t.typname ELSE null END
             AS name) AS domain_name,

           CAST(current_database() AS name) AS udt_catalog,
           CAST(coalesce(nbt.nspname, nt.nspname) AS name) AS udt_schema,
           CAST(coalesce(bt.typname, t.typname) AS name) AS udt_name,

           CAST(null AS name) AS scope_catalog,
           CAST(null AS name) AS scope_schema,
           CAST(null AS name) AS scope_name,

           CAST(null AS int4) AS maximum_cardinality,
           CAST(CAST(a.attnum AS text) AS name) AS dtd_identifier,
           CAST('NO' AS varchar(3)) AS is_self_referencing,

           CAST(CASE WHEN a.attidentity IN ('a', 'd') THEN 'YES' ELSE 'NO' END AS varchar(3)) AS is_identity,
           CAST(CASE a.attidentity WHEN 'a' THEN 'ALWAYS' WHEN 'd' THEN 'BY DEFAULT' END AS varchar) AS identity_generation,
           CAST(CAST(seq.seqstart AS text) AS varchar) AS identity_start,
           CAST(CAST(seq.seqincrement AS text) AS varchar) AS identity_increment,
           CAST(CAST(seq.seqmax AS text) AS varchar) AS identity_maximum,
           CAST(CAST(seq.seqmin AS text) AS varchar) AS identity_minimum,
           CAST(CASE WHEN seq.seqcycle THEN 'YES' ELSE 'NO' END AS varchar(3)) AS identity_cycle,

           CAST(CASE WHEN a.attgenerated <> '' THEN 'ALWAYS' ELSE 'NEVER' END AS varchar) AS is_generated,
           CAST(CASE WHEN a.attgenerated <> '' THEN pg_get_expr(ad.adbin, ad.adrelid) END AS varchar) AS generation_expression,

           CAST(CASE WHEN c.relkind IN ('r', 'p') THEN 'YES' ELSE 'NO' END AS varchar(3)) AS is_updatable

    FROM (pg_attribute a LEFT JOIN pg_attrdef ad ON attrelid = adrelid AND attnum = adnum)
         JOIN (pg_class c JOIN pg_namespace nc ON (c.relnamespace = nc.oid)) ON a.attrelid = c.oid
         JOIN (pg_type t JOIN pg_namespace nt ON (t.typnamespace = nt.oid)) ON a.atttypid = t.oid
         LEFT JOIN (pg_type bt JOIN pg_namespace nbt ON (bt.typnamespace = nbt.oid))
           ON (t.typtype = 'd' AND t.typbasetype = bt.oid)
         LEFT JOIN (pg_collation co JOIN pg_namespace nco ON (co.collnamespace = nco.oid))
           ON a.attcollation = co.oid AND (nco.nspname <> 'pg_catalog' OR co.collname <> 'default')
         LEFT JOIN (pg_depend dep JOIN pg_sequence seq ON (dep.classid = 'pg_class'::regclass AND dep.objid = seq.seqrelid AND dep.deptype = 'i'))
           ON (dep.refclassid = 'pg_class'::regclass AND dep.refobjid = c.oid AND dep.refobjsubid = a.attnum)
         CROSS JOIN LATERAL (SELECT CASE WHEN t.typtype = 'd' THEN t.typbasetype ELSE a.atttypid END AS typid,
                                    CASE WHEN t.typtype = 'd' THEN t.typtypmod ELSE a.atttypmod END AS typmod) AS tt

    WHERE (NOT pg_is_other_temp_schema(nc.oid))

          AND a.attnum > 0 AND NOT a.attisdropped
          AND c.relkind IN ('r', 'v', 'f', 'p');

CREATE VIEW information_schema.views AS
    SELECT CAST(current_database() AS name) AS table_catalog,
           CAST(nc.nspname AS name) AS table_schema,
           CAST(c.relname AS name) AS table_name,

           CAST(pqlite_get_viewdef(c.oid) AS varchar) AS view_definition,

           CAST(
             CASE WHEN 'check_option=cascaded' = ANY (c.reloptions)
                  THEN 'CASCADED'
                  WHEN 'check_option=local' = ANY (c.reloptions)
                  THEN 'LOCAL'
                  ELSE 'NONE' END
             AS varchar) AS check_option,

           CAST('NO' AS varchar(3)) AS is_updatable,
           CAST('NO' AS varchar(3)) AS is_insertable_into,

           CAST(
             -- TRIGGER_TYPE_ROW + TRIGGER_TYPE_INSTEAD + TRIGGER_TYPE_UPDATE
             CASE WHEN EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = c.oid AND tgtype & 81 = 81)
                  THEN 'YES' ELSE 'NO' END
           AS varchar(3)) AS is_trigger_updatable,

           CAST(
             -- TRIGGER_TYPE_ROW + TRIGGER_TYPE_INSTEAD + TRIGGER_TYPE_DELETE
             CASE WHEN EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = c.oid AND tgtype & 73 = 73)
                  THEN 'YES' ELSE 'NO' END
           AS varchar(3)) AS is_trigger_deletable,

           CAST(
             -- TRIGGER_TYPE_ROW + TRIGGER_TYPE_INSTEAD + TRIGGER_TYPE_INSERT
             CASE WHEN EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = c.oid AND tgtype & 69 = 69)
                  THEN 'YES' ELSE 'NO' END
           AS varchar(3)) AS is_trigger_insertable_into

    FROM pg_namespace nc, pg_class c

    WHERE c.relnamespace = nc.oid
          AND c.relkind = 'v'
          AND (NOT pg_is_other_temp_schema(nc.oid));

CREATE VIEW information_schema.domain_constraints AS
    SELECT CAST(current_database() AS name) AS constraint_catalog,
           CAST(rs.nspname AS name) AS constraint_schema,
           CAST(con.conname AS name) AS constraint_name,
           CAST(current_database() AS name) AS domain_catalog,
           CAST(n.nspname AS name) AS domain_schema,
           CAST(t.typname AS name) AS domain_name,
           CAST(CASE WHEN condeferrable THEN 'YES' ELSE 'NO' END AS varchar(3)) AS is_deferrable,
           CAST(CASE WHEN condeferred THEN 'YES' ELSE 'NO' END AS varchar(3)) AS initially_deferred
    FROM pg_namespace rs, pg_namespace n, pg_constraint con, pg_type t
    WHERE rs.oid = con.connamespace
          AND n.oid = t.typnamespace
          AND t.oid = con.contypid;

CREATE VIEW information_schema.domains AS
    SELECT CAST(current_database() AS name) AS domain_catalog,
           CAST(nt.nspname AS name) AS domain_schema,
           CAST(t.typname AS name) AS domain_name,

           CAST(
             CASE WHEN t.typelem <> 0 AND t.typlen = -1 THEN 'ARRAY'
                  WHEN nbt.nspname = 'pg_catalog' THEN format_type(t.typbasetype, null)
                  ELSE 'USER-DEFINED' END
             AS varchar)
             AS data_type,

           CAST(
             CASE WHEN t.typtypmod = -1 THEN null
                  WHEN t.typbasetype IN (1042, 1043) THEN t.typtypmod - 4
                  WHEN t.typbasetype IN (1560, 1562) THEN t.typtypmod
                  ELSE null END
             AS int4)
             AS character_maximum_length,

           CAST(
             CASE WHEN t.typbasetype IN (25, 1042, 1043)
                  THEN CASE WHEN t.typtypmod = -1 THEN CAST(2^30 AS integer)
                            ELSE (t.typtypmod - 4) * 4 END
                  ELSE null END
             AS int4)
             AS character_octet_length,

           CAST(null AS name) AS character_set_catalog,
           CAST(null AS name) AS character_set_schema,
           CAST(null AS name) AS character_set_name,

           CAST(CASE WHEN nco.nspname IS NOT NULL THEN current_database() END AS name) AS collation_catalog,
           CAST(nco.nspname AS name) AS collation_schema,
           CAST(co.collname AS name) AS collation_name,

           CAST(
             CASE t.typbasetype
               WHEN 21 THEN 16
               WHEN 23 THEN 32
               WHEN 20 THEN 64
               WHEN 1700 THEN CASE WHEN t.typtypmod = -1 THEN null ELSE ((t.typtypmod - 4) >> 16) & 65535 END
               WHEN 700 THEN 24
               WHEN 701 THEN 53
               ELSE null END
             AS int4)
             AS numeric_precision,

           CAST(
             CASE WHEN t.typbasetype IN (21, 23, 20, 700, 701) THEN 2
                  WHEN t.typbasetype = 1700 THEN 10
                  ELSE null END
             AS int4)
             AS numeric_precision_radix,

           CAST(
             CASE WHEN t.typbasetype IN (21, 23, 20) THEN 0
                  WHEN t.typbasetype = 1700 THEN CASE WHEN t.typtypmod = -1 THEN null ELSE (t.typtypmod - 4) & 65535 END
                  ELSE null END
             AS int4)
             AS numeric_scale,

           CAST(
             CASE WHEN t.typbasetype = 1082 THEN 0
                  WHEN t.typbasetype IN (1083, 1114, 1184, 1266) THEN CASE WHEN t.typtypmod < 0 THEN 6 ELSE t.typtypmod END
                  WHEN t.typbasetype = 1186 THEN CASE WHEN t.typtypmod < 0 OR t.typtypmod & 65535 = 65535 THEN 6 ELSE t.typtypmod & 65535 END
                  ELSE null END
             AS int4)
             AS datetime_precision,

           CAST(
             CASE WHEN t.typbasetype = 1186 AND format_type(t.typbasetype, t.typtypmod) LIKE 'interval %'
                  THEN upper(substr(format_type(t.typbasetype, t.typtypmod), 10))
                  ELSE null END
             AS varchar)
             AS interval_type,
           CAST(null AS int4) AS interval_precision,

           CAST(t.typdefault AS varchar) AS domain_default,

           CAST(current_database() AS name) AS udt_catalog,
           CAST(nbt.nspname AS name) AS udt_schema,
           CAST(bt.typname AS name) AS udt_name,

           CAST(null AS name) AS scope_catalog,
           CAST(null AS name) AS scope_schema,
           CAST(null AS name) AS scope_name,

           CAST(null AS int4) AS maximum_cardinality,
           CAST('1' AS name) AS dtd_identifier

    FROM (pg_type t JOIN pg_namespace nt ON t.typnamespace = nt.oid)
         JOIN (pg_type bt JOIN pg_namespace nbt ON bt.typnamespace = nbt.oid)
           ON (t.typbasetype = bt.oid AND t.typtype = 'd')
         LEFT JOIN (pg_collation co JOIN pg_namespace nco ON (co.collnamespace = nco.oid))
           ON t.typcollation = co.oid AND (nco.nspname <> 'pg_catalog' OR co.collname <> 'default');

`

// populate runs catalog.Init and the SQL files on db through a session of the superuser, with the
// search_path that initdb's backend has. It leaves next_oid at 16384 and the database checkpointed.
func populate(ctx context.Context, db *sqlitex.DB, h *session.Handler, poolSize int, user string) (initResult, error) {
	w := db.Writer()
	if err := catalog.Init(ctx, w, catalog.InitOptions{Superuser: user}); err != nil {
		return initResult{}, err
	}
	// Like initdb -F: nothing is synced until the end.
	if _, err := w.Exec(ctx, "PRAGMA synchronous=OFF"); err != nil {
		return initResult{}, err
	}
	sch := sched.New(sched.Config[*sqlitex.Conn]{
		PoolSize:  poolSize,
		OpenRead:  db.OpenReader,
		OpenWrite: func() (*sqlitex.Conn, error) { return w, nil },
	})
	defer sch.Close()
	cat := catalog.NewCache(2 << 20)
	cat.SetOIDFloor(12000) // FirstUnpinnedObjectId: initdb allocates below 16384 and this is where its objects start
	h.SetScheduler(sch)
	h.SetCaches(cat, rewrite.NewCache(4<<20))
	ws, err := h.Open(ctx, wire.Startup{User: user, Database: "template1", Params: map[string]string{"search_path": "pg_catalog"}})
	if err != nil {
		return initResult{}, err
	}
	defer ws.Close() // before sch.Close: the writer goes back first
	s := ws.(*session.Session)
	s.SetAllowSystemTableMods(true) // initdb's -O

	var res initResult
	run := func(name, src string) error {
		skipped, total, err := initsql.Run(ctx, s, name, src)
		res.skipped = append(res.skipped, skipped...)
		res.total += total
		return err
	}
	for _, name := range initsql.Files {
		src, err := initsql.Read(name)
		if err != nil {
			return res, err
		}
		if err := run(name, src); err != nil {
			return res, err
		}
	}
	if err := run("setup_schema", setupSchema); err != nil {
		return res, err
	}
	if err := installPlpgsql(ctx, w); err != nil {
		return res, err
	}
	if err := run("pqlite", pqliteViews); err != nil {
		return res, err
	}
	if err := finishOIDs(ctx, w); err != nil {
		return res, err
	}
	return res, checkpoint(ctx, w)
}

// checkpoint makes the writer sync again and moves the whole WAL into the database file, so that
// initdb ends with the data on disk and an empty WAL.
func checkpoint(ctx context.Context, w *sqlitex.Conn) error {
	for _, q := range []string{"PRAGMA synchronous=FULL", "PRAGMA wal_checkpoint(TRUNCATE)"} {
		if _, err := w.Exec(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// installPlpgsql adds the pg_extension and pg_language rows that load_plpgsql (initdb.c:1992) leaves with
// CREATE EXTENSION plpgsql, with the values of plpgsql.control (version 1.0, not relocatable, schema
// pg_catalog) and the bootstrap superuser (OID 10) as owner. SQL cannot insert them: pqlite refuses DML on a
// catalog table.
func installPlpgsql(ctx context.Context, w *sqlitex.Conn) error {
	allocOID := func() (driver.Value, error) {
		r, err := w.Query(ctx, `UPDATE pqlite_meta SET value = value + 1 WHERE key = 'next_oid' RETURNING value - 1`)
		if err != nil {
			return nil, err
		}
		dest := make([]driver.Value, 1)
		err = r.Next(dest)
		r.Close()
		if err != nil {
			return nil, fmt.Errorf("allocating an OID: %w", err)
		}
		return dest[0], nil
	}
	extOID, err := allocOID()
	if err != nil {
		return err
	}
	if _, err := w.Exec(ctx, `INSERT INTO pg_extension (oid, extname, extowner, extnamespace, extrelocatable, extversion)
		VALUES (?, 'plpgsql', 10, 11, 0, '1.0')`, extOID); err != nil {
		return err
	}
	// The three functions of the language, as plpgsql--1.0.sql creates them in pg_catalog: the handler that a PL function
	// calls, the one of DO blocks, and the validator of CREATE FUNCTION. pg_language names them, and psql's \dL lists
	// the languages whose lanplcallfoid is not 0.
	var funcs [3]driver.Value
	for i, f := range []struct {
		name, args string
		nargs      int
		ret        int
		strict     int
	}{
		{"plpgsql_call_handler", "", 0, 2280, 0},
		{"plpgsql_inline_handler", "2281", 1, 2278, 1},
		{"plpgsql_validator", "26", 1, 2278, 1},
	} {
		if funcs[i], err = allocOID(); err != nil {
			return err
		}
		argTypes, err := oidVector(f.args)
		if err != nil {
			return err
		}
		if _, err := w.Exec(ctx, `INSERT INTO pg_proc (oid, proname, pronamespace, proowner, prolang, provariadic, prosupport, prokind, prosecdef, proleakproof,
			proisstrict, proretset, provolatile, proparallel, pronargs, pronargdefaults, prorettype, proargtypes, prosrc, probin, procost, prorows)
			VALUES (?, ?, 11, 10, 13, 0, 0, 'f', 0, 0, ?, 0, 'v', 'u', ?, 0, ?, ?, ?, '$libdir/plpgsql', 1.0, 0.0)`,
			funcs[i], f.name, int64(f.strict), int64(f.nargs), int64(f.ret), argTypes, f.name); err != nil {
			return err
		}
	}
	lanOID, err := allocOID()
	if err != nil {
		return err
	}
	_, err = w.Exec(ctx, `INSERT INTO pg_language (oid, lanname, lanowner, lanispl, lanpltrusted, lanplcallfoid, laninline, lanvalidator)
		VALUES (?, 'plpgsql', 10, 1, 1, ?, ?, ?)`, lanOID, funcs[0], funcs[1], funcs[2])
	if err != nil {
		return err
	}
	// COMMENT ON LANGUAGE of plpgsql--1.0.sql, which psql's \dL shows.
	if _, err = w.Exec(ctx, `INSERT INTO pg_description (objoid, classoid, objsubid, description) VALUES (?, 2612, 0, 'PL/pgSQL procedural language')`, lanOID); err != nil {
		return err
	}
	// What PostgreSQL 18.7 records: the language needs its three functions, and the extension has the language and the
	// functions as members, so that DROP FUNCTION and DROP LANGUAGE of them are refused.
	dep := func(class, obj, refClass, ref driver.Value, typ string) error {
		_, err := w.Exec(ctx, `INSERT INTO pg_depend (classid, objid, objsubid, refclassid, refobjid, refobjsubid, deptype) VALUES (?, ?, 0, ?, ?, 0, ?)`, class, obj, refClass, ref, typ)
		return err
	}
	for _, f := range funcs {
		if err := dep(int64(2612), lanOID, int64(1255), f, "n"); err != nil {
			return err
		}
		if err := dep(int64(1255), f, int64(3079), extOID, "e"); err != nil {
			return err
		}
	}
	return dep(int64(2612), lanOID, int64(3079), extOID, "e")
}

// oidVector is the stored form of the oidvector with the space separated OIDs in text.
func oidVector(text string) (driver.Value, error) {
	typ, _ := pgtypes.Lookup(pgoid.OIDVECTOROID)
	return typ.In(text, -1, nil)
}

// finishOIDs fails if initdb allocated an OID of 16384 (FirstNormalObjectId) or more, and sets
// next_oid to 16384, where the OIDs of a user's objects start.
func finishOIDs(ctx context.Context, w *sqlitex.Conn) error {
	r, err := w.Query(ctx, `SELECT value FROM pqlite_meta WHERE key = 'next_oid'`)
	if err != nil {
		return err
	}
	dest := make([]driver.Value, 1)
	err = r.Next(dest)
	r.Close()
	if err != nil {
		return fmt.Errorf("reading next_oid: %w", err)
	}
	if next, _ := dest[0].(int64); next > 16384 {
		return fmt.Errorf("the SQL files allocated OIDs past 16383: next_oid is %d", next)
	}
	_, err = w.Exec(ctx, `UPDATE pqlite_meta SET value = 16384 WHERE key = 'next_oid'`)
	return err
}
