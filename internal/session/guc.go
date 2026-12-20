package session

import (
	"slices"
	"strings"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// gucVar is one setting of a session. Its value is kept as the text
// parseValue returns.
type gucVar struct {
	def     *def
	name    string // the spelling SHOW prints; a placeholder keeps the one it was made with
	val     string
	reset   string // what RESET goes back to: the default, or what the server or the startup packet set
	touched bool   // SET changed it since the last RESET: RESET ALL has work to do
	stack   *stackEntry
}

// stackEntry is what guc.c keeps for a setting changed in a transaction (GucStack, guc_tables.h). A setting has
// one entry for each nest level that changed it, the innermost first.
type stackEntry struct {
	state   stackState
	level   int // the nest level: 1 is the transaction, each savepoint adds one (guc.c:2235)
	prev    *stackEntry
	prior   string // the value before this level
	touched bool   // prior's touched
	masked  string // the value SET gave, while SET LOCAL hides it
}

type stackState uint8

const (
	stSet      stackState = iota // only SET: COMMIT keeps the value
	stLocal                      // only SET LOCAL: COMMIT restores prior
	stSetLocal                   // SET, then SET LOCAL: COMMIT restores masked
	stSave                       // a function's SET clause: the end of the call restores prior, as at abort
)

// setMode says who is changing a setting, which decides what it may change.
type setMode uint8

const (
	modeSQL     setMode = iota // SET, RESET and set_config
	modeStartup                // a startup parameter or an option
	modeConfig                 // the server's own configuration
)

// checkError is a refusal of a string setting's check function. msg replaces
// the usual message about the invalid value when it is not empty. err is an error that the check
// function raised itself, which is the error of the statement.
type checkError struct {
	msg, detail string
	err         error
}

// index returns the position in builtins of the setting whose lower-case name
// is key, or -1.
func index(key string) int {
	i, ok := slices.BinarySearchFunc(builtins, key, func(d def, key string) int {
		return strings.Compare(lower(d.name), key)
	})
	if !ok {
		return -1
	}
	return i
}

// validCustomName is valid_custom_variable_name: two or more identifiers
// separated by dots.
func validCustomName(name string) bool {
	sep, start := false, true
	for i := 0; i < len(name); i++ {
		switch c := name[i]; {
		case c == '.':
			if start {
				return false
			}
			sep, start = true, true
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c == '_', c >= 0x80:
			start = false
		case !start && (c >= '0' && c <= '9' || c == '$'):
		default:
			return false
		}
	}
	return sep && !start
}

// find returns the setting called name, in any case. With create, a valid
// custom name that does not exist yet becomes a placeholder.
func (s *Session) find(name string, create bool) (*gucVar, error) {
	key := lower(name)
	if i := index(key); i >= 0 {
		return &s.vars[i], nil
	}
	if v, ok := s.ph[key]; ok {
		return v, nil
	}
	if create && strings.Contains(name, ".") {
		if !validCustomName(name) {
			e := pgerr.New("42602", `invalid configuration parameter name "%s"`, name)
			e.Detail = "Custom parameter names must be two or more simple identifiers separated by dots."
			return nil, e
		}
		if prefix, _, _ := strings.Cut(name, "."); prefix == reservedPrefix {
			e := pgerr.New("42602", `invalid configuration parameter name "%s"`, name)
			e.Detail = `"` + reservedPrefix + `" is a reserved prefix.`
			return nil, e
		}
		v := &gucVar{def: placeholderDef, name: name}
		s.ph[key] = v
		return v, nil
	}
	return nil, pgerr.New("42704", `unrecognized configuration parameter "%s"`, name)
}

// checkContext refuses a change the setting's context does not allow.
func checkContext(v *gucVar, m setMode) error {
	if m == modeConfig {
		return nil
	}
	switch v.def.ctx {
	case ctxInternal:
		return pgerr.New("55P02", `parameter "%s" cannot be changed`, v.name)
	case ctxPostmaster:
		return pgerr.New("55P02", `parameter "%s" cannot be changed without restarting the server`, v.name)
	case ctxSighup:
		return pgerr.New("55P02", `parameter "%s" cannot be changed now`, v.name)
	}
	return nil
}

// coerce validates in for v and returns the value to store.
func (s *Session) coerce(v *gucVar, in string) (string, error) {
	d := v.def
	if d.kind != kString {
		return parseValue(v, in)
	}
	if d.fl&fIsName != 0 {
		in = clipName(in)
	}
	if d.check == nil {
		return in, nil
	}
	out, ce := d.check(s, v, in)
	if ce == nil {
		return out, nil
	}
	if ce.err != nil {
		return "", ce.err
	}
	e := invalidValue(v.name, in, "")
	if ce.msg != "" {
		e.Message = ce.msg
	}
	e.Detail = ce.detail
	return "", e
}

// setVar is set_config_with_handle. A nil value goes back to the reset value.
// SQL changes follow the transaction; startup and configuration values become
// the reset value too.
func (s *Session) setVar(name string, value *string, local bool, m setMode) (*gucVar, error) {
	v, err := s.find(name, m != modeConfig)
	if err != nil {
		return nil, err
	}
	if err := checkContext(v, m); err != nil {
		return nil, err
	}
	if value == nil && v.def.fl&fNoReset != 0 && m == modeSQL {
		return nil, pgerr.New("0A000", `parameter "%s" cannot be reset`, v.name)
	}
	val := v.reset
	if value != nil {
		if val, err = s.coerce(v, *value); err != nil {
			return nil, err
		}
		if e := v.def.hook; e != nil && m == modeSQL {
			if pe := e(s, v, val); pe != nil {
				return nil, pe
			}
		}
	}
	if m != modeSQL {
		v.val, v.reset = val, val
		return v, nil
	}
	s.push(v, local)
	v.val, v.touched = val, value != nil
	if v == &s.vars[transactionTimeout] {
		s.assignTxTimeout()
	}
	return v, nil
}

// push is push_old_value (guc.c:2134): it saves the value v has before this nest level changes it, and keeps
// track of SET and SET LOCAL. The nest level is the transaction, plus one for each savepoint and each running
// call of a function with a SET clause.
func (s *Session) push(v *gucVar, local bool) {
	if s.tx == txNone { // a default or a startup value: there is no transaction to undo it
		return
	}
	level := len(s.frames) + s.fnLevels + 1
	switch e := v.stack; {
	case e == nil || e.level < level:
		st := stSet
		if local {
			st = stLocal
		}
		v.stack = &stackEntry{state: st, level: level, prev: e, prior: v.val, touched: v.touched}
		if e == nil {
			s.stacked = append(s.stacked, v)
		}
	case !local:
		e.state = stSet
	case e.state == stSet:
		e.masked, e.state = v.val, stSetLocal
	}
}

// endSub is AtEOXact_GUC (guc.c:2262) for the nest level of a savepoint: when the savepoint ends in ROLLBACK TO,
// every setting goes back to its value before that level and the levels above it. When it ends in RELEASE, each
// entry merges into the one of the level below, or moves down a level if there is none there.
func (s *Session) endSub(commit bool, level int) {
	kept := s.stacked[:0]
	for _, v := range s.stacked {
		for e := v.stack; e != nil && e.level >= level; e = v.stack {
			prev := e.prev
			switch {
			case !commit || e.state == stSave:
				v.val, v.touched = e.prior, e.touched
			case prev == nil || prev.level < e.level-1:
				e.level--
				continue
			case e.state == stSet:
				prev.state = stSet
			case e.state == stLocal:
				if prev.state == stSet { // LOCAL migrates down
					prev.masked, prev.state = e.prior, stSetLocal
				}
			default: // stSetLocal: copy down the masked state
				prev.masked, prev.state = e.masked, stSetLocal
			}
			v.stack = prev
		}
		if v.stack != nil {
			kept = append(kept, v)
		}
	}
	s.stacked = kept
}

// endTx is AtEOXact_GUC: at COMMIT SET stays, SET LOCAL goes; at ROLLBACK
// everything goes. The savepoints that are still open end first, as commit or
// abort of the block ends them.
func (s *Session) endTx(commit bool) {
	s.deferral = nil // SET CONSTRAINTS lasts as long as the transaction (AfterTriggerEndXact, trigger.c:5370)
	for level := len(s.frames) + 1; level >= 2; level-- {
		s.endSub(commit, level)
	}
	for _, v := range s.stacked {
		e := v.stack
		v.stack = nil
		switch {
		case commit && e.state == stSet:
		case commit && e.state == stSetLocal:
			v.val, v.touched = e.masked, true
		default:
			v.val, v.touched = e.prior, e.touched
		}
	}
	s.stacked = s.stacked[:0]
}

// resetAll is RESET ALL: the settings SQL has changed go back to their reset
// values, except those that are not for a session to reset.
func (s *Session) resetAll() {
	reset := func(v *gucVar) {
		if !v.touched || v.def.ctx < ctxSuset || v.def.fl&fNoResetAll != 0 {
			return
		}
		s.push(v, false)
		v.val, v.touched = v.reset, false
		if v == &s.vars[transactionTimeout] {
			s.assignTxTimeout()
		}
	}
	for i := range s.vars {
		reset(&s.vars[i])
	}
	for _, v := range s.ph {
		reset(v)
	}
}
