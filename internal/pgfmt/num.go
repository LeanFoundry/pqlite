package pgfmt

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/LeanFoundry/pqlite/internal/pgerr"
)

// The number engine of formatting.c: NUM_processor and its helpers. The C code walks a C string with
// pointers; here a C string is a byte slice and a pointer an index, with a NUL for every index beyond the
// end.

// MAX_ROMAN_LEN is formatting.c:291: 'MMMDCCCLXXXVIII' (3888) is the longest valid roman numeral.
const MAX_ROMAN_LEN = 15

// NUM_MAX_ITEM_SIZ is formatting.c:115.
const NUM_MAX_ITEM_SIZ = 8

// int_to_roman is formatting.c:5193: the upper-case Roman numerals of number, not blank-padded
// (NUM_processor converts as needed), or '###############' if number is out of range.
func int_to_roman(number int) string {
	// This range limit is the same as in Oracle(TM).
	if number > 3999 || number < 1 {
		return fill_str('#', MAX_ROMAN_LEN)
	}

	// Convert to decimal, then examine each digit
	var sb strings.Builder
	numstr := strconv.Itoa(number)
	for i, ln := 0, len(numstr); i < len(numstr); i, ln = i+1, ln-1 {
		num := int(numstr[i]) - ('0' + 1)
		if num < 0 {
			continue // ignore zeroes
		}
		// switch on current column position
		switch ln {
		case 4:
			for ; num >= 0; num-- {
				sb.WriteString("M")
			}
		case 3:
			sb.WriteString(rm100[num])
		case 2:
			sb.WriteString(rm10[num])
		case 1:
			sb.WriteString(rm1[num])
		}
	}
	return sb.String()
}

// numProc is struct NUMProc (formatting.c:403). For to_char, number is the C string of digits that it prints;
// for to_number it is the buffer that receives the digits read from inout. numberP, inoutP, lastRelevant and
// the C pointers are indexes into them (lastRelevant is -1 for NULL).
type numProc struct {
	num          *NUMDesc
	isToChar     bool
	signWrote    bool // was sign written
	numCount     int  // number of write digits
	numIn        bool // is inside number
	numCurr      int  // current position in number
	outPreSpaces int  // spaces before first digit

	sign         byte // '+', '-' or 0
	number       []byte
	numberP      int
	lastRelevant int
	out          []byte // the result of to_char

	inout    []byte // the input of to_number
	inoutP   int
	readDec  bool // to_number: decimal point was read
	readPost int  // to_number: number of digits read after the decimal point
	readPre  int  // to_number: number of digits read before the decimal point

	// the locale values, which are those of the C locale (D4 of the plan)
	lNegativeSign, lPositiveSign, decimal, lThousandsSep, lCurrencySymbol string
}

// at is the byte at index i of the number, NUL beyond its end.
func (np *numProc) at(i int) byte {
	if i < len(np.number) {
		return np.number[i]
	}
	return 0
}

