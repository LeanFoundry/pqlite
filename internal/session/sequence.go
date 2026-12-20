package session

import (
	"context"
	"slices"

	"github.com/LeanFoundry/pqlite/internal/analyze"
	"github.com/LeanFoundry/pqlite/internal/catalog"
	"github.com/LeanFoundry/pqlite/internal/ddl"
	"github.com/LeanFoundry/pqlite/internal/pgerr"
	"github.com/LeanFoundry/pqlite/internal/sqlitex"
)

// seqLogVals is SEQ_LOG_VALS (sequence.c:48): how many values past the cached ones PostgreSQL logs at
// once, which log_cnt of the sequence shows.
const seqLogVals = 32

// seqElm is SeqTableData (sequence.c:77): what the session knows of a sequence. Like PostgreSQL's it
// belongs to the session and a rollback does not undo it.
type seqElm struct {
	oid        uint32
	filenumber uint32 // relfilenode the cached values are from
	lastValid  bool   // last is defined, for currval
	last       int64  // last value returned
	cached     int64  // last value fetched from the sequence into the cache
	increment  int64
}

// seqSave is what the transaction remembers of a sequence that nextval or setval changed, so that
// a rollback does not take the values back (R37). PostgreSQL gets this from the file of the sequence,
// which a transaction does not undo, in the same way as it does not undo the cached numbers; ALTER SEQUENCE
// that rewrites and TRUNCATE ... RESTART IDENTITY make a new file, which the end of the subtransaction that made it drops. Here the row is in
// the SQLite transaction of the writer, which a rollback does undo, so abortWrite writes the saved row of the
// first file back (restoreSequences), and ROLLBACK TO the saved row of the file that the savepoint had
// (rewriteSequences). A crash before the commit loses the values, which PostgreSQL keeps up to its last log
// record.
type seqSave struct {
	class *catalog.Class // the sequence
	files []seqFile      // the files of the transaction: the one it began with, and one for each rewrite
}

// seqFile is the last row written to one file of a sequence.
type seqFile struct {
	row ddl.SeqData // valid if has
	has bool
}

// NextVal, CurrVal, LastVal and SetVal implement pgfunc.SessionInfo. They read the catalog of the
// statement that runs, and nextval and setval write the sequence on the writer, which a statement that
// calls them holds (Plan.Writes, R33).

// seqOpen is init_sequence (sequence.c:1138) and sequence_open (sequence.c:37): the session's
// entry for the sequence oid, and its class. A relation that is no sequence is an error.
func (s *Session) seqOpen(oid uint32) (*seqElm, *catalog.Class, error) {
	if err := s.seqStatement(); err != nil {
		return nil, nil, err
	}
	elm := s.seqs[oid]
	if elm == nil {
		if s.seqs == nil {
			s.seqs = map[uint32]*seqElm{}
		}
		elm = &seqElm{oid: oid}
		s.seqs[oid] = elm
	}
	cl, err := s.analyzer.Cat.Class(s.stmtCtx, oid)
	if err != nil {
		return nil, nil, err
	}
	if cl == nil { // relation_open, relation.c:61
		return nil, nil, pgerr.New(pgerr.InternalError, "could not open relation with OID %d", oid)
	}
	if err := ddl.SequenceOpen(cl); err != nil {
		return nil, nil, err
	}
	// A sequence that was transactionally replaced since the session saw it: the numbers it cached but
	// has not issued are gone, the currval is not.
	if cl.FileNode != elm.filenumber {
		elm.filenumber = cl.FileNode
		elm.cached = elm.last
	}
	return elm, cl, nil
}

// seqStatement fails if no statement runs: the sequence functions read the catalog of the statement
// (s.analyzer, s.stmtCtx), which runQuery and execUtility set up.
func (s *Session) seqStatement() error {
	if s.analyzer == nil || s.stmtCtx == nil {
		return pgerr.New(pgerr.InternalError, "a sequence function ran outside a query")
	}
	return nil
}

// preventReadOnly is PreventCommandIfReadOnly (utility.c:404) for a sequence function.
func (s *Session) preventReadOnly(what string) error {
	if s.vars[txReadOnly].val == "on" {
		return pgerr.New(pgerr.ReadOnlySqlTransaction, "cannot execute %s in a read-only transaction", what)
	}
	return nil
}

