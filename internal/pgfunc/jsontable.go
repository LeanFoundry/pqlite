package pgfunc

import (
	"encoding/json"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/pgjsonb"
	"github.com/LeanFoundry/pqlite/internal/pgjsonpath"
	"github.com/LeanFoundry/pqlite/internal/pgtypes"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// JSON_TABLE as the executor runs it: JsonTableInitPlan, JsonTableResetRowPattern and the JsonTablePlanNextRow functions
// of jsonpath_exec.c (:4102-4400). The helper finds the rows of the plan, each as the row pattern item and the ordinal of
// every path scan at that row; the columns are the JSON_VALUE, JSON_QUERY and JSON_EXISTS that the rewriter evaluates
// over those rows.

// JsonTablePlan is a path scan, or the sibling join of Left and Right, of the plan that helper -72 takes as JSON text.
// Item and Ord are the columns of the row set that hold the row pattern item (as jsonb text) and the ordinal of the
// scan, -1 for none; both are NULL on a row where the scan has no current item.
type JsonTablePlan struct {
	Left  *JsonTablePlan `json:"l,omitempty"`
	Right *JsonTablePlan `json:"r,omitempty"`
	Path  string         `json:"p,omitempty"`
	Err   bool           `json:"e,omitempty"`
	Item  int            `json:"i"`
	Ord   int            `json:"o"`
	Child *JsonTablePlan `json:"c,omitempty"`
}

// jtState is JsonTablePlanState.
type jtState struct {
	plan        *JsonTablePlan
	path        *pgjsonpath.Path
	parent      *jtState
	nested      *jtState
	left, right *jtState
	found       *jvList
	pos         int
	current     *jv // nil when there is no current row
	text        []byte
	hasText     bool
	ordinal     int64
}

// jtRun is the execution of helper -72.
type jtRun struct {
	c     *Ctx
	vars  *pgjsonb.Value
	bad   map[string]error
	dts   map[string]*jvDT
	ids   *passIDs
	held  int64
	scans []*jtState // the path scans that a row records
}

// jsonTable is helper -72: the document (NULL gives no rows), the number of columns of the row set, the plan as JSON
// text, then the name, type OID and value of each PASSING variable. The answer is the rows in the form of
// pgtypes.RowSetWriter, or NULL for no row. What the run reserves is given back when it ends.
func jsonTable(c *Ctx, args []pgtypes.Datum) (pgtypes.Datum, error) {
	if c == nil || len(args) < 3 || (len(args)-3)%3 != 0 {
		return nil, badArgs(HelperJsonTable, "a context and the document, the number of columns and the plan, then three values for each variable")
	}
	if args[0] == nil {
		return nil, nil
	}
	docText, err := argString(args, 0)
	if err != nil {
		return nil, err
	}
	ncols, err := argInt(args, 1)
	if err != nil {
		return nil, err
	}
	planText, err := argString(args, 2)
	if err != nil {
		return nil, err
	}
	var plan JsonTablePlan
	if err := json.Unmarshal([]byte(planText), &plan); err != nil || ncols < 0 {
		return nil, badArgs(HelperJsonTable, "a plan in JSON")
	}
	r := &jtRun{c: c}
	defer func() { c.Mem.Release(r.held) }()
	if err := r.reserve(4 * int64(len(docText))); err != nil {
		return nil, err
	}
	doc := pgjsonb.Decode(docText)
	if doc == nil {
		return nil, pgerr.New(pgerr.InternalError, "pgfunc: stored jsonb %q is not JSON", docText)
	}
	q := &jsonExprCall{c: c}
	defer func() { c.Mem.Release(q.reserved) }()
	if r.vars, r.bad, r.dts, r.ids, err = q.passing(args[3:]); err != nil {
		return nil, err
	}
	root, err := r.init(&plan, nil)
	if err != nil {
		return nil, err
	}
	if err := r.reset(root, jvOf(doc)); err != nil {
		return nil, err
	}

	w := pgtypes.NewRowSetWriter(int(ncols))
	row := make([]pgtypes.Datum, ncols)
	rows := 0
	for {
		more, err := r.next(root)
		if err != nil {
			return nil, err
		}
		if !more {
			break
		}
		if rows++; rows&255 == 0 && c.Cancel != nil {
			if err := c.Cancel(); err != nil {
				return nil, err
			}
		}
		clear(row)
		for _, s := range r.scans {
			if s.current == nil {
				continue
			}
			if i := s.plan.Item; i >= 0 && i < len(row) {
				if !s.hasText {
					s.text, s.hasText = s.current.value().Append(nil), true
				}
				row[i] = string(s.text)
			}
			if i := s.plan.Ord; i >= 0 && i < len(row) {
				row[i] = s.ordinal
			}
		}
		before := w.Size()
		if err := w.Add(row); err != nil {
			return nil, err
		}
		if w.Size()+rowSetHeader > sqlitex.MaxRowSize {
			return nil, pgerr.New(pgerr.ProgramLimitExceeded, "the rows of a JSON_TABLE for one outer row are too big: maximum size %d bytes", sqlitex.MaxRowSize)
		}
		if err := r.reserve(int64(w.Size() - before)); err != nil {
			return nil, err
		}
	}
	if rows == 0 {
		return nil, nil
	}
	blob := w.Bytes()
	if err := r.reserve(int64(len(blob))); err != nil {
		return nil, err
	}
	return blob, nil
}

// reserve counts n bytes against the memory limit until the run ends.
func (r *jtRun) reserve(n int64) error {
	if err := r.c.Mem.Reserve(n); err != nil {
		return err
	}
	r.held += n
	return nil
}

// init is JsonTableInitPlan: the state of the plan and, for a path scan, of its nested plan.
func (r *jtRun) init(plan *JsonTablePlan, parent *jtState) (*jtState, error) {
	s := &jtState{plan: plan, parent: parent, found: &jvList{}}
	var err error
	if plan.Left != nil {
		if s.left, err = r.init(plan.Left, parent); err != nil {
			return nil, err
		}
		s.right, err = r.init(plan.Right, parent)
		return s, err
	}
	if s.path, err = parsePath(plan.Path); err != nil {
		return nil, err
	}
	if plan.Item >= 0 || plan.Ord >= 0 {
		r.scans = append(r.scans, s)
	}
	if plan.Child != nil {
		s.nested, err = r.init(plan.Child, s)
	}
	return s, err
}

// reset is JsonTableResetRowPattern: the row pattern of the scan s for the item, which an error that the path does not
// raise empties.
func (r *jtRun) reset(s *jtState, item *jv) error {
	r.c.Mem.Release(s.found.held)
	r.held -= s.found.held
	s.found = &jvList{}
	res, err := jsonPathRunVars(r.c, s.path, item.value(), r.vars, r.bad, r.dts, r.ids, s.plan.Err, s.found, true)
	r.held += s.found.held
	if err != nil {
		return err
	}
	if res == jperError {
		r.c.Mem.Release(s.found.held)
		r.held -= s.found.held
		s.found = &jvList{}
	}
	s.pos, s.current, s.hasText, s.ordinal = 0, nil, false, 0
	return nil
}

// next is JsonTablePlanNextRow: false when the plan has no more rows.
func (r *jtRun) next(s *jtState) (bool, error) {
	if s.plan.Left != nil {
		more, err := r.next(s.left)
		if err != nil || more {
			return more, err
		}
		return r.next(s.right)
	}
	// JsonTablePlanScanNextRow: the nested plan joins the current row first.
	if s.current != nil && s.nested != nil {
		if more, err := r.next(s.nested); err != nil || more {
			return more, err
		}
	}
	if s.pos >= len(s.found.items) {
		s.current, s.hasText = nil, false
		return false, nil
	}
	s.current, s.hasText = s.found.items[s.pos], false
	s.pos++
	s.ordinal++
	if s.nested != nil {
		if err := r.resetNested(s.nested); err != nil {
			return false, err
		}
		if _, err := r.next(s.nested); err != nil {
			return false, err
		}
	}
	return true, nil
}

// resetNested is JsonTableResetNestedPlan: the row pattern of a nested plan from the current row of its parent.
func (r *jtRun) resetNested(s *jtState) error {
	if s.plan.Left != nil {
		if err := r.resetNested(s.left); err != nil {
			return err
		}
		return r.resetNested(s.right)
	}
	if s.parent.current != nil {
		return r.reset(s, s.parent.current)
	}
	return nil
}