// cstr is the C string at the start of b: up to the first NUL.
func cstr(b []byte) string {
	if i := indexNUL(b); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

func indexNUL(b []byte) int {
	for i, c := range b {
		if c == 0 {
			return i
		}
	}
	return -1
}

// NUM_prepare_locale is formatting.c:5405. The locales pqlite accepts are C and en_US: in both the signs, the
// decimal point and the thousands separator are the fallbacks of the C code, and only the currency symbol of
// en_US ("$") differs from the C fallback (a space).
func (np *numProc) prepareLocale() {
	np.lNegativeSign = "-"
	np.lPositiveSign = "+"
	np.decimal = "."
	np.lThousandsSep = ","
	np.lCurrencySymbol = " "
	if np.num.currency != "" {
		np.lCurrencySymbol = np.num.currency
	}
}

// get_last_relevant_decnum is formatting.c:5487: the index of the last relevant number after the decimal
// point (12.0500: the '5'; 12.0000: the '.'), or -1 if there is no decimal point.
func get_last_relevant_decnum(num []byte) int {
	s := cstr(num)
	p := strings.IndexByte(s, '.')
	if p < 0 {
		return -1
	}
	result := p
	for i := p + 1; i < len(s); i++ {
		if s[i] != '0' {
			result = i
		}
	}
	return result
}

// isPredecSpace is IS_PREDEC_SPACE (formatting.c:5640).
func (np *numProc) isPredecSpace() bool {
	return !np.num.IS_ZERO() && np.numberP == 0 && np.at(0) == '0' && np.num.Post != 0
}

// NUM_add_locale_symbol is formatting.c:5915. The symbols are one byte long, so none is truncated.
func (np *numProc) addLocaleSymbol(pattern string) {
	np.out = append(np.out, pattern...)
}

// NUM_numpart_to_char is formatting.c:5730: add a digit or the sign to the output.
func (np *numProc) numpartToChar(id int) {
	if np.num.IS_ROMAN() {
		return
	}

	np.numIn = false

	// Write sign if real number will write to output. Note: IS_PREDEC_SPACE() handle "9.9" --> " .1"
	if !np.signWrote &&
		(np.numCurr >= np.outPreSpaces || (np.num.IS_ZERO() && np.num.ZeroStart == np.numCurr)) &&
		(!np.isPredecSpace() || (np.lastRelevant >= 0 && np.at(np.lastRelevant) == '.')) {
		switch {
		case np.num.IS_LSIGN():
			if np.num.Lsign == NUM_LSIGN_PRE {
				if np.sign == '-' {
					np.addLocaleSymbol(np.lNegativeSign)
				} else {
					np.addLocaleSymbol(np.lPositiveSign)
				}
				np.signWrote = true
			}
		case np.num.IS_BRACKET():
			if np.sign == '+' {
				np.out = append(np.out, ' ')
			} else {
				np.out = append(np.out, '<')
			}
			np.signWrote = true
		case np.sign == '+':
			if !np.num.IS_FILLMODE() {
				np.out = append(np.out, ' ') // Write +
			}
			np.signWrote = true
		case np.sign == '-': // Write -
			np.out = append(np.out, '-')
			np.signWrote = true
		}
	}

	// digits / FM / Zero / Dec. point
	if id == NUM_9 || id == NUM_0 || id == NUM_D || id == NUM_DEC {
		if np.numCurr < np.outPreSpaces && (np.num.ZeroStart > np.numCurr || !np.num.IS_ZERO()) {
			// Write blank space
			if !np.num.IS_FILLMODE() {
				np.out = append(np.out, ' ')
			}
		} else if np.num.IS_ZERO() && np.numCurr < np.outPreSpaces && np.num.ZeroStart <= np.numCurr {
			// Write ZERO
			np.out = append(np.out, '0')
			np.numIn = true
		} else {
			// Write Decimal point
			if np.at(np.numberP) == '.' {
				if np.lastRelevant < 0 || np.at(np.lastRelevant) != '.' {
					np.addLocaleSymbol(np.decimal) // Write DEC/D
				} else if np.num.IS_FILLMODE() && np.lastRelevant >= 0 && np.at(np.lastRelevant) == '.' {
					// Ora 'n' -- FM9.9 --> 'n.'
					np.addLocaleSymbol(np.decimal) // Write DEC/D
				}
			} else {
				// Write Digits
				switch {
				case np.lastRelevant >= 0 && np.numberP > np.lastRelevant && id != NUM_0:
				case np.isPredecSpace():
					// '0.1' -- 9.9 --> '  .1'
					if !np.num.IS_FILLMODE() {
						np.out = append(np.out, ' ')
					} else if np.lastRelevant >= 0 && np.at(np.lastRelevant) == '.' {
						// '0' -- FM9.9 --> '0.'
						np.out = append(np.out, '0')
					}
				default:
					np.out = append(np.out, np.at(np.numberP)) // Write DIGIT
					np.numIn = true
				}
			}
			// do no exceed string length
			if np.at(np.numberP) != 0 {
				np.numberP++
			}
		}

		end := np.numCount
		if np.outPreSpaces != 0 {
			end++
		}
		if np.num.IS_DECIMAL() {
			end++
		}

		if np.lastRelevant >= 0 && np.lastRelevant == np.numberP {
			end = np.numCurr
		}

		if np.numCurr+1 == end {
			if np.signWrote && np.num.IS_BRACKET() {
				if np.sign == '+' {
					np.out = append(np.out, ' ')
				} else {
					np.out = append(np.out, '>')
				}
			} else if np.num.IS_LSIGN() && np.num.Lsign == NUM_LSIGN_POST {
				if np.sign == '-' {
					np.addLocaleSymbol(np.lNegativeSign)
				} else {
					np.addLocaleSymbol(np.lPositiveSign)
				}
			}
		}
	}

	np.numCurr++
}

// inAt is the byte at index i of the input of to_number, NUL beyond its end.
func (np *numProc) inAt(i int) byte {
	if i >= 0 && i < len(np.inout) {
		return np.inout[i]
	}
	return 0
}

// overloadTest is OVERLOAD_TEST (formatting.c:1063): the end of the input is reached.
func (np *numProc) overloadTest() bool { return np.inoutP >= len(np.inout) }

// amountTest is AMOUNT_TEST (formatting.c:1064): at least s bytes remain in the input.
func (np *numProc) amountTest(s int) bool { return np.inoutP <= len(np.inout)-s }

// inHasPrefix is strncmp(inout_p, sym, len(sym)) == 0 for a symbol that fits (amountTest).
func (np *numProc) inHasPrefix(sym string) bool {
	return string(np.inout[np.inoutP:np.inoutP+len(sym)]) == sym
}

// putNumber writes c at index i of the buffer of to_number, which grows as C's palloc'd buffer is large
// enough for.
func (np *numProc) putNumber(i int, c byte) {
	for len(np.number) <= i {
		np.number = append(np.number, 0)
	}
	np.number[i] = c
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// romanVal is ROMAN_VAL (formatting.c:279): the value of a roman numeral, or 0 if c isn't one.
func romanVal(c byte) int {
	switch c {
	case 'I':
		return 1
	case 'V':
		return 5
	case 'X':
		return 10
	case 'L':
		return 50
	case 'C':
		return 100
	case 'D':
		return 500
	case 'M':
		return 1000
	}
	return 0
}

// isValidSubComb is IS_VALID_SUB_COMB (formatting.c:271).
func isValidSubComb(curr, next byte) bool {
	return (curr == 'I' && (next == 'V' || next == 'X')) ||
		(curr == 'X' && (next == 'L' || next == 'C')) ||
		(curr == 'C' && (next == 'D' || next == 'M'))
}

// roman_to_int is formatting.c:5255: it converts a roman numeral (standard form) at the input to an integer
// between 1 and 3999 and moves inoutP past the characters consumed. It returns -1 if the input is invalid.
func (np *numProc) roman_to_int() int {
	result := 0
	var romanChars [MAX_ROMAN_LEN]byte
	var romanValues [MAX_ROMAN_LEN]int
	repeatCount := 1
	vCount, lCount, dCount := 0, 0, 0
	subtractionEncountered := false
	lastSubtractedValue := 0

	// Skip any leading whitespace. Perhaps we should limit the amount of space skipped to MAX_ROMAN_LEN, but
	// that seems unnecessarily picky.
	for !np.overloadTest() && isspace(np.inAt(np.inoutP)) {
		np.inoutP++
	}

	// Collect and decode valid roman numerals, consuming at most MAX_ROMAN_LEN characters. We do this in a
	// separate loop to avoid repeated decoding and because the main loop needs to know when it's at the last
	// numeral.
	length := 0
	for ; length < MAX_ROMAN_LEN && !np.overloadTest(); length++ {
		currChar := pgAsciiToupper(np.inAt(np.inoutP))
		currValue := romanVal(currChar)

		if currValue == 0 {
			break // Not a valid roman numeral.
		}
		romanChars[length] = currChar
		romanValues[length] = currValue
		np.inoutP++
	}

	if length == 0 {
		return -1 // No valid roman numerals.
	}

	// Check for valid combinations and compute the represented value.
	for i := 0; i < length; i++ {
		currChar := romanChars[i]
		currValue := romanValues[i]

		// Ensure no numeral greater than or equal to the subtracted numeral appears after a subtraction.
		if subtractionEncountered && currValue >= lastSubtractedValue {
			return -1
		}

		// V, L, and D should not appear before a larger numeral, nor should they be repeated.
		if (vCount != 0 && currValue >= romanVal('V')) ||
			(lCount != 0 && currValue >= romanVal('L')) ||
			(dCount != 0 && currValue >= romanVal('D')) {
			return -1
		}
		switch currChar {
		case 'V':
			vCount++
		case 'L':
			lCount++
		case 'D':
			dCount++
		}

		if i < length-1 {
			// Compare current numeral to next numeral.
			nextChar := romanChars[i+1]
			nextValue := romanValues[i+1]

			// If the current value is less than the next value, handle subtraction. Verify valid subtractive
			// combinations and update the result accordingly.
			if currValue < nextValue {
				if !isValidSubComb(currChar, nextChar) {
					return -1
				}

				// Reject cases where same numeral is repeated with subtraction (e.g. 'MCCM' or 'DCCCD').
				if repeatCount > 1 {
					return -1
				}

				// We are going to skip nextChar, so first make checks needed for V, L, and D. These are the
				// same as we'd have applied if we reached nextChar without a subtraction.
				if (vCount != 0 && nextValue >= romanVal('V')) ||
					(lCount != 0 && nextValue >= romanVal('L')) ||
					(dCount != 0 && nextValue >= romanVal('D')) {
					return -1
				}
				switch nextChar {
				case 'V':
					vCount++
				case 'L':
					lCount++
				case 'D':
					dCount++
				}

				// Skip the next numeral as it is part of the subtractive combination.
				i++

				// Update state.
				repeatCount = 1
				subtractionEncountered = true
				lastSubtractedValue = currValue
				result += nextValue - currValue
			} else {
				// For same numerals, check for repetition.
				if currChar == nextChar {
					repeatCount++
					if repeatCount > 3 {
						return -1
					}
				} else {
					repeatCount = 1
				}
				result += currValue
			}
		} else {
			// This is the last numeral; just add it to the result.
			result += currValue
		}
	}

	return result
}

// NUM_numpart_from_char is formatting.c:5515: number extraction for to_number.
func (np *numProc) numpartFromChar(id int) {
	isread := false

	if np.overloadTest() {
		return
	}

	if np.inAt(np.inoutP) == ' ' {
		np.inoutP++
	}

	if np.overloadTest() {
		return
	}

	// read sign before number
	if np.number[0] == ' ' && (id == NUM_0 || id == NUM_9) && np.readPre+np.readPost == 0 {
		if np.num.IS_LSIGN() && np.num.Lsign == NUM_LSIGN_PRE {
			// locale sign
			if x := len(np.lNegativeSign); x != 0 && np.amountTest(x) && np.inHasPrefix(np.lNegativeSign) {
				np.inoutP += x
				np.number[0] = '-'
			} else if x := len(np.lPositiveSign); x != 0 && np.amountTest(x) && np.inHasPrefix(np.lPositiveSign) {
				np.inoutP += x
				np.number[0] = '+'
			}
		} else {
			// simple + - < >
			if np.inAt(np.inoutP) == '-' || (np.num.IS_BRACKET() && np.inAt(np.inoutP) == '<') {
				np.number[0] = '-' // set -
				np.inoutP++
			} else if np.inAt(np.inoutP) == '+' {
				np.number[0] = '+' // set +
				np.inoutP++
			}
		}
	}

	if np.overloadTest() {
		return
	}

	// read digit or decimal point
	if isDigit(np.inAt(np.inoutP)) {
		if np.readDec && np.readPost == np.num.Post {
			return
		}

		np.putNumber(np.numberP, np.inAt(np.inoutP))
		np.numberP++

		if np.readDec {
			np.readPost++
		} else {
			np.readPre++
		}

		isread = true
	} else if np.num.IS_DECIMAL() && !np.readDec {
		// We need not test IS_LDECIMAL(Np->Num) explicitly here, because Np->decimal is always just "." if we
		// don't have a D format token. So we just unconditionally match to Np->decimal.
		x := len(np.decimal)
		if x != 0 && np.amountTest(x) && np.inHasPrefix(np.decimal) {
			np.inoutP += x - 1
			np.putNumber(np.numberP, '.')
			np.numberP++
			np.readDec = true
			isread = true
		}
	}

	if np.overloadTest() {
		return
	}

	// Read sign behind "last" number
	//
	// We need sign detection because determine exact position of post-sign is difficult:
	//
	// FM9999.9999999S -> 123.001-   9.9S -> .5-   FM9.999999MI -> 5.01-
	if np.number[0] == ' ' && np.readPre+np.readPost > 0 {
		// locale sign (NUM_S) is always anchored behind a last number, if: - locale sign expected - last read
		// char was NUM_0/9 or NUM_DEC - and next char is not digit
		if np.num.IS_LSIGN() && isread && np.inoutP+1 < len(np.inout) && !isDigit(np.inAt(np.inoutP+1)) {
			tmp := np.inoutP
			np.inoutP++

			if x := len(np.lNegativeSign); x != 0 && np.amountTest(x) && np.inHasPrefix(np.lNegativeSign) {
				np.inoutP += x - 1 // -1 .. NUM_processor() do inout_p++
				np.number[0] = '-'
			} else if x := len(np.lPositiveSign); x != 0 && np.amountTest(x) && np.inHasPrefix(np.lPositiveSign) {
				np.inoutP += x - 1 // -1 .. NUM_processor() do inout_p++
				np.number[0] = '+'
			}
			if np.number[0] == ' ' {
				// no sign read
				np.inoutP = tmp
			}
		} else if !isread && !np.num.IS_LSIGN() && (np.num.IS_PLUS() || np.num.IS_MINUS()) {
			// try read non-locale sign, which happens only if format is not exact and we cannot determine
			// sign position of MI/PL/SG, an example:
			//
			// FM9.999999MI -> 5.01-
			//
			// if (.... && IS_LSIGN(Np->Num)==false) prevents read wrong formats like to_number('1 -', '9S')
			// where sign is not anchored to last number.
			//
			// simple + -
			if c := np.inAt(np.inoutP); c == '-' || c == '+' {
				// NUM_processor() do inout_p++
				np.number[0] = c
			}
		}
	}
}

// NUM_eat_non_data_chars is formatting.c:5931: skip over n input characters, but only if they aren't numeric
// data.
func (np *numProc) eatNonDataChars(n int) {
	for ; n > 0; n-- {
		if np.overloadTest() {
			break // end of input
		}
		if strings.IndexByte("0123456789.,+-", np.inAt(np.inoutP)) >= 0 {
			break // it's a data character
		}
		np.inoutP += mblen(string(np.inout[np.inoutP:]))
	}
}

// NUM_processor is formatting.c:5946. For to_char it formats the C string number, the digits that the caller
// made, with the node list of the template: outPreSpaces is the count of blanks before the first digit and
// sign is '+', '-' or 0, and the result ends at its first NUL, as C does. For to_number (isToChar false) it
// reads the input inout and returns the digits for numeric_in, with num.Pre and num.Post updated; number is
// then a buffer, and outPreSpaces and sign are 0. num is changed.
func NUM_processor(node []FormatNode, num *NUMDesc, inout []byte, number []byte, outPreSpaces int, sign byte, isToChar bool) (string, error) {
	np := &numProc{num: num, isToChar: isToChar, number: number, inout: inout, lastRelevant: -1}

	if np.num.ZeroStart != 0 {
		np.num.ZeroStart--
	}

	if np.num.IS_EEEE() {
		if !np.isToChar {
			return "", pgerr.New(pgerr.FeatureNotSupported, "\"EEEE\" not supported for input")
		}
		return cstr(number), nil
	}

	// Sign
	if isToChar {
		np.sign = sign

		// MI/PL/SG - write sign itself and not in number
		if np.num.IS_PLUS() || np.num.IS_MINUS() {
			// need sign unless both are set
			np.signWrote = !(np.num.IS_PLUS() && !np.num.IS_MINUS())
		} else {
			if np.sign != '-' {
				if np.num.IS_FILLMODE() {
					np.num.Flag &^= NUM_F_BRACKET
				}
			}

			// needn't sign
			np.signWrote = np.sign == '+' && np.num.IS_FILLMODE() && !np.num.IS_LSIGN()

			if np.num.Lsign == NUM_LSIGN_PRE && np.num.Pre == np.num.PreLsignNum {
				np.num.Lsign = NUM_LSIGN_POST
			}
		}
	}

	// Count
	np.numCount = np.num.Post + np.num.Pre - 1

	if isToChar {
		np.outPreSpaces = outPreSpaces

		if np.num.IS_FILLMODE() && np.num.IS_DECIMAL() {
			np.lastRelevant = get_last_relevant_decnum(np.number)

			// If any '0' specifiers are present, make sure we don't strip those digits. But don't advance
			// last_relevant beyond the last character of the Np->number string, which is a hazard if the
			// number got shortened due to precision limitations.
			if np.lastRelevant >= 0 && np.num.ZeroEnd > np.outPreSpaces {
				lastZeroPos := len(cstr(np.number)) - 1
				lastZeroPos = min(lastZeroPos, np.num.ZeroEnd-np.outPreSpaces)
				if np.lastRelevant < lastZeroPos {
					np.lastRelevant = lastZeroPos
				}
			}
		}

		if !np.signWrote && np.outPreSpaces == 0 {
			np.numCount++
		}
	} else {
		np.outPreSpaces = 0
		np.putNumber(0, ' ') // sign space
		np.putNumber(1, 0)
	}

	np.numIn = false
	np.numCurr = 0

	// Locale
	np.prepareLocale()

	// Processor direct cycle
	if isToChar {
		np.numberP = 0
	} else {
		np.numberP = 1 // first char is space for sign
	}

	for i := range node {
		n := &node[i]
		if n.Type == NODE_TYPE_END {
			break
		}

		if !isToChar {
			// Check at least one byte remains to be scanned. (In actions below, must use amountTest if we
			// want to read more bytes than that.)
			if np.overloadTest() {
				break
			}
		}

		// Format pictures actions
		if n.Type != NODE_TYPE_ACTION {
			// In TO_CHAR, non-pattern characters in the format are copied to the output. In TO_NUMBER, we
			// skip one input character for each non-pattern format character, whether or not it matches the
			// format character.
			if isToChar {
				np.out = append(np.out, n.Character...)
			} else {
				np.inoutP += mblen(string(np.inout[np.inoutP:]))
			}
			continue
		}

		// 'NUM_S' note: The locale sign is anchored to number and we read/write it when we work with
		// first or last number (NUM_0/NUM_9). This is why NUM_S is missing in switch().
		//
		// Notice the "Np->inout_p++" at the bottom of the loop. This is why most of the actions advance
		// inout_p one less than you might expect. In cases where we don't want that increment to happen, a
		// switch case ends with "continue" not "break".
		switch n.Key.ID {
		case NUM_9, NUM_0, NUM_DEC, NUM_D:
			if isToChar {
				np.numpartToChar(n.Key.ID)
				continue
			}
			np.numpartFromChar(n.Key.ID)

		case NUM_COMMA:
			if isToChar {
				if !np.numIn {
					if np.num.IS_FILLMODE() {
						continue
					}
					np.out = append(np.out, ' ')
				} else {
					np.out = append(np.out, ',')
				}
			} else {
				if !np.numIn {
					if np.num.IS_FILLMODE() {
						continue
					}
				}
				if np.inAt(np.inoutP) != ',' {
					continue
				}
			}

		case NUM_G:
			pattern := np.lThousandsSep
			if isToChar {
				if !np.numIn {
					if np.num.IS_FILLMODE() {
						continue
					}
					// just in case there are MB chars
					np.out = append(np.out, strings.Repeat(" ", utf8.RuneCountInString(pattern))...)
				} else {
					np.out = append(np.out, pattern...)
				}
			} else {
				if !np.numIn {
					if np.num.IS_FILLMODE() {
						continue
					}
				}

				// Because L_thousands_sep typically contains data characters (either '.' or ','), we can't
				// use NUM_eat_non_data_chars here. Instead skip only if the input matches L_thousands_sep.
				if np.amountTest(len(pattern)) && np.inHasPrefix(pattern) {
					np.inoutP += len(pattern) - 1
				} else {
					continue
				}
			}

		case NUM_L:
			if isToChar {
				np.out = append(np.out, np.lCurrencySymbol...)
			} else {
				np.eatNonDataChars(utf8.RuneCountInString(np.lCurrencySymbol))
				continue
			}

		case NUM_RN, NUM_rn:
			if isToChar {
				s := cstr(np.number[np.numberP:])
				if n.Key.ID == NUM_rn {
					s = asc_tolower(s)
				}
				if np.num.IS_FILLMODE() {
					np.out = append(np.out, s...)
				} else {
					np.out = append(np.out, strings.Repeat(" ", max(15-len(s), 0))...)
					np.out = append(np.out, s...)
				}
			} else {
				romanResult := np.roman_to_int()
				if romanResult < 0 {
					return "", pgerr.New(pgerr.InvalidTextRepresentation, "invalid Roman numeral")
				}
				digits := strconv.Itoa(romanResult)
				for j := 0; j < len(digits); j++ {
					np.putNumber(np.numberP+j, digits[j])
				}
				np.numberP += len(digits)
				np.num.Pre = len(digits)
				np.num.Post = 0
				continue // roman_to_int ate all the chars
			}

		case NUM_th, NUM_TH:
			if np.num.IS_ROMAN() || np.at(0) == '#' || np.sign == '-' || np.num.IS_DECIMAL() {
				continue
			}
			if !isToChar {
				// All variants of 'th' and 'TH' occupy 2 characters
				np.eatNonDataChars(2)
				continue
			}
			typ := TH_UPPER
			if n.Key.ID == NUM_th {
				typ = TH_LOWER
			}
			th, err := get_th(cstr(np.number), typ)
			if err != nil {
				return "", err
			}
			np.out = append(np.out, th...)

		case NUM_MI:
			if isToChar {
				switch {
				case np.sign == '-':
					np.out = append(np.out, '-')
				case np.num.IS_FILLMODE():
					continue
				default:
					np.out = append(np.out, ' ')
				}
			} else if np.inAt(np.inoutP) == '-' {
				np.number[0] = '-'
			} else {
				np.eatNonDataChars(1)
				continue
			}

		case NUM_PL:
			if isToChar {
				switch {
				case np.sign == '+':
					np.out = append(np.out, '+')
				case np.num.IS_FILLMODE():
					continue
				default:
					np.out = append(np.out, ' ')
				}
			} else if np.inAt(np.inoutP) == '+' {
				np.number[0] = '+'
			} else {
				np.eatNonDataChars(1)
				continue
			}

		case NUM_SG:
			if isToChar {
				np.out = append(np.out, np.sign)
			} else if c := np.inAt(np.inoutP); c == '-' || c == '+' {
				np.number[0] = c
			} else {
				np.eatNonDataChars(1)
				continue
			}

		default:
			continue
		}
		np.inoutP++
	}

	if isToChar {
		return cstr(np.out), nil
	}

	if np.number[np.numberP-1] == '.' {
		np.number[np.numberP-1] = 0
	} else {
		np.putNumber(np.numberP, 0)
	}

	// Correction - precision of dec. number
	np.num.Post = np.readPost

	return cstr(np.number), nil
}