// seqWriteConn is the writer, which the function that changes a sequence needs.
func (s *Session) seqWriteConn(what string) (*sqlitex.Conn, error) {
	if s.write == nil {
		return nil, pgerr.New(pgerr.InternalError, "%s without a writer", what)
	}
	return s.write.Conn, nil
}

// NextVal is nextval_internal (sequence.c:643) without the permission check, which pqlite has no
// privileges for, and without the checkpoint test of the WAL: a value is logged when log_cnt runs out.
func (s *Session) NextVal(oid uint32) (int64, error) {
	elm, cl, err := s.seqOpen(oid)
	if err != nil {
		return 0, err
	}
	if err := s.preventReadOnly("nextval()"); err != nil {
		return 0, err
	}
	if elm.last != elm.cached { // some numbers were cached
		elm.last += elm.increment
		s.lastSeq = elm
		return elm.last, nil
	}
	sf, err := s.analyzer.Cat.Sequence(s.stmtCtx, oid)
	if err != nil {
		return 0, err
	}
	if sf == nil {
		return 0, pgerr.New(pgerr.InternalError, "cache lookup failed for sequence %d", oid)
	}
	conn, err := s.seqWriteConn("nextval")
	if err != nil {
		return 0, err
	}
	d, err := ddl.ReadSequence(s.stmtCtx, conn, cl)
	if err != nil {
		return 0, err
	}
	incby, maxv, minv, cache := sf.Increment, sf.Max, sf.Min, sf.Cache
	last, next, result := d.Last, d.Last, d.Last
	fetch, log := cache, d.LogCnt
	var rescnt int64
	if !d.Called {
		rescnt++ // return last_value if not is_called
		fetch--
	}
	if log < fetch || !d.Called { // forced log to satisfy local demand for values
		fetch += seqLogVals
		log = fetch
	}
	for fetch != 0 { // try to fetch cache [+ log ] numbers
		// Check MAXVALUE for ascending sequences and MINVALUE for descending sequences.
		if incby > 0 {
			if maxv >= 0 && next > maxv-incby || maxv < 0 && next+incby > maxv {
				if rescnt > 0 {
					break // stop fetching
				}
				if !sf.Cycle {
					return 0, pgerr.New(pgerr.SequenceGeneratorLimitExceeded, `nextval: reached maximum value of sequence "%s" (%d)`, cl.Name, maxv)
				}
				next = minv
			} else {
				next += incby
			}
		} else {
			if minv < 0 && next < minv-incby || minv >= 0 && next+incby < minv {
				if rescnt > 0 {
					break
				}
				if !sf.Cycle {
					return 0, pgerr.New(pgerr.SequenceGeneratorLimitExceeded, `nextval: reached minimum value of sequence "%s" (%d)`, cl.Name, minv)
				}
				next = maxv
			} else {
				next += incby
			}
		}
		fetch--
		if rescnt < cache {
			log--
			rescnt++
			last = next
			if rescnt == 1 { // the first one is what to return
				result = next
			}
		}
	}
	log -= fetch // adjust for any unfetched numbers
	if err := s.writeSeq(conn, cl, ddl.SeqData{Last: last, LogCnt: log, Called: true}); err != nil {
		return 0, err
	}
	// Save the info in the session's cache.
	elm.increment = incby
	elm.last = result // last returned number
	elm.cached = last // last fetched number
	elm.lastValid = true
	s.lastSeq = elm
	return result, nil
}

// Keeps implements Backend: the session holds a value that currval gives, or a cursor WITH HOLD.
func (s *Session) Keeps() bool {
	for _, c := range s.sqlCursors {
		if c.hold {
			return true
		}
	}
	for _, e := range s.seqs {
		if e.lastValid {
			return true
		}
	}
	return false
}

// CurrVal is currval_oid (sequence.c:878).
func (s *Session) CurrVal(oid uint32) (int64, error) {
	elm, cl, err := s.seqOpen(oid)
	if err != nil {
		return 0, err
	}
	if !elm.lastValid {
		return 0, pgerr.New(pgerr.ObjectNotInPrerequisiteState, `currval of sequence "%s" is not yet defined in this session`, cl.Name)
	}
	return elm.last, nil
}

