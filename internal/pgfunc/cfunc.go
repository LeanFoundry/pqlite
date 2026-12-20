package pgfunc

import (
	"path"
	"strings"
	"sync"
)

// The functions of CREATE FUNCTION ... LANGUAGE C. PostgreSQL loads the symbol from a shared
// library; pqlite has no loader, so a Go package registers its functions under the library's base
// name and the link symbol (RegisterC), and a pg_proc row of language C finds its function there.

// cKey names a function of a library.
type cKey struct{ library, symbol string }

var (
	cFuncs = map[cKey]Func{} // filled by init functions only
	// bound holds the functions of pg_proc rows of language C by OID (BindC), read by Ctx.Call after the
	// registry has no function of the OID. It is process-wide and keyed by OID alone, which holds for the
	// one database that a process serves; two databases in one process would clash on equal OIDs.
	bound sync.Map // uint32 -> boundFunc
)

type boundFunc struct {
	f      Func
	strict bool
}

// RegisterC adds the Go function that stands behind symbol of library, the base name of the file
// (CLibrary). It is called from init functions.
func RegisterC(library, symbol string, f Func) {
	k := cKey{library, symbol}
	if _, dup := cFuncs[k]; dup {
		panic("pgfunc: C function " + library + ", " + symbol + " registered twice")
	}
	cFuncs[k] = f
}

// CLibrary is the key of a library file name as written in CREATE FUNCTION: its base name without
// directory and suffix, so '$libdir/regress', '/pqlite/regress.so' and 'regress' are one library.
func CLibrary(file string) string {
	b := path.Base(file)
	return strings.TrimSuffix(b, path.Ext(b))
}

// HasLibraryC reports whether any function is registered for the library.
func HasLibraryC(library string) bool {
	for k := range cFuncs {
		if k.library == library {
			return true
		}
	}
	return false
}

// LookupC returns the function registered for symbol of library.
func LookupC(library, symbol string) (Func, bool) {
	f, ok := cFuncs[cKey{library, symbol}]
	return f, ok
}

// BindC makes Ctx.Call run f for the pg_proc function procOID, which is strict if its pg_proc row
// says so (the Register rule). Binding again replaces the binding.
func BindC(procOID uint32, f Func, strict bool) { bound.Store(procOID, boundFunc{f, strict}) }

// BindCProc binds procOID to the function registered for the pg_proc row's probin file and prosrc
// symbol, and reports whether there is one.
func BindCProc(procOID uint32, probin, prosrc string, strict bool) bool {
	f, ok := LookupC(CLibrary(probin), prosrc)
	if ok {
		BindC(procOID, f, strict)
	}
	return ok
}

// UnbindC drops any C binding for procOID (e.g. when a function is dropped or replaced).
func UnbindC(procOID uint32) { bound.Delete(procOID) }

// ResetBoundC drops every binding, as a restart does: a test of the rebind at planning time.
func ResetBoundC() { bound.Clear() }

func lookupBound(procOID uint32) (f Func, strict, ok bool) {
	v, ok := bound.Load(procOID)
	if !ok {
		return nil, false, false
	}
	b := v.(boundFunc)
	return b.f, b.strict, true
}
