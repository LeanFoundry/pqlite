package ddl

import (
	"context"
	"math"
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/gucval"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	nodes "github.com/LeanFoundry/pqlite/third_party/omni/ast"
)

const (
	// MIN_BAS_VAC_RING_SIZE_KB and MAX_BAS_VAC_RING_SIZE_KB (miscadmin.h:278), the limits of BUFFER_USAGE_LIMIT.
	minVacRingKB = 128
	maxVacRingKB = 16 * 1024 * 1024
	// MAX_PARALLEL_WORKER_LIMIT (bgworker_internals.h:24).
	maxParallelWorkers = 1024
)

// defGetString is defGetString (define.c:34) for the values that an option list has: the option needs
// a value.
func defGetString(d *nodes.DefElem) (string, error) {
	if d.Arg == nil {
		return "", pgerr.New(pgerr.SyntaxError, "%s requires a parameter", d.Defname)
	}
	return defString(d)
}

// defGetBoolean is defGetBoolean (define.c:93): no value is true, and the others are 0, 1 and the
// strings true, false, on and off.
func defGetBoolean(d *nodes.DefElem) (bool, error) {
	if d.Arg == nil {
		return true, nil
	}
	if i, ok := d.Arg.(*nodes.Integer); ok {
		if i.Ival == 0 || i.Ival == 1 {
			return i.Ival == 1, nil
		}
	} else {
		s, err := defGetString(d)
		if err != nil {
			return false, err
		}
		switch strings.ToLower(s) {
		case "true", "on":
			return true, nil
		case "false", "off":
			return false, nil
		}
	}
	return false, pgerr.New(pgerr.SyntaxError, "%s requires a Boolean value", d.Defname)
}

// defGetInt32 is defGetInt32 (define.c:150). PostgreSQL's lexer makes a Float of an integer literal that
// does not fit an int4, and of -2147483648 whose digits do not, so only -2147483647..2147483647 is an
// Integer there; the parser of pqlite gives an Integer of any int64.
func defGetInt32(d *nodes.DefElem) (int32, error) {
	if i, ok := d.Arg.(*nodes.Integer); ok && i.Ival > math.MinInt32 && i.Ival <= math.MaxInt32 {
		return int32(i.Ival), nil
	}
	return 0, pgerr.New(pgerr.SyntaxError, "%s requires an integer value", d.Defname)
}