// LastVal is lastval (sequence.c:909).
func (s *Session) LastVal() (int64, error) {
	notDefined := pgerr.New(pgerr.ObjectNotInPrerequisiteState, "lastval is not yet defined in this session")
	if s.lastSeq == nil {
		return 0, notDefined
	}
	if err := s.seqStatement(); err != nil {
		return 0, err
	}
	// Someone may have dropped the sequence since the last nextval().
	cl, err := s.analyzer.Cat.Class(s.stmtCtx, s.lastSeq.oid)
	if err != nil {
		return 0, err
	}
	if cl == nil {
		return 0, notDefined
	}
	return s.lastSeq.last, nil
}

// SetVal is do_setval (sequence.c:951), which setval_oid and setval3_oid call; it returns next.
func (s *Session) SetVal(oid uint32, next int64, called bool) (int64, error) {
	elm, cl, err := s.seqOpen(oid)
	if err != nil {
		return 0, err
	}
	sf, err := s.analyzer.Cat.Sequence(s.stmtCtx, oid)
	if err != nil {
		return 0, err
	}
	if sf == nil {
		return 0, pgerr.New(pgerr.InternalError, "cache lookup failed for sequence %d", oid)
	}
	if err := s.preventReadOnly("setval()"); err != nil {
		return 0, err
	}
	conn, err := s.seqWriteConn("setval")
	if err != nil {
		return 0, err
	}
	if next < sf.Min || next > sf.Max {
		return 0, pgerr.New(pgerr.NumericValueOutOfRange, `setval: value %d is out of bounds for sequence "%s" (%d..%d)`, next, cl.Name, sf.Min, sf.Max)
	}
	// Set the currval() state only if called, and in any case forget the cached numbers.
	if called {
		elm.last = next
		elm.lastValid = true
	}
	elm.cached = elm.last
	if err := s.writeSeq(conn, cl, ddl.SeqData{Last: next, Called: called}); err != nil {
		return 0, err
	}
	return next, nil
}

// savedSeq is the entry of seqSaved for the sequence oid, made with the one file that it has until a rewrite.
func (s *Session) savedSeq(oid uint32) *seqSave {
	sv := s.seqSaved[oid]
	if sv == nil {
		if s.seqSaved == nil {
			s.seqSaved = map[uint32]*seqSave{}
		}
		sv = &seqSave{files: make([]seqFile, 1)}
		s.seqSaved[oid] = sv
	}
	return sv
}

// writeSeq writes the row of the sequence cl, and keeps it for a rollback (seqSave) as the last row of the
// file that the sequence has now.
func (s *Session) writeSeq(conn *sqlitex.Conn, cl *catalog.Class, r ddl.SeqData) error {
	if err := ddl.WriteSequence(s.stmtCtx, conn, cl, r, false); err != nil {
		return err
	}
	sv := s.savedSeq(cl.OID)
	sv.class = cl
	sv.files[len(sv.files)-1] = seqFile{r, true}
	return nil
}

// TextRegClass implements pgfunc.SessionInfo with text_regclass (regproc.c:1774) on the catalog and
// search path of the statement that runs.
func (s *Session) TextRegClass(text string) (uint32, error) {
	if err := s.seqStatement(); err != nil {
		return 0, err
	}
	return s.analyzer.TextRegclass(s.stmtCtx, text)
}

// BinaryCoercible implements pgfunc.SessionInfo with IsBinaryCoercible (parse_coerce.c:3033) on the
// catalog of the statement that runs.
func (s *Session) BinaryCoercible(src, target uint32) (bool, error) {
	if s.analyzer == nil || s.stmtCtx == nil {
		return false, pgerr.New(pgerr.InternalError, "binary_coercible ran outside a query")
	}
	return s.analyzer.IsBinaryCoercible(s.stmtCtx, src, target)
}

