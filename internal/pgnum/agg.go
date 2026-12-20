package pgnum

// AggState is NumericAggState (numeric.c:4934), the transition state of sum, avg and the variance
// and standard deviation family: the number of finite values, their sum and the sum of their
// squares, and the counts of NaN, +Infinity and -Infinity, which are not part of the number.
// PostgreSQL adds into a NumericSumAccum, which holds the exact sum with the largest display scale
// of its inputs; repeated Add gives the same value and display scale. The scale of the maximum
// and its count belong to the inverse transition and the combine function, which pqlite has not.
type AggState struct {
	calcSumX2       bool
	n               int64
	sumX, sumX2     Var
	nan, pInf, nInf int64
}

// NewAggState is makeNumericAggState: calcSumX2 says whether the squares are summed too.
func NewAggState(calcSumX2 bool) *AggState { return &AggState{calcSumX2: calcSumX2} }

// total is NA_TOTAL_COUNT.
func (s *AggState) total() int64 { return s.n + s.nan + s.pInf + s.nInf }

// Accum is do_numeric_accum (numeric.c:4982): it adds one non-NULL value. It cannot fail.
func (s *AggState) Accum(x Var) {
	if x.special() {
		switch x.sign {
		case signPInf:
			s.pInf++
		case signNInf:
			s.nInf++
		default:
			s.nan++
		}
		return
	}
	// accum_sum_add has no limit on the running sums: only the final make_result checks them.
	s.n++
	s.sumX = addUnchecked(s.sumX, x)
	if s.calcSumX2 {
		s.sumX2 = addUnchecked(s.sumX2, mulVar(x, x, x.dscale*2))
	}
}

// addUnchecked is add_var for two finite values, stripped as accum_sum_final leaves a sum.
func addUnchecked(a, b Var) Var {
	r := addVar(a, b)
	r.strip()
	return r
}

// special is the answer that numeric_avg and numeric_sum give when a NaN or an infinity came: NaN,
// unless only one kind of infinity did.
func (s *AggState) special() (Var, bool) {
	switch {
	case s.nan > 0, s.pInf > 0 && s.nInf > 0:
		return constNaN, true
	case s.pInf > 0:
		return constPInf, true
	case s.nInf > 0:
		return constNInf, true
	}
	return Var{}, false
}

// Sum is numeric_sum (numeric.c:6320). ok is false for the NULL result of no input.
func (s *AggState) Sum() (v Var, ok bool, err error) {
	if s.total() == 0 {
		return Var{}, false, nil
	}
	if v, ok = s.special(); ok {
		return v, true, nil
	}
	v, err = s.sumX.finish()
	return v, err == nil, err
}

// Avg is numeric_avg (numeric.c:6285): the sum divided by the count with numeric_div.
func (s *AggState) Avg() (v Var, ok bool, err error) {
	if s.total() == 0 {
		return Var{}, false, nil
	}
	if v, ok = s.special(); ok {
		return v, true, nil
	}
	sum, err := s.sumX.finish()
	if err != nil {
		return Var{}, false, err
	}
	v, err = Div(sum, fromInt64(s.n))
	return v, err == nil, err
}

// Variance is numeric_stddev_internal (numeric.c:6363), behind var_pop, var_samp, stddev_pop and
// stddev_samp. variance says variance rather than standard deviation; sample says N - 1 rather
// than N as the divisor. ok is false for NULL: no input, or one input for the sample functions.
func (s *AggState) Variance(variance, sample bool) (v Var, ok bool, err error) {
	total := s.total()
	if total == 0 || (sample && total <= 1) {
		return Var{}, false, nil
	}
	// Any NaN or infinity input gives NaN.
	if s.nan > 0 || s.pInf > 0 || s.nInf > 0 {
		return constNaN, true, nil
	}
	vN := fromInt64(s.n)
	vNminus1 := subVar(vN, constOne)
	rscale := s.sumX.dscale * 2
	sumX := mulVar(s.sumX, s.sumX, rscale)
	sumX2 := mulVar(vN, s.sumX2, rscale)
	sumX2 = subVar(sumX2, sumX) // N * sumX2 - sumX * sumX
	if cmpVar(sumX2, Var{}) <= 0 {
		return Var{}, true, nil // roundoff error can make the numerator negative
	}
	if sample {
		vNminus1 = mulVar(vN, vNminus1, 0) // N * (N - 1)
	} else {
		vNminus1 = mulVar(vN, vN, 0) // N * N
	}
	rscale = selectDivScale(sumX2, vNminus1)
	if sumX, err = divVar(sumX2, vNminus1, rscale, true, true); err != nil {
		return Var{}, false, err
	}
	if !variance {
		if sumX, err = sqrtVar(sumX, rscale); err != nil {
			return Var{}, false, err
		}
	}
	v, err = sumX.finish()
	return v, err == nil, err
}