// execVacuum is ExecVacuum (vacuum.c:162) and vacuum() (vacuum.c:488). VACUUM and ANALYZE change no
// catalog row: what is left of them is SQLite's ANALYZE of the tables they name, or of the database.
// pqlite has no inheritance tables, TOAST tables or foreign tables, so a relation is
// vacuumable and analyzable if it is a table, a partitioned table or a materialized view, and the roles that pqlite has
// are superusers, which pass vacuum_is_permitted_for_relation.
func execVacuum(ctx context.Context, x *Ctx, n *nodes.VacuumStmt) error {
	var skipLocked, analyze, freeze, full, disablePageSkipping, skipDatabaseStats, onlyDatabaseStats bool
	processToast := true
	nworkers := int32(0)
	ringSize := int64(-1)
	var defs []nodes.Node
	if n.Options != nil {
		defs = n.Options.Items
	}
	for _, it := range defs {
		opt := it.(*nodes.DefElem)
		var err error
		switch {
		case opt.Defname == "verbose":
			_, err = defGetBoolean(opt)
		case opt.Defname == "skip_locked":
			skipLocked, err = defGetBoolean(opt)
		case opt.Defname == "buffer_usage_limit":
			var s, hint string
			var ok bool
			if s, err = defGetString(opt); err != nil {
				return err
			}
			if ringSize, hint, ok = gucval.ParseInt(s, "kB"); !ok || ringSize != 0 && (ringSize < minVacRingKB || ringSize > maxVacRingKB) {
				pe := pgerr.New(pgerr.InvalidParameterValue, "BUFFER_USAGE_LIMIT option must be 0 or between %d kB and %d kB", minVacRingKB, maxVacRingKB)
				pe.Hint = hint
				return pe
			}
		case !n.IsVacuumCmd:
			return x.optionError(opt, `unrecognized ANALYZE option "%s"`, opt.Defname)
		case opt.Defname == "analyze":
			analyze, err = defGetBoolean(opt)
		case opt.Defname == "freeze":
			freeze, err = defGetBoolean(opt)
		case opt.Defname == "full":
			full, err = defGetBoolean(opt)
		case opt.Defname == "disable_page_skipping":
			disablePageSkipping, err = defGetBoolean(opt)
		case opt.Defname == "index_cleanup":
			// No value and the string auto are auto; anything else is a Boolean.
			if opt.Arg != nil {
				var s string
				if s, err = defGetString(opt); err == nil && !strings.EqualFold(s, "auto") {
					_, err = defGetBoolean(opt)
				}
			}
		case opt.Defname == "process_main", opt.Defname == "truncate":
			_, err = defGetBoolean(opt)
		case opt.Defname == "process_toast":
			processToast, err = defGetBoolean(opt)
		case opt.Defname == "parallel":
			if opt.Arg == nil {
				return x.optionError(opt, "parallel option requires a value between 0 and %d", maxParallelWorkers)
			}
			if nworkers, err = defGetInt32(opt); err == nil && (nworkers < 0 || nworkers > maxParallelWorkers) {
				return x.optionError(opt, "parallel workers for vacuum must be between 0 and %d", maxParallelWorkers)
			}
		case opt.Defname == "skip_database_stats":
			skipDatabaseStats, err = defGetBoolean(opt)
		case opt.Defname == "only_database_stats":
			onlyDatabaseStats, err = defGetBoolean(opt)
		default:
			return x.optionError(opt, `unrecognized VACUUM option "%s"`, opt.Defname)
		}
		if err != nil {
			return err
		}
	}
	vacuum := n.IsVacuumCmd
	doAnalyze := !vacuum || analyze // VACOPT_ANALYZE
	var rels []*nodes.VacuumRelation
	if n.Rels != nil {
		for _, r := range n.Rels.Items {
			rels = append(rels, r.(*nodes.VacuumRelation))
		}
	}

	if full && nworkers > 0 {
		return pgerr.New(pgerr.FeatureNotSupported, "VACUUM FULL cannot be performed in parallel")
	}
	if ringSize != -1 && full && !doAnalyze {
		return pgerr.New(pgerr.FeatureNotSupported, "BUFFER_USAGE_LIMIT cannot be specified for VACUUM FULL")
	}
	if !doAnalyze {
		for _, r := range rels {
			if r.VaCols != nil {
				return pgerr.New(pgerr.FeatureNotSupported, "ANALYZE option must be specified when a column list is provided")
			}
		}
	}
	if full && disablePageSkipping {
		return pgerr.New(pgerr.FeatureNotSupported, "VACUUM option DISABLE_PAGE_SKIPPING cannot be used with FULL")
	}
	if full && !processToast {
		return pgerr.New(pgerr.FeatureNotSupported, "PROCESS_TOAST required with VACUUM FULL")
	}
	if onlyDatabaseStats {
		if rels != nil {
			return pgerr.New(pgerr.FeatureNotSupported, "ONLY_DATABASE_STATS cannot be specified with a list of tables")
		}
		if skipLocked || analyze || freeze || full || disablePageSkipping || skipDatabaseStats {
			return pgerr.New(pgerr.FeatureNotSupported, "ONLY_DATABASE_STATS cannot be specified with other VACUUM options")
		}
	}

	// vacuum(): VACUUM cannot run in a transaction block, ANALYZE can.
	if vacuum {
		if err := preventInTransactionBlock(x, "VACUUM"); err != nil {
			return err
		}
	}
	if onlyDatabaseStats {
		return nil
	}
	if rels == nil {
		// Every table of the database, which is what SQLite's ANALYZE does.
		if doAnalyze {
			_, err := x.Conn.Exec(ctx, "ANALYZE")
			return err
		}
		return nil
	}
	// expand_vacuum_rel (vacuum.c:899) looks up all the relations before any is processed.
	classes := make([]*catalog.Class, len(rels))
	for i, r := range rels {
		var err error
		if classes[i], err = openRelation(ctx, x, r.Relation); err != nil {
			return err
		}
	}
	for i, r := range rels {
		cl := classes[i]
		if vacuum && !vacuumable(cl) {
			x.warning(pgerr.Warning, "", "skipping \"%s\" --- cannot vacuum non-tables or special system tables", cl.Name)
			continue
		}
		if !doAnalyze {
			continue
		}
		if !vacuumable(cl) {
			x.warning(pgerr.Warning, "", "skipping \"%s\" --- cannot analyze non-tables or special system tables", cl.Name)
			continue
		}
		if err := analyzeRelation(ctx, x, cl, r.VaCols); err != nil {
			return err
		}
	}
	return nil
}

// vacuumable is the test of vacuum_rel (vacuum.c:2137) and analyze_rel (analyze.c:190) for the kinds
// of relation that pqlite has. A partitioned table is processed, as vacuum_rel returns for it quietly and
// analyze_rel analyzes it.
func vacuumable(cl *catalog.Class) bool { return cl.Kind == 'r' || cl.Kind == 'm' || cl.Kind == 'p' }

// optionError is an error of the option opt, with the position of its name.
func (x *Ctx) optionError(opt *nodes.DefElem, format string, args ...any) error {
	pe := pgerr.New(pgerr.SyntaxError, format, args...)
	pe.Position = x.position(opt.Loc.Start)
	return pe
}

// analyzeRelation is do_analyze_rel (analyze.c:278) without the statistics of PostgreSQL: the column
// list is checked as attnameAttNum (parse_relation.c:3621) with no system columns, and SQLite analyzes the table.
func analyzeRelation(ctx context.Context, x *Ctx, cl *catalog.Class, cols *nodes.List) error {
	if cols != nil {
		atts, err := x.Tx.Attributes(ctx, cl.OID)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, c := range cols.Items {
			name := c.(*nodes.String).Str
			if !slices.ContainsFunc(atts, func(a *catalog.Attribute) bool { return a.Name == name && !a.IsDropped }) {
				return pgerr.New(pgerr.UndefinedColumn, `column "%s" of relation "%s" does not exist`, name, cl.Name)
			}
			if seen[name] {
				return pgerr.New(pgerr.DuplicateColumn, `column "%s" of relation "%s" appears more than once`, name, cl.Name)
			}
			seen[name] = true
		}
	}
	_, err := x.Conn.Exec(ctx, "ANALYZE "+catalog.PhysTable(cl))
	return err
}