// liveAnalyzer is a copy of the analyzer on the search path that the setting has now, as FormatType
// reads it.
func (s *Session) liveAnalyzer() (*analyze.Analyzer, error) {
	a := *s.analyzer
	var err error
	_, a.Path, err = s.livePath(s.stmtCtx, a.Cat)
	return &a, err
}

// ParseTypeString implements pgfunc.SessionInfo with parseTypeString (parse_type.c:785) on the catalog
// and search path of the statement that runs.
func (s *Session) ParseTypeString(text string) (uint32, int32, error) {
	if s.analyzer == nil || s.stmtCtx == nil {
		return 0, 0, pgerr.New(pgerr.InternalError, "pg_input_is_valid ran outside a query")
	}
	a, err := s.liveAnalyzer()
	if err != nil {
		return 0, 0, err
	}
	oid, typmod, _, err := a.ParseTypeString(s.stmtCtx, text, false)
	return oid, typmod, err
}

// RegNameValid implements pgfunc.SessionInfo for the reg* types that RegIn resolves: whether the input function of
// the type takes the name, as it reports to an ErrorSaveContext, which is how pg_input_is_valid asks. Any other
// error is raised.
func (s *Session) RegNameValid(typ uint32, text string) (bool, error) {
	_, ok, err := s.RegIn(typ, text, true)
	return ok, err
}

// DomainConstrained implements pgfunc.SessionInfo: whether the type oid is a domain with a NOT NULL or a CHECK, in it or in a
// domain that it stands on. Their tests are SQL that the input function of a domain does not run, so what asks the input function
// whether a text is valid (pg_input_is_valid) refuses such a domain.
func (s *Session) DomainConstrained(oid uint32) (bool, error) {
	if s.analyzer == nil || s.stmtCtx == nil {
		return false, pgerr.New(pgerr.InternalError, "a domain test ran outside a query")
	}
	return s.analyzer.Cat.DomainConstrained(s.stmtCtx, oid)
}

// TypeSchemaName implements pgfunc.SessionInfo: the name of the schema and the name of the type oid, which an error that names
// a type carries as its SCHEMA NAME and DATATYPE NAME fields (errdatatype, domains.c:407).
func (s *Session) TypeSchemaName(oid uint32) (schema, name string, err error) {
	if s.analyzer == nil || s.stmtCtx == nil {
		return "", "", pgerr.New(pgerr.InternalError, "a type name was asked outside a query")
	}
	t, err := s.analyzer.Cat.Type(s.stmtCtx, oid)
	if err != nil || t == nil {
		return "", "", err
	}
	ns, err := s.analyzer.Cat.Namespace(s.stmtCtx, t.Namespace)
	if err != nil || ns == nil {
		return "", "", err
	}
	return ns.Name, t.Name, nil
}

// seqAltered is ddl.Ctx.SeqAltered. AlterSequence (sequence.c:529) always forgets the numbers the session
// has cached, whether or not the sequence was rewritten; currval is kept. A rewrite gives the sequence a
// new file, so the values taken from now on are in the file that a rollback drops, while the values
// taken before stay (see seqSave).
func (s *Session) seqAltered(oid uint32, rewrote bool) {
	if elm := s.seqs[oid]; elm != nil {
		elm.cached = elm.last
	}
	if rewrote {
		sv := s.savedSeq(oid)
		sv.files = append(sv.files, seqFile{})
	}
}

// seqState is a copy of what the session knows of sequences at one moment, which seqMark takes before a
// statement that may be replayed and seqRestore puts back: the entries of seqs, the sequence that lastval
// reads (its OID, 0 for none), and the rows of seqSaved. Nothing in it is shared with the session.
type seqState struct {
	seqs  map[uint32]seqElm
	last  uint32
	saved map[uint32]seqSave
}

// seqMark copies the session's sequence state (U13). The files of a sequence are only added by ALTER SEQUENCE and TRUNCATE ... RESTART IDENTITY,
// which no statement that is replayed runs, so the copy of seqs and seqSaved is the whole state of a statement.
func (s *Session) seqMark() seqState {
	m := seqState{seqs: make(map[uint32]seqElm, len(s.seqs)), saved: make(map[uint32]seqSave, len(s.seqSaved))}
	for oid, e := range s.seqs {
		m.seqs[oid] = *e
	}
	for oid, sv := range s.seqSaved {
		c := *sv
		c.files = slices.Clone(sv.files)
		m.saved[oid] = c
	}
	if s.lastSeq != nil {
		m.last = s.lastSeq.oid
	}
	return m
}

