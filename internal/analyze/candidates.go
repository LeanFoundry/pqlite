package analyze

import (
	"github.com/LeanFoundry/pqlite/internal/pgoid"
)

// candidate is a function or operator that a call may resolve to: FuncCandidateList of namelist.h.
type candidate struct {
	oid     uint32   // 0 when two functions are equally good matches
	args    []uint32 // the declared argument types, with the variadic one expanded and the defaults added
	pathpos int      // the position of the function's schema in the search path
	nvargs  int      // the arguments that the variadic parameter stands for
	ndargs  int      // the arguments that come from defaults
	// argnumbers maps the call's arguments, the defaulted ones last, to the function's parameters; nil for
	// a call in positional notation.
	argnumbers []int
}

// funcMatchArgtypes is func_match_argtypes (parse_func.c:978): the candidates that accept the
// input types, exactly or by implicit coercion. An unknown input fits any candidate.
func (p *pstate) funcMatchArgtypes(inputs []uint32, cands []*candidate) ([]*candidate, error) {
	var out []*candidate
	for _, c := range cands {
		ok, err := p.canCoerce(inputs, c.args[:len(inputs)], coerceImplicit)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// isPreferredType is IsPreferredType: the type is preferred in the category, or in any category
// when the category is 0.
func (p *pstate) isPreferredType(category byte, oid uint32) (bool, error) {
	cat, preferred, err := p.typeCategory(oid)
	if err != nil {
		return false, err
	}
	return (category == cat || category == 0) && preferred, nil
}

// keepBest returns the candidates with the highest score, in order.
func keepBest(cands []*candidate, score func(*candidate) (int, error)) ([]*candidate, error) {
	var out []*candidate
	best := 0
	for i, c := range cands {
		n, err := score(c)
		if err != nil {
			return nil, err
		}
		switch {
		case n > best || i == 0:
			best, out = n, append(out[:0], c)
		case n == best:
			out = append(out, c)
		}
	}
	return out, nil
}

// funcSelectCandidate is func_select_candidate (parse_func.c:1063): the one candidate that the
// heuristics pick among several that accept the inputs, or nil when they cannot decide. The caller
// has already found no exact match and dropped the candidates that do not accept the inputs.
func (p *pstate) funcSelectCandidate(inputs []uint32, cands []*candidate) (*candidate, error) {
	// Domains are reduced to their base types.
	base := make([]uint32, len(inputs))
	nunknowns := 0
	for i, t := range inputs {
		if t == pgoid.UNKNOWNOID {
			base[i] = t
			nunknowns++
			continue
		}
		var err error
		if base[i], err = p.getBaseType(t); err != nil {
			return nil, err
		}
	}

	// Keep the candidates with the most exact matches.
	cands, err := keepBest(cands, func(c *candidate) (int, error) {
		n := 0
		for i, t := range base {
			if t != pgoid.UNKNOWNOID && c.args[i] == t {
				n++
			}
		}
		return n, nil
	})
	if err != nil || len(cands) == 1 {
		return first(cands), err
	}

	// Keep those with exact matches or preferred types of the input's category at the arguments
	// that need coercion.
	slotCategory := make([]byte, len(base))
	for i, t := range base {
		if slotCategory[i], _, err = p.typeCategory(t); err != nil {
			return nil, err
		}
	}
	cands, err = keepBest(cands, func(c *candidate) (int, error) {
		n := 0
		for i, t := range base {
			if t == pgoid.UNKNOWNOID {
				continue
			}
			pref, err := p.isPreferredType(slotCategory[i], c.args[i])
			if err != nil {
				return 0, err
			}
			if c.args[i] == t || pref {
				n++
			}
		}
		return n, nil
	})
	if err != nil || len(cands) == 1 {
		return first(cands), err
	}

	// With no unknown input there is no heuristic left.
	if nunknowns == 0 {
		return nil, nil
	}

	// Assign a category to each unknown input: string if any candidate has it there, else the one
	// category the candidates agree on.
	slotPreferred := make([]bool, len(base))
	resolved := false
	for i, t := range base {
		if t != pgoid.UNKNOWNOID {
			continue
		}
		resolved = true
		slotCategory[i], slotPreferred[i] = 0, false
		conflict := false
		for _, c := range cands {
			cat, pref, err := p.typeCategory(c.args[i])
			if err != nil {
				return nil, err
			}
			switch {
			case slotCategory[i] == 0:
				slotCategory[i], slotPreferred[i] = cat, pref
			case cat == slotCategory[i]:
				slotPreferred[i] = slotPreferred[i] || pref
			case cat == 'S':
				slotCategory[i], slotPreferred[i] = cat, pref // string always wins
			default:
				conflict = true
			}
		}
		if conflict && slotCategory[i] != 'S' {
			resolved = false
			break
		}
	}
	if resolved {
		// Drop the candidates that accept another category at an unknown input, or a type that is
		// not preferred where some candidate takes a preferred one; keep all if that drops all.
		var kept []*candidate
		for _, c := range cands {
			keep := true
			for i, t := range base {
				if t != pgoid.UNKNOWNOID {
					continue
				}
				cat, pref, err := p.typeCategory(c.args[i])
				if err != nil {
					return nil, err
				}
				if cat != slotCategory[i] || (slotPreferred[i] && !pref) {
					keep = false
					break
				}
			}
			if keep {
				kept = append(kept, c)
			}
		}
		if len(kept) > 0 {
			cands = kept
		}
		if len(kept) == 1 {
			return kept[0], nil
		}
	}

	// Last gasp: with known and unknown inputs and all known types the same, take the unknown
	// inputs to be that type, and use the candidate that accepts them if there is just one.
	if nunknowns < len(base) {
		known := uint32(pgoid.UNKNOWNOID)
		for _, t := range base {
			if t == pgoid.UNKNOWNOID {
				continue
			}
			if known == pgoid.UNKNOWNOID {
				known = t
			} else if known != t {
				known = pgoid.UNKNOWNOID
				break
			}
		}
		if known != pgoid.UNKNOWNOID {
			all := make([]uint32, len(base))
			for i := range all {
				all[i] = known
			}
			var found *candidate
			for _, c := range cands {
				ok, err := p.canCoerce(all, c.args, coerceImplicit)
				if err != nil {
					return nil, err
				}
				if !ok {
					continue
				}
				if found != nil {
					return nil, nil // not unique
				}
				found = c
			}
			return found, nil
		}
	}
	return nil, nil
}

// first is the head of a list that is empty or has a single element, else nil.
func first(cands []*candidate) *candidate {
	if len(cands) == 1 {
		return cands[0]
	}
	return nil
}

// makeFnArguments is make_fn_arguments (parse_func.c): each argument coerced implicitly from its
// actual type to the declared one.
func (p *pstate) makeFnArguments(args []Expr, actual, declared []uint32) error {
	for i, a := range args {
		if actual[i] == declared[i] {
			continue
		}
		e, err := p.coerceType(a, actual[i], declared[i], -1, coerceImplicit, CoerceImplicitCast, -1)
		if err != nil {
			return err
		}
		args[i] = e
	}
	return nil
}