// seqRestore sets the sequence state back to m. The values go back into the structs that the session already
// has, and an entry that the statement made is dropped; lastSeq points into the restored map again.
func (s *Session) seqRestore(m seqState) {
	for oid := range s.seqs {
		if _, ok := m.seqs[oid]; !ok {
			delete(s.seqs, oid)
		}
	}
	for oid, e := range m.seqs {
		if s.seqs[oid] == nil {
			if s.seqs == nil {
				s.seqs = map[uint32]*seqElm{}
			}
			s.seqs[oid] = new(seqElm)
		}
		*s.seqs[oid] = e
	}
	s.lastSeq = s.seqs[m.last]
	s.seqSaved = nil
	if len(m.saved) > 0 {
		s.seqSaved = make(map[uint32]*seqSave, len(m.saved))
		for oid, sv := range m.saved {
			sv.files = slices.Clone(sv.files)
			s.seqSaved[oid] = &sv
		}
	}
}

// restoreSequences writes the rows that nextval and setval left in the transaction that has just rolled
// back, in a short transaction of their own on the writer, which a Commit hook commits as it does any other. If the
// transaction fails to start the values are lost, as they are in a crash.
//
// A sequence that the transaction created has no table any more, so the write fails. The session then
// forgets it, which is only defensive: an OID is never used twice (Tx.NewOID), so nothing finds the
// entry again, and lastval checks that the sequence exists. A sequence that was created, altered
// with a rewrite and used keeps its entry for the same reason: it has no saved row to write.
func (s *Session) restoreSequences() {
	saved := s.seqSaved
	s.seqSaved = nil
	if len(saved) == 0 {
		return
	}
	ctx := context.Background()
	conn := s.write.Conn
	if _, err := conn.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		return
	}
	if s.handler.commit != nil {
		if err := conn.StartCapture(s.handler.cat.IsTemp); err != nil {
			conn.Exec(ctx, "ROLLBACK")
			return
		}
	}
	for oid, sv := range saved {
		s.writeSaved(ctx, conn, oid, sv, sv.files[0])
	}
	commit := func() error {
		_, err := conn.Exec(ctx, "COMMIT")
		return err
	}
	var err error
	if s.handler.commit == nil {
		err = commit()
	} else if segs, cerr := conn.EndCapture(); cerr != nil {
		err = cerr
	} else {
		_, err = s.handler.callCommit(ctx, conn, segs, nil, commit)
	}
	if err != nil {
		conn.DropCapture()
		conn.Exec(ctx, "ROLLBACK")
	}
}

// rewriteSequences is restoreSequences for ROLLBACK TO the savepoint that has frame f (D13): the rollback has
// taken the rows of the sequences back with the rest of the work, and nextval does not give a number twice, so
// the last row of the file that each sequence had at the savepoint is written again, in the transaction that
// goes on. The files that the sequence got since are dropped. A sequence that the savepoint created is forgotten.
func (s *Session) rewriteSequences(ctx context.Context, f frame) {
	for oid, sv := range s.seqSaved {
		n := max(min(f.files[oid], len(sv.files)), 1) // a sequence that the savepoint did not see had its first file
		sv.files = sv.files[:n]
		s.writeSaved(ctx, s.write.Conn, oid, sv, sv.files[n-1])
	}
}

// writeSaved writes the row f of the sequence oid on conn, if it has one, and forgets a sequence whose row cannot
// be written.
func (s *Session) writeSaved(ctx context.Context, conn *sqlitex.Conn, oid uint32, sv *seqSave, f seqFile) {
	if !f.has {
		return
	}
	if err := ddl.WriteSequence(ctx, conn, sv.class, f.row, false); err != nil {
		delete(s.seqs, oid)
		delete(s.seqSaved, oid)
		if s.lastSeq != nil && s.lastSeq.oid == oid {
			s.lastSeq = nil
		}
	}
}
